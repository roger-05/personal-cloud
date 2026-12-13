package server

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/activity"
)

func TestActivityLogCoversTheFileLifecycle(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	dir := alice.mustMkdir("", "docs")
	f := alice.mustUpload("", "a.bin", randBytes(300))
	alice.doJSON("PATCH", "/files/"+f.ID, map[string]any{"name": "b.bin"})
	alice.doJSON("PATCH", "/files/"+f.ID, map[string]any{"parent_id": dir.ID})
	alice.doJSON("POST", "/files/"+f.ID+"/copy", map[string]any{})
	alice.download(f.ID)
	alice.getRange("/files/"+f.ID+"/content", "bytes=10-20") // not a new download
	alice.mustAddVersion(f.ID, randBytes(400))
	alice.get("/files/" + f.ID + "/versions/1/content")
	alice.doJSON("POST", "/files/"+f.ID+"/versions/1/restore", nil)
	alice.doJSON("DELETE", "/files/"+f.ID+"/versions/2", nil)
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	alice.doJSON("POST", "/trash/file/"+f.ID+"/restore", nil)
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	alice.doJSON("DELETE", "/trash/file/"+f.ID, nil)

	got := events(alice.activity("file_id=" + f.ID))

	want := []string{
		"file.deleted", "file.trashed", "file.restored", "file.trashed", "file.version_deleted", "file.version_restored",
		"file.downloaded", "file.version_added", "file.downloaded", "file.moved", "file.renamed", "file.uploaded",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("file feed:\n got  %v\n want %v", got, want)
	}
	all := events(alice.activity("limit=200"))
	for _, ev := range []string{"folder.created", "file.copied"} {
		if !contains(all, ev) {
			t.Errorf("%s missing from the feed", ev)
		}
	}
	// Details are useful and never contain internal identifiers.
	_, raw, _ := alice.get("/activity?limit=200")
	var sids []string
	rows, _ := env.pool.Query(context.Background(), `SELECT storage_id FROM file_versions`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		sids = append(sids, s)
	}
	rows.Close()
	for _, s := range sids {
		if strings.Contains(string(raw), s) {
			t.Fatal("activity feed leaks a storage id")
		}
	}

	entries := alice.activity("file_id=" + f.ID)
	if len(entries) == 0 || entries[0].Event != "file.deleted" || entries[0].ItemName != "b.bin" {
		t.Errorf("history of a deleted file: %+v", entries)
	}
	env.settle()
}

func TestActivityFeedFiltersPagingAndPrivacy(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	f := alice.mustUpload("", "a.txt", []byte("a"))
	for i := 0; i < 7; i++ {
		alice.download(f.ID)
	}
	alice.mustShare(f.ID, nil)
	bob.mustUpload("", "bobs.txt", []byte("b"))

	if got := events(alice.activity("type=share")); len(got) != 1 || got[0] != "share.created" {
		t.Errorf("share filter: %v", got)
	}
	if got := events(alice.activity("type=file&limit=200")); len(got) != 8 {
		t.Errorf("file filter: %v", got)
	}

	seen := map[int64]bool{}
	cursor := ""
	for pages := 0; pages < 20; pages++ {
		q := "limit=3"
		if cursor != "" {
			q += "&before=" + cursor
		}
		var out struct {
			Entries    []activityEntry `json:"entries"`
			NextBefore int64           `json:"next_before"`
		}
		if st := alice.call("GET", "/activity?"+q, nil, &out); st != 200 {
			t.Fatalf("page: %d", st)
		}
		for _, e := range out.Entries {
			if seen[e.ID] {
				t.Errorf("entry %d on two pages", e.ID)
			}
			seen[e.ID] = true
		}
		if out.NextBefore == 0 {
			break
		}
		cursor = url.QueryEscape(itoa(int(out.NextBefore)))
	}
	if len(seen) != 9 {
		t.Errorf("paging saw %d entries, want 9", len(seen))
	}
	// Privacy: bob sees only bob's.
	be := bob.activity("limit=200")
	if len(be) != 1 || be[0].ItemName != "bobs.txt" {
		t.Errorf("bob's feed: %+v", be)
	}
	if be := bob.activity("file_id=" + f.ID); len(be) != 0 {
		t.Errorf("bob read alice's file history: %+v", be)
	}
	for _, bad := range []string{"type=bogus", "limit=0", "limit=x", "before=-1", "file_id=zzz", "share_id=zzz"} {
		if st, _, _ := alice.get("/activity?" + bad); st != 422 {
			t.Errorf("%s: %d", bad, st)
		}
	}
	if st, _, _ := alice.get("/files/not-a-uuid/activity"); st != 404 {
		t.Errorf("bad file id: %d", st)
	}
}

func TestActivityRetentionPurge(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	alice.mustUpload("", "old.txt", []byte("o"))
	alice.mustUpload("", "new.txt", []byte("n"))
	env.exec(`UPDATE activity_log SET created_at = now() - interval '200 days' WHERE item_name = 'old.txt'`)
	n, err := activity.NewStore(env.pool).Purge(context.Background(), time.Now().Add(-90*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if got := alice.activity("limit=200"); len(got) != 1 || got[0].ItemName != "new.txt" {
		t.Errorf("after purge: %+v", got)
	}
}

func TestEveryRouteRequiresAuthentication(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "a.bin", []byte("a"))
	sh := alice.mustShare(f.ID, nil)
	anon := env.anonymous()
	id := f.ID
	for _, r := range []struct{ m, p string }{
		{"GET", "/files/" + id + "/preview"}, {"GET", "/files/" + id + "/inline"}, {"GET", "/files/" + id + "/versions"},
		{"POST", "/files/" + id + "/versions"}, {"GET", "/files/" + id + "/versions/1/content"},
		{"POST", "/files/" + id + "/versions/1/restore"}, {"DELETE", "/files/" + id + "/versions/1"},
		{"GET", "/search"}, {"GET", "/recent"}, {"GET", "/trash"}, {"DELETE", "/trash"},
		{"POST", "/trash/file/" + id + "/restore"}, {"DELETE", "/trash/file/" + id},
		{"POST", "/files/" + id + "/shares"}, {"GET", "/files/" + id + "/shares"}, {"GET", "/shares"},
		{"GET", "/shares/" + sh.ID}, {"PATCH", "/shares/" + sh.ID}, {"DELETE", "/shares/" + sh.ID},
		{"GET", "/activity"}, {"GET", "/files/" + id + "/activity"},
	} {
		if st, b := anon.doJSON(r.m, r.p, map[string]any{}); st != 401 {
			t.Errorf("%s %s without a session: %d %s", r.m, r.p, st, b)
		}
	}
	// A foreign Origin cannot drive state-changing owner routes (CSRF).
	req, _ := newRequest("POST", alice.url("/trash/file/"+id+"/restore"), "https://evil.example")
	resp, err := alice.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("cross-origin state change allowed: %d", resp.StatusCode)
	}
}
