package server

import "testing"

func TestPasswordResetIntegration(t *testing.T) {
	env := newEnv(t, 1<<30)
	const oldPW, newPW = "correct horse battery staple", "a brand new passphrase"
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	dev := alice.registerDevice("laptop")
	anon := env.anonymous()

	ask := func(email string) {
		t.Helper()
		if st, b := anon.doJSON("POST", "/auth/password-reset-request", map[string]string{"email": email}); st != 202 {
			t.Fatalf("request for %s: %d %s", email, st, b)
		}
	}
	ask("nobody@example.com")
	ask("alice@example.com")
	ask("alice@example.com")

	var list struct {
		Requests []struct {
			UserID string `json:"user_id"`
		} `json:"requests"`
	}
	if st := admin.call("GET", "/admin/password-resets", nil, &list); st != 200 || len(list.Requests) != 1 {
		t.Fatalf("list: %d %+v", st, list)
	}
	id := list.Requests[0].UserID
	issue := "/admin/users/" + id + "/temporary-password"
	if st, _ := alice.doJSON("POST", issue, nil); st != 403 {
		t.Fatalf("a regular user issued a temporary password: %d", st)
	}
	generate := func() string {
		t.Helper()
		var out struct {
			Temp string `json:"temporary_password"`
		}
		if st := admin.call("POST", issue, nil, &out); st != 200 || len(out.Temp) != 19 {
			t.Fatalf("issue: %d %q", st, out.Temp)
		}
		return out.Temp
	}
	reset := func(temp, next string) int {
		st, _ := anon.doJSON("POST", "/auth/reset-password", map[string]string{"email": "alice@example.com", "temporary_password": temp, "new_password": next})
		return st
	}

	// Expired.
	temp := generate()
	env.exec(`UPDATE password_resets SET expires_at = now() - interval '1 second'`)
	if st := reset(temp, newPW); st != 401 {
		t.Fatalf("expired temporary password: %d", st)
	}

	// A new one replaces the old, gets through a lockout, and does not sign anyone in.
	for range 6 {
		login(env, "alice@example.com", "wrong wrong wrong")
	}
	if st, _, _ := login(env, "alice@example.com", oldPW); st != 429 {
		t.Fatalf("account not locked: %d", st)
	}
	temp = generate()
	if st, b, _ := login(env, "alice@example.com", temp); st != 403 || errCode([]byte(b)) != "password_change_required" {
		t.Fatalf("login with temporary password: %d %s", st, b)
	}
	if st, _ := alice.doJSON("GET", "/auth/me", nil); st != 200 {
		t.Errorf("issuing a temporary password ended a session: %d", st)
	}
	if st := reset(temp, temp); st != 422 {
		t.Errorf("temporary password reused as the new one: %d", st)
	}
	if st := reset(temp, newPW); st != 200 {
		t.Fatalf("reset: %d", st)
	}
	if st := reset(temp, "yet another passphrase"); st != 401 {
		t.Errorf("temporary password worked twice: %d", st)
	}
	if st, _ := alice.doJSON("GET", "/auth/me", nil); st != 401 {
		t.Errorf("old session survived: %d", st)
	}
	if st, _, _ := dev.req("GET", "/changes?cursor=0", nil, nil); st != 401 {
		t.Errorf("desktop device survived: %d", st)
	}
	if st, _, _ := login(env, "alice@example.com", oldPW); st != 401 {
		t.Errorf("old password still works: %d", st)
	}
	if st, _, _ := login(env, "alice@example.com", newPW); st != 200 {
		t.Errorf("new password does not work: %d", st)
	}

	// Remembering the password cancels a request.
	ask("alice@example.com")
	login(env, "alice@example.com", newPW)
	if admin.call("GET", "/admin/password-resets", nil, &list); len(list.Requests) != 0 {
		t.Errorf("request not cleared by sign-in: %+v", list)
	}
}
