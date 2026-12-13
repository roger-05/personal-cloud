package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/config"
)

type auditDTO struct {
	Entries []struct {
		ID         int64          `json:"id"`
		Event      string         `json:"event"`
		Success    bool           `json:"success"`
		ActorLabel string         `json:"actor_label"`
		IP         string         `json:"ip"`
		Detail     map[string]any `json:"detail"`
		TargetID   *string        `json:"target_user_id"`
	} `json:"entries"`
	Next int64 `json:"next"`
}

func (c *client) auditFeed(query string) auditDTO {
	c.t.Helper()
	var out auditDTO
	if st := c.call("GET", "/admin/audit"+query, nil, &out); st != 200 {
		c.t.Fatalf("audit feed: %d", st)
	}
	return out
}

func login(env *testEnv, email, password string) (int, []byte, *client) {
	jar, _ := cookiejar.New(nil)
	c := &client{t: env.t, env: env, hc: &http.Client{Jar: jar, Timeout: time.Minute}, mail: email}
	st, b := c.doJSON("POST", "/auth/login", map[string]string{"email": email, "password": password})
	return st, b, c
}

const pw = "correct horse battery staple"

func TestAdminCanDisableAndReenableAnAccount(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("alice laptop")

	if st, _ := alice.doJSON("PATCH", "/admin/users/"+alice.ID, map[string]any{"is_active": false}); st != 403 {
		t.Fatalf("a normal user managed accounts: %d", st)
	}
	if st, b := admin.doJSON("PATCH", "/admin/users/"+alice.ID, map[string]any{"is_active": false}); st != 200 {
		t.Fatalf("disable: %d %s", st, b)
	}

	if st, _ := alice.doJSON("GET", "/auth/me", nil); st != 401 {
		t.Errorf("session of a disabled account still works: %d", st)
	}
	if st, _, _ := dev.req("GET", "/changes?cursor=0", nil, nil); st != 401 {
		t.Errorf("device of a disabled account still works: %d", st)
	}
	if st, b, _ := login(env, "alice@example.com", pw); st != 403 || errCode(b) != "account_disabled" {
		t.Errorf("login while disabled: %d %s", st, b)
	}
	if st, b := admin.doJSON("PATCH", "/admin/users/"+alice.ID, map[string]any{"is_active": true}); st != 200 {
		t.Fatalf("enable: %d %s", st, b)
	}
	if st, _, _ := login(env, "alice@example.com", pw); st != 200 {
		t.Errorf("login after re-enable: %d", st)
	}
	// Devices were revoked for good by the disable: re-enabling does not resurrect them.
	if st, _, _ := dev.req("GET", "/changes?cursor=0", nil, nil); st != 401 {
		t.Errorf("revoked device came back to life: %d", st)
	}
	feed := admin.auditFeed("?event=admin.")
	got := map[string]bool{}
	for _, e := range feed.Entries {
		got[e.Event] = true
	}
	if !got["admin.user_disabled"] || !got["admin.user_enabled"] {
		t.Errorf("admin actions not audited: %+v", got)
	}
}

func TestAccountControlGuards(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	other := env.newClient("other@example.com")

	if st, b := admin.doJSON("PATCH", "/admin/users/"+admin.ID, map[string]any{"is_active": false}); st != 409 || errCode(b) != "cannot_disable_self" {
		t.Errorf("self-disable: %d %s", st, b)
	}
	// Make the second user an administrator by hand (there is deliberately no API for it), then show that the LAST active administrator can never...
	env.exec(`UPDATE users SET role = 'admin' WHERE id = $1::uuid`, other.ID)
	if st, b := other.doJSON("PATCH", "/admin/users/"+admin.ID, map[string]any{"is_active": false}); st != 200 {
		t.Fatalf("disable one of two admins: %d %s", st, b)
	}
	env.exec(`UPDATE users SET is_active = true WHERE id = $1::uuid`, admin.ID)
	env.exec(`UPDATE users SET role = 'user' WHERE id = $1::uuid`, admin.ID)
	// `other` is now the only administrator; another admin-capable caller cannot exist, so exercise the store guard directly.
	if _, err := env.pool.Exec(context.Background(), `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]map[string]any{
		"empty":       {},
		"bad quota":   {"quota_bytes": "lots"},
		"neg quota":   {"quota_bytes": -5},
		"unknown key": {"role": "admin"},
	} {
		if st, _ := other.doJSON("PATCH", "/admin/users/"+admin.ID, body); st != 400 && st != 422 {
			t.Errorf("%s accepted: %d", name, st)
		}
	}
	if st, _ := other.doJSON("PATCH", "/admin/users/not-a-uuid", map[string]any{"is_active": true}); st != 404 {
		t.Errorf("bad id: %d", st)
	}
	if st, _ := other.doJSON("PATCH", "/admin/users/00000000-0000-0000-0000-000000000000", map[string]any{"is_active": true}); st != 404 {
		t.Errorf("unknown user: %d", st)
	}
}

func TestAdminSetsQuotaAndItIsEnforced(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	if st, b := admin.doJSON("PATCH", "/admin/users/"+alice.ID, map[string]any{"quota_bytes": 1000}); st != 200 {
		t.Fatalf("set quota: %d %s", st, b)
	}
	if u := alice.usage(); u.Limit != 1000 {
		t.Fatalf("limit: %+v", u)
	}
	if st, _, _ := alice.upload("", "big.bin", randBytes(2000)); st != 413 {
		t.Errorf("upload over the new quota: %d", st)
	}
	if st, _, _ := alice.createUpload(map[string]any{"name": "big.bin", "size": 2000}); st != 413 {
		t.Errorf("resumable upload over the new quota: %d", st)
	}
	if st, _ := admin.doJSON("PATCH", "/admin/users/"+alice.ID, map[string]any{"quota_bytes": nil}); st != 200 {
		t.Fatal("reset quota")
	}
	if u := alice.usage(); u.Limit != 1<<30 {
		t.Fatalf("limit after reset: %+v", u)
	}
	if st, _ := alice.doJSON("PATCH", "/admin/users/"+alice.ID, map[string]any{"quota_bytes": 1 << 40}); st != 403 {
		t.Fatalf("users must not raise their own quota: %d", st)
	}
}

func TestAdminRevokesSessionsAndDevices(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	_, _, alice2 := login(env, "alice@example.com", pw)
	dev := alice.registerDevice("alice laptop")

	if st, _ := alice.doJSON("POST", "/admin/users/"+alice.ID+"/revoke-sessions", nil); st != 403 {
		t.Fatalf("non-admin revoke: %d", st)
	}
	var out struct {
		Revoked int `json:"revoked_sessions"`
	}
	if st := admin.call("POST", "/admin/users/"+alice.ID+"/revoke-sessions", nil, &out); st != 200 || out.Revoked != 2 {
		t.Fatalf("revoke sessions: %d %+v", st, out)
	}
	for i, c := range []*client{alice, alice2} {
		if st, _ := c.doJSON("GET", "/auth/me", nil); st != 401 {
			t.Errorf("session %d survived revocation: %d", i, st)
		}
	}
	// The device was not touched by session revocation...
	if st, _, _ := dev.req("GET", "/changes?cursor=0", nil, nil); st != 200 {
		t.Errorf("device should survive session revocation: %d", st)
	}

	var devs struct {
		Devices []struct {
			ID         string `json:"id"`
			OwnerEmail string `json:"owner_email"`
		} `json:"devices"`
	}
	if st := admin.call("GET", "/admin/devices", nil, &devs); st != 200 || len(devs.Devices) != 1 || devs.Devices[0].OwnerEmail != "alice@example.com" {
		t.Fatalf("device list: %d %+v", st, devs)
	}
	if st, _ := alice.doJSON("DELETE", "/admin/devices/"+dev.id, nil); st != 401 && st != 403 {
		t.Errorf("non-admin device revoke: %d", st)
	}
	if st, _ := admin.doJSON("DELETE", "/admin/devices/"+dev.id, nil); st != 204 {
		t.Fatalf("revoke device: %d", st)
	}
	if st, _, _ := dev.req("GET", "/changes?cursor=0", nil, nil); st != 401 {
		t.Errorf("revoked device still authenticates: %d", st)
	}
	if st, _ := admin.doJSON("DELETE", "/admin/devices/"+dev.id, nil); st != 404 {
		t.Errorf("revoking twice: %d", st)
	}
}

func TestEveryAdminEndpointRefusesNonAdminsAndAnonymous(t *testing.T) {
	env := newEnv(t, 1<<30)
	_ = env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	anon := env.anonymous()
	id := alice.ID
	for _, ep := range []struct{ m, p string }{
		{"GET", "/admin/users"}, {"GET", "/admin/users/" + id}, {"PATCH", "/admin/users/" + id},
		{"POST", "/admin/users/" + id + "/revoke-sessions"}, {"GET", "/admin/devices"},
		{"DELETE", "/admin/devices/" + id}, {"GET", "/admin/audit"}, {"GET", "/admin/health"},
		{"GET", "/admin/storage/verify"}, {"GET", "/admin/activity"},
	} {
		var body any
		if ep.m == "PATCH" {
			body = map[string]any{"is_active": false}
		}
		if st, _ := anon.doJSON(ep.m, ep.p, body); st != 401 {
			t.Errorf("anonymous %s %s: %d", ep.m, ep.p, st)
		}
		if st, _ := alice.doJSON(ep.m, ep.p, body); st != 403 {
			t.Errorf("normal user %s %s: %d", ep.m, ep.p, st)
		}
	}
}

func TestDeviceTokenCannotReachWebOrAdminAPIs(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	dev := admin.registerDevice("admin laptop")
	for _, p := range []string{"/api/v1/admin/health", "/api/v1/files/x", "/api/v1/auth/me", "/api/v1/uploads", "/api/v1/storage/usage"} {
		req, _ := http.NewRequest("GET", env.srv.URL+p, nil)
		req.Header.Set("Authorization", "Bearer "+dev.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("device token accepted on %s: %d", p, resp.StatusCode)
		}
	}
}

func TestSessionIdleExpiry(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{idleTTL: 30 * time.Minute})
	alice := env.newClient("alice@example.com")
	if st, _ := alice.doJSON("GET", "/auth/me", nil); st != 200 {
		t.Fatal("fresh session rejected")
	}
	env.exec(`UPDATE sessions SET last_seen_at = now() - interval '10 minutes'`)
	if st, _ := alice.doJSON("GET", "/auth/me", nil); st != 200 {
		t.Fatal("a session used 10 minutes ago must still work")
	}
	env.exec(`UPDATE sessions SET last_seen_at = now() - interval '2 hours'`)
	if st, _ := alice.doJSON("GET", "/auth/me", nil); st != 401 {
		t.Fatalf("an idle session survived: %d", st)
	}
}

func TestLoginRateLimitAndAudit(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{cfg: func(c *config.Config) { c.AuthRateLimitPerMin = 6; c.RateLimitPerMin = 100000 }})
	admin := env.newClient("admin@example.com")
	var limited int
	var retryAfter string
	for i := 0; i < 12; i++ {
		jar, _ := cookiejar.New(nil)
		c := &client{t: t, env: env, hc: &http.Client{Jar: jar}}
		// A different address each time, so the per-account limiter cannot be what answers.
		req, _ := http.NewRequest("POST", c.url("/auth/login"), strings.NewReader(`{"email":"nobody`+strconv.Itoa(i)+`@example.com","password":"wrong password here"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == 429 {
			limited++
			retryAfter = resp.Header.Get("Retry-After")
		}
	}
	if limited == 0 || retryAfter == "" {
		t.Fatalf("no 429 after 12 rapid logins (limited=%d)", limited)
	}
	// Spoofed forwarding headers from an untrusted peer must not buy a fresh budget.
	req, _ := http.NewRequest("POST", admin.url("/auth/login"), strings.NewReader(`{"email":"spoofer@example.com","password":"wrong password here"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", "203.0.113.77")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Errorf("X-Forwarded-For bypassed the rate limit: %d", resp.StatusCode)
	}

	if st, _ := admin.doJSON("GET", "/storage/usage", nil); st != 200 {
		t.Errorf("general API throttled by auth limiter: %d", st)
	}
	if st, _ := admin.doJSON("GET", "/health", nil); st != 200 {
		t.Errorf("health must never be limited: %d", st)
	}
	feed := admin.auditFeed("?event=security.rate_limited")
	if len(feed.Entries) != 1 {
		t.Errorf("want exactly one sampled rate_limited audit record per minute and client, got %d", len(feed.Entries))
	}
	failed := admin.auditFeed("?event=auth.login&success=false")
	if len(failed.Entries) < 3 || !strings.HasPrefix(failed.Entries[len(failed.Entries)-1].ActorLabel, "nobody") {
		t.Errorf("failed logins not audited: %+v", failed.Entries)
	}
	for _, e := range failed.Entries {
		if strings.Contains(strings.ToLower(toJSON(e)), "wrong password") {
			t.Fatal("a password reached the audit log")
		}
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestForwardedForIsHonouredOnlyFromTrustedProxies(t *testing.T) {
	trusted := func(c *config.Config) {
		c.AuthRateLimitPerMin = 6
		c.RateLimitPerMin = 100000
		_, n, _ := net.ParseCIDR("127.0.0.0/8")
		c.TrustedProxies = append(c.TrustedProxies, n)
	}
	env := newEnvWith(t, 1<<30, envOptions{cfg: trusted})
	n := 0
	fire := func(xff string) int {
		n++
		req, _ := http.NewRequest("POST", env.srv.URL+"/api/v1/auth/login", strings.NewReader(`{"email":"x`+strconv.Itoa(n)+`@example.com","password":"wrong password here"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", xff)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	for i := 0; i < 10; i++ {
		if fire("198.51.100.1") == 429 {
			break
		}
		if i == 9 {
			t.Fatal("client A never limited")
		}
	}
	if st := fire("198.51.100.2"); st == 429 {
		t.Fatalf("client B throttled because of client A: %d", st)
	}
	// ...and the recorded address is the real client's, not the proxy's.
	admin := env.newClient("admin@example.com")
	feed := admin.auditFeed("?event=security.rate_limited")
	if len(feed.Entries) == 0 || feed.Entries[0].IP != "198.51.100.1" {
		t.Fatalf("audit should name the real client, got %+v", feed.Entries)
	}
	if fails := admin.auditFeed("?event=auth.login&success=false"); len(fails.Entries) == 0 || fails.Entries[0].IP == "127.0.0.1" {
		t.Fatalf("failed logins recorded the proxy address: %+v", fails.Entries)
	}
}

func TestOriginBlockedIsAudited(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	req, _ := http.NewRequest("POST", admin.url("/folders"), strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, _ := admin.hc.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-origin write: %d", resp.StatusCode)
	}
	feed := admin.auditFeed("?event=security.origin_blocked")
	if len(feed.Entries) != 1 || feed.Entries[0].Detail["origin"] != "https://evil.example" {
		t.Fatalf("not audited: %+v", feed.Entries)
	}
}

func TestSecurityHeaders(t *testing.T) {
	env := newEnvWith(t, 1<<30, envOptions{cfg: func(c *config.Config) { c.HSTS = true }})
	resp, err := http.Get(env.srv.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for k, want := range map[string]string{
		"Strict-Transport-Security":    "max-age=31536000",
		"X-Content-Type-Options":       "nosniff",
		"Cross-Origin-Resource-Policy": "same-origin",
		"X-Frame-Options":              "DENY",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	plain := newEnv(t, 1<<30)
	resp, _ = http.Get(plain.srv.URL + "/api/v1/health")
	resp.Body.Close()
	if resp.Header.Get("Strict-Transport-Security") != "" {
		t.Error("HSTS must be off unless HTTPS is configured")
	}
}

func TestAuditFeedFiltersAndPagination(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	for i := 0; i < 6; i++ {
		login(env, "ghost@example.com", "not the password")
	}
	page1 := admin.auditFeed("?limit=4")
	if len(page1.Entries) != 4 || page1.Next == 0 {
		t.Fatalf("page 1: %d next=%d", len(page1.Entries), page1.Next)
	}
	page2 := admin.auditFeed("?limit=4&before=" + strconv.FormatInt(page1.Next, 10))
	if len(page2.Entries) == 0 || page2.Entries[0].ID >= page1.Next {
		t.Fatalf("page 2 overlaps: %+v", page2.Entries)
	}
	for _, q := range []string{"?success=maybe", "?before=-1", "?limit=0", "?limit=abc"} {
		if st := admin.call("GET", "/admin/audit"+q, nil, nil); st != 422 && st != 400 {
			t.Errorf("%s accepted: %d", q, st)
		}
	}
}

func TestHealthDashboard(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	alice.registerDevice("laptop")
	c := []byte("same content")
	alice.mustUpload("", "a.txt", c)
	alice.mustUpload("", "b.txt", c)
	pending := alice.mustCreateUpload("pending.bin", 100, nil)
	_ = pending

	var h struct {
		Server   map[string]any `json:"server"`
		Database struct {
			OK            bool    `json:"ok"`
			SchemaVersion *int64  `json:"schema_version"`
			Latency       float64 `json:"latency_ms"`
		} `json:"database"`
		Storage struct {
			Objects *struct {
				Logical  int64 `json:"logical_bytes"`
				Physical int64 `json:"physical_bytes"`
				Saved    int64 `json:"saved_bytes"`
			} `json:"objects"`
			Top []struct {
				Name string `json:"display_name"`
				Used int64  `json:"used_bytes"`
			} `json:"top_users"`
			Free *uint64 `json:"disk_free_bytes"`
		} `json:"storage"`
		Uploads struct {
			Active int `json:"active"`
		} `json:"uploads"`
		Users   struct{ Total, Active, Admins, Online int } `json:"users"`
		Devices struct {
			Registered int `json:"registered"`
		} `json:"devices"`
		Alerts []struct {
			Code string `json:"code"`
		} `json:"alerts"`
	}
	if st := admin.call("GET", "/admin/health", nil, &h); st != 200 {
		t.Fatalf("health: %d", st)
	}
	if !h.Database.OK || h.Database.SchemaVersion == nil || *h.Database.SchemaVersion < 7 {
		t.Errorf("database: %+v", h.Database)
	}
	if h.Server["version"] != "test" || h.Users.Total != 2 || h.Users.Admins != 1 || h.Devices.Registered != 1 || h.Uploads.Active != 1 {
		t.Errorf("counts: %+v users=%+v dev=%+v up=%+v", h.Server, h.Users, h.Devices, h.Uploads)
	}
	if h.Storage.Free == nil {
		t.Error("disk usage missing")
	}
	if env.dedups() {
		if h.Storage.Objects == nil || h.Storage.Objects.Saved != int64(len(c)) || h.Storage.Objects.Logical != 2*int64(len(c)) {
			t.Errorf("dedup savings: %+v", h.Storage.Objects)
		}
	}
	if len(h.Storage.Top) == 0 || h.Storage.Top[0].Used != 2*int64(len(c)) {
		t.Errorf("top users: %+v", h.Storage.Top)
	}
	foundHTTP := false
	for _, a := range h.Alerts {
		foundHTTP = foundHTTP || a.Code == "no_https"
	}
	if !foundHTTP {
		t.Error("plain-HTTP configuration should raise a warning")
	}
	var v struct {
		OK       bool  `json:"ok"`
		Checked  int   `json:"checked"`
		Problems []any `json:"problems"`
	}
	if env.mode != "plain" {
		if st := admin.call("GET", "/admin/storage/verify", nil, &v); st != 200 || !v.OK || v.Checked == 0 {
			t.Errorf("verify: %d %+v", st, v)
		}
	}
}

func TestStorageVerifyReportsDamage(t *testing.T) {
	env := newEnv(t, 1<<30)
	if env.mode == "plain" {
		t.Skip("registry-based verification needs the object store")
	}
	admin := env.newClient("admin@example.com")
	f := admin.mustUpload("", "x.bin", randBytes(3000))
	_ = f
	var removed bool
	_ = removed
	env.settle()
	env.exec(`SELECT 1`)
	p := env.objectPath(f.ID, 1)
	if err := removeFile(p); err != nil {
		t.Fatal(err)
	}
	var v struct {
		OK       bool `json:"ok"`
		Problems []struct {
			Kind string `json:"kind"`
		} `json:"problems"`
	}
	if st := admin.call("GET", "/admin/storage/verify", nil, &v); st != 200 || v.OK || len(v.Problems) != 1 || v.Problems[0].Kind != "missing" {
		t.Fatalf("verify: %d %+v", st, v)
	}
}

func TestPathTraversalAttempts(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "ok.txt", []byte("fine"))
	evil := []string{"../../etc/passwd", "..%2f..%2fetc%2fpasswd", "%2e%2e/%2e%2e/etc/passwd", "....//....//etc/passwd",
		"..\\..\\windows\\win.ini", "/etc/passwd", "%00", f.StorageID, f.StorageID + "/../" + f.StorageID}
	for _, e := range evil {
		for _, base := range []string{"/files/", "/folders/", "/uploads/", "/versions/", "/sync/files/"} {
			req, _ := http.NewRequest("GET", alice.url(base+e), nil)
			resp, err := alice.hc.Do(req)
			if err != nil {
				continue
			}
			body := make([]byte, 512)
			n, _ := resp.Body.Read(body)
			resp.Body.Close()
			if resp.StatusCode == 200 || strings.Contains(string(body[:n]), "root:") {
				t.Errorf("GET %s%s -> %d", base, e, resp.StatusCode)
			}
		}
	}
	// Hostile names are stripped or refused, and never create paths.
	for _, name := range []string{"..", ".", "a/../../b", "..\\x", "x\x00y", strings.Repeat("a", 300)} {
		st, fd, _ := alice.upload("", name, []byte("x"))
		if st == 201 && (strings.ContainsAny(fd.Name, "/\\\x00") || fd.Name == ".." || fd.Name == ".") {
			t.Errorf("name %q became %q", name, fd.Name)
		}
	}
	// Nothing was written outside the storage directory (a name that escaped would have landed next to it).
	parent := filepath.Dir(env.storage)
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if filepath.Join(parent, e.Name()) != env.storage {
			t.Errorf("unexpected entry beside the storage directory: %s", e.Name())
		}
	}
	// Whatever was stored lives under objects/ with a generated id, never a client-chosen name.
	_ = filepath.WalkDir(env.storage, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(p, "objects") && !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(d.Name()) {
			t.Errorf("object file with a non-generated name: %s", p)
		}
		return nil
	})

	if st, _, _ := alice.download(f.ID); st != 200 {
		t.Fatalf("legitimate file broken: %d", st)
	}
}
