package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/roger-05/personal-cloud/desktop/internal/api"
	"github.com/roger-05/personal-cloud/desktop/internal/state"
)

var (
	// errNeedPull: the server's state differs from what the plan assumed.
	errNeedPull = errors.New("the server's state changed; re-reading it")

	errRescan = errors.New("a file changed while it was being processed")
)

func mapAPI(err error) error {
	switch {
	case err == nil:
		return nil
	case api.IsCode(err, "checksum_mismatch"):
		return errRescan
	case api.IsCode(err, "version_conflict"), api.IsCode(err, "revision_conflict"),
		api.IsCode(err, "folder_not_empty"), api.IsCode(err, "name_conflict"), api.IsStatus(err, 404):
		return fmt.Errorf("%w (%v)", errNeedPull, err)
	}
	return err
}

// Execution phases, in the order they run. Folders come before what goes in them, moves before content, transfers
// before deletions, and emptied directories last.
const (
	phaseMkdirLocal = iota
	phaseMkdirRemote
	phaseMoveLocal
	phaseMoveRemote
	phaseCheap
	phaseConflict
	phaseTransfer
	phaseDeleteFiles
	phaseDeleteDirs
	numPhases
)

// phasePlan says how one phase runs: on the worker pool or one op at a time, and whether to order its ops by path depth.
var phasePlan = [numPhases]struct {
	parallel bool
	depth    int // 1: shallowest first, -1: deepest first, 0: keep plan order
}{
	phaseMkdirLocal:  {depth: 1},
	phaseMkdirRemote: {depth: 1},
	phaseMoveLocal:   {depth: 1},
	phaseMoveRemote:  {depth: 1},
	phaseTransfer:    {parallel: true},
	phaseDeleteFiles: {parallel: true},
	phaseDeleteDirs:  {depth: -1},
}

func (op Op) phase() int {
	switch op.Kind {
	case OpMkdirLocal:
		return phaseMkdirLocal
	case OpMkdirRemote:
		return phaseMkdirRemote
	case OpMoveLocal:
		return phaseMoveLocal
	case OpMoveRemote, OpMoveRemoteDir:
		return phaseMoveRemote
	case OpAdopt, OpForget:
		return phaseCheap
	case OpConflict:
		return phaseConflict
	case OpDownload, OpUpload, OpCreate:
		return phaseTransfer
	case OpDeleteLocal:
		if op.Base.Kind == state.KindDir {
			return phaseDeleteDirs
		}
		return phaseDeleteFiles
	case OpDeleteRemote:
		return phaseDeleteFiles
	case OpDeleteRemoteDir:
		return phaseDeleteDirs
	}
	panic(fmt.Sprintf("engine: no execution phase for op kind %q", op.Kind))
}

func sortByDepth(l []Op, dir int) {
	sort.SliceStable(l, func(i, j int) bool {
		if di, dj := depth(l[i].Path), depth(l[j].Path); di != dj {
			return (di < dj) == (dir > 0)
		}
		return l[i].Path < l[j].Path
	})
}

// execute carries out ops phase by phase (see the phase constants), stopping at the first error.
func (e *Engine) execute(ctx context.Context, ops []Op) (int, error) {
	var phases [numPhases][]Op
	for _, op := range ops {
		ph := op.phase()
		phases[ph] = append(phases[ph], op)
	}

	done := 0
	seq := func(list []Op) error {
		for _, op := range list {
			ok, err := e.runOp(ctx, op)
			if err != nil {
				return err
			}
			if ok {
				done++
			}
		}
		return nil
	}
	pool := func(list []Op) error {
		if len(list) == 0 {
			return nil
		}
		pctx, cancel := context.WithCancel(ctx)
		defer cancel()
		work := make(chan Op)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var first error
		for i := 0; i < min(e.cfg.Workers, len(list)); i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for op := range work {
					ok, err := e.runOp(pctx, op)
					mu.Lock()
					if err != nil && first == nil {
						first = err
						cancel()
					}
					if ok {
						done++
					}
					mu.Unlock()
				}
			}()
		}
	feed:
		for _, op := range list {
			select {
			case work <- op:
			case <-pctx.Done():
				break feed
			}
		}
		close(work)
		wg.Wait()
		if first != nil {
			return first
		}
		return ctx.Err()
	}

	for ph, list := range phases {
		plan := phasePlan[ph]
		if plan.depth != 0 {
			sortByDepth(list, plan.depth)
		}
		run := seq
		if plan.parallel {
			run = pool
		}
		if err := run(list); err != nil {
			return done, err
		}
	}
	return done, nil
}

// runOp executes one operation and sorts its outcome: success, "look again" (not a failure), a network problem (stop and go offline), or a...
func (e *Engine) runOp(ctx context.Context, op Op) (bool, error) {
	err := e.dispatch(ctx, op)
	key := string(op.Kind) + "|" + op.Path
	switch {
	case err == nil:
		_ = e.db.ClearFailure(key)
		return true, nil
	case ctx.Err() != nil:
		return false, ctx.Err()
	case api.IsTransient(err):
		return false, err
	case errors.Is(err, errRescan):
		e.addTouched(op.Path)
		return false, nil
	case errors.Is(err, errNeedPull):
		e.mu.Lock()
		e.pullAgain = true
		again := e.cycleRefused[key]
		e.cycleRefused[key] = true
		e.mu.Unlock()
		if !again {
			return false, nil
		}

		fallthrough
	default:
		f, _ := e.db.RecordFailure(key, string(op.Kind), op.Path, err, time.Now())
		e.mu.Lock()
		e.counters.Errors++
		e.mu.Unlock()
		e.event("warn", "%s %s failed (attempt %d, next try in %s): %v", op.Kind, op.Path, f.Attempts,
			time.Until(f.NextTryAt).Round(time.Second), err)
		return false, nil
	}
}

func (e *Engine) dispatch(ctx context.Context, op Op) error {
	switch op.Kind {
	case OpMkdirLocal:
		return e.mkdirLocal(op)
	case OpMkdirRemote:
		return e.mkdirRemote(ctx, op)
	case OpMoveLocal:
		return e.moveLocal(op)
	case OpMoveRemote, OpMoveRemoteDir:
		return e.moveRemote(ctx, op)
	case OpAdopt:
		return e.adopt(op)
	case OpForget:
		return e.forget(op)
	case OpConflict:
		return e.conflict(ctx, op)
	case OpDownload:
		return e.download(ctx, op)
	case OpUpload, OpCreate:
		return e.upload(ctx, op)
	case OpDeleteRemote:
		return e.deleteRemote(ctx, op)
	case OpDeleteRemoteDir:
		return e.deleteRemoteDir(ctx, op)
	case OpDeleteLocal:
		return e.deleteLocal(ctx, op)
	}
	return fmt.Errorf("unknown operation %q", op.Kind)
}

// parentID is the server id of the folder that contains rel ("" = top level).
func (e *Engine) parentID(rel string) (string, error) {
	dir := path.Dir(rel)
	if dir == "." || dir == "" {
		return "", nil
	}
	b, ok := e.db.BaseByPath(dir)
	if !ok {
		return "", fmt.Errorf("the folder %q is not synchronized yet", dir)
	}
	return b.RemoteID, nil
}

func (e *Engine) count(f func(c *Counters)) {
	e.mu.Lock()
	f(&e.counters)
	e.mu.Unlock()
}

func (e *Engine) mkdirLocal(op Op) error {
	p := e.abs(op.Path)
	if fi, err := os.Lstat(p); err == nil && !fi.IsDir() {
		return fmt.Errorf("%s exists and is not a folder", op.Path)
	}
	if err := os.MkdirAll(p, 0o755); err != nil {
		return err
	}
	e.addTouched(op.Path)
	return e.db.PutBase(state.Base{RemoteID: op.ID, Path: op.Path, Kind: state.KindDir})
}

func (e *Engine) mkdirRemote(ctx context.Context, op Op) error {
	pid, err := e.parentID(op.Path)
	if err != nil {
		return err
	}
	ent, err := e.cl.CreateFolder(ctx, pid, path.Base(op.Path))
	if err != nil {
		return mapAPI(err)
	}
	if err := e.db.PutRemote(toRemote(ent)); err != nil {
		return err
	}
	return e.db.PutBase(state.Base{RemoteID: ent.ID, Path: op.Path, Kind: state.KindDir})
}

func (e *Engine) moveLocal(op Op) error {
	from, to := e.abs(op.Path), e.abs(op.To)
	if _, err := os.Lstat(from); err != nil {
		return e.db.MoveBase(op.ID, op.To)
	}
	if _, err := os.Lstat(to); err == nil {
		if _, err := e.setAside(op.To, "create-create", op.ID, "something else already existed where the server moved this item"); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	e.addTouched(op.Path, op.To)
	e.count(func(c *Counters) { c.Moved++ })
	e.event("info", "moved %s -> %s (renamed on the server)", op.Path, op.To)
	return e.db.MoveBase(op.ID, op.To)
}

func (e *Engine) moveRemote(ctx context.Context, op Op) error {
	pid, err := e.parentID(op.To)
	if err != nil {
		return err
	}
	name := path.Base(op.To)
	ent, err := e.cl.Move(ctx, op.ID, &name, true, pid, op.Remote.Revision)
	if err != nil {
		return mapAPI(err)
	}
	if err := e.db.PutRemote(toRemote(ent)); err != nil {
		return err
	}
	e.count(func(c *Counters) { c.Moved++ })
	e.event("info", "moved %s -> %s on the server", op.Path, op.To)
	return e.db.MoveBase(op.ID, op.To)
}

func (e *Engine) adopt(op Op) error {
	if op.Remote.Kind == state.KindDir || op.Base.Kind == state.KindDir {
		return e.db.PutBase(state.Base{RemoteID: op.ID, Path: op.Path, Kind: state.KindDir})
	}
	return e.db.PutBase(state.Base{RemoteID: op.ID, Path: op.Path, Kind: state.KindFile,
		SHA256: op.Remote.SHA, Size: op.Local.Size, MtimeNs: op.Local.MtimeNs, Version: op.Remote.Version})
}

func (e *Engine) forget(op Op) error {
	if op.Conflict != "" {
		e.recordConflict(op.Conflict, op.Path, "", op.ID, op.Note)
	}
	return e.db.DeleteBase(op.ID)
}

func (e *Engine) upload(ctx context.Context, op Op) error {
	abs := e.abs(op.Path)
	f, err := os.Open(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return errRescan
		}
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() != op.Local.Size || fi.ModTime().UnixNano() != op.Local.MtimeNs {
		return errRescan // changed since it was checksummed; the checksum would be a lie
	}
	tr := e.beginTransfer(op.Path, "upload", fi.Size())
	defer e.endTransfer(tr)
	progress := func(n int) { tr.done.Add(int64(n)) }

	var ent api.Entry
	if op.ID == "" {
		pid, perr := e.parentID(op.Path)
		if perr != nil {
			return perr
		}
		ent, err = e.cl.CreateFile(ctx, pid, path.Base(op.Path), op.Local.SHA, f, fi.Size(), progress)
	} else {
		ent, _, err = e.cl.PutContent(ctx, op.ID, op.BaseVersion, op.Local.SHA, f, fi.Size(), progress)
	}
	if err != nil {
		return mapAPI(err)
	}
	if err := e.db.PutRemote(toRemote(ent)); err != nil {
		return err
	}
	e.count(func(c *Counters) { c.Uploaded++ })
	e.event("info", "uploaded %s (%s)", op.Path, humanSize(fi.Size()))

	return e.db.PutBase(state.Base{RemoteID: ent.ID, Path: op.Path, Kind: state.KindFile,
		SHA256: op.Local.SHA, Size: fi.Size(), MtimeNs: op.Local.MtimeNs, Version: ent.Version})
}

func (e *Engine) download(ctx context.Context, op Op) error {
	r := op.Remote
	if r.SHA == "" {
		return fmt.Errorf("the server did not report a checksum for %s", op.Path)
	}
	part := e.metaDir("tmp", r.ID+"."+r.SHA[:16]+".part")
	tr := e.beginTransfer(op.Path, "download", r.Size)
	defer e.endTransfer(tr)

	h := sha256.New()
	var offset int64
	if fi, err := os.Stat(part); err == nil && fi.Size() > 0 && fi.Size() < r.Size {
		if pf, err := os.Open(part); err == nil {
			n, cerr := io.Copy(h, pf)
			pf.Close()
			if cerr == nil {
				offset = n
			}
		}
	}
	if offset == 0 {
		h.Reset()
		_ = os.Remove(part)
	}
	body, resumed, _, err := e.cl.Download(ctx, r.ID, offset, r.SHA)
	if err != nil {
		return mapAPI(err)
	}
	defer body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	if resumed {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
		h.Reset()
		offset = 0
	}
	out, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	tr.done.Store(offset)
	written := offset
	buf := make([]byte, 256<<10)
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				out.Close()
				return werr
			}
			h.Write(buf[:n])
			written += int64(n)
			tr.done.Add(int64(n))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return rerr
		}
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != r.SHA {
		// Either the file changed on the server since we read its state (the common case) or the bytes were damaged.
		_ = os.Remove(part)
		return fmt.Errorf("%w (downloaded content does not match the expected checksum)", errNeedPull)
	}
	if err := e.install(op, part); err != nil {
		return err
	}
	if op.Conflict != "" {
		e.recordConflict(op.Conflict, op.Path, "", op.ID, op.Note)
	}
	e.count(func(c *Counters) { c.Downloaded++ })
	e.event("info", "downloaded %s (%s)", op.Path, humanSize(written))
	return nil
}

// install moves a verified download into place without ever overwriting something the user may have changed.
func (e *Engine) install(op Op, part string) error {
	r := op.Remote
	target := e.abs(op.Path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	finish := func() error {
		fi, err := os.Stat(target)
		if err != nil {
			return err
		}
		e.addTouched(op.Path)
		_ = e.db.PutHashes([]state.HashEntry{{Path: op.Path, Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano(), SHA256: r.SHA}})
		return e.db.PutBase(state.Base{RemoteID: op.ID, Path: op.Path, Kind: state.KindFile,
			SHA256: r.SHA, Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano(), Version: r.Version})
	}

	if op.ExpectSHA == "" {
		// The path must be empty.
		if err := os.Link(part, target); err == nil {
			_ = os.Remove(part)
			return finish()
		} else if os.IsExist(err) {
			return errRescan
		}
		if _, err := os.Lstat(target); err == nil {
			return errRescan
		}
		if err := os.Rename(part, target); err != nil {
			return err
		}
		return finish()
	}

	backup := e.metaDir("tmp", r.ID+".replaced")
	_ = os.Remove(backup)
	if err := os.Rename(target, backup); err != nil {
		if os.IsNotExist(err) {
			if err := os.Rename(part, target); err != nil {
				return err
			}
			return finish()
		}
		return err
	}
	got, err := HashFile(context.Background(), backup)
	if err != nil {
		_ = os.Rename(backup, target)
		return err
	}
	if err := os.Rename(part, target); err != nil {
		_ = os.Rename(backup, target)
		return err
	}
	if got == op.ExpectSHA {
		e.trashFile(backup, op.Path)
	} else {
		copyRel := e.conflictPath(op.Path)
		if err := os.MkdirAll(filepath.Dir(e.abs(copyRel)), 0o755); err == nil && os.Rename(backup, e.abs(copyRel)) == nil {
			e.recordConflict("edit-edit", op.Path, copyRel, op.ID, "edited while the server's version was being downloaded: both were kept")
			e.addTouched(copyRel)
		} else {
			e.trashFile(backup, op.Path)
		}
	}
	return finish()
}

func (e *Engine) deleteRemote(ctx context.Context, op Op) error {
	err := e.cl.DeleteFile(ctx, op.ID, op.BaseVersion)
	if err != nil && !api.IsStatus(err, 404) {
		return mapAPI(err)
	}
	_ = e.db.MarkRemoteDeleted(op.ID)
	e.count(func(c *Counters) { c.DeletedRemote++ })
	e.event("info", "deleted %s on the server (it was deleted here)", op.Path)
	return e.db.DeleteBase(op.ID)
}

func (e *Engine) deleteRemoteDir(ctx context.Context, op Op) error {
	err := e.cl.DeleteFolder(ctx, op.ID)
	if err != nil && !api.IsStatus(err, 404) {
		return mapAPI(err)
	}
	_ = e.db.MarkRemoteDeleted(op.ID)
	e.count(func(c *Counters) { c.DeletedRemote++ })
	e.event("info", "deleted folder %s on the server (it was deleted here)", op.Path)
	return e.db.DeleteBase(op.ID)
}

// deleteLocal removes a local item because the server deleted it.
func (e *Engine) deleteLocal(ctx context.Context, op Op) error {
	ent, err := e.cl.GetEntry(ctx, op.ID)
	if err != nil {
		return mapAPI(err)
	}
	if !ent.Deleted {
		return fmt.Errorf("%w (the server still has %s)", errNeedPull, op.Path)
	}
	p := e.abs(op.Path)
	fi, err := os.Lstat(p)
	if err != nil {
		return e.db.DeleteBase(op.ID)
	}
	if op.Base.Kind == state.KindDir {
		return e.deleteLocalDir(op, p, fi)
	}
	if !fi.Mode().IsRegular() {
		return errRescan
	}
	sha, err := HashFile(ctx, p)
	if err != nil {
		return err
	}
	if sha != op.Base.SHA256 {
		return errRescan // edited since the plan was made: keep it
	}
	e.trashFile(p, op.Path)
	e.addTouched(op.Path)
	e.count(func(c *Counters) { c.DeletedLocal++ })
	e.event("info", "removed %s (deleted on the server; kept in %s)", op.Path, filepath.Join(MetaDir, "trash"))
	return e.db.DeleteBase(op.ID)
}

func (e *Engine) deleteLocalDir(op Op, p string, fi os.FileInfo) error {
	if !fi.IsDir() {
		return errRescan
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		if err := os.Remove(p); err != nil {
			return err
		}
	} else if e.onlyIgnored(op.Path) {
		e.trashFile(p, op.Path)
	} else {
		// There is local content the server has never seen.
		e.event("info", "kept folder %s: it was deleted on the server but still holds files that are not there", op.Path)
		return e.db.DeleteBase(op.ID)
	}
	e.addTouched(op.Path)
	e.count(func(c *Counters) { c.DeletedLocal++ })
	e.event("info", "removed folder %s (deleted on the server)", op.Path)
	return e.db.DeleteBase(op.ID)
}

// onlyIgnored reports whether everything below dir is something the engine does not synchronize anyway (.DS_Store and the like).
func (e *Engine) onlyIgnored(rel string) bool {
	only := true
	_ = filepath.WalkDir(e.abs(rel), func(p string, d os.DirEntry, err error) error {
		if err != nil || !only {
			return nil
		}
		r, ok := relPath(e.root, p)
		if !ok || r == rel {
			return nil
		}
		if !e.ignore(r) {
			only = false
		}
		if d.IsDir() && e.ignore(r) {
			return filepath.SkipDir
		}
		return nil
	})
	return only
}

// trashFile moves src into .pcsync/trash/<timestamp>/<rel>.
func (e *Engine) trashFile(src, rel string) {
	dst := e.metaDir("trash", time.Now().Format("20060102-150405"), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
		if err = os.Rename(src, dst); err == nil {
			return
		}
	}
	// Could not preserve it; leaving it where it is beats losing it.
	e.event("warn", "could not move %s to the trash folder; left in place", rel)
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
