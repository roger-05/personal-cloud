package engine

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

var unsafeLabel = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (e *Engine) conflictPath(rel string) string {
	dir, name := path.Split(rel)
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	label := strings.Trim(unsafeLabel.ReplaceAllString(e.cfg.DeviceName, "-"), "-")
	if label == "" {
		label = "device"
	}
	stamp := time.Now().Format("2006-01-02 150405")
	for i := 1; ; i++ {
		suffix := fmt.Sprintf(" (conflicted copy %s %s)", label, stamp)
		if i > 1 {
			suffix = fmt.Sprintf(" (conflicted copy %s %s %d)", label, stamp, i)
		}
		cand := dir + stem + suffix + ext
		if _, err := os.Lstat(e.abs(cand)); os.IsNotExist(err) {
			if _, taken := e.db.BaseByPath(cand); !taken {
				return cand
			}
		}
	}
}

// moveAside renames a local item to a conflict-copy name (an atomic rename, so the user's data is safe from the instant it happens).
func (e *Engine) moveAside(rel string) (string, error) {
	copyRel := e.conflictPath(rel)
	if err := os.MkdirAll(filepath.Dir(e.abs(copyRel)), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(e.abs(rel), e.abs(copyRel)); err != nil {
		return "", err
	}
	e.addTouched(rel, copyRel)
	return copyRel, nil
}

func (e *Engine) setAside(rel, kind, id, note string) (string, error) {
	copyRel, err := e.moveAside(rel)
	if err != nil {
		return "", err
	}
	e.recordConflict(kind, rel, copyRel, id, note)
	return copyRel, nil
}

func (e *Engine) recordConflict(kind, rel, copyRel, id, note string) {
	if _, err := e.db.AddConflict(state.Conflict{Kind: kind, Path: rel, CopyPath: copyRel, RemoteID: id, Note: note}); err != nil {
		e.event("warn", "could not record the conflict on %s: %v", rel, err)
	}
	e.count(func(c *Counters) { c.Conflicts++ })
	if copyRel != "" {
		e.event("warn", "conflict on %s (%s): %s -> kept as %s", rel, kind, note, copyRel)
	} else {
		e.event("warn", "conflict on %s (%s): %s", rel, kind, note)
	}
}

// conflict preserves the local item next to the server's and puts the server's version in the original place.
func (e *Engine) conflict(ctx context.Context, op Op) error {
	copyRel, err := e.moveAside(op.Path)
	if err != nil {
		return err
	}
	var rerr error
	if op.Remote.Kind == state.KindDir {
		rerr = e.mkdirLocal(Op{Path: op.Path, ID: op.ID})
	} else {
		rerr = e.download(ctx, Op{Kind: OpDownload, Path: op.Path, ID: op.ID, Remote: op.Remote})
	}
	if rerr != nil {
		if _, err := os.Lstat(e.abs(op.Path)); os.IsNotExist(err) {
			_ = os.Rename(e.abs(copyRel), e.abs(op.Path))
		}
		e.addTouched(op.Path, copyRel)
		return rerr
	}
	e.recordConflict(op.Conflict, op.Path, copyRel, op.ID, op.Note)
	return nil
}

func (e *Engine) ResolveConflict(id int64, action string) error {
	e.cycleMu.Lock()
	defer e.cycleMu.Unlock()
	c, err := e.db.GetConflict(id)
	if err != nil {
		return fmt.Errorf("no conflict with id %d", id)
	}
	if c.ResolvedAt != nil {
		return fmt.Errorf("conflict %d was already resolved (%s)", id, c.Resolution)
	}
	switch action {
	case "keep-local", "keep-remote", "keep-both":
	default:
		return fmt.Errorf("unknown resolution %q (use keep-local, keep-remote or keep-both)", action)
	}
	if c.CopyPath == "" {
		if err := e.db.ResolveConflict(id, "acknowledged"); err != nil {
			return err
		}
		return nil
	}
	copyAbs, origAbs := e.abs(c.CopyPath), e.abs(c.Path)
	_, copyErr := os.Lstat(copyAbs)
	switch action {
	case "keep-remote":
		if copyErr == nil {
			e.trashFile(copyAbs, c.CopyPath)
		}
	case "keep-local":
		if copyErr != nil {
			return fmt.Errorf("the preserved copy %s no longer exists, so there is nothing to keep", c.CopyPath)
		}
		if _, err := os.Lstat(origAbs); err == nil {
			e.trashFile(origAbs, c.Path)
		}
		if err := os.MkdirAll(filepath.Dir(origAbs), 0o755); err != nil {
			return err
		}
		if err := os.Rename(copyAbs, origAbs); err != nil {
			return err
		}
	}
	if err := e.db.ResolveConflict(id, action); err != nil {
		return err
	}
	e.markDirty([]string{c.Path, c.CopyPath})
	e.event("info", "conflict %d on %s resolved: %s", id, c.Path, action)
	return nil
}

// Conflicts lists conflicts (all, or only those still open).
func (e *Engine) Conflicts(openOnly bool) ([]state.Conflict, error) {
	return e.db.ListConflicts(openOnly)
}
