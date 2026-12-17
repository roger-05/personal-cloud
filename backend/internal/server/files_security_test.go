package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestQuotaRejectsUploadThatDoesNotFit(t *testing.T) {
	env := newEnv(t, 1*mib)
	alice := env.newClient("alice@example.com")

	first := alice.mustUpload("", "a.bin", randBytes(600*1024))

	// Does not fit next to the first file: rejected, nothing kept anywhere.
	st, _, body := alice.upload("", "b.bin", randBytes(600*1024))
	if st != 413 || errCode(body) != "quota_exceeded" {
		t.Fatalf("second upload: %d %s", st, body)
	}
	if u := alice.usage(); u.Used != 600*1024 || u.Files != 1 {
		t.Fatalf("usage after rejection: %+v", u)
	}
	if objs, tmp := env.blobCount(); objs != 1 || tmp != 0 {
		t.Fatalf("rejected upload left data: objects=%d tmp=%d", objs, tmp)
	}

	// Freeing space makes room again.
	if st, _ := alice.doJSON("DELETE", "/files/"+first.ID, nil); st != 204 {
		t.Fatal("delete failed")
	}
	if st, _, body := alice.upload("", "b.bin", randBytes(600*1024)); st != 413 {
		t.Fatalf("upload while the old file is only trashed: %d %s", st, body)
	}

	if st, _ := alice.doJSON("DELETE", "/trash/file/"+first.ID, nil); st != 204 {
		t.Fatal("purge failed")
	}
	if st, _, body := alice.upload("", "b.bin", randBytes(600*1024)); st != 201 {
		t.Fatalf("upload after freeing space: %d %s", st, body)
	}
}

func TestQuotaExactBoundary(t *testing.T) {
	env := newEnv(t, 1000)
	alice := env.newClient("alice@example.com")
	if st, _, b := alice.upload("", "exact.bin", randBytes(1000)); st != 201 {
		t.Fatalf("a file of exactly the limit must fit: %d %s", st, b)
	}
	if st, _, b := alice.upload("", "one-more.bin", randBytes(1)); st != 413 {
		t.Fatalf("one byte over: %d %s", st, b)
	}
	// Zero-byte files never exceed a full quota.
	if st, _, b := alice.upload("", "empty.bin", nil); st != 201 {
		t.Fatalf("empty file on a full quota: %d %s", st, b)
	}
}

func TestOversizedUploadIsRefusedBeforeStreaming(t *testing.T) {
	env := newEnv(t, 1*mib)
	alice := env.newClient("alice@example.com")
	// 8 MiB declared against a 1 MiB quota: the server must answer from the Content-Length alone.
	size := int64(8 * mib)
	st, _, body := alice.uploadStream("", "huge.bin", "", "", newGen(size, 1), size)
	// Depending on how fast the server replies versus the client finishes writing, the client may observe a reset instead of the 413 body.
	if st != 413 || errCode(body) != "quota_exceeded" {
		t.Fatalf("status %d %s", st, body)
	}
	if objs, tmp := env.blobCount(); objs != 0 || tmp != 0 {
		t.Fatalf("data written for a request that should have been refused up front: objects=%d tmp=%d", objs, tmp)
	}
}

func TestChunkedUploadWithoutContentLengthIsStillQuotaChecked(t *testing.T) {
	// No Content-Length means no up-front check; the limit must still hold while streaming.
	env := newEnv(t, 1*mib)
	alice := env.newClient("alice@example.com")
	head, tail, ct := multipartBody("chunked.bin", "", 0)
	pr, pw := io.Pipe()
	go func() {
		pw.Write(head)
		io.Copy(pw, newGen(4*mib, 7))
		pw.Write(tail)
		pw.Close()
	}()
	req, _ := http.NewRequest("POST", alice.url("/files"), pr)
	req.Header.Set("Content-Type", ct)
	resp, err := alice.hc.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != 413 {
			t.Fatalf("status = %d, want 413", resp.StatusCode)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if objs, tmp := env.blobCount(); objs != 0 || tmp != 0 {
		t.Fatalf("data left behind: objects=%d tmp=%d", objs, tmp)
	}
	if u := alice.usage(); u.Used != 0 || u.Files != 0 {
		t.Fatalf("usage: %+v", u)
	}
}

func TestCopyRespectsQuota(t *testing.T) {
	env := newEnv(t, 1*mib)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "big.bin", randBytes(600*1024))
	st, b := alice.doJSON("POST", "/files/"+f.ID+"/copy", map[string]any{})
	if st != 413 || errCode(b) != "quota_exceeded" {
		t.Fatalf("copy over quota: %d %s", st, b)
	}
	if objs, tmp := env.blobCount(); objs != 1 || tmp != 0 {
		t.Fatalf("failed copy left data: objects=%d tmp=%d", objs, tmp)
	}
}

func TestQuotasAreIndependentPerUser(t *testing.T) {
	env := newEnv(t, 1*mib)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	alice.mustUpload("", "a.bin", randBytes(900*1024))
	if st, _, b := bob.upload("", "b.bin", randBytes(900*1024)); st != 201 {
		t.Fatalf("bob blocked by alice's usage: %d %s", st, b)
	}
	if bob.usage().Used != 900*1024 || alice.usage().Used != 900*1024 {
		t.Fatal("usage mixed up between users")
	}
}

func TestConcurrentUploadsAllSucceedAndAreAccountedExactly(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	const n = 24
	var wg sync.WaitGroup
	var total atomic.Int64
	errs := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data := randBytes(500*1024 + i*1000)
			st, f, b := alice.upload("", fmt.Sprintf("file-%02d.bin", i), data)
			if st != 201 || f.SHA256 != sum(data) {
				errs <- fmt.Sprintf("upload %d: %d %s", i, st, b)
				return
			}
			total.Add(int64(len(data)))
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	u := alice.usage()
	if u.Used != total.Load() || u.Files != n {
		t.Fatalf("usage %+v, want used=%d files=%d", u, total.Load(), n)
	}
	if objs, tmp := env.blobCount(); objs != n || tmp != 0 {
		t.Fatalf("objects=%d tmp=%d, want %d/0", objs, tmp, n)
	}
}

func TestConcurrentUploadsNeverExceedQuota(t *testing.T) {
	// 20 concurrent 1 MiB uploads into a 10 MiB quota.
	const limit, fileSize, workers = 10 * mib, 1 * mib, 20
	env := newEnv(t, limit)
	alice := env.newClient("alice@example.com")

	var wg sync.WaitGroup
	var ok, refused atomic.Int64
	var unexpected sync.Map
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			st, _, b := alice.upload("", fmt.Sprintf("f%02d.bin", i), randBytes(fileSize))
			switch st {
			case 201:
				ok.Add(1)
			case 413:
				refused.Add(1)
			default:
				unexpected.Store(i, fmt.Sprintf("%d %s", st, b))
			}
		}(i)
	}
	close(start)
	wg.Wait()
	unexpected.Range(func(k, v any) bool { t.Errorf("upload %v: %v", k, v); return true })

	u := alice.usage()
	if u.Used > limit {
		t.Fatalf("QUOTA EXCEEDED: used %d > limit %d", u.Used, limit)
	}
	if ok.Load() < 1 || ok.Load() > 10 || ok.Load()+refused.Load() != workers {
		t.Fatalf("ok=%d refused=%d", ok.Load(), refused.Load())
	}
	if u.Used != ok.Load()*fileSize || u.Files != ok.Load() {
		t.Fatalf("usage %+v inconsistent with %d successes", u, ok.Load())
	}
	if objs, tmp := env.blobCount(); int64(objs) != ok.Load() || tmp != 0 {
		t.Fatalf("disk objects=%d tmp=%d, successes=%d", objs, tmp, ok.Load())
	}
	t.Logf("accepted %d of %d (limit allows 10)", ok.Load(), workers)
}

func TestConcurrentCommitsAreExactlyAtomicAgainstQuota(t *testing.T) {
	// Bypass the HTTP in-flight tracker entirely and race the database check-and-charge itself: 30 simultaneous commits of 1 MiB against a 10 MiB...
	const limit, size, workers = 10 * mib, 1 * mib, 30
	env := newEnv(t, limit)
	alice := env.newClient("alice@example.com")

	var wg sync.WaitGroup
	var ok, refused atomic.Int64
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := env.blobs.Put(context.Background(), bytes.NewReader(randBytes(size)))
			if err != nil {
				t.Error(err)
				return
			}
			<-start
			_, err = env.store.CreateFile(context.Background(), newFile(alice.ID, fmt.Sprintf("c%02d", i), res.ID, res.Size, res.SHA256), "reject")
			switch {
			case err == nil:
				ok.Add(1)
			case err.Error() == "files: storage quota exceeded":
				refused.Add(1)
				_ = env.blobs.Delete(res.ID)
			default:
				t.Errorf("commit %d: %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if ok.Load() != 10 || refused.Load() != 20 {
		t.Fatalf("winners=%d refused=%d, want exactly 10/20", ok.Load(), refused.Load())
	}
	if u := alice.usage(); u.Used != limit {
		t.Fatalf("used %d, want %d", u.Used, limit)
	}
}

func TestConcurrentSameNameUploadsOnlyOneWins(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	const n = 12
	var wg sync.WaitGroup
	var created, conflicts atomic.Int64
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			switch st, _, b := alice.upload("", "same.txt", randBytes(50_000)); st {
			case 201:
				created.Add(1)
			case 409:
				conflicts.Add(1)
			default:
				t.Errorf("unexpected %d %s", st, b)
			}
		}()
	}
	close(start)
	wg.Wait()
	if created.Load() != 1 || conflicts.Load() != n-1 {
		t.Fatalf("created=%d conflicts=%d", created.Load(), conflicts.Load())
	}
	if objs, tmp := env.blobCount(); objs != 1 || tmp != 0 {
		t.Fatalf("losers left data behind: objects=%d tmp=%d", objs, tmp)
	}
	if u := alice.usage(); u.Used != 50_000 || u.Files != 1 {
		t.Fatalf("usage: %+v", u)
	}
}

func TestConcurrentRenamePolicyProducesDistinctNames(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	const n = 12
	var wg sync.WaitGroup
	names := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, f, b := alice.uploadStream("", "dup.txt", "", "rename", bytes.NewReader([]byte("x")), 1)
			if st != 201 {
				t.Errorf("%d %s", st, b)
				return
			}
			names <- f.Name
		}()
	}
	wg.Wait()
	close(names)
	seen := map[string]bool{}
	for nm := range names {
		if seen[strings.ToLower(nm)] {
			t.Fatalf("duplicate name %q", nm)
		}
		seen[strings.ToLower(nm)] = true
	}
	if len(seen) != n {
		t.Fatalf("got %d distinct names, want %d", len(seen), n)
	}
}

func TestConcurrentFolderMovesCannotCreateACycle(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	for round := 0; round < 15; round++ {
		a := alice.mustMkdir("", fmt.Sprintf("a%d", round))
		b := alice.mustMkdir("", fmt.Sprintf("b%d", round))
		var wg sync.WaitGroup
		start := make(chan struct{})
		var okCount atomic.Int64
		for _, mv := range [][2]string{{a.ID, b.ID}, {b.ID, a.ID}} {
			wg.Add(1)
			go func(id, into string) {
				defer wg.Done()
				<-start
				if st, _ := alice.doJSON("PATCH", "/folders/"+id, map[string]any{"parent_id": into}); st == 200 {
					okCount.Add(1)
				}
			}(mv[0], mv[1])
		}
		close(start)
		wg.Wait()
		if okCount.Load() != 1 {
			t.Fatalf("round %d: %d moves succeeded; exactly one may (the other would form a cycle)", round, okCount.Load())
		}
	}
	// Whatever happened, every folder must still reach the root.
	rows, err := env.pool.Query(context.Background(), `
		WITH RECURSIVE up AS (SELECT id, parent_id, 1 AS d FROM folders
		  UNION ALL SELECT u.id, f.parent_id, u.d + 1 FROM up u JOIN folders f ON f.id = u.parent_id WHERE u.d < 100)
		SELECT count(*) FROM up WHERE d >= 100`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	rows.Next()
	var stuck int
	rows.Scan(&stuck)
	if stuck != 0 {
		t.Fatalf("%d folders loop forever", stuck)
	}
}

func TestDeletingFolderWhileUploadingIntoItNeverLeaksQuotaOrData(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	for round := 0; round < 12; round++ {
		dir := alice.mustMkdir("", fmt.Sprintf("d%d", round))
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				alice.upload(dir.ID, fmt.Sprintf("f%d", i), randBytes(20_000))
			}(i)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			time.Sleep(time.Millisecond)
			alice.doJSON("DELETE", "/folders/"+dir.ID, nil)
		}()
		close(start)
		wg.Wait()
		if st, _ := alice.doJSON("DELETE", "/folders/"+dir.ID, nil); st != 204 && st != 404 {
			t.Fatalf("cleanup delete: %d", st)
		}
	}
	// Uploads that raced the trashing must have been rejected outright, so once the trash is emptied nothing may remain charged or stored.
	if st, b := alice.doJSON("DELETE", "/trash", nil); st != 200 {
		t.Fatalf("empty trash: %d %s", st, b)
	}
	env.files.Maintain(context.Background())
	if u := alice.usage(); u.Used != 0 || u.Files != 0 {
		t.Fatalf("quota leaked: %+v", u)
	}
	if objs, tmp := env.blobCount(); objs != 0 || tmp != 0 {
		t.Fatalf("data leaked: objects=%d tmp=%d", objs, tmp)
	}
}

func TestAbortedUploadLeavesNothingBehind(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	head, _, ct := multipartBody("abort.bin", "", 0)
	pr, pw := io.Pipe()
	go func() {
		pw.Write(head)
		pw.Write(randBytes(2 * mib))
		time.Sleep(100 * time.Millisecond)
		pw.CloseWithError(fmt.Errorf("client vanished"))
	}()
	req, _ := http.NewRequest("POST", alice.url("/files"), pr)
	req.Header.Set("Content-Type", ct)
	if resp, err := alice.hc.Do(req); err == nil {
		resp.Body.Close()
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		objs, tmp := env.blobCount()
		if objs == 0 && tmp == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("aborted upload left data: objects=%d tmp=%d", objs, tmp)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if u := alice.usage(); u.Used != 0 || u.Files != 0 {
		t.Fatalf("aborted upload was recorded: %+v", u)
	}
}

func TestEveryFileRouteRequiresAuthentication(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "x.txt", []byte("x"))
	d := alice.mustMkdir("", "d")
	anon := env.anonymous()

	routes := []struct{ method, path string }{
		{"GET", "/folders/root"}, {"GET", "/folders/" + d.ID},
		{"POST", "/folders"}, {"PATCH", "/folders/" + d.ID}, {"DELETE", "/folders/" + d.ID},
		{"POST", "/files"}, {"GET", "/files/" + f.ID}, {"GET", "/files/" + f.ID + "/content"},
		{"PATCH", "/files/" + f.ID}, {"POST", "/files/" + f.ID + "/copy"}, {"DELETE", "/files/" + f.ID},
		{"GET", "/storage/usage"},
	}
	for _, r := range routes {
		req, _ := http.NewRequest(r.method, anon.url(r.path), strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := anon.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s without a session: %d, want 401", r.method, r.path, resp.StatusCode)
		}
	}

	if u := alice.usage(); u.Files != 1 || u.Folders != 1 {
		t.Fatalf("anonymous requests changed state: %+v", u)
	}
}

// Shared access replaced the old "other users' data does not exist" isolation with shared access: everyone may READ everything, but only the...
func TestUsersCannotModifyEachOthersData(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")

	aDir := alice.mustMkdir("", "alice-private")
	aSub := alice.mustMkdir(aDir.ID, "inner")
	secret := []byte("alice's secret")
	aFile := alice.mustUpload(aDir.ID, "secret.txt", secret)
	bFile := bob.mustUpload("", "mine.txt", []byte("bob"))
	bDir := bob.mustMkdir("", "bob-dir")

	forbidden := func(label string, st int, body []byte) {
		t.Helper()
		if st != 404 || errCode(body) != "not_found" {
			t.Errorf("%s: status %d %s, want 404 not_found", label, st, body)
		}
	}

	// Nothing of alice's is visible to bob, and nothing can be changed, in any way.
	st, body := bob.doJSON("GET", "/files/"+aFile.ID, nil)
	forbidden("read metadata", st, body)
	if dst, dbody, _ := bob.download(aFile.ID); dst != 404 || bytes.Contains(dbody, secret) {
		t.Errorf("download: %d %q", dst, dbody)
	}
	if lst, _ := bob.list(aDir.ID); lst != 404 {
		t.Errorf("list alice's folder: %d", lst)
	}

	st, body = bob.doJSON("PATCH", "/files/"+aFile.ID, map[string]any{"name": "pwned.txt"})
	forbidden("rename file", st, body)
	st, body = bob.doJSON("PATCH", "/files/"+aFile.ID, map[string]any{"parent_id": bDir.ID})
	forbidden("move file out", st, body)
	st, body = bob.doJSON("DELETE", "/files/"+aFile.ID, nil)
	forbidden("delete file", st, body)
	st, body = bob.doJSON("PATCH", "/folders/"+aDir.ID, map[string]any{"name": "pwned"})
	forbidden("rename folder", st, body)
	st, body = bob.doJSON("PATCH", "/folders/"+aDir.ID, map[string]any{"parent_id": bDir.ID})
	forbidden("move folder out", st, body)
	st, body = bob.doJSON("DELETE", "/folders/"+aDir.ID, nil)
	forbidden("delete folder", st, body)

	ust, _, ubody := bob.upload(aDir.ID, "planted.txt", []byte("x"))
	forbidden("upload into foreign folder", ust, ubody)
	mst, _, mbody := bob.mkdir(aDir.ID, "planted")
	forbidden("mkdir in foreign folder", mst, mbody)
	st, body = bob.doJSON("PATCH", "/files/"+bFile.ID, map[string]any{"parent_id": aDir.ID})
	forbidden("move own file into foreign folder", st, body)
	st, body = bob.doJSON("PATCH", "/folders/"+bDir.ID, map[string]any{"parent_id": aSub.ID})
	forbidden("move own folder into foreign folder", st, body)
	st, body = bob.doJSON("POST", "/files/"+bFile.ID+"/copy", map[string]any{"parent_id": aDir.ID})
	forbidden("copy own file into foreign folder", st, body)

	for _, id := range []string{"not-a-uuid", "../../etc/passwd", "ALICE", "00000000-0000-0000-0000-000000000000"} {
		st, body = bob.doJSON("GET", "/files/"+strings.ReplaceAll(id, "/", "%2F"), nil)
		if st != 404 || errCode(body) != "not_found" {
			t.Errorf("id %s: status %d %s, want 404 not_found", id, st, body)
		}
	}

	if _, got, _ := alice.download(aFile.ID); !bytes.Equal(got, secret) {
		t.Fatal("alice's file changed")
	}
	_, l := alice.list(aDir.ID)
	if len(l.Files) != 1 || len(l.Folders) != 1 || l.Files[0].Name != "secret.txt" {
		t.Fatalf("alice's folder changed: %+v", l)
	}
	if u := bob.usage(); u.Files != 1 || u.Folders != 1 || u.Used != 3 {
		t.Fatalf("bob usage: %+v", u)
	}
	// Your own top level shows only your own items; other people's spaces are reached through their owner id (see privacy_test.go).
	_, bl := bob.list("")
	for _, fo := range bl.Folders {
		if fo.ID == aDir.ID {
			t.Fatal("bob's own top level lists alice's folder")
		}
	}
}

func TestSessionRevocationStopsFileAccess(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "x.txt", []byte("x"))
	if st, _ := alice.doJSON("POST", "/auth/logout", nil); st != 204 {
		t.Fatal("logout failed")
	}
	if st, _, _ := alice.download(f.ID); st != 401 {
		t.Fatalf("download after logout: %d", st)
	}
}

func TestPathTraversalCannotEscapeStorage(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	// Snapshot the directory that CONTAINS the storage root: a traversal would show up as a new file there (or above it).
	sandbox := filepath.Dir(env.storage)
	before := snapshot(t, sandbox)

	evil := []string{
		"../../../../etc/passwd", "..\\..\\windows\\system32\\config", "/etc/shadow",
		"....//....//x", "a/../../b", "%2e%2e%2f%2e%2e%2fetc%2fpasswd", "..", ".",
	}
	for _, name := range evil {
		st, f, _ := alice.upload("", name, []byte("payload"))
		if st == 201 && (strings.ContainsAny(f.Name, `/\`) || f.Name == ".." || f.Name == ".") {
			t.Errorf("upload %q stored with unsafe name %q", name, f.Name)
		}

		if st, _, _ := alice.mkdir("", name); st == 201 && strings.ContainsAny(name, `/\`) {
			t.Errorf("mkdir %q accepted", name)
		}
	}
	good := alice.mustUpload("", "legit.txt", []byte("ok"))
	for _, name := range []string{"../escape", "a/b", `a\b`, "..", "x/../y"} {
		if st, _ := alice.doJSON("PATCH", "/files/"+good.ID, map[string]any{"name": name}); st != 422 {
			t.Errorf("rename to %q: status %d, want 422", name, st)
		}
	}
	// Whatever was accepted must be entirely inside storage/objects with hex names.
	after := snapshot(t, sandbox)
	for p := range after {
		if before[p] {
			continue
		}
		rel, _ := filepath.Rel(env.storage, p)
		if strings.HasPrefix(rel, "..") {
			t.Errorf("file created OUTSIDE storage: %s", p)
		}
	}

	if b, err := os.ReadFile("/etc/passwd"); err == nil && strings.Contains(string(b), "payload") {
		t.Fatal("/etc/passwd was modified")
	}
}

func snapshot(t *testing.T, root string) map[string]bool {
	t.Helper()
	m := map[string]bool{}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			m[p] = true
		}
		return nil
	})
	return m
}

// TestLargeFileStreamingUsesConstantMemory pushes a large file through the real HTTP stack both ways and watches the Go heap.
func TestLargeFileStreamingUsesConstantMemory(t *testing.T) {
	sizeMiB := int64(256)
	if v := os.Getenv("PC_TEST_LARGE_MIB"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			t.Fatalf("PC_TEST_LARGE_MIB=%q", v)
		}
		sizeMiB = n
	}
	size := sizeMiB * mib
	if testing.Short() {
		t.Skip("large file test skipped in -short mode")
	}
	env := newEnv(t, size+10*mib)
	alice := env.newClient("alice@example.com")

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var ms runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				runtime.ReadMemStats(&ms)
				if ms.HeapInuse > peak.Load() {
					peak.Store(ms.HeapInuse)
				}
			}
		}
	}()

	gen := newGen(size, 99)
	start := time.Now()
	st, f, body := alice.uploadStream("", "large.bin", "application/octet-stream", "", gen, size)
	if st != 201 {
		t.Fatalf("upload: %d %s", st, body)
	}
	upDur := time.Since(start)
	if f.Size != size || f.SHA256 != gen.hexSum() {
		t.Fatalf("stored size/checksum wrong: %d vs %d, %s vs %s", f.Size, size, f.SHA256, gen.hexSum())
	}

	// Download the whole thing, hashing as it streams (never held in memory).
	start = time.Now()
	resp, err := alice.hc.Get(alice.url("/files/" + f.ID + "/content"))
	if err != nil {
		t.Fatal(err)
	}
	h := newHasher()
	n, err := io.Copy(h, resp.Body)
	resp.Body.Close()
	if err != nil || n != size || h.hex() != gen.hexSum() {
		t.Fatalf("download: %d bytes (want %d), err %v, checksum ok=%v", n, size, err, h.hex() == gen.hexSum())
	}
	downDur := time.Since(start)

	req, _ := http.NewRequest("GET", alice.url("/files/"+f.ID+"/content"), nil)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", size-1000, size-1))
	rresp, err := alice.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rb, _ := io.ReadAll(rresp.Body)
	rresp.Body.Close()
	if rresp.StatusCode != 206 || len(rb) != 1000 {
		t.Fatalf("tail range: %d, %d bytes", rresp.StatusCode, len(rb))
	}

	close(stop)
	wg.Wait()
	growth := int64(peak.Load()) - int64(base.HeapInuse)
	t.Logf("%d MiB: upload %.1fs (%.0f MiB/s), download %.1fs (%.0f MiB/s), heap growth at peak: %.1f MiB",
		sizeMiB, upDur.Seconds(), float64(sizeMiB)/upDur.Seconds(), downDur.Seconds(), float64(sizeMiB)/downDur.Seconds(),
		float64(growth)/mib)

	if growth > 96*mib {
		t.Fatalf("heap grew %.0f MiB while streaming a %d MiB file: something buffers the file", float64(growth)/mib, sizeMiB)
	}
	if u := alice.usage(); u.Used != size {
		t.Fatalf("usage %d != %d", u.Used, size)
	}
}
