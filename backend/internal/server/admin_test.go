package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type connDTO struct {
	Status         string     `json:"status"`
	LastSeenAt     *time.Time `json:"last_seen_at"`
	ActiveSessions int        `json:"active_sessions"`
	OpenSessions   int        `json:"open_sessions"`
	ActiveDevices  int        `json:"active_devices"`
	Devices        int        `json:"devices"`
}

type adminUserDTO struct {
	ID             string     `json:"id"`
	Email          string     `json:"email"`
	DisplayName    string     `json:"display_name"`
	Role           string     `json:"role"`
	IsActive       bool       `json:"is_active"`
	Connection     connDTO    `json:"connection"`
	LastActivityAt *time.Time `json:"last_activity_at"`
	Storage        struct {
		Used    int64 `json:"used_bytes"`
		Limit   int64 `json:"limit_bytes"`
		Files   int64 `json:"file_count"`
		Folders int64 `json:"folder_count"`
	} `json:"storage"`
}

func (c *client) adminUsers() map[string]adminUserDTO {
	c.t.Helper()
	var out struct {
		Users []adminUserDTO `json:"users"`
	}
	if st := c.call("GET", "/admin/users", nil, &out); st != 200 {
		c.t.Fatalf("admin users: %d", st)
	}
	m := map[string]adminUserDTO{}
	for _, u := range out.Users {
		m[u.ID] = u
	}
	return m
}

type auditEntry struct {
	ID          int64   `json:"id"`
	Event       string  `json:"event"`
	ItemName    string  `json:"item_name"`
	ActorID     *string `json:"actor_id"`
	ActorName   *string `json:"actor_name"`
	AdminAction bool    `json:"admin_action"`
	OwnerID     string  `json:"owner_id"`
}

func (c *client) audit(query string) ([]auditEntry, int64) {
	c.t.Helper()
	var out struct {
		Entries    []auditEntry `json:"entries"`
		NextBefore int64        `json:"next_before"`
	}
	if st := c.call("GET", "/admin/activity?"+query, nil, &out); st != 200 {
		c.t.Fatalf("admin activity %q: %d", query, st)
	}
	return out.Entries, out.NextBefore
}

func (c *client) feed(query string) []auditEntry {
	c.t.Helper()
	var out struct {
		Entries []auditEntry `json:"entries"`
	}
	if st := c.call("GET", "/activity?"+query, nil, &out); st != 200 {
		c.t.Fatalf("activity: %d", st)
	}
	return out.Entries
}

func find(es []auditEntry, event string) *auditEntry {
	for i := range es {
		if es[i].Event == event {
			return &es[i]
		}
	}
	return nil
}

// login signs the same account in again, as a second browser or phone would.
func (e *testEnv) login(email string) *client {
	e.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &client{t: e.t, env: e, hc: &http.Client{Jar: jar, Timeout: time.Minute}, mail: email}
	st, body := c.doJSON("POST", "/auth/login", map[string]string{"email": email, "password": "correct horse battery staple"})
	if st != http.StatusOK {
		e.t.Fatalf("login %s: %d %s", email, st, body)
	}
	return c
}

func (e *testEnv) sessionSeen(userID string) time.Time {
	e.t.Helper()
	var ts time.Time
	err := e.pool.QueryRow(context.Background(),
		`SELECT last_seen_at FROM sessions WHERE user_id = $1::uuid ORDER BY created_at LIMIT 1`, userID).Scan(&ts)
	if err != nil {
		e.t.Fatal(err)
	}
	return ts
}

func TestAdminSeesEveryUserWithStatusStorageAndActivity(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	alice.mustUpload("", "a.bin", make([]byte, 1000))
	alice.mustMkdir("", "d")

	st, raw := admin.doJSON("GET", "/admin/users", nil)
	if st != 200 {
		t.Fatalf("list: %d %s", st, raw)
	}
	if s := string(raw); strings.Contains(s, "password") || strings.Contains(s, "argon") {
		t.Errorf("the user list exposes credentials: %s", s)
	}
	users := admin.adminUsers()
	if len(users) != 3 {
		t.Fatalf("users: %+v", users)
	}
	a := users[alice.ID]
	if a.Email != "alice@example.com" || a.Role != "user" || !a.IsActive || users[admin.ID].Role != "admin" {
		t.Errorf("identity fields: %+v", a)
	}
	if a.Storage.Used != 1000 || a.Storage.Files != 1 || a.Storage.Folders != 1 || a.Storage.Limit != 1<<30 {
		t.Errorf("alice's storage: %+v", a.Storage)
	}
	if b := users[bob.ID]; b.Storage.Used != 0 || b.Storage.Files != 0 || b.Storage.Limit != 1<<30 {
		t.Errorf("a user with no files must still report a limit: %+v", b.Storage)
	}
	if a.LastActivityAt == nil {
		t.Error("alice has activity but last_activity_at is empty")
	}
	if users[bob.ID].LastActivityAt != nil {
		t.Errorf("bob has done nothing: %v", users[bob.ID].LastActivityAt)
	}
	for _, u := range users {
		if u.Connection.Status != "connected" && u.Connection.Status != "disconnected" {
			t.Errorf("status of %s: %q", u.Email, u.Connection.Status)
		}
	}
}

func TestAdminUserDetailListsSessionsDevicesAndRecentActivity(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	alice.mustUpload("", "a.txt", []byte("a"))
	alice.registerDevice("alice laptop")

	var out struct {
		User     adminUserDTO `json:"user"`
		Sessions []struct {
			ID     string `json:"id"`
			Active bool   `json:"active"`
		} `json:"sessions"`
		Devices []struct {
			Name   string `json:"name"`
			Active bool   `json:"active"`
		} `json:"devices"`
		Recent []auditEntry `json:"recent_activity"`
	}
	st, raw := admin.doJSON("GET", "/admin/users/"+alice.ID, nil)
	if st != 200 {
		t.Fatalf("detail: %d %s", st, raw)
	}
	_ = json.Unmarshal(raw, &out)
	if out.User.ID != alice.ID || len(out.Sessions) != 1 || !out.Sessions[0].Active {
		t.Errorf("detail: %+v", out)
	}
	if len(out.Devices) != 1 || out.Devices[0].Name != "alice laptop" || out.Devices[0].Active {
		t.Errorf("a registered device with no open socket is not active: %+v", out.Devices)
	}
	if find(out.Recent, "file.uploaded") == nil {
		t.Errorf("recent activity: %+v", out.Recent)
	}
	// Session secrets never leave the server.
	for _, bad := range []string{"token", "hash"} {
		if strings.Contains(strings.ToLower(string(raw)), bad) {
			t.Errorf("the detail response mentions %q: %s", bad, raw)
		}
	}
	for _, id := range []string{"nope", "00000000-0000-0000-0000-000000000000"} {
		if st, _, _ := admin.get("/admin/users/" + id); st != 404 {
			t.Errorf("detail of %q: %d", id, st)
		}
	}
}

func TestActivityRecordsWhoActedAndFlagsAdministrativeActions(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	f := alice.mustUpload("", "plan.txt", []byte("plan"))

	// Bob reads alice's file only because she shared her folders with him; the administrator has no such access, so cannot touch it.
	if st, _ := alice.doJSON("POST", "/share/all", map[string]any{"user_ids": []string{bob.ID}}); st != 204 {
		t.Fatal("share all")
	}
	if st, _, _ := bob.download(f.ID); st != 200 {
		t.Fatal("download")
	}
	if st, _ := admin.doJSON("PATCH", "/files/"+f.ID, map[string]any{"name": "plan-v2.txt"}); st != 404 {
		t.Fatal("admin rename must be refused")
	}
	if st, _ := admin.doJSON("DELETE", "/files/"+f.ID, nil); st != 404 {
		t.Fatal("admin delete must be refused")
	}
	if st, _, _ := admin.get("/admin/users/" + bob.ID); st != 200 {
		t.Fatal("detail")
	}
	if st, _, _ := admin.get("/admin/users/" + admin.ID); st != 200 {
		t.Fatal("self detail")
	}

	mine := alice.feed("limit=100")
	if e := find(mine, "file.uploaded"); e == nil || e.ActorID != nil || e.AdminAction {
		t.Errorf("her own upload must carry no actor: %+v", e)
	}
	e := find(mine, "file.downloaded")
	if e == nil || e.ActorID == nil || *e.ActorID != bob.ID || e.ActorName == nil || e.AdminAction {
		t.Fatalf("a download by another user must name them, without the admin flag: %+v", e)
	}
	for _, ev := range []string{"file.renamed", "file.trashed"} {
		if find(mine, ev) != nil {
			t.Errorf("%s: the administrator changed alice's file", ev)
		}
	}

	// The administrator's audit view: only administrative actions on request.
	adminOnly, _ := admin.audit("admin_only=true&limit=100")
	for _, x := range adminOnly {
		if !x.AdminAction {
			t.Errorf("admin_only returned an unflagged entry: %+v", x)
		}
	}
	for _, ev := range []string{"admin.user_viewed"} {
		if find(adminOnly, ev) == nil {
			t.Errorf("admin_only is missing %s: %+v", ev, adminOnly)
		}
	}
	if find(adminOnly, "file.downloaded") != nil || find(adminOnly, "file.uploaded") != nil {
		t.Errorf("ordinary activity must not appear as administrative: %+v", adminOnly)
	}
	// Viewing bob's page is recorded against bob; viewing your own is not.
	views := 0
	for _, x := range adminOnly {
		if x.Event == "admin.user_viewed" {
			views++
			if x.OwnerID != bob.ID {
				t.Errorf("view recorded against the wrong user: %+v", x)
			}
		}
	}
	if views != 1 {
		t.Errorf("expected exactly one recorded view, got %d", views)
	}

	if es, _ := admin.audit("user_id=" + bob.ID + "&limit=100"); find(es, "file.downloaded") == nil {
		t.Errorf("filter by actor: %+v", es)
	}
	if es, _ := admin.audit("type=admin&limit=100"); len(es) != 1 || es[0].Event != "admin.user_viewed" {
		t.Errorf("filter by type: %+v", es)
	}
	page1, next := admin.audit("limit=2")
	if len(page1) != 2 || next == 0 {
		t.Fatalf("paging: %+v next=%d", page1, next)
	}
	page2, _ := admin.audit("limit=2&before=" + itoa(int(next)))
	if len(page2) == 0 || page2[0].ID >= page1[1].ID {
		t.Errorf("page 2 must continue after page 1: %+v", page2)
	}
	for _, q := range []string{"limit=0", "limit=x", "before=-1", "type=bogus", "admin_only=maybe", "user_id=nope"} {
		if st, _, _ := admin.get("/admin/activity?" + q); st != 422 && st != 400 {
			t.Errorf("bad query %q accepted: %d", q, st)
		}
	}

	if st, _, _ := bob.get("/files/" + f.ID + "/activity"); st != 404 && st != 403 {
		t.Errorf("bob reading a trashed file's history: %d", st)
	}
	env.settle()
}

func statusOf(admin *client, id string) connDTO {
	admin.t.Helper()
	return admin.adminUsers()[id].Connection
}

func TestConnectionStatusFollowsWebSessions(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")

	if c := statusOf(admin, alice.ID); c.Status != "connected" || c.ActiveSessions != 1 || c.LastSeenAt == nil {
		t.Fatalf("after login: %+v", c)
	}

	env.exec(`UPDATE sessions SET last_seen_at = now() - interval '10 minutes' WHERE user_id = $1::uuid`, alice.ID)
	c := statusOf(admin, alice.ID)
	if c.Status != "disconnected" || c.ActiveSessions != 0 || c.OpenSessions != 1 {
		t.Fatalf("after the heartbeat went stale: %+v", c)
	}
	if c.LastSeenAt == nil {
		t.Error("a disconnected user should still show when they were last seen")
	}

	if st, _, _ := alice.get("/storage/usage"); st != 200 {
		t.Fatal("request")
	}
	if c := statusOf(admin, alice.ID); c.Status != "connected" {
		t.Fatalf("after a request: %+v", c)
	}

	// Heartbeat writes are throttled: a burst of requests must not rewrite the row each time.
	env.exec(`UPDATE sessions SET last_seen_at = now() - interval '5 seconds' WHERE user_id = $1::uuid`, alice.ID)
	before := env.sessionSeen(alice.ID)
	for i := 0; i < 5; i++ {
		alice.get("/storage/usage")
	}
	if after := env.sessionSeen(alice.ID); !after.Equal(before) {
		t.Errorf("heartbeat was written within its throttle window: %v -> %v", before, after)
	}

	phone := env.login("alice@example.com")
	env.exec(`UPDATE sessions SET last_seen_at = now() - interval '10 minutes'
	          WHERE user_id = $1::uuid AND id = (SELECT id FROM sessions WHERE user_id = $1::uuid ORDER BY created_at LIMIT 1)`, alice.ID)
	c = statusOf(admin, alice.ID)
	if c.Status != "connected" || c.OpenSessions != 2 || c.ActiveSessions != 1 {
		t.Fatalf("one stale and one fresh session: %+v", c)
	}

	// Expired session: not counted even though it was seen a moment ago, and it can no longer be used.
	env.exec(`UPDATE sessions SET expires_at = now() - interval '1 second' WHERE user_id = $1::uuid`, alice.ID)
	c = statusOf(admin, alice.ID)
	if c.Status != "disconnected" || c.OpenSessions != 0 {
		t.Fatalf("after expiry: %+v", c)
	}
	if st, _, _ := alice.get("/storage/usage"); st != 401 {
		t.Errorf("an expired session still works: %d", st)
	}
	if st, _, _ := phone.get("/storage/usage"); st != 401 {
		t.Errorf("an expired second session still works: %d", st)
	}
}

func TestLogoutAndDisabledAccountsDisconnectImmediately(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	if statusOf(admin, alice.ID).Status != "connected" || statusOf(admin, bob.ID).Status != "connected" {
		t.Fatal("both should be connected")
	}

	if st, _ := alice.doJSON("POST", "/auth/logout", nil); st != 204 && st != 200 {
		t.Fatalf("logout: %d", st)
	}
	if c := statusOf(admin, alice.ID); c.Status != "disconnected" || c.OpenSessions != 0 {
		t.Errorf("after logout: %+v", c)
	}

	env.exec(`UPDATE users SET is_active = false WHERE id = $1::uuid`, bob.ID)
	if c := statusOf(admin, bob.ID); c.Status != "disconnected" {
		t.Errorf("disabled account: %+v", c)
	}
	if st, _, _ := bob.get("/storage/usage"); st != 401 {
		t.Errorf("a disabled account still works: %d", st)
	}

	env.exec(`UPDATE users SET is_active = true WHERE id = $1::uuid`, bob.ID)
	bob.get("/storage/usage")
	if c := statusOf(admin, bob.ID); c.Status != "connected" {
		t.Errorf("re-enabled account: %+v", c)
	}
}

func waitStatus(t *testing.T, admin *client, id, want string) connDTO {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c := statusOf(admin, id)
		if c.Status == want {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("status never became %q: %+v", want, c)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitDevices(t *testing.T, admin *client, id string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c := statusOf(admin, id)
		if c.ActiveDevices == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("active devices never became %d: %+v", want, c)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestConnectionStatusFollowsDesktopSockets(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("alice laptop")
	tabletDev := alice.registerDevice("alice tablet")

	// Only the web session so far; end it, as if she closed the browser.
	alice.doJSON("POST", "/auth/logout", nil)
	waitStatus(t, admin, alice.ID, "disconnected")

	conn, _, err := dialSync(t, env, dev.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := waitStatus(t, admin, alice.ID, "connected")
	if c.ActiveDevices != 1 || c.ActiveSessions != 0 || c.Devices != 2 {
		t.Errorf("device presence: %+v", c)
	}
	// ...and the per-device view agrees: of her two registered devices, only the one holding a socket is active.
	var detail struct {
		Devices []struct {
			Name   string `json:"name"`
			Active bool   `json:"active"`
		} `json:"devices"`
	}
	if st := admin.call("GET", "/admin/users/"+alice.ID, nil, &detail); st != 200 || len(detail.Devices) != 2 {
		t.Fatalf("device detail: %d %+v", st, detail)
	}
	for _, d := range detail.Devices {
		if d.Active != (d.Name == "alice laptop") {
			t.Errorf("device %q active=%v", d.Name, d.Active)
		}
	}

	// Clean shutdown: the client says goodbye and is gone at once, not after a timeout.
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	conn.Close()
	waitStatus(t, admin, alice.ID, "disconnected")

	conn, _, err = dialSync(t, env, dev.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, admin, alice.ID, "connected")
	_ = conn.UnderlyingConn().Close()
	waitStatus(t, admin, alice.ID, "disconnected")

	// Two devices at once count as two; both must drop to disconnect.
	laptop, _, _ := dialSync(t, env, dev.token, nil)
	tablet, _, _ := dialSync(t, env, tabletDev.token, nil)
	waitDevices(t, admin, alice.ID, 2)
	laptop.Close()
	waitDevices(t, admin, alice.ID, 1)
	if c := statusOf(admin, alice.ID); c.Status != "connected" {
		t.Errorf("one device left, must still be connected: %+v", c)
	}
	tablet.Close()
	waitStatus(t, admin, alice.ID, "disconnected")
}
