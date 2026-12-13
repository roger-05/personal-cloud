package state

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func paths(t *testing.T, db *DB) map[string]string {
	t.Helper()
	bs, err := db.LoadBase()
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, b := range bs {
		m[b.RemoteID] = b.Path
	}
	return m
}

func TestMoveBaseRewritesDescendantsEvenWhenTreesOverlap(t *testing.T) {
	db := open(t)
	put := func(id, path, kind string) {
		if err := db.PutBase(Base{RemoteID: id, Path: path, Kind: kind}); err != nil {
			t.Fatal(err)
		}
	}
	put("d1", "a/b", KindDir)
	put("f1", "a/b/x.txt", KindFile)
	put("d2", "a/b/sub", KindDir)
	put("f2", "a/b/sub/y.txt", KindFile)
	put("other", "a/bb/z.txt", KindFile) // shares a textual prefix but is not inside a/b

	// a/b -> a/b/c : the new tree contains the old one.
	if err := db.MoveBase("d1", "a/b/c"); err != nil {
		t.Fatal(err)
	}
	got := paths(t, db)
	want := map[string]string{
		"d1": "a/b/c", "f1": "a/b/c/x.txt", "d2": "a/b/c/sub", "f2": "a/b/c/sub/y.txt", "other": "a/bb/z.txt",
	}
	for id, p := range want {
		if got[id] != p {
			t.Errorf("%s = %q, want %q (all: %v)", id, got[id], p, got)
		}
	}
}

func TestMoveBaseTreatsLikeWildcardsLiterally(t *testing.T) {
	db := open(t)
	db.PutBase(Base{RemoteID: "d", Path: "100%_done", Kind: KindDir})
	db.PutBase(Base{RemoteID: "in", Path: "100%_done/a.txt", Kind: KindFile})
	db.PutBase(Base{RemoteID: "decoy", Path: "100xxdone/a.txt", Kind: KindFile})
	if err := db.MoveBase("d", "done"); err != nil {
		t.Fatal(err)
	}
	got := paths(t, db)
	if got["in"] != "done/a.txt" || got["decoy"] != "100xxdone/a.txt" {
		t.Errorf("wildcard characters were not escaped: %v", got)
	}
}

func TestPutBaseReplacesAStaleRowAtTheSamePath(t *testing.T) {
	db := open(t)
	db.PutBase(Base{RemoteID: "old", Path: "a.txt", Kind: KindFile, SHA256: "1"})
	if err := db.PutBase(Base{RemoteID: "new", Path: "a.txt", Kind: KindFile, SHA256: "2"}); err != nil {
		t.Fatal(err)
	}
	if got := paths(t, db); len(got) != 1 || got["new"] != "a.txt" {
		t.Errorf("base = %v", got)
	}
}

func TestApplyRemoteKeepsWhatItKnewAboutADeletedItemAndAdvancesTheCursorWithIt(t *testing.T) {
	db := open(t)
	if err := db.ApplyRemote([]Remote{{ID: "f", Kind: KindFile, ParentID: "p", Name: "a.txt", Revision: 3, Version: 2, SHA256: "abc"}}, 5); err != nil {
		t.Fatal(err)
	}
	if err := db.ApplyRemote([]Remote{{ID: "f", Kind: KindFile, Revision: 4, Deleted: true}}, 9); err != nil {
		t.Fatal(err)
	}
	m, _ := db.LoadRemote()
	if r := m["f"]; !r.Deleted || r.Name != "a.txt" || r.Revision != 4 {
		t.Errorf("tombstone merge: %+v", r)
	}
	if c, _ := db.Meta("cursor"); c != "9" {
		t.Errorf("cursor = %q", c)
	}
}

func TestReplaceRemoteTreeMarksMissingItemsDeleted(t *testing.T) {
	db := open(t)
	db.ApplyRemote([]Remote{{ID: "keep", Kind: KindFile, Name: "k"}, {ID: "gone", Kind: KindFile, Name: "g"}}, 1)
	if err := db.ReplaceRemoteTree([]Remote{{ID: "keep", Kind: KindFile, Name: "k"}, {ID: "new", Kind: KindDir, Name: "n"}}, 7); err != nil {
		t.Fatal(err)
	}
	m, _ := db.LoadRemote()
	if m["keep"].Deleted || !m["gone"].Deleted || m["new"].Deleted {
		t.Errorf("tree replacement: %+v", m)
	}
}

func TestHashCacheIsKeyedBySizeAndMtime(t *testing.T) {
	db := open(t)
	db.PutHashes([]HashEntry{{Path: "a", Size: 10, MtimeNs: 100, SHA256: "h"}})
	if h, ok := db.CachedHash("a", 10, 100); !ok || h != "h" {
		t.Error("exact match must hit")
	}
	if _, ok := db.CachedHash("a", 10, 101); ok {
		t.Error("a changed mtime must miss")
	}
	if _, ok := db.CachedHash("a", 11, 100); ok {
		t.Error("a changed size must miss")
	}
}

func TestFailureBackoffGrowsAndClears(t *testing.T) {
	db := open(t)
	now := time.Unix(1000, 0)
	var last time.Duration
	for i := 1; i <= 12; i++ {
		f, err := db.RecordFailure("up:a", "upload", "a", errors.New("boom"), now)
		if err != nil {
			t.Fatal(err)
		}
		d := f.NextTryAt.Sub(now)
		if f.Attempts != i || d < last {
			t.Fatalf("attempt %d: attempts=%d delay=%v (previous %v)", i, f.Attempts, d, last)
		}
		last = d
	}
	if last != 5*time.Minute {
		t.Errorf("backoff must cap at 5m, got %v", last)
	}
	if fs, _ := db.Failures(); len(fs) != 1 || fs[0].LastError != "boom" {
		t.Errorf("failures: %+v", fs)
	}
	db.ClearFailure("up:a")
	if fs, _ := db.Failures(); len(fs) != 0 {
		t.Errorf("not cleared: %+v", fs)
	}
}

func TestConflictLifecycle(t *testing.T) {
	db := open(t)
	id, err := db.AddConflict(Conflict{Kind: "edit-edit", Path: "a.txt", CopyPath: "a (conflicted copy).txt", RemoteID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if cs, _ := db.ListConflicts(true); len(cs) != 1 || cs[0].ID != id {
		t.Fatalf("unresolved: %+v", cs)
	}
	db.ResolveConflict(id, "keep-both")
	if cs, _ := db.ListConflicts(true); len(cs) != 0 {
		t.Errorf("resolved conflict still listed: %+v", cs)
	}
	if c, _ := db.GetConflict(id); c.Resolution != "keep-both" || c.ResolvedAt == nil {
		t.Errorf("resolution not recorded: %+v", c)
	}
}
