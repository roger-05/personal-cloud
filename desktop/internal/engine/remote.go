package engine

import (
	"context"
	"fmt"
	"path"
	"strconv"

	"github.com/personal-cloud/personal-cloud/desktop/internal/api"
	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

const feedPage = 1000

func toRemote(e api.Entry) state.Remote {
	r := state.Remote{ID: e.ID, Kind: state.KindFile, Name: e.Name, Revision: e.Revision, Version: e.Version,
		Size: e.Size, SHA256: e.SHA256, Deleted: e.Deleted}
	if e.Kind == "folder" {
		r.Kind = state.KindDir
	}
	if e.ParentID != nil {
		r.ParentID = *e.ParentID
	}
	if e.ModifiedAt != nil {
		r.Modified = e.ModifiedAt.UnixNano()
	}
	return r
}

func toRemotes(es []api.Entry) []state.Remote {
	out := make([]state.Remote, len(es))
	for i, e := range es {
		out[i] = toRemote(e)
	}
	return out
}

// pull brings the server mirror up to date.
func (e *Engine) pull(ctx context.Context) (changed bool, err error) {
	raw, err := e.db.Meta("cursor")
	if err != nil {
		return false, err
	}
	if raw == "" {
		return true, e.resyncTree(ctx)
	}
	cursor, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return true, e.resyncTree(ctx)
	}
	for {
		page, err := e.cl.Changes(ctx, cursor, feedPage)
		if api.IsCode(err, "cursor_expired") {
			e.event("info", "the server's change history no longer reaches this device; re-reading the whole tree")
			return true, e.resyncTree(ctx)
		}
		if err != nil {
			return changed, err
		}
		if len(page.Entries) > 0 || page.Cursor != cursor {
			if err := e.db.ApplyRemote(toRemotes(page.Entries), page.Cursor); err != nil {
				return changed, err
			}
			changed = changed || len(page.Entries) > 0
		}
		cursor = page.Cursor
		if !page.HasMore {
			return changed, nil
		}
	}
}

func (e *Engine) resyncTree(ctx context.Context) error {
	var all []state.Remote
	var first int64 = -1
	after := ""
	for {
		page, err := e.cl.Tree(ctx, after, feedPage)
		if err != nil {
			return err
		}
		if first < 0 {
			first = page.Cursor
		}
		all = append(all, toRemotes(page.Entries)...)
		if page.NextAfter == "" {
			break
		}
		after = page.NextAfter
	}
	return e.db.ReplaceRemoteTree(all, first)
}

func liveItems(rows map[string]state.Remote) map[string]RemoteItem {
	out := make(map[string]RemoteItem, len(rows))
	paths := map[string]string{}
	var resolve func(id string, depth int) (string, bool)
	resolve = func(id string, depth int) (string, bool) {
		if p, ok := paths[id]; ok {
			return p, p != "\x00"
		}
		r, ok := rows[id]
		if !ok || r.Deleted || depth > 256 {
			return "", false
		}
		p := r.Name
		if r.ParentID != "" {
			pp, ok := resolve(r.ParentID, depth+1)
			if !ok {
				paths[id] = "\x00"
				return "", false
			}
			p = path.Join(pp, r.Name)
		}
		paths[id] = p
		return p, true
	}
	for id, r := range rows {
		if r.Deleted {
			continue
		}
		p, ok := resolve(id, 0)
		if !ok {
			continue
		}
		out[id] = RemoteItem{ID: id, Kind: r.Kind, ParentID: r.ParentID, Name: r.Name, Path: p, SHA: r.SHA256,
			Revision: r.Revision, Version: r.Version, Size: r.Size, Modified: r.Modified}
	}
	return out
}

func describeCursor(db *state.DB) string {
	c, _ := db.Meta("cursor")
	if c == "" {
		return "none"
	}
	return fmt.Sprint(c)
}
