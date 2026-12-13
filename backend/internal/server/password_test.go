package server

import (
	"net/http"
	"testing"
)

func TestChangePasswordIntegration(t *testing.T) {
	env := newEnv(t, 1<<30)
	const oldPW, newPW = "correct horse battery staple", "a brand new passphrase"
	alice := env.newClient("alice@example.com")
	phone := env.login("alice@example.com")
	dev := alice.registerDevice("laptop")
	bob := env.newClient("bob@example.com")

	// An attacker holding a stolen session still has to know the current password.
	if st, b := alice.doJSON("POST", "/auth/change-password", map[string]string{"current_password": "guess-guess-guess", "new_password": newPW}); st != 422 {
		t.Fatalf("wrong current password: %d %s", st, b)
	}

	var out struct {
		Others int `json:"other_sessions_ended"`
	}
	if st := alice.call("POST", "/auth/change-password", map[string]string{"current_password": oldPW, "new_password": newPW}, &out); st != http.StatusOK {
		t.Fatalf("change: %d", st)
	}
	if out.Others != 1 {
		t.Errorf("other sessions ended = %d, want 1", out.Others)
	}
	if st, _ := alice.doJSON("GET", "/auth/me", nil); st != 200 {
		t.Errorf("the browser that changed the password was signed out: %d", st)
	}
	if st, _ := phone.doJSON("GET", "/auth/me", nil); st != 401 {
		t.Errorf("another browser stayed signed in: %d", st)
	}
	if st, _, _ := dev.req("GET", "/changes?cursor=0", nil, nil); st != 200 {
		t.Errorf("desktop device was signed out by a password change: %d", st)
	}
	if st, _ := bob.doJSON("GET", "/auth/me", nil); st != 200 {
		t.Errorf("another user's session was affected: %d", st)
	}
	if st, _, _ := login(env, "alice@example.com", oldPW); st != 401 {
		t.Errorf("old password still works: %d", st)
	}
	if st, _, _ := login(env, "alice@example.com", newPW); st != 200 {
		t.Errorf("new password does not work: %d", st)
	}
	var me struct {
		User struct {
			Name string `json:"display_name"`
		} `json:"user"`
	}
	if st := alice.call("PATCH", "/auth/me", map[string]string{"display_name": "Alice A."}, nil); st != 200 {
		t.Errorf("rename: %d", st)
	}
	if st := alice.call("GET", "/auth/me", nil, &me); st != 200 || me.User.Name != "Alice A." {
		t.Errorf("name not saved: %d %+v", st, me)
	}
	if st, _ := env.anonymous().doJSON("POST", "/auth/change-password", map[string]string{"current_password": newPW, "new_password": oldPW}); st != 401 {
		t.Errorf("anonymous change-password: %d", st)
	}
}
