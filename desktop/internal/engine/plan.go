package engine

import (
	"path"
	"sort"
	"strings"

	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

// RemoteItem is a live item on the server with its path resolved.
type RemoteItem struct {
	ID       string
	Kind     string
	ParentID string
	Name     string
	Path     string
	SHA      string
	Revision int64
	Version  int
	Size     int64
	Modified int64
}

// OpKind names one synchronization action.
type OpKind string

const (
	OpMoveLocal       OpKind = "move-local"
	OpMoveRemote      OpKind = "move-remote"
	OpMoveRemoteDir   OpKind = "move-remote-dir"
	OpMkdirLocal      OpKind = "mkdir-local"
	OpMkdirRemote     OpKind = "mkdir-remote"
	OpDownload        OpKind = "download"
	OpUpload          OpKind = "upload"
	OpCreate          OpKind = "create"
	OpAdopt           OpKind = "adopt"
	OpDeleteRemote    OpKind = "delete-remote"
	OpDeleteRemoteDir OpKind = "delete-remote-dir"
	OpDeleteLocal     OpKind = "delete-local"
	OpForget          OpKind = "forget"
	OpConflict        OpKind = "conflict"
)

// Op is one planned action.
type Op struct {
	Kind   OpKind
	Path   string
	To     string
	ID     string
	Remote RemoteItem
	Base   state.Base
	Local  LocalItem

	BaseVersion int    // version the server must still be at for uploads and deletes
	ExpectSHA   string // download that replaces a file: the checksum it must still have ("" = path must be empty)

	// Conflict, when set, is recorded for the user: edit-edit, create-create, delete-edit or type.
	Conflict string
	Note     string
}

// Input is everything the planner looks at.
type Input struct {
	Base  []state.Base
	Live  map[string]RemoteItem
	Local map[string]LocalItem

	Frozen map[string]bool
}

type shaKey struct {
	sha  string
	size int64
}

// Plan decides what to do.
func Plan(in Input) []Op {
	baseByID := make(map[string]state.Base, len(in.Base))
	baseByPath := make(map[string]state.Base, len(in.Base))
	for _, b := range in.Base {
		baseByID[b.RemoteID] = b
		baseByPath[b.Path] = b
	}
	skip := func(p string) bool {
		if in.Frozen[p] {
			return true
		}
		l, ok := in.Local[p]
		return ok && l.Unsettled
	}

	if ops := planStructure(in, baseByID, baseByPath, skip); len(ops) > 0 {
		return ops
	}
	return planContent(in, baseByID, baseByPath, skip)
}

func parentOfBase(b state.Base, baseByPath map[string]state.Base) string {
	dir := path.Dir(b.Path)
	if dir == "." {
		return ""
	}
	if pb, ok := baseByPath[dir]; ok {
		return pb.RemoteID
	}
	return "?"
}

func depth(p string) int { return strings.Count(p, "/") }

func planStructure(in Input, baseByID, baseByPath map[string]state.Base, skip func(string) bool) []Op {
	var ops []Op

	// 1.
	for _, b := range in.Base {
		r, ok := in.Live[b.RemoteID]
		if !ok || r.Path == b.Path || skip(b.Path) || skip(r.Path) {
			continue
		}
		if path.Base(b.Path) == r.Name && parentOfBase(b, baseByPath) == r.ParentID {
			continue
		}
		ops = append(ops, Op{Kind: OpMoveLocal, Path: b.Path, To: r.Path, ID: b.RemoteID, Base: b, Remote: r})
	}
	if len(ops) > 0 {
		return ops
	}

	var missing []state.Base
	for _, b := range in.Base {
		if _, live := in.Live[b.RemoteID]; !live || skip(b.Path) {
			continue
		}
		if _, here := in.Local[b.Path]; here {
			continue
		}
		missing = append(missing, b)
	}
	if len(missing) == 0 {
		return nil
	}
	byContent := map[shaKey][]string{}
	for p, l := range in.Local {
		if l.Kind != state.KindFile || l.Unsettled || l.SHA == "" || skip(p) {
			continue
		}
		if _, known := baseByPath[p]; known {
			continue
		}
		k := shaKey{l.SHA, l.Size}
		byContent[k] = append(byContent[k], p)
	}
	for k := range byContent {
		sort.Strings(byContent[k])
	}
	consumedNew := map[string]bool{}
	consumedBase := map[string]bool{}

	// A moved item may only be reported once its destination folder exists on the server; otherwise create that folder first and retry next round.
	var needDirs []string
	parentReady := func(to string) bool {
		ready := true
		for dir := path.Dir(to); dir != "." && dir != ""; dir = path.Dir(dir) {
			if _, ok := baseByPath[dir]; !ok {
				if l, ok := in.Local[dir]; ok && l.Kind == state.KindDir && !skip(dir) {
					needDirs = append(needDirs, dir)
				}
				ready = false
			}
		}
		return ready
	}

	// 2a.
	var missingDirs []state.Base
	for _, b := range missing {
		if b.Kind == state.KindDir {
			missingDirs = append(missingDirs, b)
		}
	}
	sort.Slice(missingDirs, func(i, j int) bool {
		if di, dj := depth(missingDirs[i].Path), depth(missingDirs[j].Path); di != dj {
			return di < dj
		}
		return missingDirs[i].Path < missingDirs[j].Path
	})
	for _, d := range missingDirs {
		if consumedBase[d.RemoteID] {
			continue
		}
		var files []state.Base
		for _, b := range in.Base {
			if b.Kind == state.KindFile && strings.HasPrefix(b.Path, d.Path+"/") {
				files = append(files, b)
			}
		}
		if len(files) == 0 {
			continue
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
		rel0 := strings.TrimPrefix(files[0].Path, d.Path+"/")
		for _, cand := range byContent[shaKey{files[0].SHA256, files[0].Size}] {
			if consumedNew[cand] || !strings.HasSuffix(cand, "/"+rel0) {
				continue
			}
			dest := strings.TrimSuffix(cand, "/"+rel0)
			if dest == "" || dest == d.Path {
				continue
			}
			if _, taken := baseByPath[dest]; taken {
				continue
			}
			if l, ok := in.Local[dest]; !ok || l.Kind != state.KindDir || skip(dest) {
				continue
			}
			// The directory counts as moved when most of its files reappear under the new name.
			var claimed []string
			for _, f := range files {
				np := dest + strings.TrimPrefix(f.Path, d.Path)
				l, ok := in.Local[np]
				if _, known := baseByPath[np]; ok && !known && !consumedNew[np] && l.Kind == state.KindFile && l.SHA == f.SHA256 {
					claimed = append(claimed, np)
				}
			}
			if len(claimed) == 0 || len(claimed)*2 < len(files) {
				continue
			}
			// Claim everything that moves with the folder even if the move itself has to wait for its new parent: otherwise nested folders would ask for...
			for _, np := range claimed {
				consumedNew[np] = true
			}
			claimedBase := map[string]bool{}
			for _, np := range claimed {
				claimedBase[d.Path+strings.TrimPrefix(np, dest)] = true
			}
			for _, m := range missing {
				if m.RemoteID == d.RemoteID || (m.Kind == state.KindDir && strings.HasPrefix(m.Path, d.Path+"/")) || claimedBase[m.Path] {
					consumedBase[m.RemoteID] = true
				}
			}
			if parentReady(dest) {
				ops = append(ops, Op{Kind: OpMoveRemoteDir, Path: d.Path, To: dest, ID: d.RemoteID, Base: d, Remote: in.Live[d.RemoteID]})
			}
			break
		}
	}

	missingByContent := map[shaKey]int{}
	for _, b := range missing {
		if b.Kind == state.KindFile && !consumedBase[b.RemoteID] {
			missingByContent[shaKey{b.SHA256, b.Size}]++
		}
	}
	for _, b := range missing {
		if b.Kind != state.KindFile || consumedBase[b.RemoteID] || b.SHA256 == "" {
			continue
		}
		k := shaKey{b.SHA256, b.Size}
		var cands []string
		for _, c := range byContent[k] {
			if !consumedNew[c] {
				cands = append(cands, c)
			}
		}
		if len(cands) == 0 {
			continue
		}
		var pick string
		switch {
		case len(cands) == 1 && missingByContent[k] == 1:
			pick = cands[0]
		default:
			var same []string
			for _, c := range cands {
				if path.Base(c) == path.Base(b.Path) {
					same = append(same, c)
				}
			}
			if len(same) == 1 && missingByContent[k] == 1 {
				pick = same[0]
			}
		}
		if pick == "" {
			continue
		}
		if !parentReady(pick) {
			continue
		}
		consumedNew[pick] = true
		ops = append(ops, Op{Kind: OpMoveRemote, Path: b.Path, To: pick, ID: b.RemoteID, Base: b, Remote: in.Live[b.RemoteID]})
	}

	// Folders that must exist before a move can be reported.
	if len(needDirs) > 0 {
		seen := map[string]bool{}
		for _, d := range needDirs {
			if !seen[d] {
				seen[d] = true
				ops = append(ops, Op{Kind: OpMkdirRemote, Path: d, Local: in.Local[d]})
			}
		}
	}
	return ops
}

func planContent(in Input, baseByID, baseByPath map[string]state.Base, skip func(string) bool) []Op {
	var ops []Op
	handled := map[string]bool{}

	liveChildren := map[string]int{}
	for _, r := range in.Live {
		liveChildren[r.ParentID]++
	}

	for _, b := range in.Base {
		handled[b.Path] = true
		if skip(b.Path) {
			continue
		}
		r, live := in.Live[b.RemoteID]
		l, hasL := in.Local[b.Path]

		if b.Kind == state.KindDir {
			switch {
			case live && !hasL:
				// Deleted here.
				if liveChildren[r.ID] == 0 {
					ops = append(ops, Op{Kind: OpDeleteRemoteDir, Path: b.Path, ID: b.RemoteID, Base: b})
				}
			case live && hasL && l.Kind != state.KindDir:
				ops = append(ops, Op{Kind: OpConflict, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r, Local: l,
					Conflict: "type", Note: "a file was created where a folder exists on the server"})
			case !live && !hasL:
				ops = append(ops, Op{Kind: OpForget, Path: b.Path, ID: b.RemoteID, Base: b})
			case !live && hasL && l.Kind == state.KindDir:
				ops = append(ops, Op{Kind: OpDeleteLocal, Path: b.Path, ID: b.RemoteID, Base: b, Local: l})
			case !live && hasL:
				ops = append(ops, Op{Kind: OpForget, Path: b.Path, ID: b.RemoteID, Base: b})
			}
			continue
		}

		if live {
			switch {
			case !hasL:
				if r.SHA == b.SHA256 {
					ops = append(ops, Op{Kind: OpDeleteRemote, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r, BaseVersion: r.Version})
				} else {
					ops = append(ops, Op{Kind: OpDownload, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r,
						Conflict: "delete-edit",
						Note:     "deleted here but edited elsewhere: the edited version was restored"})
				}
			case l.Kind != state.KindFile:
				ops = append(ops, Op{Kind: OpConflict, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r, Local: l,
					Conflict: "type", Note: "a folder was created where a file exists on the server"})
			case l.SHA == r.SHA:
				if b.SHA256 != r.SHA || b.Version != r.Version {
					ops = append(ops, Op{Kind: OpAdopt, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r, Local: l})
				}
			default:
				localChanged, remoteChanged := l.SHA != b.SHA256, r.SHA != b.SHA256
				switch {
				case localChanged && !remoteChanged:
					ops = append(ops, Op{Kind: OpUpload, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r, Local: l, BaseVersion: r.Version})
				case !localChanged && remoteChanged:
					ops = append(ops, Op{Kind: OpDownload, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r, Local: l, ExpectSHA: l.SHA})
				default:
					ops = append(ops, Op{Kind: OpConflict, Path: b.Path, ID: b.RemoteID, Base: b, Remote: r, Local: l,
						Conflict: "edit-edit", Note: "changed on both sides: your copy was kept next to the server's"})
				}
			}
			continue
		}

		switch {
		case !hasL:
			ops = append(ops, Op{Kind: OpForget, Path: b.Path, ID: b.RemoteID, Base: b})
		case l.Kind == state.KindFile && l.SHA == b.SHA256:
			ops = append(ops, Op{Kind: OpDeleteLocal, Path: b.Path, ID: b.RemoteID, Base: b, Local: l})
		default:

			ops = append(ops, Op{Kind: OpForget, Path: b.Path, ID: b.RemoteID, Base: b, Local: l,
				Conflict: "delete-edit", Note: "deleted elsewhere but edited here: your edited copy was kept and will be uploaded again"})
		}
	}

	// Items that exist on the server but are not known here yet.
	for id, r := range in.Live {
		if _, known := baseByID[id]; known {
			continue
		}
		p := r.Path
		handled[p] = true
		if skip(p) {
			continue
		}
		l, hasL := in.Local[p]
		switch r.Kind {
		case state.KindDir:
			switch {
			case !hasL:
				ops = append(ops, Op{Kind: OpMkdirLocal, Path: p, ID: id, Remote: r})
			case l.Kind == state.KindDir:
				ops = append(ops, Op{Kind: OpAdopt, Path: p, ID: id, Remote: r, Local: l})
			default:
				ops = append(ops, Op{Kind: OpConflict, Path: p, ID: id, Remote: r, Local: l, Conflict: "type",
					Note: "a file was created where a folder exists on the server"})
			}
		default:
			switch {
			case !hasL:
				ops = append(ops, Op{Kind: OpDownload, Path: p, ID: id, Remote: r})
			case l.Kind != state.KindFile:
				ops = append(ops, Op{Kind: OpConflict, Path: p, ID: id, Remote: r, Local: l, Conflict: "type",
					Note: "a folder was created where a file exists on the server"})
			case l.SHA == r.SHA:
				ops = append(ops, Op{Kind: OpAdopt, Path: p, ID: id, Remote: r, Local: l})
			default:
				ops = append(ops, Op{Kind: OpConflict, Path: p, ID: id, Remote: r, Local: l, Conflict: "create-create",
					Note: "created on both sides with different content: both were kept"})
			}
		}
	}

	// Items that exist only here.
	for p, l := range in.Local {
		if handled[p] || skip(p) {
			continue
		}
		if l.Kind == state.KindDir {
			ops = append(ops, Op{Kind: OpMkdirRemote, Path: p, Local: l})
		} else if l.SHA != "" {
			ops = append(ops, Op{Kind: OpCreate, Path: p, Local: l})
		}
	}
	return ops
}
