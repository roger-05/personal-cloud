package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/personal-cloud/personal-cloud/backend/internal/files"
	"github.com/personal-cloud/personal-cloud/backend/internal/syncapi"
)

type syncDev struct {
	t     *testing.T
	env   *testEnv
	hc    *http.Client
	token string
	id    string
}

type entryDTO struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	ParentID *string `json:"parent_id"`
	Name     string  `json:"name"`
	Revision int64   `json:"revision"`
	Version  int     `json:"version"`
	Size     int64   `json:"size_bytes"`
	SHA256   string  `json:"sha256"`
	Deleted  bool    `json:"deleted"`
}

type changePage struct {
	Entries []entryDTO `json:"entries"`
	Cursor  int64      `json:"cursor"`
	HasMore bool       `json:"has_more"`
}

func hexSum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (c *client) registerDevice(name string) *syncDev {
	c.t.Helper()
	var out struct {
		Device struct {
			ID string `json:"id"`
		} `json:"device"`
		Token string `json:"token"`
	}
	if st := c.call("POST", "/sync/devices", map[string]string{"name": name, "platform": "linux"}, &out); st != http.StatusCreated {
		c.t.Fatalf("register device: %d", st)
	}
	return &syncDev{t: c.t, env: c.env, hc: &http.Client{Timeout: time.Minute}, token: out.Token, id: out.Device.ID}
}

func (d *syncDev) req(method, path string, hdr map[string]string, body []byte) (int, []byte, http.Header) {
	d.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	r, _ := http.NewRequest(method, d.env.srv.URL+"/api/v1/sync"+path, rd)
	r.Header.Set("Authorization", "Bearer "+d.token)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	resp, err := d.hc.Do(r)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

func (d *syncDev) jsonCall(method, path string, body any, out any) (int, []byte) {
	d.t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	st, b, _ := d.req(method, path, map[string]string{"Content-Type": "application/json"}, raw)
	if out != nil && len(b) > 0 {
		_ = json.Unmarshal(b, out)
	}
	return st, b
}

func (d *syncDev) changes(cursor int64) changePage {
	d.t.Helper()
	var p changePage
	if st, b := d.jsonCall("GET", fmt.Sprintf("/changes?cursor=%d", cursor), nil, &p); st != 200 {
		d.t.Fatalf("changes: %d %s", st, b)
	}
	return p
}

type entryEnv struct {
	Entry     entryDTO `json:"entry"`
	Unchanged bool     `json:"unchanged"`
}

func (d *syncDev) mkdir(parent *string, name string) entryDTO {
	d.t.Helper()
	var e entryEnv
	if st, b := d.jsonCall("POST", "/folders", map[string]any{"name": name, "parent_id": parent}, &e); st != 201 {
		d.t.Fatalf("mkdir %s: %d %s", name, st, b)
	}
	return e.Entry
}

func (d *syncDev) create(parent *string, name string, data []byte) (int, entryEnv, []byte) {
	d.t.Helper()
	q := "?name=" + strings.ReplaceAll(name, " ", "%20")
	if parent != nil {
		q += "&parent_id=" + *parent
	}
	st, b, _ := d.req("POST", "/files"+q, map[string]string{"X-Content-SHA256": hexSum(data)}, data)
	var e entryEnv
	_ = json.Unmarshal(b, &e)
	return st, e, b
}

func (d *syncDev) mustCreate(parent *string, name string, data []byte) entryDTO {
	d.t.Helper()
	st, e, b := d.create(parent, name, data)
	if st != 201 {
		d.t.Fatalf("create %s: %d %s", name, st, b)
	}
	return e.Entry
}

func (d *syncDev) put(id string, base int, data []byte) (int, entryEnv, []byte) {
	d.t.Helper()
	st, b, _ := d.req("PUT", fmt.Sprintf("/files/%s/content?base_version=%d", id, base),
		map[string]string{"X-Content-SHA256": hexSum(data)}, data)
	var e entryEnv
	_ = json.Unmarshal(b, &e)
	return st, e, b
}

func (d *syncDev) read(id string) (int, []byte, http.Header) {
	return d.req("GET", "/files/"+id+"/content", nil, nil)
}

func ptr(s string) *string { return &s }

func TestDeviceTokensAuthenticateAndCanBeRevoked(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("alice laptop")

	if st, _, _ := dev.req("GET", "/info", nil, nil); st != 200 {
		t.Fatalf("valid token: %d", st)
	}

	// Anything that is not a device token is refused on the sync API.
	bad := &syncDev{t: t, env: env, hc: dev.hc, token: "pcd_" + strings.Repeat("A", 43)}
	if st, _, _ := bad.req("GET", "/info", nil, nil); st != 401 {
		t.Errorf("unknown token: %d, want 401", st)
	}
	if st, _, _ := (&syncDev{t: t, env: env, hc: dev.hc, token: "not-a-device-token"}).req("GET", "/info", nil, nil); st != 401 {
		t.Errorf("wrong token shape: %d, want 401", st)
	}
	// A browser session is not a device credential.
	if st, _ := alice.doJSON("GET", "/sync/changes?cursor=0", nil); st != 401 {
		t.Errorf("session cookie on a device route: %d, want 401", st)
	}
	// And a device token is not a session.
	r, _ := http.NewRequest("GET", env.srv.URL+"/api/v1/auth/me", nil)
	r.Header.Set("Authorization", "Bearer "+dev.token)
	if resp, err := http.DefaultClient.Do(r); err != nil || resp.StatusCode != 401 {
		t.Errorf("device token as session: %v %v, want 401", resp.StatusCode, err)
	}

	if st, _ := env.anonymous().doJSON("POST", "/sync/devices", map[string]string{"name": "x"}); st != 401 {
		t.Errorf("anonymous register: %d, want 401", st)
	}

	// Only a hash is stored.
	var stored int
	_ = env.pool.QueryRow(context.Background(), `SELECT count(*) FROM sync_devices WHERE token_hash = convert_to($1, 'UTF8')`, dev.token).Scan(&stored)
	if stored != 0 {
		t.Error("raw token must not be stored")
	}

	// Another user cannot revoke it; the owner can.
	bob := env.newClient("bob@example.com")
	if st, _ := bob.doJSON("DELETE", "/sync/devices/"+dev.id, nil); st != 404 {
		t.Errorf("revoke someone else's device: %d, want 404", st)
	}
	if st, _, _ := dev.req("GET", "/info", nil, nil); st != 200 {
		t.Fatal("token must survive a foreign revoke attempt")
	}
	if st, _ := alice.doJSON("DELETE", "/sync/devices/"+dev.id, nil); st != 204 {
		t.Fatalf("revoke: %d", st)
	}
	if st, _, _ := dev.req("GET", "/info", nil, nil); st != 401 {
		t.Errorf("revoked token: %d, want 401", st)
	}

	dev2 := alice.registerDevice("second")
	if st, _, _ := dev2.req("DELETE", "/device", nil, nil); st != 204 {
		t.Fatalf("self revoke: %d", st)
	}
	if st, _, _ := dev2.req("GET", "/info", nil, nil); st != 401 {
		t.Errorf("self-revoked token: %d, want 401", st)
	}
}

func TestFeedReportsEveryKindOfChangeIncludingWebUIEdits(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")

	folder := alice.mustMkdir("", "Docs")
	file := alice.mustUpload(folder.ID, "a.txt", []byte("hello"))
	p := dev.changes(0)
	if len(p.Entries) != 2 || p.HasMore {
		t.Fatalf("initial feed: %+v", p)
	}
	got := map[string]entryDTO{}
	for _, e := range p.Entries {
		got[e.ID] = e
	}
	if e := got[file.ID]; e.Kind != "file" || e.Name != "a.txt" || e.SHA256 != sum([]byte("hello")) || e.Version != 1 || *e.ParentID != folder.ID {
		t.Errorf("file entry: %+v", e)
	}
	if e := got[folder.ID]; e.Kind != "folder" || e.Name != "Docs" || e.ParentID != nil {
		t.Errorf("folder entry: %+v", e)
	}
	cur := p.Cursor
	if again := dev.changes(cur); len(again.Entries) != 0 || again.Cursor != cur {
		t.Errorf("nothing new, got %+v", again)
	}

	// Rename through the WEB API (not the sync API) must reach the feed.
	if st := alice.call("PATCH", "/files/"+file.ID, map[string]any{"name": "b.txt"}, nil); st != 200 {
		t.Fatalf("rename: %d", st)
	}
	p = dev.changes(cur)
	if len(p.Entries) != 1 || p.Entries[0].Name != "b.txt" || p.Entries[0].Revision <= got[file.ID].Revision {
		t.Fatalf("rename not reported / revision not bumped: %+v", p)
	}
	cur = p.Cursor

	alice.call("DELETE", "/files/"+file.ID, nil, nil)
	p = dev.changes(cur)
	if len(p.Entries) != 1 || !p.Entries[0].Deleted || p.Entries[0].ID != file.ID {
		t.Fatalf("trash must be a tombstone: %+v", p)
	}
	cur = p.Cursor
	if st := alice.call("POST", "/trash/file/"+file.ID+"/restore", nil, nil); st != 200 {
		t.Fatalf("restore: %d", st)
	}
	p = dev.changes(cur)
	if len(p.Entries) != 1 || p.Entries[0].Deleted || p.Entries[0].Name != "b.txt" {
		t.Fatalf("restore must make it live again: %+v", p)
	}
	cur = p.Cursor
	alice.call("DELETE", "/files/"+file.ID, nil, nil)
	alice.call("DELETE", "/trash/file/"+file.ID, nil, nil)
	p = dev.changes(cur)
	if len(p.Entries) != 1 || !p.Entries[0].Deleted {
		t.Fatalf("purge must be a tombstone: %+v", p)
	}
	if st, b, _ := dev.read(file.ID); st != 404 {
		t.Errorf("purged content must be gone: %d %s", st, b)
	}

	cur = p.Cursor
	inner := alice.mustMkdir(folder.ID, "inner")
	f2 := alice.mustUpload(inner.ID, "deep.txt", []byte("x"))
	cur = dev.changes(cur).Cursor
	alice.call("DELETE", "/folders/"+folder.ID, nil, nil)
	dead := map[string]bool{}
	for _, e := range dev.changes(cur).Entries {
		if e.Deleted {
			dead[e.ID] = true
		}
	}
	for _, id := range []string{folder.ID, inner.ID, f2.ID} {
		if !dead[id] {
			t.Errorf("%s missing from tombstones after folder trash: %v", id, dead)
		}
	}
}

func TestFeedPagesAreOrderedAndLossless(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	want := map[string]bool{}
	for i := 0; i < 25; i++ {
		want[alice.mustUpload("", fmt.Sprintf("f%02d.txt", i), []byte{byte(i)}).ID] = true
	}
	seen := map[string]bool{}
	var cursor int64
	for pages := 0; ; pages++ {
		var p changePage
		if st, b := dev.jsonCall("GET", fmt.Sprintf("/changes?cursor=%d&limit=10", cursor), nil, &p); st != 200 {
			t.Fatalf("page: %d %s", st, b)
		}
		for _, e := range p.Entries {
			seen[e.ID] = true
		}
		if p.Cursor < cursor {
			t.Fatalf("cursor went backwards: %d -> %d", cursor, p.Cursor)
		}
		cursor = p.Cursor
		if !p.HasMore {
			if pages != 2 {
				t.Errorf("25 items at 10/page should take 3 pages, took %d", pages+1)
			}
			break
		}
		if pages > 5 {
			t.Fatal("paging did not terminate")
		}
	}
	if len(seen) != 25 {
		t.Errorf("saw %d of 25 items", len(seen))
	}

	treeSeen := map[string]bool{}
	var after string
	var firstCursor int64 = -1
	for i := 0; i < 10; i++ {
		var tp struct {
			Entries   []entryDTO `json:"entries"`
			NextAfter string     `json:"next_after"`
			Cursor    int64      `json:"cursor"`
		}
		if st, b := dev.jsonCall("GET", "/tree?limit=10&after="+after, nil, &tp); st != 200 {
			t.Fatalf("tree: %d %s", st, b)
		}
		if firstCursor < 0 {
			firstCursor = tp.Cursor
		}
		for _, e := range tp.Entries {
			treeSeen[e.ID] = true
		}
		if tp.NextAfter == "" {
			break
		}
		after = tp.NextAfter
	}
	if len(treeSeen) != 25 || firstCursor != cursor {
		t.Errorf("tree saw %d items, cursor %d (feed head %d)", len(treeSeen), firstCursor, cursor)
	}
}

func TestFeedIsolatesUsers(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	secret := alice.mustUpload("", "secret.txt", []byte("alice only"))
	bd := bob.registerDevice("bob laptop")
	bob.mustUpload("", "mine.txt", []byte("bob"))

	for _, e := range bd.changes(0).Entries {
		if e.ID == secret.ID || e.Name == "secret.txt" {
			t.Fatalf("bob's feed leaked alice's item: %+v", e)
		}
	}
	if st, _, _ := bd.read(secret.ID); st != 404 {
		t.Errorf("bob read alice's content: %d", st)
	}
	var e entryEnv
	bd.jsonCall("GET", "/entries/"+secret.ID, nil, &e)
	if !e.Entry.Deleted || e.Entry.Name != "" {
		t.Errorf("another user's item must look like 'not there': %+v", e.Entry)
	}

	if st, _ := bd.jsonCall("PATCH", "/items/"+secret.ID, map[string]any{"name": "pwn", "base_revision": 1}, nil); st != 404 {
		t.Errorf("bob moved alice's file: %d", st)
	}
	if st, _, _ := bd.req("DELETE", "/files/"+secret.ID+"?base_version=1", nil, nil); st != 404 {
		t.Errorf("bob deleted alice's file: %d", st)
	}
	if st, _, _ := bd.put(secret.ID, 1, []byte("overwritten")); st != 404 {
		t.Errorf("bob overwrote alice's file: %d", st)
	}
	if st, b, _ := alice.download(secret.ID); st != 200 || string(b) != "alice only" {
		t.Errorf("alice's file was damaged: %d %q", st, b)
	}
}

func TestExpiredCursorsAreRefusedAndPruningKeepsLiveItems(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	keep := alice.mustUpload("", "keep.txt", []byte("keep"))
	gone := alice.mustUpload("", "gone.txt", []byte("gone"))
	alice.call("DELETE", "/files/"+gone.ID, nil, nil)
	alice.call("DELETE", "/trash/file/"+gone.ID, nil, nil)
	head := dev.changes(0).Cursor

	if st, b := dev.jsonCall("GET", fmt.Sprintf("/changes?cursor=%d", head+100), nil, nil); st != 410 || errCode(b) != "cursor_expired" {
		t.Errorf("cursor from the future: %d %s", st, b)
	}

	ctx := context.Background()
	if _, err := env.pool.Exec(ctx, `UPDATE sync_changes SET created_at = now() - interval '200 days'`); err != nil {
		t.Fatal(err)
	}
	n, err := syncapi.NewStore(env.pool).PruneTombstones(ctx, time.Now().Add(-syncapi.TombstoneRetention))
	if err != nil || n != 1 {
		t.Fatalf("prune: %d %v (only the tombstone should go)", n, err)
	}
	if st, b := dev.jsonCall("GET", "/changes?cursor=0", nil, nil); st != 410 || errCode(b) != "cursor_expired" {
		t.Errorf("a cursor older than the pruned history must be refused: %d %s", st, b)
	}

	if p := dev.changes(head); len(p.Entries) != 0 {
		t.Errorf("up-to-date cursor: %+v", p)
	}
	found := false
	var tp struct {
		Entries []entryDTO `json:"entries"`
	}
	dev.jsonCall("GET", "/tree", nil, &tp)
	for _, e := range tp.Entries {
		found = found || e.ID == keep.ID
	}
	if !found {
		t.Error("live item missing from tree after pruning")
	}
}

func TestContentWritesAreConditionalOnTheBaseVersion(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	f := dev.mustCreate(nil, "doc.txt", []byte("v1"))
	if f.Version != 1 {
		t.Fatalf("new file version = %d", f.Version)
	}

	st, e, b := dev.put(f.ID, 1, []byte("v2"))
	if st != 200 || e.Entry.Version != 2 || e.Entry.SHA256 != hexSum([]byte("v2")) {
		t.Fatalf("update at the right base: %d %s", st, b)
	}

	// Someone who still believes the file is at version 1 must be refused...
	st, _, b = dev.put(f.ID, 1, []byte("stale write"))
	if st != 409 || errCode(b) != "version_conflict" {
		t.Fatalf("stale base: %d %s", st, b)
	}

	if _, got, _ := dev.read(f.ID); string(got) != "v2" {
		t.Errorf("content after refused write: %q", got)
	}
	_, vs := alice.versions(f.ID)
	if len(vs) != 2 {
		t.Errorf("a refused write must not leave a version behind: %d versions", len(vs))
	}

	// Retrying a write whose response was lost is not a conflict.
	st, e, b = dev.put(f.ID, 1, []byte("v2"))
	if st != 200 || !e.Unchanged || e.Entry.Version != 2 {
		t.Errorf("idempotent retry: %d %s", st, b)
	}
	if _, vs := alice.versions(f.ID); len(vs) != 2 {
		t.Errorf("idempotent retry created a version: %d", len(vs))
	}
	// Content that is not the same but arrives at a stale base is still refused, and a missing base is a client error.
	if st, _, _ := dev.req("PUT", "/files/"+f.ID+"/content", map[string]string{"X-Content-SHA256": hexSum([]byte("z"))}, []byte("z")); st != 400 {
		t.Errorf("missing base_version: %d", st)
	}

	alice.call("DELETE", "/files/"+f.ID, nil, nil)
	if st, _, _ := dev.put(f.ID, 2, []byte("late")); st != 404 {
		t.Errorf("write to trashed file: %d, want 404", st)
	}
}

func TestSimultaneousWritersExactlyOneWins(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	f := dev.mustCreate(nil, "race.txt", []byte("base"))

	const writers = 12
	var wins, conflicts, other atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch st, _, _ := dev.put(f.ID, 1, []byte(fmt.Sprintf("writer %d", i))); st {
			case 200:
				wins.Add(1)
			case 409:
				conflicts.Add(1)
			default:
				other.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != writers-1 || other.Load() != 0 {
		t.Fatalf("wins=%d conflicts=%d other=%d, want exactly one winner", wins.Load(), conflicts.Load(), other.Load())
	}
	if _, vs := alice.versions(f.ID); len(vs) != 2 {
		t.Errorf("versions = %d, want 2", len(vs))
	}
}

// The handler pre-checks the version to save bandwidth, but correctness must not depend on it: the guard inside the storage transaction is...
func TestGuardIsAtomicInsideTheStorageTransaction(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "guarded.txt", []byte("base"))

	const writers = 16
	var wins, conflicts atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data := []byte(fmt.Sprintf("writer %d", i))
			ctx := files.WithGuard(context.Background(), files.RequireFileVersion(f.ID, 1))
			_, _, err := env.files.UploadVersion(ctx, alice.ID, f.ID, bytes.NewReader(data), int64(len(data)))
			switch {
			case err == nil:
				wins.Add(1)
			case strings.Contains(err.Error(), "version_conflict") || strings.Contains(err.Error(), "changed by someone else"):
				conflicts.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != writers-1 {
		t.Fatalf("wins=%d conflicts=%d, want 1/%d", wins.Load(), conflicts.Load(), writers-1)
	}
	if objects, tmp := env.blobCount(); objects != 2 || tmp != 0 {
		t.Errorf("losing writers must not leave objects behind: objects=%d tmp=%d (want 2/0)", objects, tmp)
	}
}

func TestUploadsAreVerifiedAgainstTheDeclaredChecksum(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")

	st, b, _ := dev.req("POST", "/files?name=x.txt", map[string]string{"X-Content-SHA256": hexSum([]byte("old"))}, []byte("new"))
	if st != 422 || errCode(b) != "checksum_mismatch" {
		t.Fatalf("mismatching create: %d %s", st, b)
	}
	_, l := alice.list("")
	if len(l.Files) != 0 {
		t.Errorf("a rejected upload left a file: %+v", l.Files)
	}
	f := dev.mustCreate(nil, "y.txt", []byte("good"))
	st, b, _ = dev.req("PUT", fmt.Sprintf("/files/%s/content?base_version=1", f.ID), map[string]string{"X-Content-SHA256": hexSum([]byte("old"))}, []byte("new"))
	if st != 422 || errCode(b) != "checksum_mismatch" {
		t.Fatalf("mismatching update: %d %s", st, b)
	}
	if _, got, _ := dev.read(f.ID); string(got) != "good" {
		t.Errorf("content changed by a rejected update: %q", got)
	}
	if objects, tmp := env.blobCount(); objects != 1 || tmp != 0 {
		t.Errorf("objects=%d tmp=%d, want 1/0", objects, tmp)
	}
	if st, _, _ := dev.req("POST", "/files?name=z.txt", nil, []byte("z")); st != 400 {
		t.Errorf("missing checksum header: %d, want 400", st)
	}

	if st, _, _ := dev.create(nil, "..", []byte("z")); st == 201 {
		t.Error("created a file named ..")
	}
	if st, _, _ := dev.create(nil, "a%2Fb", []byte("z")); st == 201 {
		t.Error("created a file with a slash in its name")
	}
}

func TestMovesAreConditionalOnTheRevision(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	dir := dev.mkdir(nil, "dir")
	a := dev.mustCreate(nil, "a.txt", []byte("a"))
	dev.mustCreate(nil, "taken.txt", []byte("t"))

	var e entryEnv
	st, b := dev.jsonCall("PATCH", "/items/"+a.ID, map[string]any{"name": "b.txt", "base_revision": a.Revision}, &e)
	if st != 200 || e.Entry.Name != "b.txt" || e.Entry.Revision <= a.Revision {
		t.Fatalf("rename: %d %s", st, b)
	}

	st, b = dev.jsonCall("PATCH", "/items/"+a.ID, map[string]any{"name": "c.txt", "base_revision": a.Revision}, nil)
	if st != 409 || errCode(b) != "revision_conflict" {
		t.Fatalf("stale revision: %d %s", st, b)
	}
	// A content change by someone else also bumps the revision, so a move that was planned before it is refused and re-planned, not applied...
	dev.put(a.ID, 1, []byte("a2"))
	if st, b = dev.jsonCall("PATCH", "/items/"+a.ID, map[string]any{"name": "d.txt", "base_revision": e.Entry.Revision}, nil); st != 409 {
		t.Fatalf("move after concurrent content change: %d %s", st, b)
	}

	var cur entryEnv
	dev.jsonCall("GET", "/entries/"+a.ID, nil, &cur)
	st, b = dev.jsonCall("PATCH", "/items/"+a.ID, map[string]any{"parent_id": dir.ID, "base_revision": cur.Entry.Revision}, &e)
	if st != 200 || e.Entry.ParentID == nil || *e.Entry.ParentID != dir.ID {
		t.Fatalf("move into folder: %d %s", st, b)
	}
	st, _ = dev.jsonCall("PATCH", "/items/"+a.ID, map[string]any{"parent_id": nil, "base_revision": e.Entry.Revision}, &e)
	if st != 200 || e.Entry.ParentID != nil {
		t.Fatalf("move to root: %d", st)
	}
	// Name collisions are conflicts, not silent replacements.
	st, b = dev.jsonCall("PATCH", "/items/"+a.ID, map[string]any{"name": "taken.txt", "base_revision": e.Entry.Revision}, nil)
	if st != 409 || errCode(b) != "name_conflict" {
		t.Errorf("rename onto an existing name: %d %s", st, b)
	}
	if st, _ = dev.jsonCall("PATCH", "/items/"+a.ID, map[string]any{"name": "x"}, nil); st != 400 {
		t.Errorf("missing base_revision: %d", st)
	}

	var fe entryEnv
	st, _ = dev.jsonCall("PATCH", "/items/"+dir.ID, map[string]any{"name": "renamed", "base_revision": dir.Revision}, &fe)
	if st != 200 || fe.Entry.Name != "renamed" || fe.Entry.Kind != "folder" {
		t.Errorf("folder rename: %d %+v", st, fe)
	}
}

func TestDeletesNeverRemoveWhatTheDeviceHasNotSeen(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")

	f := dev.mustCreate(nil, "f.txt", []byte("v1"))
	dev.put(f.ID, 1, []byte("v2"))
	st, b, _ := dev.req("DELETE", "/files/"+f.ID+"?base_version=1", nil, nil)
	if st != 409 || errCode(b) != "version_conflict" {
		t.Fatalf("delete of an unseen version: %d %s", st, b)
	}
	if st, got, _ := dev.read(f.ID); st != 200 || string(got) != "v2" {
		t.Fatalf("file must survive a refused delete: %d %q", st, got)
	}
	if st, _, _ := dev.req("DELETE", "/files/"+f.ID, nil, nil); st != 400 {
		t.Errorf("delete without base_version: %d", st)
	}
	if st, _, _ := dev.req("DELETE", "/files/"+f.ID+"?base_version=2", nil, nil); st != 204 {
		t.Fatalf("delete at the right version: %d", st)
	}
	if st, _, _ := dev.req("DELETE", "/files/"+f.ID+"?base_version=2", nil, nil); st != 404 {
		t.Errorf("deleting twice: %d, want 404 (clients treat it as done)", st)
	}
	// The data went to the trash, not into the void.
	if entries := alice.trash(); len(entries) != 1 {
		t.Errorf("trash: %+v", entries)
	}

	// Folders: only when empty.
	dir := dev.mkdir(nil, "dir")
	child := dev.mustCreate(&dir.ID, "inside.txt", []byte("c"))
	st, b, _ = dev.req("DELETE", "/folders/"+dir.ID, nil, nil)
	if st != 409 || errCode(b) != "folder_not_empty" {
		t.Fatalf("non-empty folder: %d %s", st, b)
	}
	sub := dev.mkdir(&dir.ID, "sub")
	dev.req("DELETE", "/files/"+child.ID+"?base_version=1", nil, nil)
	if st, _, _ := dev.req("DELETE", "/folders/"+dir.ID, nil, nil); st != 409 {
		t.Errorf("folder with a subfolder: %d, want 409", st)
	}
	if st, _, _ := dev.req("DELETE", "/folders/"+sub.ID, nil, nil); st != 204 {
		t.Errorf("empty subfolder: %d", st)
	}
	if st, _, _ := dev.req("DELETE", "/folders/"+dir.ID, nil, nil); st != 204 {
		t.Errorf("now-empty folder: %d", st)
	}
}

func TestDownloadsResumeAndNeverSpliceVersions(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	data := randBytes(100_000)
	f := dev.mustCreate(nil, "big.bin", data)

	st, got, h := dev.read(f.ID)
	if st != 200 || !bytes.Equal(got, data) {
		t.Fatalf("download: %d (%d bytes)", st, len(got))
	}
	if h.Get("X-Content-SHA256") != f.SHA256 || h.Get("ETag") != `"`+f.SHA256+`"` || h.Get("X-File-Version") != "1" {
		t.Errorf("headers: %v", h)
	}

	st, part, h := dev.req("GET", "/files/"+f.ID+"/content", map[string]string{"Range": "bytes=60000-", "If-Range": `"` + f.SHA256 + `"`}, nil)
	if st != 206 || !bytes.Equal(part, data[60000:]) || !strings.HasPrefix(h.Get("Content-Range"), "bytes 60000-") {
		t.Fatalf("resume: %d %d bytes %q", st, len(part), h.Get("Content-Range"))
	}

	// The file changes between the two requests: If-Range no longer matches, so the server sends the entire new content instead of its tail.
	dev.put(f.ID, 1, []byte("completely different"))
	st, body, _ := dev.req("GET", "/files/"+f.ID+"/content", map[string]string{"Range": "bytes=60000-", "If-Range": `"` + f.SHA256 + `"`}, nil)
	if st != 200 || string(body) != "completely different" {
		t.Errorf("If-Range with a stale ETag: %d %q", st, body)
	}
}

func dialSync(t *testing.T, env *testEnv, token string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	if hdr == nil {
		hdr = http.Header{}
	}
	if token != "" {
		hdr.Set("Authorization", "Bearer "+token)
	}
	url := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/api/v1/sync/ws"
	return websocket.DefaultDialer.Dial(url, hdr)
}

func readWS(t *testing.T, c *websocket.Conn, within time.Duration) map[string]any {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(within))
	var m map[string]any
	if err := c.ReadJSON(&m); err != nil {
		t.Fatalf("websocket read: %v", err)
	}
	return m
}

func TestWebSocketWakesDevicesOnAnyChangeIncludingWebUIEdits(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	dev := alice.registerDevice("laptop")
	bdev := bob.registerDevice("bob")

	if _, resp, err := dialSync(t, env, "", nil); err == nil || resp == nil || resp.StatusCode != 401 {
		t.Errorf("unauthenticated websocket: %v %v", resp, err)
	}
	if _, resp, err := dialSync(t, env, dev.token, http.Header{"Origin": {"http://evil.example"}}); err == nil || resp == nil || resp.StatusCode != 403 {
		t.Errorf("browser origin must be refused: %v %v", resp, err)
	}

	c, _, err := dialSync(t, env, dev.token, nil)
	if err != nil {
		t.Fatalf("dial (this is what fails when the access-log wrapper hides http.Hijacker): %v", err)
	}
	defer c.Close()
	bc, _, err := dialSync(t, env, bdev.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()

	if m := readWS(t, c, 5*time.Second); m["type"] != "hello" {
		t.Fatalf("first message: %v", m)
	}
	readWS(t, bc, 5*time.Second)

	f := alice.mustUpload("", "from-the-browser.txt", []byte("hi"))
	m := readWS(t, c, 5*time.Second)
	if m["type"] != "changed" || int64(m["cursor"].(float64)) < 1 {
		t.Fatalf("wake-up: %v", m)
	}
	if int64(m["cursor"].(float64)) != dev.changes(0).Cursor {
		t.Errorf("cursor in the message must be the feed head")
	}
	// Rapid changes coalesce but are never lost: the last message carries the head.
	for i := 0; i < 5; i++ {
		alice.mustUpload("", fmt.Sprintf("burst%d.txt", i), []byte("x"))
	}
	head := dev.changes(0).Cursor
	deadline := time.Now().Add(5 * time.Second)
	var last int64
	for last < head && time.Now().Before(deadline) {
		last = int64(readWS(t, c, 5*time.Second)["cursor"].(float64))
	}
	if last != head {
		t.Errorf("never saw head %d, last %d", head, last)
	}
	_ = f

	_ = bc.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	var junk map[string]any
	if err := bc.ReadJSON(&junk); err == nil {
		t.Errorf("bob was woken by alice's change: %v", junk)
	}
}

func TestWebSocketDropsRevokedDevices(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{syncPing: 100 * time.Millisecond})
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	c, _, err := dialSync(t, env, dev.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	readWS(t, c, 5*time.Second)
	if st, _ := alice.doJSON("DELETE", "/sync/devices/"+dev.id, nil); st != 204 {
		t.Fatalf("revoke: %d", st)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
				t.Errorf("expected a policy-violation close, got %v", err)
			}
			return
		}
	}
}
