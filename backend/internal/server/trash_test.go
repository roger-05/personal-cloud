package server

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type trashEntryDTO struct {
	Kind         string     `json:"kind"`
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Size         int64      `json:"size_bytes"`
	FileCount    int64      `json:"file_count"`
	OriginalPath string     `json:"original_path"`
	PurgeAt      *time.Time `json:"purge_at"`
}

func (c *client) trash() []trashEntryDTO {
	c.t.Helper()
	var out struct {
		Entries []trashEntryDTO `json:"entries"`
	}
	if st := c.call("GET", "/trash", nil, &out); st != 200 {
		c.t.Fatalf("trash: %d", st)
	}
	return out.Entries
}

type restoredDTO struct {
	Restored struct {
		Name      string  `json:"name"`
		ParentID  *string `json:"parent_id"`
		Relocated bool    `json:"relocated"`
		Renamed   bool    `json:"renamed"`
	} `json:"restored"`
}

func TestTrashAndRestoreFile(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(2500)
	dir := alice.mustMkdir("", "Work")
	f := alice.mustUpload(dir.ID, "plan.bin", data)

	if st, _ := alice.doJSON("DELETE", "/files/"+f.ID, nil); st != 204 {
		t.Fatal("trash failed")
	}

	if st, _ := alice.doJSON("GET", "/files/"+f.ID, nil); st != 404 {
		t.Errorf("trashed file readable: %d", st)
	}
	if st, _, _ := alice.download(f.ID); st != 404 {
		t.Error("trashed file downloadable")
	}
	if _, l := alice.list(dir.ID); len(l.Files) != 0 {
		t.Error("trashed file still listed")
	}
	if st, _, _ := alice.addVersion(f.ID, []byte("x")); st != 404 {
		t.Error("new version accepted for a trashed file")
	}
	if st, _ := alice.doJSON("PATCH", "/files/"+f.ID, map[string]any{"name": "new.bin"}); st != 404 {
		t.Error("trashed file can be renamed")
	}
	if st, _ := alice.doJSON("POST", "/files/"+f.ID+"/copy", map[string]any{}); st != 404 {
		t.Error("trashed file can be copied")
	}

	tr := alice.trash()
	if len(tr) != 1 || tr[0].Kind != "file" || tr[0].ID != f.ID || tr[0].OriginalPath != "/Work" || tr[0].PurgeAt != nil {
		t.Fatalf("trash listing: %+v", tr)
	}

	again := alice.mustUpload(dir.ID, "plan.bin", []byte("replacement"))

	var r restoredDTO
	if st := alice.call("POST", "/trash/file/"+f.ID+"/restore", nil, &r); st != 200 {
		t.Fatalf("restore: %d", st)
	}
	if !r.Restored.Renamed || r.Restored.Name != "plan (1).bin" || r.Restored.Relocated {
		t.Fatalf("name conflict on restore should rename: %+v", r.Restored)
	}
	if st, got, _ := alice.download(f.ID); st != 200 || !bytes.Equal(got, data) {
		t.Error("restored content differs")
	}
	if st, got, _ := alice.download(again.ID); st != 200 || string(got) != "replacement" {
		t.Error("the replacement file was disturbed")
	}
	if len(alice.trash()) != 0 {
		t.Error("restored item still in trash")
	}
	if st, _ := alice.doJSON("POST", "/trash/file/"+f.ID+"/restore", nil); st != 404 {
		t.Error("restoring twice should be 404")
	}

	g := alice.mustUpload("", "solo.bin", []byte("s"))
	alice.doJSON("DELETE", "/files/"+g.ID, nil)
	alice.call("POST", "/trash/file/"+g.ID+"/restore", nil, &r)
	if r.Restored.Renamed || r.Restored.Name != "solo.bin" {
		t.Errorf("unexpected rename: %+v", r.Restored)
	}
	env.settle()
}

func TestTrashFolderTreeRestore(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	top := alice.mustMkdir("", "top")
	mid := alice.mustMkdir(top.ID, "mid")
	a := alice.mustUpload(top.ID, "a.bin", randBytes(100))
	b := alice.mustUpload(mid.ID, "b.bin", randBytes(200))

	if st, body := alice.doJSON("DELETE", "/folders/"+top.ID, nil); st != 204 {
		t.Fatalf("trash folder: %d %s", st, body)
	}
	for _, id := range []string{top.ID, mid.ID} {
		if st, _ := alice.list(id); st != 404 {
			t.Errorf("folder %s still listable", id)
		}
	}
	for _, id := range []string{a.ID, b.ID} {
		if st, _, _ := alice.download(id); st != 404 {
			t.Errorf("file %s downloadable from a trashed folder", id)
		}
	}
	// New things cannot be put into a trashed folder.
	if st, _, _ := alice.upload(top.ID, "late.bin", []byte("x")); st != 404 {
		t.Errorf("upload into trashed folder: %d", st)
	}
	if st, _, _ := alice.mkdir(top.ID, "late"); st != 404 {
		t.Errorf("mkdir in trashed folder: %d", st)
	}
	free := alice.mustUpload("", "free.bin", []byte("f"))
	if st, _ := alice.doJSON("PATCH", "/files/"+free.ID, map[string]any{"parent_id": top.ID}); st != 404 {
		t.Errorf("moving a file into a trashed folder: %d", st)
	}
	// Only the folder the user deleted is listed, summarising its contents.
	tr := alice.trash()
	if len(tr) != 1 || tr[0].Kind != "folder" || tr[0].ID != top.ID || tr[0].FileCount != 2 || tr[0].Size != 300 {
		t.Fatalf("trash: %+v", tr)
	}
	// Items inside cannot be restored one by one (they are not entries).
	if st, _ := alice.doJSON("POST", "/trash/file/"+b.ID+"/restore", nil); st != 404 {
		t.Errorf("restoring a nested file directly: %d", st)
	}
	if u := alice.usage(); u.Used != 301 {
		t.Errorf("quota while trashed: %+v", u)
	}

	if st := alice.call("POST", "/trash/folder/"+top.ID+"/restore", nil, nil); st != 200 {
		t.Fatalf("restore: %d", st)
	}
	_, l := alice.list(mid.ID)
	if len(l.Files) != 1 || l.Files[0].ID != b.ID {
		t.Errorf("nested contents not restored: %+v", l)
	}
	if st, got, _ := alice.download(a.ID); st != 200 || len(got) != 100 {
		t.Error("file not restored")
	}
	if u := alice.usage(); u.Folders != 2 || u.Files != 3 {
		t.Errorf("usage after restore: %+v", u)
	}
	env.settle()
}

func TestRestoreWhenOriginalFolderIsGone(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dir := alice.mustMkdir("", "gone")
	f := alice.mustUpload(dir.ID, "orphan.bin", []byte("o"))
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	alice.doJSON("DELETE", "/folders/"+dir.ID, nil)

	var r restoredDTO
	if st := alice.call("POST", "/trash/file/"+f.ID+"/restore", nil, &r); st != 200 {
		t.Fatal("restore failed")
	}
	if !r.Restored.Relocated || r.Restored.ParentID != nil {
		t.Errorf("should land at the top level: %+v", r.Restored)
	}
	if _, l := alice.list(""); len(l.Files) != 1 {
		t.Errorf("root listing: %+v", l)
	}

	d2 := alice.mustMkdir("", "d2")
	g := alice.mustUpload(d2.ID, "g.bin", []byte("g"))
	h := alice.mustUpload(d2.ID, "h.bin", []byte("h"))
	alice.doJSON("DELETE", "/files/"+g.ID, nil)
	alice.doJSON("DELETE", "/folders/"+d2.ID, nil)

	if n := len(alice.trash()); n != 3 {
		t.Fatalf("expected three entries, got %d", n)
	}
	alice.doJSON("POST", "/trash/folder/"+d2.ID+"/restore", nil)
	if _, l := alice.list(d2.ID); len(l.Files) != 1 || l.Files[0].ID != h.ID {
		t.Errorf("folder restored with wrong contents: %+v", l)
	}
	alice.call("POST", "/trash/file/"+g.ID+"/restore", nil, &r)
	if r.Restored.Relocated || r.Restored.ParentID == nil || *r.Restored.ParentID != d2.ID {
		t.Errorf("g should return to its folder: %+v", r.Restored)
	}
	env.settle()
}

func TestRestoredFolderNameConflictIsRenamed(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	old := alice.mustMkdir("", "Photos")
	alice.mustUpload(old.ID, "p.bin", []byte("p"))
	alice.doJSON("DELETE", "/folders/"+old.ID, nil)
	alice.mustMkdir("", "Photos")
	var r restoredDTO
	alice.call("POST", "/trash/folder/"+old.ID+"/restore", nil, &r)
	if !r.Restored.Renamed || r.Restored.Name != "Photos (1)" {
		t.Errorf("restored folder name: %+v", r.Restored)
	}
	env.settle()
}

func TestPermanentDeleteFromTrash(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "p.bin", randBytes(1000))
	alice.mustAddVersion(f.ID, randBytes(1500))
	alice.mustShare(f.ID, nil)
	keep := alice.mustUpload("", "keep.bin", randBytes(400))

	// Live items cannot be purged through the trash.
	if st, _ := alice.doJSON("DELETE", "/trash/file/"+f.ID, nil); st != 404 {
		t.Errorf("purging a live file via the trash route: %d", st)
	}
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	if st, b := alice.doJSON("DELETE", "/trash/file/"+f.ID, nil); st != 204 {
		t.Fatalf("purge: %d %s", st, b)
	}
	if st, _ := alice.doJSON("DELETE", "/trash/file/"+f.ID, nil); st != 404 {
		t.Error("second purge should be 404")
	}
	if u := alice.usage(); u.Used != 400 || u.Files != 1 {
		t.Errorf("purge must free every version's quota: %+v", u)
	}
	env.settle()
	if st, _, _ := alice.download(keep.ID); st != 200 {
		t.Error("collateral damage")
	}

	if !contains(events(alice.activity("")), "file.deleted") {
		t.Error("permanent deletion not logged")
	}
}

func TestEmptyTrash(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	dir := alice.mustMkdir("", "d")
	inner := alice.mustUpload(dir.ID, "inner.bin", randBytes(300))
	loose := alice.mustUpload("", "loose.bin", randBytes(200))
	alice.mustUpload("", "stays.bin", randBytes(100))
	b := bob.mustUpload("", "bobs.bin", randBytes(50))
	bob.doJSON("DELETE", "/files/"+b.ID, nil)

	alice.doJSON("DELETE", "/files/"+inner.ID, nil)
	alice.doJSON("DELETE", "/folders/"+dir.ID, nil)
	alice.doJSON("DELETE", "/files/"+loose.ID, nil)

	var out struct{ Deleted int64 }
	var raw map[string]int64
	if st := alice.call("DELETE", "/trash", nil, &raw); st != 200 {
		t.Fatalf("empty: %d", st)
	}
	out.Deleted = raw["deleted"]
	if out.Deleted != 2 {
		t.Errorf("deleted = %d", out.Deleted)
	}
	if len(alice.trash()) != 0 {
		t.Error("trash not empty")
	}
	if u := alice.usage(); u.Used != 100 || u.Files != 1 {
		t.Errorf("usage: %+v", u)
	}
	if len(bob.trash()) != 1 {
		t.Error("emptying alice's trash touched bob's")
	}
	env.settle()
}

func TestTrashAutomaticCleanup(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{trashKeep: 30 * 24 * time.Hour})
	alice := env.newClient("alice@example.com")
	dir := alice.mustMkdir("", "old")
	alice.mustUpload(dir.ID, "in.bin", randBytes(300))
	oldFile := alice.mustUpload("", "oldfile.bin", randBytes(200))
	recent := alice.mustUpload("", "recent.bin", randBytes(100))
	alice.doJSON("DELETE", "/folders/"+dir.ID, nil)
	alice.doJSON("DELETE", "/files/"+oldFile.ID, nil)
	alice.doJSON("DELETE", "/files/"+recent.ID, nil)

	tr := alice.trash()
	if len(tr) != 3 || tr[0].PurgeAt == nil {
		t.Fatalf("entries should show their cleanup time: %+v", tr)
	}
	if d := time.Until(*tr[0].PurgeAt); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Errorf("purge_at is %v away", d)
	}

	env.exec(`UPDATE files   SET deleted_at = now() - interval '31 days' WHERE name IN ('in.bin','oldfile.bin')`)
	env.exec(`UPDATE folders SET deleted_at = now() - interval '31 days' WHERE name = 'old'`)
	env.settle()

	tr = alice.trash()
	if len(tr) != 1 || tr[0].ID != recent.ID {
		t.Fatalf("only the recent entry should remain: %+v", tr)
	}
	if u := alice.usage(); u.Used != 100 {
		t.Errorf("usage after cleanup: %+v", u)
	}
	if !contains(events(alice.activity("")), "folder.deleted") {
		t.Error("automatic cleanup not logged")
	}
}

func TestTrashIsPrivate(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	f := alice.mustUpload("", "mine.bin", []byte("m"))
	d := alice.mustMkdir("", "dir")
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	alice.doJSON("DELETE", "/folders/"+d.ID, nil)

	if len(bob.trash()) != 0 {
		t.Error("bob sees alice's trash")
	}
	for _, c := range []struct{ m, p string }{
		{"POST", "/trash/file/" + f.ID + "/restore"}, {"DELETE", "/trash/file/" + f.ID},
		{"POST", "/trash/folder/" + d.ID + "/restore"}, {"DELETE", "/trash/folder/" + d.ID},
	} {
		if st, b := bob.doJSON(c.m, c.p, nil); st != 404 {
			t.Errorf("bob %s %s: %d %s", c.m, c.p, st, b)
		}
		if st, _ := env.anonymous().doJSON(c.m, c.p, nil); st != 401 {
			t.Errorf("anonymous %s %s: %d", c.m, c.p, st)
		}
	}
	for _, bad := range []string{"/trash/other/" + f.ID + "/restore", "/trash/file/not-a-uuid/restore"} {
		if st, _ := alice.doJSON("POST", bad, nil); st != 404 {
			t.Errorf("%s: %d", bad, st)
		}
	}
	if st, _ := env.anonymous().doJSON("GET", "/trash", nil); st != http.StatusUnauthorized {
		t.Error("anonymous trash listing")
	}
	if len(alice.trash()) != 2 {
		t.Error("alice's trash was altered")
	}
	env.settle()
}

func TestConcurrentTrashRestoreAndPurgeNeverCorruptBooks(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	for round := 0; round < 6; round++ {
		dir := alice.mustMkdir("", "r"+string(rune('a'+round)))
		f := alice.mustUpload(dir.ID, "f.bin", randBytes(500))
		var wg sync.WaitGroup
		for _, op := range []func(){
			func() { alice.doJSON("DELETE", "/folders/"+dir.ID, nil) },
			func() { alice.doJSON("POST", "/trash/folder/"+dir.ID+"/restore", nil) },
			func() { alice.doJSON("DELETE", "/trash/folder/"+dir.ID, nil) },
			func() { alice.doJSON("DELETE", "/files/"+f.ID, nil) },
			func() { alice.addVersion(f.ID, randBytes(100)) },
		} {
			wg.Add(1)
			go func(op func()) { defer wg.Done(); op() }(op)
		}
		wg.Wait()
	}
	alice.doJSON("DELETE", "/trash", nil)
	env.settle() // whatever interleaving happened, disk, versions and quota must agree
}

func TestUploadsToTrashedNamesDoNotCollide(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "same.txt", []byte("1"))
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	st, _, b := alice.uploadStream("", "same.txt", "", "reject", strings.NewReader("2"), 1)
	if st != 201 {
		t.Fatalf("a trashed name should be reusable: %d %s", st, b)
	}

	if st, _, _ := alice.uploadStream("", "same.txt", "", "reject", strings.NewReader("3"), 1); st != 409 {
		t.Errorf("live duplicate: %d", st)
	}
	env.settle()
	_ = context.Background()
}
