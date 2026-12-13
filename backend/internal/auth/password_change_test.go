package auth

import (
	"context"
	"net/http"
	"testing"
)

const newPassword = "another-long-passphrase"

func loginTok(t *testing.T, svc *Service, email, pw string) SessionResult {
	t.Helper()
	res, err := svc.Login(context.Background(), LoginInput{Email: email, Password: pw}, ClientMeta{})
	if err != nil {
		t.Fatalf("login %s: %v", email, err)
	}
	return res
}

func TestChangePasswordReplacesPasswordAndEndsSessions(t *testing.T) {
	svc, store, _ := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")
	a := loginTok(t, svc, "owner@example.com", goodPassword)
	b := loginTok(t, svc, "owner@example.com", goodPassword)
	cur := loginTok(t, svc, "owner@example.com", goodPassword) // the browser making the request
	other := mustRegister(t, svc, "other@example.com")
	otherSess := loginTok(t, svc, "other@example.com", goodPassword)

	res, others, err := svc.ChangePassword(context.Background(), u, goodPassword, newPassword, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if others != 2 {
		t.Errorf("other sessions ended = %d, want 2", others)
	}
	ctx := context.Background()
	for name, tok := range map[string]string{"a": a.Token, "b": b.Token} {
		if _, err := svc.Authenticate(ctx, tok); err == nil {
			t.Errorf("session %s survived a password change", name)
		}
	}
	if _, err := svc.Authenticate(ctx, cur.Token); err == nil {
		t.Error("the old token of the requesting browser survived")
	}
	if _, err := svc.Authenticate(ctx, res.Token); err != nil {
		t.Errorf("the fresh session for this browser does not work: %v", err)
	}
	if _, err := svc.Authenticate(ctx, otherSess.Token); err != nil {
		t.Errorf("someone else's session was ended: %v", err)
	}
	_, err = svc.Login(ctx, LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})
	requireCode(t, err, 401, "invalid_credentials")
	loginTok(t, svc, "owner@example.com", newPassword)
	loginTok(t, svc, other.Email, goodPassword)
	if h := store.users[u.ID].PasswordHash; h == "" || h == newPassword {
		t.Errorf("stored hash looks wrong: %q", h)
	}
}

func TestChangePasswordRejectsWrongCurrentPassword(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")
	_, _, err := svc.ChangePassword(context.Background(), u, "not-the-password", newPassword, ClientMeta{})
	ae := requireCode(t, err, 422, "validation_failed")
	if ae.Details["current_password"] == "" {
		t.Errorf("details = %v", ae.Details)
	}
	loginTok(t, svc, "owner@example.com", goodPassword)
}

func TestChangePasswordValidatesNewPassword(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")
	long := make([]byte, maxPasswordBytes+1)
	for i := range long {
		long[i] = 'x'
	}
	cases := map[string][2]string{
		"too short":     {goodPassword, "short"},
		"too long":      {goodPassword, string(long)},
		"same":          {goodPassword, goodPassword},
		"empty current": {"", newPassword},
		"empty new":     {goodPassword, ""},
		"giant current": {string(long), newPassword},
	}
	for name, c := range cases {
		_, _, err := svc.ChangePassword(context.Background(), u, c[0], c[1], ClientMeta{})
		requireCode(t, err, 422, "validation_failed")
		_ = name
	}
	loginTok(t, svc, "owner@example.com", goodPassword)
}

func TestChangePasswordFailuresAreRateLimitedPerAccount(t *testing.T) {
	svc, _, clock := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")
	other := mustRegister(t, svc, "other@example.com")

	for i := 0; i < loginMaxFailures; i++ {
		_, _, err := svc.ChangePassword(context.Background(), u, "wrong-password-1", newPassword, ClientMeta{})
		requireCode(t, err, 422, "validation_failed")
	}
	_, _, err := svc.ChangePassword(context.Background(), u, goodPassword, newPassword, ClientMeta{})
	requireCode(t, err, 429, "too_many_attempts")

	if _, _, err := svc.ChangePassword(context.Background(), other, goodPassword, newPassword, ClientMeta{}); err != nil {
		t.Errorf("unrelated account locked out: %v", err)
	}
	// Guessing the current password here must not lock the owner out of signing in.
	loginTok(t, svc, "owner@example.com", goodPassword)

	clock.Advance(loginWindow + 1)
	if _, _, err := svc.ChangePassword(context.Background(), u, goodPassword, newPassword, ClientMeta{}); err != nil {
		t.Errorf("should work after the window: %v", err)
	}
}

func TestChangePasswordHTTP(t *testing.T) {
	ts := newTestServer(t, true)
	reg := ts.do("POST", "/api/v1/auth/register", registerBody("owner@example.com"))
	old := sessionCookie(t, reg)
	body := `{"current_password":"` + goodPassword + `","new_password":"` + newPassword + `"}`

	if rr := ts.do("POST", "/api/v1/auth/change-password", body); rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", rr.Code)
	}
	bad := `{"current_password":"nope-nope-nope","new_password":"` + newPassword + `"}`
	rr := ts.do("POST", "/api/v1/auth/change-password", bad, old)
	if rr.Code != 422 || errorCode(t, rr) != "validation_failed" {
		t.Errorf("wrong current: %d %s", rr.Code, rr.Body.String())
	}
	if rr := ts.do("GET", "/api/v1/auth/me", "", old); rr.Code != 200 {
		t.Errorf("a failed attempt must not end the session: %d", rr.Code)
	}

	rr = ts.do("POST", "/api/v1/auth/change-password", body, old)
	if rr.Code != 200 {
		t.Fatalf("change: %d %s", rr.Code, rr.Body.String())
	}
	fresh := sessionCookie(t, rr)
	if fresh.Value == old.Value {
		t.Error("session token was not rotated")
	}
	if rr := ts.do("GET", "/api/v1/auth/me", "", old); rr.Code != 401 {
		t.Errorf("old session still valid: %d", rr.Code)
	}
	if rr := ts.do("GET", "/api/v1/auth/me", "", fresh); rr.Code != 200 {
		t.Errorf("new session invalid: %d", rr.Code)
	}
	if rr := ts.do("POST", "/api/v1/auth/login", `{"email":"owner@example.com","password":"`+newPassword+`"}`); rr.Code != 200 {
		t.Errorf("login with new password: %d", rr.Code)
	}
	if rr := ts.do("POST", "/api/v1/auth/login", `{"email":"owner@example.com","password":"`+goodPassword+`"}`); rr.Code != 401 {
		t.Errorf("login with old password: %d", rr.Code)
	}
}
