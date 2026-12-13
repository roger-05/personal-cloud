package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/blobcrypt"
	"github.com/personal-cloud/personal-cloud/backend/internal/files"
	"github.com/personal-cloud/personal-cloud/backend/internal/objstore"
)

type upDTO struct {
	ID       string  `json:"id"`
	Status   string  `json:"status"`
	Size     int64   `json:"size"`
	Offset   int64   `json:"offset"`
	Error    string  `json:"error"`
	ResultID *string `json:"result_file_id"`
	MaxChunk int64   `json:"max_chunk_bytes"`
	FileID   *string `json:"file_id"`
	SHA256   string  `json:"sha256"`
}

type upEnv struct {
	Upload upDTO   `json:"upload"`
	File   fileDTO `json:"file"`
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func (c *client) patchChunk(id string, offset int64, data []byte, hdr map[string]string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest("PATCH", c.url(fmt.Sprintf("/uploads/%s?offset=%d", id, offset)), bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/octet-stream")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (c *client) createUpload(body map[string]any) (int, upEnv, []byte) {
	c.t.Helper()
	st, b := c.doJSON("POST", "/uploads", body)
	var e upEnv
	_ = jsonUnmarshal(b, &e)
	return st, e, b
}

func (c *client) mustCreateUpload(name string, size int, extra map[string]any) upDTO {
	c.t.Helper()
	body := map[string]any{"name": name, "size": size}
	for k, v := range extra {
		body[k] = v
	}
	st, e, b := c.createUpload(body)
	if st != 201 {
		c.t.Fatalf("create upload: %d %s", st, b)
	}
	return e.Upload
}

func (c *client) mustPatch(id string, offset int64, data []byte) upDTO {
	c.t.Helper()
	st, b := c.patchChunk(id, offset, data, nil)
	if st != 200 {
		c.t.Fatalf("patch at %d: %d %s", offset, st, b)
	}
	var e upEnv
	_ = jsonUnmarshal(b, &e)
	return e.Upload
}

func (c *client) complete(id string, body map[string]any) (int, upEnv, []byte) {
	c.t.Helper()
	st, b := c.doJSON("POST", "/uploads/"+id+"/complete", body)
	var e upEnv
	_ = jsonUnmarshal(b, &e)
	return st, e, b
}

func (c *client) upload2(id string) upDTO {
	c.t.Helper()
	st, b, _ := c.get("/uploads/" + id)
	if st != 200 {
		c.t.Fatalf("get upload: %d %s", st, b)
	}
	var e upEnv
	_ = jsonUnmarshal(b, &e)
	return e.Upload
}

func sendAll(t *testing.T, c *client, id string, data []byte, chunk int) {
	t.Helper()
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		c.mustPatch(id, int64(off), data[off:end])
	}
}

func (e *testEnv) sessionDir(id string) string { return filepath.Join(e.storage, "uploads", id) }

func TestResumableUploadHappyPath(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(700_000)
	u := alice.mustCreateUpload("big.bin", len(data), map[string]any{"sha256": sha(data)})
	if u.Offset != 0 || u.Status != "active" || u.MaxChunk != 1<<20 {
		t.Fatalf("new session: %+v", u)
	}
	sendAll(t, alice, u.ID, data, 300_000)
	if got := alice.upload2(u.ID); got.Offset != int64(len(data)) {
		t.Fatalf("offset after all chunks: %d", got.Offset)
	}
	st, e, b := alice.complete(u.ID, nil)
	if st != 201 || e.File.Name != "big.bin" || e.File.Size != int64(len(data)) || e.File.SHA256 != sha(data) {
		t.Fatalf("complete: %d %s", st, b)
	}
	if code, got, _ := alice.download(e.File.ID); code != 200 || !bytes.Equal(got, data) {
		t.Fatal("downloaded content differs from what was uploaded")
	}
	if us := alice.usage(); us.Used != int64(len(data)) || us.Files != 1 {
		t.Fatalf("usage: %+v", us)
	}
	if _, err := os.Stat(env.sessionDir(u.ID)); !os.IsNotExist(err) {
		t.Fatal("chunk directory not removed after completion")
	}

	st, e2, b := alice.complete(u.ID, nil)
	if st != 201 || e2.File.ID != e.File.ID {
		t.Fatalf("second complete: %d %s", st, b)
	}
	env.settle()
}

func TestUploadResumeAfterInterruption(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(500_000)
	u := alice.mustCreateUpload("resume.bin", len(data), nil)
	alice.mustPatch(u.ID, 0, data[:200_000])

	st, b := alice.patchChunk(u.ID, 0, data[:200_000], nil)
	if st != 409 || errCode(b) != "offset_mismatch" || !strings.Contains(string(b), `"offset":"200000"`) {
		t.Fatalf("stale offset: %d %s", st, b)
	}

	if st, b := alice.patchChunk(u.ID, 300_000, data[300_000:], nil); st != 409 {
		t.Fatalf("hole: %d %s", st, b)
	}

	cur := alice.upload2(u.ID)
	alice.mustPatch(u.ID, cur.Offset, data[cur.Offset:])
	st, e, b := alice.complete(u.ID, nil)
	if st != 201 {
		t.Fatalf("complete: %d %s", st, b)
	}
	if _, got, _ := alice.download(e.File.ID); !bytes.Equal(got, data) {
		t.Fatal("content differs after resume")
	}
	env.settle()
}

// A server restart is a new manager over the same database and disk.
func TestUploadSurvivesServerRestart(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(400_000)
	u := alice.mustCreateUpload("restart.bin", len(data), map[string]any{"sha256": sha(data)})
	alice.mustPatch(u.ID, 0, data[:150_000])

	var keys *blobcrypt.Keyring
	if os, ok := env.files.Blobs().(*objstore.Store); ok {
		keys = os.Keys()
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	fresh, err := files.NewUploads(env.files, env.pool, filepath.Join(env.storage, "uploads"), keys,
		files.UploadOptions{MaxChunk: 1 << 20, TTL: time.Hour, MaxPerUser: 5}, log)
	if err != nil {
		t.Fatal(err)
	}
	var uid string
	if err := env.pool.QueryRow(context.Background(), `SELECT id::text FROM users WHERE email = 'alice@example.com'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	actor := files.Actor{ID: uid}
	s, err := fresh.Get(context.Background(), actor, u.ID)
	if err != nil || s.Offset != 150_000 {
		t.Fatalf("session after restart: %+v %v", s, err)
	}
	if _, err := fresh.Append(context.Background(), actor, u.ID, 150_000, bytes.NewReader(data[150_000:]), ""); err != nil {
		t.Fatal(err)
	}
	res, err := fresh.Complete(context.Background(), actor, u.ID, "", "")
	if err != nil || res.File == nil || res.File.SHA256 != sha(data) {
		t.Fatalf("complete after restart: %+v %v", res, err)
	}
	env.settle()
}

func TestUploadChecksumVerification(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(100_000)
	wrong := sha([]byte("something else"))

	u := alice.mustCreateUpload("bad.bin", len(data), map[string]any{"sha256": wrong})
	alice.mustPatch(u.ID, 0, data)
	st, _, b := alice.complete(u.ID, nil)
	if st != 400 || errCode(b) != "checksum_mismatch" {
		t.Fatalf("wrong checksum accepted: %d %s", st, b)
	}
	if got := alice.upload2(u.ID); got.Status != "failed" {
		t.Fatalf("session after bad checksum: %+v", got)
	}
	if us := alice.usage(); us.Used != 0 || us.Files != 0 {
		t.Fatalf("a rejected upload must cost nothing: %+v", us)
	}
	if objs, tmp := env.blobCount(); objs != 0 || tmp != 0 {
		t.Fatalf("bytes of a rejected upload were stored: objects=%d tmp=%d", objs, tmp)
	}
	if _, err := os.Stat(env.sessionDir(u.ID)); !os.IsNotExist(err) {
		t.Fatal("chunks of a failed upload not removed")
	}
	// Supplying the checksum only at completion works too, and a mismatch there is caught.
	u2 := alice.mustCreateUpload("ok.bin", len(data), nil)
	alice.mustPatch(u2.ID, 0, data)
	if st, _, b := alice.complete(u2.ID, map[string]any{"sha256": wrong}); st != 400 || errCode(b) != "checksum_mismatch" {
		t.Fatalf("completion checksum: %d %s", st, b)
	}
	u3 := alice.mustCreateUpload("ok2.bin", len(data), nil)
	alice.mustPatch(u3.ID, 0, data)
	if st, _, b := alice.complete(u3.ID, map[string]any{"sha256": strings.ToUpper(sha(data))}); st != 201 {
		t.Fatalf("correct checksum rejected: %d %s", st, b)
	}
	env.settle()
}

func TestUploadChunkValidation(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(2000)
	u := alice.mustCreateUpload("v.bin", len(data), nil)

	if st, b := alice.patchChunk(u.ID, 0, data, map[string]string{"X-Chunk-SHA256": sha([]byte("nope"))}); st != 400 || errCode(b) != "chunk_checksum_mismatch" {
		t.Fatalf("bad chunk checksum: %d %s", st, b)
	}
	if got := alice.upload2(u.ID); got.Offset != 0 {
		t.Fatal("a rejected chunk advanced the offset")
	}
	if st, b := alice.patchChunk(u.ID, 0, data, map[string]string{"X-Chunk-SHA256": sha(data)}); st != 200 {
		t.Fatalf("good chunk checksum: %d %s", st, b)
	}
	if st, b := alice.patchChunk(u.ID, 2000, []byte("x"), nil); st != 413 || errCode(b) != "exceeds_declared_size" {
		t.Fatalf("past declared size: %d %s", st, b)
	}
	if st, b := alice.patchChunk(u.ID, 2000, nil, nil); st != 400 || errCode(b) != "empty_chunk" {
		t.Fatalf("empty chunk: %d %s", st, b)
	}
	big := alice.mustCreateUpload("huge.bin", 5<<20, nil)
	if st, b := alice.patchChunk(big.ID, 0, randBytes(1<<20+1), nil); st != 413 || errCode(b) != "chunk_too_large" {
		t.Fatalf("oversized chunk: %d %s", st, b)
	}
	if st, _, b := alice.complete(big.ID, nil); st != 409 || errCode(b) != "upload_incomplete" {
		t.Fatalf("incomplete: %d %s", st, b)
	}
	req, _ := http.NewRequest("PATCH", alice.url("/uploads/"+big.ID+"?offset=0"), strings.NewReader("x"))
	req.Header.Set("Content-Type", "text/plain")
	resp, _ := alice.hc.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 415 {
		t.Fatalf("wrong content type: %d", resp.StatusCode)
	}
	if st, b := alice.doJSON("PATCH", "/uploads/"+big.ID, nil); st != 400 && st != 415 && st != 422 {
		t.Fatalf("missing offset: %d %s", st, b)
	}
	// Path components are stripped exactly as in a normal upload: never a traversal.
	if st, e, b := alice.createUpload(map[string]any{"name": "../../etc/passwd", "size": 1}); st != 201 {
		t.Fatalf("sanitised name: %d %s", st, b)
	} else if st2, _, _ := alice.complete(e.Upload.ID, nil); st2 != 409 {
		t.Fatalf("incomplete upload completed: %d", st2)
	} else if got := alice.upload2(e.Upload.ID); got.ID == "" {
		t.Fatal("session lost")
	}

	for name, body := range map[string]map[string]any{
		"negative size": {"name": "a", "size": -1},
		"no size":       {"name": "a"},
		"bad sha":       {"name": "a", "size": 1, "sha256": "xyz"},
		"dot-dot name":  {"name": "..", "size": 1},
		"nul in name":   {"name": "a\x00b", "size": 1},
		"empty name":    {"name": "", "size": 1},
	} {
		if st, _, b := alice.createUpload(body); st != 400 && st != 422 {
			t.Errorf("%s accepted: %d %s", name, st, b)
		}
	}
}

func TestUploadSessionsArePrivateAndAuthenticated(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	anon := env.anonymous()
	u := alice.mustCreateUpload("mine.bin", 10, nil)

	for _, tc := range []struct{ m, p string }{
		{"GET", "/uploads/" + u.ID}, {"PATCH", "/uploads/" + u.ID + "?offset=0"},
		{"POST", "/uploads/" + u.ID + "/complete"}, {"DELETE", "/uploads/" + u.ID}, {"GET", "/uploads"}, {"POST", "/uploads"},
	} {
		if st, _ := anon.doJSON(tc.m, tc.p, nil); st != 401 {
			t.Errorf("anonymous %s %s: %d", tc.m, tc.p, st)
		}
	}
	for _, tc := range []struct{ m, p string }{
		{"GET", "/uploads/" + u.ID}, {"POST", "/uploads/" + u.ID + "/complete"}, {"DELETE", "/uploads/" + u.ID},
	} {
		if st, b := bob.doJSON(tc.m, tc.p, nil); st != 404 {
			t.Errorf("bob %s %s: %d %s (another user's session must look nonexistent)", tc.m, tc.p, st, b)
		}
	}
	if st, _ := bob.patchChunk(u.ID, 0, []byte("0123456789"), nil); st != 404 {
		t.Errorf("bob appended to alice's upload: %d", st)
	}
	if st, b, _ := bob.get("/uploads"); st != 200 || strings.Contains(string(b), u.ID) {
		t.Error("bob's upload list leaks alice's session")
	}

	for _, id := range []string{"..", "..%2F..%2Fetc", "not-a-uuid", "00000000-0000-0000-0000-000000000000"} {
		if st, _, _ := alice.get("/uploads/" + id); st != 404 {
			t.Errorf("id %q: %d", id, st)
		}
	}

	folder := alice.mustMkdir("", "alice-only")
	plainSt, _, _ := bob.upload(folder.ID, "x.bin", []byte("x"))
	upSt, _, _ := bob.createUpload(map[string]any{"name": "x.bin", "size": 1, "parent_id": folder.ID})
	if plainSt == 201 || upSt != plainSt {
		t.Fatalf("permission parity broken: normal upload %d vs resumable %d", plainSt, upSt)
	}
	// Nor can anyone create a version of a file they may not write.
	f := alice.mustUpload("", "owned.bin", []byte("data"))
	plain, _ := bob.doJSON("POST", "/files/"+f.ID+"/versions", nil)
	st, _, _ := bob.createUpload(map[string]any{"file_id": f.ID, "size": 4})
	if st == 201 && plain != 201 {
		t.Fatalf("bob can start a version upload for alice's file (plain version endpoint said %d)", plain)
	}
}

func TestUploadNameConflictAndRename(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	alice.mustUpload("", "taken.txt", []byte("existing"))
	data := []byte("new content")
	u := alice.mustCreateUpload("taken.txt", len(data), nil)
	alice.mustPatch(u.ID, 0, data)
	st, _, b := alice.complete(u.ID, nil)
	if st != 409 {
		t.Fatalf("conflict: %d %s", st, b)
	}
	if got := alice.upload2(u.ID); got.Status != "active" || got.Error == "" {
		t.Fatalf("a name conflict must leave the session retryable with the reason: %+v", got)
	}
	st, e, b := alice.complete(u.ID, map[string]any{"conflict": "rename"})
	if st != 201 || e.File.Name != "taken (1).txt" {
		t.Fatalf("rename on complete: %d %s", st, b)
	}
	env.settle()
}

func TestUploadQuota(t *testing.T) {
	env := newEnv(t, 10_000)
	alice := env.newClient("alice@example.com")
	if st, _, b := alice.createUpload(map[string]any{"name": "toobig.bin", "size": 10_001}); st != 413 {
		t.Fatalf("declared size above quota: %d %s", st, b)
	}

	data := randBytes(6000)
	u := alice.mustCreateUpload("a.bin", 6000, nil)
	alice.mustPatch(u.ID, 0, data)
	alice.mustUpload("", "filler.bin", randBytes(6000))
	st, _, b := alice.complete(u.ID, nil)
	if st != 413 {
		t.Fatalf("quota at commit: %d %s", st, b)
	}
	if us := alice.usage(); us.Used != 6000 {
		t.Fatalf("usage after refused commit: %+v", us)
	}
	env.settle()
}

func TestUploadAbortAndLimits(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	u := alice.mustCreateUpload("gone.bin", 100, nil)
	alice.mustPatch(u.ID, 0, randBytes(50))
	if st, b := alice.doJSON("DELETE", "/uploads/"+u.ID, nil); st != 204 {
		t.Fatalf("abort: %d %s", st, b)
	}
	if _, err := os.Stat(env.sessionDir(u.ID)); !os.IsNotExist(err) {
		t.Fatal("aborted upload data remains")
	}
	if st, _ := alice.patchChunk(u.ID, 50, randBytes(50), nil); st != 409 {
		t.Fatalf("append after abort: %d", st)
	}

	var last int
	for i := 0; i < 6; i++ {
		last, _, _ = alice.createUpload(map[string]any{"name": fmt.Sprintf("f%d.bin", i), "size": 1})
	}
	if last != 429 {
		t.Fatalf("sixth open session: %d, want 429", last)
	}
}

func TestUploadNewVersion(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "doc.bin", randBytes(1000))
	v2 := randBytes(300_000)
	u := alice.mustCreateUpload("", len(v2), map[string]any{"file_id": f.ID})
	sendAll(t, alice, u.ID, v2, 128_000)
	st, e, b := alice.complete(u.ID, nil)
	if st != 201 || e.File.ID != f.ID {
		t.Fatalf("version complete: %d %s", st, b)
	}
	if _, vs := alice.versions(f.ID); len(vs) != 2 {
		t.Fatalf("versions: %d", len(vs))
	}
	if _, got, _ := alice.download(f.ID); !bytes.Equal(got, v2) {
		t.Fatal("current content is not the new version")
	}
	env.settle()
}

func TestUploadHousekeeping(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	ctx := context.Background()

	expired := alice.mustCreateUpload("old.bin", 100, nil)
	alice.mustPatch(expired.ID, 0, randBytes(10))
	env.exec(`UPDATE upload_sessions SET expires_at = now() - interval '1 minute' WHERE id = $1`, expired.ID)
	if st, b := alice.patchChunk(expired.ID, 10, randBytes(10), nil); st != 410 {
		t.Fatalf("append to expired: %d %s", st, b)
	}
	orphan := filepath.Join(env.storage, "uploads", "11111111-2222-3333-4444-555555555555")
	os.MkdirAll(orphan, 0o700)
	os.WriteFile(filepath.Join(orphan, "00000000000000000000.chunk"), []byte("x"), 0o600)
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(orphan, old, old)
	fresh := filepath.Join(env.storage, "uploads", "99999999-2222-3333-4444-555555555555")
	os.MkdirAll(fresh, 0o700)

	env.uploads.Maintain(ctx)
	if _, err := os.Stat(env.sessionDir(expired.ID)); !os.IsNotExist(err) {
		t.Fatal("expired session data not removed")
	}
	if n := countRows(t, env, `SELECT count(*) FROM upload_sessions`); n != 0 {
		t.Fatalf("expired session row remains: %d", n)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("old orphan upload directory not removed")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a brand-new directory (maybe a session being created) must not be removed")
	}
}

func countRows(t *testing.T, e *testEnv, q string) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The server died while finalising, after the file had been created but before the session was marked complete.
func TestInterruptedCompletionIsRecognisedOnRetry(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(50_000)
	u := alice.mustCreateUpload("crash.bin", len(data), nil)
	alice.mustPatch(u.ID, 0, data)
	created := alice.mustUpload("", "crash.bin", data)

	env.exec(`UPDATE upload_sessions SET status = 'completing', updated_at = now() - interval '10 minutes' WHERE id = $1`, u.ID)
	env.uploads.Maintain(context.Background())
	if got := alice.upload2(u.ID); got.Status != "active" || got.Error != "interrupted" {
		t.Fatalf("stuck completion not revived: %+v", got)
	}
	st, e, b := alice.complete(u.ID, nil)
	if st != 201 || e.File.ID != created.ID {
		t.Fatalf("retry: %d %s (want the already-created file %s)", st, b, created.ID)
	}
	if us := alice.usage(); us.Files != 1 || us.Used != int64(len(data)) {
		t.Fatalf("duplicate created: %+v", us)
	}
	env.settle()
}

func TestInterruptedCompletionWithDifferentContentIsNotConfused(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(5000)
	u := alice.mustCreateUpload("same-name.bin", len(data), nil)
	alice.mustPatch(u.ID, 0, data)
	alice.mustUpload("", "same-name.bin", randBytes(5000))
	env.exec(`UPDATE upload_sessions SET status = 'completing', updated_at = now() - interval '10 minutes' WHERE id = $1`, u.ID)
	env.uploads.Maintain(context.Background())
	if st, _, b := alice.complete(u.ID, nil); st != 409 {
		t.Fatalf("a different file with the same name must still be a conflict: %d %s", st, b)
	}
}

func TestChunksAreEncryptedOnDiskWhenEncryptionIsOn(t *testing.T) {
	env := newEnv(t, 1<<30)
	if env.mode != "enc" && env.mode != "encdedup" {
		t.Skip("only meaningful with PC_TEST_BLOBS=enc|encdedup")
	}
	alice := env.newClient("alice@example.com")
	data := bytes.Repeat([]byte("PARTIAL-UPLOAD-SECRET-"), 5000)
	u := alice.mustCreateUpload("s.bin", len(data)*2, nil)
	alice.mustPatch(u.ID, 0, data)
	entries, _ := os.ReadDir(env.sessionDir(u.ID))
	found := false
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(env.sessionDir(u.ID), e.Name()))
		if bytes.Contains(raw, []byte("PARTIAL-UPLOAD-SECRET")) {
			t.Fatalf("plaintext in partial upload %s", e.Name())
		}
		found = found || strings.HasSuffix(e.Name(), ".echunk")
	}
	if !found {
		t.Fatal("no encrypted chunk file found")
	}
}
