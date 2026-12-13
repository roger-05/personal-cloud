package server

import "testing"

func TestSetupStatusAndAdminCreateUser(t *testing.T) {
	env := newEnv(t, 1<<30)
	var st struct {
		NeedsSetup bool `json:"needs_setup"`
	}
	anon := env.anonymous()
	if code := anon.call("GET", "/setup", nil, &st); code != 200 || !st.NeedsSetup {
		t.Fatalf("empty server: %d %+v", code, st)
	}
	admin := env.newClient("admin@example.com")
	if code := anon.call("GET", "/setup", nil, &st); code != 200 || st.NeedsSetup {
		t.Fatalf("after first account: %d %+v", code, st)
	}
	body := map[string]string{"email": "new@example.com", "display_name": "New", "password": "correct horse battery staple"}
	if code := admin.call("POST", "/admin/users", body, nil); code != 201 {
		t.Fatalf("admin create: %d", code)
	}
	if code := admin.call("POST", "/admin/users", body, nil); code != 409 {
		t.Fatalf("duplicate: %d", code)
	}
	user := env.newClient("plain@example.com")
	body["email"] = "other@example.com"
	if code := user.call("POST", "/admin/users", body, nil); code != 403 {
		t.Fatalf("non-admin create: %d", code)
	}
	if code := anon.call("POST", "/admin/users", body, nil); code != 401 {
		t.Fatalf("anonymous create: %d", code)
	}
}
