package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/personal-cloud/personal-cloud/backend/internal/files"
)

const mib = 1 << 20

func TestUploadAndDownloadRoundTrip(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	data := randBytes(3*mib + 123)
	f := alice.mustUpload("", "report.pdf", data)
	if f.Name != "report.pdf" || f.Size != int64(len(data)) || f.SHA256 != sum(data) || f.FolderID != nil {
		t.Fatalf("unexpected metadata: %+v", f)
	}
	if f.StorageID != "" {
		t.Fatal("internal storage id leaked to the client")
	}

	st, got, hdr := alice.download(f.ID)
	if st != 200 || !bytes.Equal(got, data) {
		t.Fatalf("download mismatch: status %d, %d bytes", st, len(got))
	}
	if cd := hdr.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") || !strings.Contains(cd, "report.pdf") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(hdr.Get("Cache-Control"), "no-transform") {
		t.Errorf("missing hardening headers: %v", hdr)
	}
	if hdr.Get("ETag") != `"`+sum(data)+`"` || hdr.Get("Accept-Ranges") != "bytes" {
		t.Errorf("ETag/Accept-Ranges wrong: %v", hdr)
	}

	st, b := alice.doJSON("GET", "/files/"+f.ID, nil)
	if st != 200 || !strings.Contains(string(b), f.SHA256) {
		t.Fatalf("metadata: %d %s", st, b)
	}
	_, l := alice.list("")
	if len(l.Files) != 1 || l.Files[0].ID != f.ID || l.Folder != nil || len(l.Breadcrumbs) != 0 {
		t.Fatalf("root listing: %+v", l)
	}

	if u := alice.usage(); u.Used != int64(len(data)) || u.Files != 1 || u.Limit != 1<<30 {
		t.Fatalf("usage: %+v", u)
	}
}

func TestDownloadSupportsRangeAndConditionalRequests(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(1 * mib)
	f := alice.mustUpload("", "blob.bin", data)

	req, _ := http.NewRequest("GET", alice.url("/files/"+f.ID+"/content"), nil)
	req.Header.Set("Range", "bytes=1000-1999")
	resp, err := alice.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got bytes.Buffer
	_, _ = got.ReadFrom(resp.Body)
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(got.Bytes(), data[1000:2000]) {
		t.Fatalf("range: status %d, %d bytes", resp.StatusCode, got.Len())
	}
	if resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 1000-1999/%d", len(data)) {
		t.Errorf("Content-Range = %q", resp.Header.Get("Content-Range"))
	}

	req, _ = http.NewRequest("GET", alice.url("/files/"+f.ID+"/content"), nil)
	req.Header.Set("If-None-Match", `"`+f.SHA256+`"`)
	resp2, _ := alice.hc.Do(req)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotModified {
		t.Errorf("conditional GET status = %d, want 304", resp2.StatusCode)
	}
}

func TestMimeTypeIsDetectedNotTrusted(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), randBytes(64)...)

	st, f, b := alice.uploadStream("", "picture.png", "text/html", "", bytes.NewReader(png), int64(len(png)))
	if st != 201 || f.MimeType != "image/png" {
		t.Fatalf("mime = %q (status %d, %s)", f.MimeType, st, b)
	}
	// HTML content is served as a download, never inline.
	html := []byte("<!DOCTYPE html><html><script>alert(1)</script></html>")
	h := alice.mustUpload("", "page.html", html)
	_, _, hdr := alice.download(h.ID)
	if !strings.HasPrefix(hdr.Get("Content-Disposition"), "attachment") {
		t.Errorf("HTML must be an attachment, got %q", hdr.Get("Content-Disposition"))
	}
}

func TestNonASCIIFilenamesSurviveDownload(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "日本語 ファイル.txt", []byte("konnichiwa"))
	if f.Name != "日本語 ファイル.txt" {
		t.Fatalf("name = %q", f.Name)
	}
	_, body, hdr := alice.download(f.ID)
	if string(body) != "konnichiwa" || !strings.Contains(hdr.Get("Content-Disposition"), "filename*=") {
		t.Errorf("disposition = %q", hdr.Get("Content-Disposition"))
	}
}

func TestEmptyFileIsAllowed(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "empty.txt", nil)
	st, body, _ := alice.download(f.ID)
	if st != 200 || len(body) != 0 || f.Size != 0 {
		t.Fatalf("empty file: %d %d", st, len(body))
	}
}

func TestNestedFoldersBreadcrumbsMoveAndCycles(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	a := alice.mustMkdir("", "a")
	b := alice.mustMkdir(a.ID, "b")
	c := alice.mustMkdir(b.ID, "c")
	d := alice.mustMkdir(c.ID, "d")
	f := alice.mustUpload(d.ID, "deep.txt", []byte("deep"))

	st, l := alice.list(d.ID)
	names := []string{}
	for _, cr := range l.Breadcrumbs {
		names = append(names, cr.Name)
	}
	if st != 200 || strings.Join(names, "/") != "a/b/c/d" || l.Folder == nil || l.Folder.Name != "d" || len(l.Files) != 1 || l.Files[0].ID != f.ID {
		t.Fatalf("deep listing wrong: %d %+v", st, l)
	}

	for _, target := range []string{d.ID, c.ID, a.ID} {
		st, body := alice.doJSON("PATCH", "/folders/"+a.ID, map[string]any{"parent_id": target})
		if st != 400 || errCode(body) != "invalid_move" {
			t.Errorf("move a into %s: %d %s", target, st, body)
		}
	}

	st, body := alice.rawJSON("PATCH", "/folders/"+b.ID, `{"parent_id": null}`)
	if st != 200 {
		t.Fatalf("move b to root: %d %s", st, body)
	}
	_, l = alice.list(d.ID)
	names = names[:0]
	for _, cr := range l.Breadcrumbs {
		names = append(names, cr.Name)
	}
	if strings.Join(names, "/") != "b/c/d" || len(l.Files) != 1 {
		t.Fatalf("after move: %v %+v", names, l)
	}

	if st, body := alice.doJSON("PATCH", "/folders/"+b.ID, map[string]any{"name": "renamed"}); st != 200 {
		t.Fatalf("rename: %d %s", st, body)
	}
	_, root := alice.list("")
	got := []string{}
	for _, fo := range root.Folders {
		got = append(got, fo.Name)
	}
	if strings.Join(got, ",") != "a,renamed" {
		t.Fatalf("root folders = %v", got)
	}
	if u := alice.usage(); u.Folders != 4 || u.Files != 1 {
		t.Fatalf("usage counts: %+v", u)
	}
}

func TestFolderDepthLimit(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	parent := ""
	for i := 1; i <= 64; i++ {
		parent = alice.mustMkdir(parent, fmt.Sprintf("l%d", i)).ID
	}
	st, _, body := alice.mkdir(parent, "too-deep")
	if st != 400 || errCode(body) != "too_deep" {
		t.Fatalf("65th level: %d %s", st, body)
	}
	// Moving a shallow tree under the deepest folder must also be refused.
	shallow := alice.mustMkdir("", "shallow")
	alice.mustMkdir(shallow.ID, "child")
	st, body = alice.doJSON("PATCH", "/folders/"+shallow.ID, map[string]any{"parent_id": parent})
	if st != 400 || errCode(body) != "too_deep" {
		t.Fatalf("move beyond limit: %d %s", st, body)
	}
}

func TestNameConflictsAreCaseInsensitiveAndShareOneNamespace(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	alice.mustMkdir("", "Docs")
	if st, _, body := alice.mkdir("", "docs"); st != 409 || errCode(body) != "name_conflict" {
		t.Errorf("case-variant folder: %d %s", st, body)
	}
	// A file may not take a folder's name, nor a folder a file's.
	if st, _, body := alice.upload("", "DOCS", []byte("x")); st != 409 || errCode(body) != "name_conflict" {
		t.Errorf("file named like folder: %d %s", st, body)
	}
	alice.mustUpload("", "notes.txt", []byte("x"))
	if st, _, body := alice.mkdir("", "Notes.TXT"); st != 409 {
		t.Errorf("folder named like file: %d %s", st, body)
	}

	sub := alice.mustMkdir("", "sub")
	if st, _, body := alice.upload(sub.ID, "notes.txt", []byte("y")); st != 201 {
		t.Errorf("same name elsewhere: %d %s", st, body)
	}
	if objs, tmp := env.blobCount(); objs != 2 || tmp != 0 {
		t.Errorf("rejected uploads left data behind: objects=%d tmp=%d", objs, tmp)
	}
}

func TestConflictRenamePolicy(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	alice.mustUpload("", "photo.jpg", []byte("1"))
	want := []string{"photo (1).jpg", "photo (2).jpg", "photo (3).jpg"}
	for i, w := range want {
		st, f, body := alice.uploadStream("", "photo.jpg", "", "rename", bytes.NewReader([]byte("x")), 1)
		if st != 201 || f.Name != w {
			t.Fatalf("attempt %d: %d name=%q %s", i, st, f.Name, body)
		}
	}
	if st, _, body := alice.uploadStream("", "x", "", "bogus", bytes.NewReader([]byte("x")), 1); st != 400 || errCode(body) != "invalid_conflict" {
		t.Errorf("bogus policy: %d %s", st, body)
	}
}

func TestRenameAndMoveFiles(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dir := alice.mustMkdir("", "dir")
	f := alice.mustUpload("", "a.txt", []byte("a"))
	alice.mustUpload("", "taken.txt", []byte("t"))

	if st, b := alice.doJSON("PATCH", "/files/"+f.ID, map[string]any{"name": "TAKEN.txt"}); st != 409 || errCode(b) != "name_conflict" {
		t.Errorf("rename onto existing: %d %s", st, b)
	}
	if st, b := alice.doJSON("PATCH", "/files/"+f.ID, map[string]any{"name": "a.txt"}); st != 200 {
		t.Errorf("rename to own name must be a no-op: %d %s", st, b)
	}
	if st, b := alice.doJSON("PATCH", "/files/"+f.ID, map[string]any{"name": "b.txt", "parent_id": dir.ID}); st != 200 {
		t.Fatalf("rename+move: %d %s", st, b)
	}
	_, l := alice.list(dir.ID)
	if len(l.Files) != 1 || l.Files[0].Name != "b.txt" {
		t.Fatalf("dir listing: %+v", l)
	}
	if st, b := alice.rawJSON("PATCH", "/files/"+f.ID, `{"parent_id": null}`); st != 200 {
		t.Fatalf("move to root: %d %s", st, b)
	}
	if st, b := alice.doJSON("PATCH", "/files/"+f.ID, map[string]any{}); st != 400 || errCode(b) != "empty_update" {
		t.Errorf("empty patch: %d %s", st, b)
	}
	if st, b := alice.rawJSON("PATCH", "/files/"+f.ID, `{"name":"x","owner_id":"evil"}`); st != 400 {
		t.Errorf("unknown field must be rejected: %d %s", st, b)
	}

	if _, body, _ := alice.download(f.ID); string(body) != "a" {
		t.Error("content changed")
	}
}

func TestCopyFile(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dir := alice.mustMkdir("", "backup")
	data := randBytes(2*mib + 7)
	orig := alice.mustUpload("", "data.bin", data)

	st, b := alice.doJSON("POST", "/files/"+orig.ID+"/copy", map[string]any{})
	var c1 struct{ File fileDTO }
	_ = jsonUnmarshal(b, &c1)
	if st != 201 || c1.File.Name != "data (1).bin" || c1.File.ID == orig.ID {
		t.Fatalf("same-folder copy: %d %s", st, b)
	}

	st, b = alice.doJSON("POST", "/files/"+orig.ID+"/copy", map[string]any{"parent_id": dir.ID})
	var c2 struct{ File fileDTO }
	_ = jsonUnmarshal(b, &c2)
	if st != 201 || c2.File.Name != "data.bin" || c2.File.FolderID == nil || *c2.File.FolderID != dir.ID {
		t.Fatalf("cross-folder copy: %d %s", st, b)
	}
	// Explicit conflict=reject.
	if st, b := alice.doJSON("POST", "/files/"+orig.ID+"/copy", map[string]any{"parent_id": dir.ID, "conflict": "reject"}); st != 409 {
		t.Errorf("reject conflict: %d %s", st, b)
	}

	if u := alice.usage(); u.Used != 3*int64(len(data)) || u.Files != 3 {
		t.Fatalf("usage after copies: %+v", u)
	}
	wantObjs := 3
	if env.dedups() {
		wantObjs = 1 // ...unless identical content is deduplicated; quota is still charged per copy (checked above)
	}
	if objs, _ := env.blobCount(); objs != wantObjs {
		t.Fatalf("objects on disk = %d, want %d", objs, wantObjs)
	}
	if st, b := alice.doJSON("DELETE", "/files/"+orig.ID, nil); st != 204 {
		t.Fatalf("delete original: %d %s", st, b)
	}
	for _, id := range []string{c1.File.ID, c2.File.ID} {
		if st, body, _ := alice.download(id); st != 200 || !bytes.Equal(body, data) {
			t.Fatalf("copy %s damaged after original deleted", id)
		}
	}
}

func TestDeleteFileAndFolderFreesDiskAndQuota(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	top := alice.mustMkdir("", "top")
	mid := alice.mustMkdir(top.ID, "mid")
	alice.mustUpload(top.ID, "1.bin", randBytes(100_000))
	alice.mustUpload(mid.ID, "2.bin", randBytes(200_000))
	keep := alice.mustUpload("", "keep.bin", randBytes(300_000))
	if u := alice.usage(); u.Used != 600_000 {
		t.Fatalf("setup usage: %+v", u)
	}

	if st, b := alice.doJSON("DELETE", "/folders/"+top.ID, nil); st != 204 {
		t.Fatalf("delete folder: %d %s", st, b)
	}
	if st, _ := alice.list(top.ID); st != 404 {
		t.Errorf("trashed folder still listable: %d", st)
	}

	u := alice.usage()
	if u.Used != 600_000 || u.Files != 1 || u.Folders != 0 {
		t.Fatalf("usage after trashing folder: %+v", u)
	}
	if objs, _ := env.blobCount(); objs != 3 {
		t.Fatalf("objects on disk = %d, want 3 (trash keeps content)", objs)
	}

	if st, b := alice.doJSON("DELETE", "/trash/folder/"+top.ID, nil); st != 204 {
		t.Fatalf("purge folder: %d %s", st, b)
	}
	u = alice.usage()
	if u.Used != 300_000 || u.Files != 1 || u.Folders != 0 {
		t.Fatalf("usage after purging folder: %+v", u)
	}
	if objs, _ := env.blobCount(); objs != 1 {
		t.Fatalf("objects on disk = %d, want 1", objs)
	}
	var pending int
	_ = env.pool.QueryRow(context.Background(), "SELECT count(*) FROM blob_deletions").Scan(&pending)
	if pending != 0 {
		t.Errorf("deletion outbox not drained: %d", pending)
	}

	if st, _ := alice.doJSON("DELETE", "/files/"+keep.ID, nil); st != 204 {
		t.Fatal("delete file failed")
	}
	if st, _ := alice.doJSON("DELETE", "/files/"+keep.ID, nil); st != 404 {
		t.Error("second delete must be 404")
	}
	if st, _ := alice.doJSON("DELETE", "/trash/file/"+keep.ID, nil); st != 204 {
		t.Fatal("purge file failed")
	}
	if u := alice.usage(); u.Used != 0 {
		t.Errorf("usage after deleting everything: %+v", u)
	}
	if objs, _ := env.blobCount(); objs != 0 {
		t.Errorf("objects left on disk: %d", objs)
	}
}

func TestInterruptedDeletionIsFinishedBySweeper(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "x.bin", randBytes(1000))

	// Simulate a crash between the database commit and the unlink: purge via the store only, which commits the row removal and queues the object.
	ctx := context.Background()
	if err := env.store.TrashFile(ctx, alice.ID, f.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.PurgeTrash(ctx, alice.ID, files.TrashFileKind, f.ID); err != nil {
		t.Fatal(err)
	}
	if objs, _ := env.blobCount(); objs != 1 {
		t.Fatalf("object should still be on disk, got %d", objs)
	}
	env.files.Maintain(ctx)
	if objs, _ := env.blobCount(); objs != 0 {
		t.Fatalf("sweeper left %d objects", objs)
	}
}

func TestUploadValidation(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	req, _ := http.NewRequest("POST", alice.url("/files"), strings.NewReader("raw"))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, _ := alice.hc.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 415 {
		t.Errorf("non-multipart upload: %d", resp.StatusCode)
	}
	// Field not called "file".
	var buf bytes.Buffer
	mw := newMultipart(&buf)
	w, _ := mw.CreateFormField("notfile")
	w.Write([]byte("x"))
	mw.Close()
	req, _ = http.NewRequest("POST", alice.url("/files"), &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, _ = alice.hc.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("wrong field: %d", resp.StatusCode)
	}

	buf.Reset()
	mw = newMultipart(&buf)
	for _, n := range []string{"one.txt", "two.txt"} {
		w, _ := mw.CreateFormFile("file", n)
		w.Write([]byte("data"))
	}
	mw.Close()
	req, _ = http.NewRequest("POST", alice.url("/files"), &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, _ = alice.hc.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("two files: %d", resp.StatusCode)
	}
	if u := alice.usage(); u.Files != 0 || u.Used != 0 {
		t.Errorf("rejected multi-file upload kept data: %+v", u)
	}
	if objs, tmp := env.blobCount(); objs != 0 || tmp != 0 {
		t.Errorf("leftovers: objects=%d tmp=%d", objs, tmp)
	}

	for _, name := range []string{"..", "tab\tname", strings.Repeat("n", 300), " lead", "trail."} {
		if st, _, b := alice.upload("", name, []byte("x")); st != 422 {
			t.Errorf("name %q: status %d %s", name, st, b)
		}
	}
	// A raw control byte is refused by Go's MIME parser before our own validation sees it; either layer's rejection is acceptable.
	if st, _, b := alice.upload("", "bad\x01name", []byte("x")); st != 400 && st != 422 {
		t.Errorf("control byte in name: status %d %s", st, b)
	}
	if u := alice.usage(); u.Files != 0 {
		t.Errorf("a rejected name stored a file: %+v", u)
	}

	if st, _, b := alice.uploadStream("00000000-0000-4000-8000-000000000000", "x", "", "", bytes.NewReader([]byte("x")), 1); st != 404 {
		t.Errorf("missing folder: %d %s", st, b)
	}
	if st, _, b := alice.uploadStream("not-a-uuid", "x", "", "", bytes.NewReader([]byte("x")), 1); st != 422 {
		t.Errorf("malformed folder id: %d %s", st, b)
	}
}

func TestUsageEndpointAndPerUserOverride(t *testing.T) {
	env := newEnv(t, 5*mib)
	alice := env.newClient("alice@example.com")
	if u := alice.usage(); u.Limit != 5*mib || u.Used != 0 {
		t.Fatalf("default: %+v", u)
	}

	if _, err := env.pool.Exec(context.Background(), `UPDATE storage_quotas SET limit_bytes = $2 WHERE user_id = $1::uuid`, alice.ID, 7*mib); err != nil {
		t.Fatal(err)
	}
	if u := alice.usage(); u.Limit != 7*mib {
		t.Fatalf("override: %+v", u)
	}
	if st, _, b := alice.upload("", "6mib.bin", randBytes(6*mib)); st != 201 {
		t.Fatalf("upload within override: %d %s", st, b)
	}
}

func TestStorageLayoutNeverUsesUserNames(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dir := alice.mustMkdir("", "secret-folder")
	alice.mustUpload(dir.ID, "passwords.txt", []byte("hunter2"))
	alice.mustUpload("", "日本語.txt", []byte("x"))

	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	n := 0
	_ = filepath.WalkDir(env.storage, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(env.storage, p)
		if strings.Contains(rel, "passwords") || strings.Contains(rel, "secret-folder") || strings.Contains(rel, "日本語") {
			t.Errorf("user-supplied name leaked into physical path: %s", rel)
		}
		if err == nil && !d.IsDir() && strings.HasPrefix(rel, "objects") {
			n++
			parts := strings.Split(rel, string(filepath.Separator))
			if len(parts) != 4 || !hex32.MatchString(parts[3]) || parts[3][:2] != parts[1] || parts[3][2:4] != parts[2] {
				t.Errorf("unexpected object path %q", rel)
			}
		}
		return nil
	})
	if n != 2 {
		t.Errorf("objects = %d, want 2", n)
	}
}
