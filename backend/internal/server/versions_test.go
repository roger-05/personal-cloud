package server

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/files"
)

func TestVersionHistoryAndRestore(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	v1, v2, v3 := randBytes(1000), randBytes(2000), randBytes(3000)

	f := alice.mustUpload("", "notes.bin", v1)
	if st, vs := alice.versions(f.ID); st != 200 || len(vs) != 1 || vs[0].Number != 1 || !vs[0].IsCurrent || vs[0].SHA256 != sum(v1) {
		t.Fatalf("fresh file history: %d %+v", st, vs)
	}
	r2 := alice.mustAddVersion(f.ID, v2)
	r3 := alice.mustAddVersion(f.ID, v3)
	if r2.Version.Number != 2 || r3.Version.Number != 3 || r3.File.Size != 3000 || r3.File.SHA256 != sum(v3) {
		t.Fatalf("version numbering: %+v %+v", r2.Version, r3)
	}
	if r3.File.Name != "notes.bin" || r3.File.ID != f.ID {
		t.Errorf("a new version must keep the file's identity: %+v", r3.File)
	}

	st, vs := alice.versions(f.ID)
	if st != 200 || len(vs) != 3 || vs[0].Number != 3 || !vs[0].IsCurrent || vs[1].IsCurrent || vs[2].IsCurrent {
		t.Fatalf("history (newest first, one current): %+v", vs)
	}
	for n, want := range map[int][]byte{1: v1, 2: v2, 3: v3} {
		st, got, h := alice.get(fmt.Sprintf("/files/%s/versions/%d/content", f.ID, n))
		if st != 200 || !bytes.Equal(got, want) {
			t.Errorf("version %d content wrong (%d, %d bytes)", n, st, len(got))
		}
		if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
			t.Errorf("version %d not an attachment", n)
		}
	}
	if st, got, _ := alice.download(f.ID); st != 200 || !bytes.Equal(got, v3) {
		t.Error("the file itself must serve the newest version")
	}
	if u := alice.usage(); u.Used != 6000 || u.Files != 1 {
		t.Errorf("quota counts every retained version: %+v", u)
	}

	// Restore v1: history is appended to, never rewritten.
	var out versionEnv
	if st := alice.call("POST", fmt.Sprintf("/files/%s/versions/1/restore", f.ID), nil, &out); st != 201 {
		t.Fatalf("restore: %d", st)
	}
	if out.Version.Number != 4 || out.Version.RestoredFrom == nil || *out.Version.RestoredFrom != 1 || out.File.SHA256 != sum(v1) {
		t.Fatalf("restore result: %+v", out)
	}
	if st, got, _ := alice.download(f.ID); st != 200 || !bytes.Equal(got, v1) {
		t.Error("file does not serve the restored content")
	}
	_, vs = alice.versions(f.ID)
	if len(vs) != 4 {
		t.Fatalf("restore must add a version, history = %+v", vs)
	}
	for n, want := range map[int][]byte{1: v1, 2: v2, 3: v3, 4: v1} {
		if _, got, _ := alice.get(fmt.Sprintf("/files/%s/versions/%d/content", f.ID, n)); !bytes.Equal(got, want) {
			t.Errorf("version %d changed after the restore", n)
		}
	}

	if st, b := alice.doJSON("POST", fmt.Sprintf("/files/%s/versions/4/restore", f.ID), nil); st != 409 || errCode(b) != "already_current" {
		t.Errorf("restore current: %d %s", st, b)
	}
	if u := alice.usage(); u.Used != 7000 {
		t.Errorf("quota after restore: %+v", u)
	}
	env.settle()
}

// Version history follows the shared-access policy: everyone may read versions of anyone's file; creating, restoring or deleting...
func TestVersionAccessFollowsSharedPolicy(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	f := alice.mustUpload("", "private.bin", []byte("one"))
	alice.mustAddVersion(f.ID, []byte("two"))
	bobFile := bob.mustUpload("", "bobs.bin", []byte("bob"))

	probes := []struct {
		m, p string
		want int
	}{
		{"GET", "/files/" + f.ID + "/versions", 200},
		{"GET", "/files/" + f.ID + "/versions/1/content", 200},
		{"POST", "/files/" + f.ID + "/versions/1/restore", 403},
		{"DELETE", "/files/" + f.ID + "/versions/1", 403},
		{"GET", "/files/" + f.ID + "/preview", 200},
		{"GET", "/files/" + f.ID + "/inline", 415}, // readable, but plain text is not inline-displayable
	}
	for _, c := range probes {
		if st, b := bob.doJSON(c.m, c.p, nil); st != c.want {
			t.Errorf("bob %s %s: %d %s, want %d", c.m, c.p, st, b, c.want)
		}
		if st, b := env.anonymous().doJSON(c.m, c.p, nil); st != 401 {
			t.Errorf("anonymous %s %s: %d %s", c.m, c.p, st, b)
		}
	}
	if st, _, _ := bob.addVersion(f.ID, []byte("hijack")); st != 403 {
		t.Errorf("bob uploaded a version to alice's file: %d", st)
	}
	// A version number from alice's file does not resolve on bob's.
	if st, _, _ := bob.get("/files/" + bobFile.ID + "/versions/2/content"); st != 404 {
		t.Errorf("nonexistent version: %d", st)
	}
	for _, bad := range []string{"0", "-1", "abc", "99999999999999999999", "1.5"} {
		if st, _, _ := alice.get("/files/" + f.ID + "/versions/" + bad + "/content"); st != 404 {
			t.Errorf("version %q: %d", bad, st)
		}
	}
	if st, _, _ := alice.get("/files/" + f.ID + "/versions/7/content"); st != 404 {
		t.Error("missing version should be 404")
	}

	_, b, _ := alice.get("/files/" + f.ID + "/versions")
	var sid string
	_ = env.pool.QueryRow(context.Background(), `SELECT string_agg(storage_id, ',') FROM file_versions`).Scan(&sid)
	for _, id := range strings.Split(sid, ",") {
		if strings.Contains(string(b), id) {
			t.Error("version listing leaks a storage id")
		}
	}
	if _, vs := alice.versions(f.ID); len(vs) != 2 {
		t.Errorf("alice's history was altered: %+v", vs)
	}

	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	for _, c := range probes[:4] {
		if st, b := alice.doJSON(c.m, c.p, nil); st != 404 {
			t.Errorf("trashed file: %s %s: %d %s", c.m, c.p, st, b)
		}
	}
	env.settle()
}

func TestVersionCountRetention(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{versionLimit: 3})
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "r.bin", []byte("v1"))
	contents := [][]byte{[]byte("v1")}
	for i := 2; i <= 7; i++ {
		c := randBytes(100 * i)
		contents = append(contents, c)
		alice.mustAddVersion(f.ID, c)
	}
	st, vs := alice.versions(f.ID)
	if st != 200 || len(vs) != 3 || vs[0].Number != 7 || vs[1].Number != 6 || vs[2].Number != 5 {
		t.Fatalf("retention should keep the newest 3: %+v", vs)
	}
	if !vs[0].IsCurrent {
		t.Error("the current version must survive retention")
	}
	if st, _, _ := alice.get("/files/" + f.ID + "/versions/1/content"); st != 404 {
		t.Error("pruned version still downloadable")
	}
	if _, got, _ := alice.get("/files/" + f.ID + "/versions/5/content"); !bytes.Equal(got, contents[4]) {
		t.Error("kept version content wrong")
	}
	if u := alice.usage(); u.Used != 500+600+700 {
		t.Errorf("pruned versions must release quota: %+v", u)
	}
	env.settle()

	alice.doJSON("POST", "/files/"+f.ID+"/versions/5/restore", nil)
	_, vs = alice.versions(f.ID)
	if len(vs) != 3 || vs[0].Number != 8 {
		t.Errorf("after restore: %+v", vs)
	}
	env.settle()
}

func TestVersionAgeRetention(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{versionAge: 24 * time.Hour})
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "age.bin", randBytes(100))
	alice.mustAddVersion(f.ID, randBytes(200))
	alice.mustAddVersion(f.ID, randBytes(300))

	env.exec(`UPDATE file_versions SET created_at = now() - interval '10 days'`)
	env.settle()
	st, vs := alice.versions(f.ID)
	if st != 200 || len(vs) != 1 || vs[0].Number != 3 || !vs[0].IsCurrent {
		t.Fatalf("only the current version may outlive the age limit: %+v", vs)
	}
	if st, got, _ := alice.download(f.ID); st != 200 || len(got) != 300 {
		t.Error("file unreadable after age pruning")
	}
	if u := alice.usage(); u.Used != 300 {
		t.Errorf("quota after age pruning: %+v", u)
	}
}

func TestDeleteSingleVersion(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "d.bin", randBytes(1000))
	alice.mustAddVersion(f.ID, randBytes(2000))
	alice.mustAddVersion(f.ID, randBytes(4000))

	if st, b := alice.doJSON("DELETE", "/files/"+f.ID+"/versions/3", nil); st != 409 || errCode(b) != "current_version" {
		t.Errorf("deleting the current version: %d %s", st, b)
	}
	if st, b := alice.doJSON("DELETE", "/files/"+f.ID+"/versions/1", nil); st != 204 {
		t.Fatalf("delete old version: %d %s", st, b)
	}
	if st, _ := alice.doJSON("DELETE", "/files/"+f.ID+"/versions/1", nil); st != 404 {
		t.Error("second delete should be 404")
	}
	if _, vs := alice.versions(f.ID); len(vs) != 2 {
		t.Errorf("history: %+v", vs)
	}
	if u := alice.usage(); u.Used != 6000 {
		t.Errorf("quota: %+v", u)
	}
	env.settle()
}

func TestVersionUploadHonoursQuotaAndLeavesNothingBehind(t *testing.T) {
	env := newEnv(t, 10_000)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "q.bin", randBytes(6000))
	st, _, b := alice.addVersion(f.ID, randBytes(6000))
	if st != 413 || errCode(b) != "quota_exceeded" {
		t.Fatalf("version that does not fit: %d %s", st, b)
	}
	if _, vs := alice.versions(f.ID); len(vs) != 1 {
		t.Error("a rejected version must not appear")
	}

	alice.mustAddVersion(f.ID, randBytes(4000))
	if st, _, _ := alice.addVersion(f.ID, randBytes(1)); st != 413 {
		t.Error("quota boundary not enforced for versions")
	}

	if st, b := alice.doJSON("POST", "/files/"+f.ID+"/versions/1/restore", nil); st != 413 {
		t.Errorf("restore without room: %d %s", st, b)
	}
	env.settle()
}

func TestConcurrentVersionUploadsGetDistinctNumbers(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "c.bin", randBytes(500))
	var wg sync.WaitGroup
	nums := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, v, b := alice.addVersion(f.ID, randBytes(1000))
			if st != 201 {
				t.Errorf("concurrent version: %d %s", st, b)
				return
			}
			nums <- v.Version.Number
		}()
	}
	wg.Wait()
	close(nums)
	seen := map[int]bool{}
	for n := range nums {
		if seen[n] {
			t.Errorf("version number %d assigned twice", n)
		}
		seen[n] = true
	}
	for n := 2; n <= 13; n++ {
		if !seen[n] {
			t.Errorf("version number %d missing (gap)", n)
		}
	}
	env.settle()
}

func TestRestoreRefusesCorruptStoredVersion(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "bad.bin", randBytes(2000))
	alice.mustAddVersion(f.ID, randBytes(2000))

	p := env.objectPath(f.ID, 1)
	data, _ := os.ReadFile(p)
	data[len(data)-1] ^= 0xFF
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	st, b := alice.doJSON("POST", "/files/"+f.ID+"/versions/1/restore", nil)
	if st != 500 || errCode(b) != "content_corrupt" {
		t.Fatalf("restore of corrupt version: %d %s", st, b)
	}
	if _, vs := alice.versions(f.ID); len(vs) != 2 {
		t.Error("a failed restore must not add a version")
	}
	env.settle()
}

func TestUndoVersionRevertsToThePreviousOne(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	v1 := randBytes(700)
	f := alice.mustUpload("", "u.bin", v1)
	ctx := context.Background()
	if _, _, err := env.files.UploadVersion(ctx, alice.ID, f.ID, bytes.NewReader(randBytes(900)), 900); err != nil {
		t.Fatal(err)
	}
	// Only the newest version can be undone.
	if err := env.files.UndoVersion(ctx, alice.ID, f.ID, 1); err == nil {
		t.Error("undoing an old version should fail")
	}
	if err := env.files.UndoVersion(ctx, alice.ID, f.ID, 2); err != nil {
		t.Fatal(err)
	}
	if st, got, _ := alice.download(f.ID); st != 200 || !bytes.Equal(got, v1) {
		t.Error("file did not return to its previous content")
	}
	if _, vs := alice.versions(f.ID); len(vs) != 1 || !vs[0].IsCurrent {
		t.Errorf("history after undo: %+v", vs)
	}
	env.settle()
}

func TestInvariantCheckerHasTeeth(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "x.bin", randBytes(1000))
	if p := env.drift(); len(p) != 0 {
		t.Fatalf("clean state reported as drifted: %v", p)
	}

	env.exec(`UPDATE storage_quotas SET used_bytes = used_bytes + 1`)
	if p := env.drift(); len(p) != 1 || !strings.Contains(p[0], "quota drift") {
		t.Errorf("tampered quota not detected: %v", p)
	}
	env.exec(`UPDATE storage_quotas SET used_bytes = used_bytes - 1`)

	if err := os.Remove(env.objectPath(f.ID, 1)); err != nil {
		t.Fatal(err)
	}
	if p := env.drift(); len(p) != 1 || !strings.Contains(p[0], "storage drift") {
		t.Errorf("missing object not detected: %v", p)
	}
}

// The service checks ownership before touching versions, but the store must refuse on its own too: a future caller that forgets the...
func TestStoreRefusesVersionOperationsForTheWrongOwner(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	f := alice.mustUpload("", "mine.bin", randBytes(300))
	alice.mustAddVersion(f.ID, randBytes(400))
	ctx := context.Background()

	if _, err := env.store.ListVersions(ctx, bob.ID, f.ID); err != files.ErrNotFound {
		t.Errorf("ListVersions as bob: %v", err)
	}
	if _, err := env.store.GetVersion(ctx, bob.ID, f.ID, 1); err != files.ErrNotFound {
		t.Errorf("GetVersion as bob: %v", err)
	}
	nv := files.NewVersion{StorageID: strings.Repeat("a", 32), Size: 1, SHA256: make([]byte, 32), MimeType: "a/b"}
	if _, _, err := env.store.AddVersion(ctx, bob.ID, f.ID, nv); err != files.ErrNotFound {
		t.Errorf("AddVersion as bob: %v", err)
	}
	if err := env.store.DeleteVersion(ctx, bob.ID, f.ID, 1); err != files.ErrNotFound {
		t.Errorf("DeleteVersion as bob: %v", err)
	}
	if err := env.store.UndoVersion(ctx, bob.ID, f.ID, 2); err != files.ErrNotFound {
		t.Errorf("UndoVersion as bob: %v", err)
	}
	if err := env.store.TrashFile(ctx, bob.ID, f.ID); err != files.ErrNotFound {
		t.Errorf("TrashFile as bob: %v", err)
	}
	if _, err := env.store.RestoreTrash(ctx, bob.ID, files.TrashFileKind, f.ID); err != files.ErrNotFound {
		t.Errorf("RestoreTrash as bob: %v", err)
	}
	if _, err := env.store.PurgeTrash(ctx, bob.ID, files.TrashFileKind, f.ID); err != files.ErrNotFound {
		t.Errorf("PurgeTrash as bob: %v", err)
	}
	if err := env.store.DiscardFile(ctx, bob.ID, f.ID); err != files.ErrNotFound {
		t.Errorf("DiscardFile as bob: %v", err)
	}

	if _, vs := alice.versions(f.ID); len(vs) != 2 {
		t.Errorf("history altered: %+v", vs)
	}
	env.settle()
}
