package server

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestShareLinkLifecycle(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(5000)
	f := alice.mustUpload("", "report.bin", data)

	sh := alice.mustShare(f.ID, nil)
	if sh.Status != "active" || !sh.AllowDownload || sh.HasPassword || sh.ExpiresAt == nil {
		t.Fatalf("unexpected defaults: %+v", sh)
	}
	if !strings.HasPrefix(sh.URL, "http://localhost:3000/s/") {
		t.Fatalf("url = %q", sh.URL)
	}

	visitor := env.anonymous()
	st, body, _ := visitor.get("/public/shares/" + sh.token())
	if st != 200 {
		t.Fatalf("meta: %d %s", st, body)
	}
	st, got, hdr := visitor.get("/public/shares/" + sh.token() + "/content")
	if st != 200 || string(got) != string(data) {
		t.Fatalf("download: %d, %d bytes", st, len(got))
	}
	if cd := hdr.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Errorf("Content-Disposition = %q", cd)
	}

	if st, b := alice.doJSON("DELETE", "/shares/"+sh.ID, nil); st != 204 {
		t.Fatalf("revoke: %d %s", st, b)
	}
	for _, p := range []string{"", "/content", "/preview", "/inline"} {
		st, b, _ := visitor.get("/public/shares/" + sh.token() + p)
		if st != http.StatusGone || errCode(b) != "share_revoked" {
			t.Errorf("revoked link %q: %d %s", p, st, b)
		}
	}
	if st, _ := alice.doJSON("DELETE", "/shares/"+sh.ID, nil); st != 204 {
		t.Error("revoking twice should be harmless")
	}
	if st, b := alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"allow_download": false}); st != 409 {
		t.Errorf("editing a revoked link: %d %s", st, b)
	}
	if got := alice.shareByID(sh.ID); got.Status != "revoked" {
		t.Errorf("status after revoke = %q", got.Status)
	}

	if st, b, _ := alice.download(f.ID); st != 200 || string(b) != string(data) {
		t.Error("revoking a link must not affect the file")
	}
	env.settle()
}

func TestShareTokensAreRandomAndUnguessable(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "a.txt", []byte("hello"))

	seen := map[string]bool{}
	for i := 0; i < 150; i++ {
		tok := alice.mustShare(f.ID, nil).token()
		raw, err := base64.RawURLEncoding.DecodeString(tok)
		if err != nil || len(raw) != 32 {
			t.Fatalf("token %q is not 256 bits of base64url (%v)", tok, err)
		}
		if seen[tok] {
			t.Fatalf("duplicate token %q", tok)
		}
		seen[tok] = true
	}
	visitor := env.anonymous()
	for _, bad := range []string{
		strings.Repeat("A", 43), "short", strings.Repeat("A", 44), strings.Repeat("!", 43), "..%2f..%2fetc%2fpasswd",
		f.ID, // a file id is not a token
	} {
		st, b, _ := visitor.get("/public/shares/" + url.PathEscape(bad))
		if st != 404 {
			t.Errorf("guess %q: %d %s", bad, st, b)
		}
	}
	// A real token with one character changed must not work either.
	var real string
	for k := range seen {
		real = k
		break
	}
	flipped := real[:42] + map[bool]string{true: "B", false: "A"}[real[42] == 'A']
	if seen[flipped] {
		t.Skip("astronomically unlikely collision")
	}
	if st, _, _ := visitor.get("/public/shares/" + flipped); st != 404 {
		t.Errorf("near-miss token: %d", st)
	}
}

func TestPublicResponsesExposeNoInternalIdentifiers(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "secret-plan.txt", []byte("plan"))
	sh := alice.mustShare(f.ID, nil)
	var storageID string
	_ = env.pool.QueryRow(context.Background(), `SELECT storage_id FROM files WHERE id=$1::uuid`, f.ID).Scan(&storageID)

	visitor := env.anonymous()
	for _, p := range []string{"", "/preview"} {
		st, b, h := visitor.get("/public/shares/" + sh.token() + p)
		if st != 200 {
			t.Fatalf("%q: %d %s", p, st, b)
		}
		body := string(b)
		for label, secret := range map[string]string{"file id": f.ID, "owner id": alice.ID, "share id": sh.ID, "storage id": storageID, "storage field": "storage"} {
			if strings.Contains(body, secret) {
				t.Errorf("public %q response contains %s (%s): %s", p, label, secret, body)
			}
		}
		if h.Get("Cache-Control") != "no-store" {
			t.Errorf("public response may be cached: %q", h.Get("Cache-Control"))
		}
	}
	// Owner-side JSON never carries storage ids either.
	_, b := alice.doJSON("GET", "/shares", nil)
	if strings.Contains(string(b), storageID) {
		t.Error("share list leaks the storage id")
	}
}

func TestSharePasswordProtection(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := randBytes(3000)
	f := alice.mustUpload("", "locked.bin", data)
	sh := alice.mustShare(f.ID, map[string]any{"password": "open sesame"})
	if !sh.HasPassword {
		t.Fatal("has_password should be true")
	}
	other := alice.mustShare(f.ID, map[string]any{"password": "open sesame"})

	var stored string
	_ = env.pool.QueryRow(context.Background(), `SELECT password_hash FROM shares WHERE id=$1::uuid`, sh.ID).Scan(&stored)
	if !strings.HasPrefix(stored, "$argon2id$") || strings.Contains(stored, "open sesame") {
		t.Fatalf("password not hashed with argon2id: %q", stored)
	}

	b := env.browser()
	base := "/public/shares/" + sh.token()
	var meta map[string]any
	if st := b.call("GET", base, nil, &meta); st != 200 || meta["requires_password"] != true || meta["unlocked"] != false {
		t.Fatalf("locked meta: %d %v", st, meta)
	}
	if _, leaked := meta["file"]; leaked {
		t.Error("locked link must not reveal the file's name or size")
	}
	for _, p := range []string{"/content", "/preview", "/inline"} {
		if st, bb, _ := b.get(base + p); st != 401 || errCode(bb) != "password_required" {
			t.Errorf("locked %s: %d %s", p, st, bb)
		}
	}
	if st, bb := b.doJSON("POST", base+"/unlock", map[string]string{"password": "wrong"}); st != 403 || errCode(bb) != "wrong_password" {
		t.Fatalf("wrong password: %d %s", st, bb)
	}
	if st, bb, _ := b.get(base + "/content"); st != 401 {
		t.Fatalf("a failed unlock must not unlock: %d %s", st, bb)
	}
	if st, bb := b.doJSON("POST", base+"/unlock", map[string]string{"password": "open sesame"}); st != 204 {
		t.Fatalf("unlock: %d %s", st, bb)
	}
	st, got, _ := b.get(base + "/content")
	if st != 200 || string(got) != string(data) {
		t.Fatalf("download after unlock: %d", st)
	}

	// The unlock is for this link only.
	u, _ := url.Parse(b.url(base))
	cookies := b.hc.Jar.Cookies(u)
	if len(cookies) != 1 {
		t.Fatalf("expected one unlock cookie, got %v", cookies)
	}
	if other := b.hc.Jar.Cookies(mustURL(b.url("/public/shares/" + other.token()))); len(other) != 0 {
		t.Errorf("cookie is sent to a different link: %v", other)
	}
	req, _ := http.NewRequest("GET", b.url("/public/shares/"+other.token()+"/content"), nil)
	req.AddCookie(cookies[0])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("an unlock cookie from another link was accepted: %d", resp.StatusCode)
	}

	resp2, _ := env.anonymous().hc.Post(b.url(base+"/unlock"), "application/json", strings.NewReader(`{"password":"open sesame"}`))
	resp2.Body.Close()
	sc := resp2.Header.Get("Set-Cookie")
	for _, want := range []string{"HttpOnly", "SameSite=Lax", "Path=/api/v1/public/shares/" + sh.token()} {
		if !strings.Contains(sc, want) {
			t.Errorf("Set-Cookie %q lacks %q", sc, want)
		}
	}

	if st, bb := alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"password": "brand new pass"}); st != 200 {
		t.Fatalf("change password: %d %s", st, bb)
	}
	if st, _, _ := b.get(base + "/content"); st != 401 {
		t.Errorf("old unlock still works after a password change: %d", st)
	}

	if st, bb := alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"password": nil}); st != 200 {
		t.Fatalf("remove password: %d %s", st, bb)
	}
	if st, _, _ := env.anonymous().get(base + "/content"); st != 200 {
		t.Errorf("link should be open after removing the password: %d", st)
	}

	if st, _, _ := alice.share(f.ID, map[string]any{"password": "abc"}); st != 422 {
		t.Errorf("short password accepted: %d", st)
	}
	env.settle()
}

func TestSharePasswordBruteForceIsLockedOut(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "x.bin", randBytes(100))
	sh := alice.mustShare(f.ID, map[string]any{"password": "correct-horse"})
	base := b2(sh)
	v := env.anonymous()

	for i := 1; i <= 4; i++ {
		if st, bb := v.doJSON("POST", base+"/unlock", map[string]string{"password": "guess"}); st != 403 {
			t.Fatalf("attempt %d: %d %s", i, st, bb)
		}
	}
	resp, err := v.hc.Post(v.url(base+"/unlock"), "application/json", strings.NewReader(`{"password":"guess"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("5th failure: %d retry-after=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	if st, bb := v.doJSON("POST", base+"/unlock", map[string]string{"password": "correct-horse"}); st != 429 {
		t.Fatalf("correct password during lockout: %d %s", st, bb)
	}
	// The owner can see the attack in the log, and resetting the password lifts the lock.
	if !contains(events(alice.activity("type=share")), "share.unlock_failed") {
		t.Error("failed unlocks are not logged")
	}
	alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"password": "fresh-password"})
	if st, bb := v.doJSON("POST", base+"/unlock", map[string]string{"password": "fresh-password"}); st != 204 {
		t.Fatalf("after owner reset: %d %s", st, bb)
	}
}

func b2(sh shareDTO) string { return "/public/shares/" + sh.token() }

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

func TestShareExpiry(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "e.txt", []byte("expiring"))
	visitor := env.anonymous()

	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if st, _, b := alice.share(f.ID, map[string]any{"expires_at": past}); st != 422 {
		t.Errorf("past expiry accepted: %d %s", st, b)
	}
	if st, _, _ := alice.share(f.ID, map[string]any{"expires_at": "tomorrow"}); st != 400 {
		t.Errorf("garbage expiry accepted: %d", st)
	}
	// Omitted => server default (7 days); null => never.
	d := alice.mustShare(f.ID, nil)
	if d.ExpiresAt == nil || time.Until(*d.ExpiresAt) < 6*24*time.Hour || time.Until(*d.ExpiresAt) > 8*24*time.Hour {
		t.Errorf("default expiry = %v", d.ExpiresAt)
	}
	never := alice.mustShare(f.ID, map[string]any{"expires_at": nil})
	if never.ExpiresAt != nil {
		t.Errorf("explicit null should never expire: %v", never.ExpiresAt)
	}

	soon := time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)
	sh := alice.mustShare(f.ID, map[string]any{"expires_at": soon})
	if st, _, _ := visitor.get(b2(sh) + "/content"); st != 200 {
		t.Fatal("link should work before it expires")
	}
	env.exec(`UPDATE shares SET expires_at = now() - interval '1 second' WHERE id = $1::uuid`, sh.ID)
	for _, p := range []string{"", "/content", "/preview", "/inline"} {
		st, b, _ := visitor.get(b2(sh) + p)
		if st != http.StatusGone || errCode(b) != "share_expired" {
			t.Errorf("expired %q: %d %s", p, st, b)
		}
	}
	if got := alice.shareByID(sh.ID); got.Status != "expired" {
		t.Errorf("owner sees status %q", got.Status)
	}

	later := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	if st, b := alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"expires_at": later}); st != 200 {
		t.Fatalf("extend: %d %s", st, b)
	}
	if st, _, _ := visitor.get(b2(sh) + "/content"); st != 200 {
		t.Error("extended link should work again")
	}
	// The never-expiring link is unaffected by all of this.
	if st, _, _ := visitor.get(b2(never) + "/content"); st != 200 {
		t.Error("link without expiry stopped working")
	}
}

func TestShareMaximumLifetimeIsEnforced(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{shareMax: 48 * time.Hour})
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "m.txt", []byte("m"))
	far := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if st, _, b := alice.share(f.ID, map[string]any{"expires_at": far}); st != 422 {
		t.Errorf("lifetime beyond the cap accepted: %d %s", st, b)
	}
	if st, _, b := alice.share(f.ID, map[string]any{"expires_at": nil}); st != 422 {
		t.Errorf("never-expiring link accepted under a cap: %d %s", st, b)
	}
	ok := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	sh := alice.mustShare(f.ID, map[string]any{"expires_at": ok})
	if st, b := alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"expires_at": far}); st != 422 {
		t.Errorf("extending past the cap: %d %s", st, b)
	}
	if st, b := alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"expires_at": nil}); st != 422 {
		t.Errorf("removing expiry under a cap: %d %s", st, b)
	}
}

func TestShareDownloadPermission(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	img := pngBytes(4000)
	f := alice.mustUpload("", "pic.png", img)
	sh := alice.mustShare(f.ID, map[string]any{"allow_download": false})
	v := env.anonymous()

	var meta map[string]any
	v.call("GET", b2(sh), nil, &meta)
	if meta["allow_download"] != false {
		t.Errorf("meta should advertise no downloads: %v", meta)
	}
	st, b, _ := v.get(b2(sh) + "/content")
	if st != 403 || errCode(b) != "download_disabled" {
		t.Fatalf("download of a view-only link: %d %s", st, b)
	}
	if st, _ := v.getRange(b2(sh)+"/content", "bytes=0-10"); st != 403 {
		t.Errorf("a Range request must not bypass the download restriction: %d", st)
	}

	st, got, h := v.get(b2(sh) + "/inline")
	if st != 200 || string(got) != string(img) || h.Get("Content-Type") != "image/png" {
		t.Fatalf("inline view: %d %q", st, h.Get("Content-Type"))
	}
	if !strings.HasPrefix(h.Get("Content-Disposition"), "inline") || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("inline headers: %v", h)
	}
	if got := alice.shareByID(sh.ID); got.DownloadCount != 0 {
		t.Errorf("denied downloads were counted: %d", got.DownloadCount)
	}

	alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"allow_download": true})
	if st, _, _ := v.get(b2(sh) + "/content"); st != 200 {
		t.Error("download should work once enabled")
	}
}

func TestOnlyTheOwnerCanManageShares(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	f := alice.mustUpload("", "a.txt", []byte("alice data"))
	sh := alice.mustShare(f.ID, nil)

	if st, _, _ := bob.share(f.ID, nil); st != 404 {
		t.Errorf("bob shared alice's file: %d", st)
	}
	for _, c := range []struct{ m, p string }{
		{"GET", "/files/" + f.ID + "/shares"}, {"GET", "/shares/" + sh.ID}, {"PATCH", "/shares/" + sh.ID},
		{"DELETE", "/shares/" + sh.ID}, {"GET", "/activity?share_id=" + sh.ID},
	} {
		var body any
		if c.m == "PATCH" {
			body = map[string]any{"allow_download": false}
		}
		st, b := bob.doJSON(c.m, c.p, body)
		if c.p[:9] == "/activity" {
			if st != 200 || strings.Contains(string(b), sh.ID) {
				t.Errorf("bob sees alice's share activity: %d %s", st, b)
			}
			continue
		}
		if c.m == "GET" && strings.HasSuffix(c.p, "/shares") {
			if st != 200 || strings.Contains(string(b), sh.ID) {
				t.Errorf("bob lists alice's shares: %d %s", st, b)
			}
			continue
		}
		if st != 404 {
			t.Errorf("bob %s %s: %d %s", c.m, c.p, st, b)
		}
	}
	if _, b := bob.doJSON("GET", "/shares", nil); strings.Contains(string(b), sh.ID) {
		t.Error("bob's share list contains alice's link")
	}

	if got := alice.shareByID(sh.ID); got.Status != "active" || !got.AllowDownload {
		t.Errorf("link was altered: %+v", got)
	}
	// Anonymous visitors cannot use any owner endpoint.
	anon := env.anonymous()
	for _, c := range []struct{ m, p string }{
		{"POST", "/files/" + f.ID + "/shares"}, {"GET", "/files/" + f.ID + "/shares"}, {"GET", "/shares"},
		{"GET", "/shares/" + sh.ID}, {"PATCH", "/shares/" + sh.ID}, {"DELETE", "/shares/" + sh.ID}, {"GET", "/activity"},
	} {
		if st, b := anon.doJSON(c.m, c.p, map[string]any{}); st != 401 {
			t.Errorf("anonymous %s %s: %d %s", c.m, c.p, st, b)
		}
	}
	// A link grants access to its own file only; the file endpoints stay private.
	v := env.anonymous()
	for _, p := range []string{"/files/" + f.ID, "/files/" + f.ID + "/content", "/files/" + f.ID + "/versions", "/files/" + f.ID + "/preview"} {
		if st, _, _ := v.get(p); st != 401 {
			t.Errorf("a share link leaked owner access to %s: %d", p, st)
		}
	}
}

func TestShareFollowsTheFilesLifecycle(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	dir := alice.mustMkdir("", "docs")
	f := alice.mustUpload(dir.ID, "a.txt", []byte("content"))
	sh := alice.mustShare(f.ID, nil)
	v := env.anonymous()
	ok := func() int { st, _, _ := v.get(b2(sh) + "/content"); return st }

	if ok() != 200 {
		t.Fatal("setup")
	}

	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	if ok() != 404 {
		t.Error("link works for a trashed file")
	}
	if got := alice.shareByID(sh.ID); got.Status != "file_in_trash" {
		t.Errorf("status = %q", got.Status)
	}
	alice.doJSON("POST", "/trash/file/"+f.ID+"/restore", nil)
	if ok() != 200 {
		t.Error("link should work again after restore")
	}
	alice.doJSON("DELETE", "/folders/"+dir.ID, nil)
	if ok() != 404 {
		t.Error("link works for a file inside a trashed folder")
	}
	if st, _, _ := alice.share(f.ID, nil); st != 404 {
		t.Errorf("sharing a trashed file: %d", st)
	}

	alice.doJSON("DELETE", "/trash/folder/"+dir.ID, nil)
	if ok() != 404 {
		t.Error("link works after permanent deletion")
	}
	var n int
	_ = env.pool.QueryRow(context.Background(), `SELECT count(*) FROM shares`).Scan(&n)
	if n != 0 {
		t.Errorf("%d share rows left behind", n)
	}
	env.settle()
}

func TestShareNewVersionIsServedAndOldOnesAreNot(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "doc.bin", []byte("version one"))
	sh := alice.mustShare(f.ID, nil)
	alice.mustAddVersion(f.ID, []byte("version two"))
	st, got, _ := env.anonymous().get(b2(sh) + "/content")
	if st != 200 || string(got) != "version two" {
		t.Fatalf("link serves %q", got)
	}

	if st, _, _ := env.anonymous().get(b2(sh) + "/versions/1/content"); st != 404 {
		t.Errorf("public version route: %d", st)
	}
}

func TestShareActivityIsTracked(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "t.bin", randBytes(2000))
	sh := alice.mustShare(f.ID, nil)
	v := env.anonymous()

	v.get(b2(sh))
	v.get(b2(sh))
	v.get(b2(sh) + "/content")
	v.getRange(b2(sh)+"/content", "bytes=100-199") // a resumed chunk is not a new download
	alice.doJSON("PATCH", "/shares/"+sh.ID, map[string]any{"allow_download": false})
	alice.doJSON("DELETE", "/shares/"+sh.ID, nil)

	got := alice.shareByID(sh.ID)
	if got.AccessCount != 2 || got.DownloadCount != 1 {
		t.Errorf("counters: access=%d download=%d", got.AccessCount, got.DownloadCount)
	}
	var feed struct {
		Entries []activityEntry `json:"entries"`
	}
	alice.call("GET", "/activity?share_id="+sh.ID, nil, &feed)
	want := []string{"share.revoked", "share.updated", "share.downloaded", "share.opened", "share.opened", "share.created"}
	if g := events(feed.Entries); strings.Join(g, ",") != strings.Join(want, ",") {
		t.Errorf("share activity = %v, want %v", g, want)
	}
	for _, e := range feed.Entries {
		if strings.Contains(string(e.Detail), sh.token()) {
			t.Errorf("activity detail contains the token: %s", e.Detail)
		}
	}

	var perFile struct {
		Entries []activityEntry `json:"entries"`
	}
	alice.call("GET", "/files/"+f.ID+"/activity", nil, &perFile)
	if !contains(events(perFile.Entries), "share.created") || !contains(events(perFile.Entries), "file.uploaded") {
		t.Errorf("file feed: %v", events(perFile.Entries))
	}
}
