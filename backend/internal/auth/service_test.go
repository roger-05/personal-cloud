package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/user"
)

const goodPassword = "a-long-enough-passphrase"

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestService(t *testing.T, open bool) (*Service, *fakeStore, *testClock) {
	t.Helper()
	store := newFakeStore()
	svc, err := NewService(store, NewHasher(testParams), Config{SessionTTL: 24 * time.Hour, RegistrationOpen: open})
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	svc.clock = clock.Now
	return svc, store, clock
}

func mustRegister(t *testing.T, svc *Service, email string) user.User {
	t.Helper()
	u, err := svc.Register(context.Background(), RegisterInput{Email: email, DisplayName: "Test User", Password: goodPassword})
	if err != nil {
		t.Fatalf("register %s: %v", email, err)
	}
	return u
}

func requireCode(t *testing.T, err error, status int, code string) *apperror.Error {
	t.Helper()
	var ae *apperror.Error
	if !errors.As(err, &ae) {
		t.Fatalf("expected *apperror.Error, got %T: %v", err, err)
	}
	if ae.Status != status || ae.Code != code {
		t.Fatalf("got %d/%s, want %d/%s", ae.Status, ae.Code, status, code)
	}
	return ae
}

func TestRegisterFirstUserIsAdminOthersAreNot(t *testing.T) {
	svc, _, _ := newTestService(t, true)

	first := mustRegister(t, svc, "owner@example.com")
	second := mustRegister(t, svc, "guest@example.com")

	if first.Role != user.RoleAdmin {
		t.Errorf("first user role = %q, want admin", first.Role)
	}
	if second.Role != user.RoleUser {
		t.Errorf("second user role = %q, want user", second.Role)
	}
}

func TestRegisterStoresArgon2idHashNeverPlaintext(t *testing.T) {
	svc, store, _ := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")

	stored := store.users[u.ID].PasswordHash
	if !strings.HasPrefix(stored, "$argon2id$") {
		t.Fatalf("stored hash is not argon2id: %q", stored)
	}
	if strings.Contains(stored, goodPassword) {
		t.Fatal("password stored in plaintext")
	}
}

func TestRegisterNormalisesEmail(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	u, err := svc.Register(context.Background(), RegisterInput{Email: "  Owner@Example.COM ", DisplayName: " Ada ", Password: goodPassword})
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != "owner@example.com" || u.DisplayName != "Ada" {
		t.Errorf("not normalised: %+v", u)
	}
}

func TestRegisterDuplicateEmailIsCaseInsensitive(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")

	_, err := svc.Register(context.Background(), RegisterInput{Email: "OWNER@example.com", DisplayName: "Dup", Password: goodPassword})
	requireCode(t, err, 409, "email_taken")
}

func TestRegisterValidation(t *testing.T) {
	svc, store, _ := newTestService(t, true)

	cases := []struct {
		name  string
		in    RegisterInput
		field string
	}{
		{"empty email", RegisterInput{"", "N", goodPassword}, "email"},
		{"no at sign", RegisterInput{"not-an-email", "N", goodPassword}, "email"},
		{"display name form", RegisterInput{"Bob <bob@example.com>", "N", goodPassword}, "email"},
		{"email with space", RegisterInput{"a b@example.com", "N", goodPassword}, "email"},
		{"email too long", RegisterInput{strings.Repeat("a", 250) + "@x.io", "N", goodPassword}, "email"},
		{"empty name", RegisterInput{"a@example.com", "   ", goodPassword}, "display_name"},
		{"name too long", RegisterInput{"a@example.com", strings.Repeat("n", 101), goodPassword}, "display_name"},
		{"name control chars", RegisterInput{"a@example.com", "bad\x00name", goodPassword}, "display_name"},
		{"short password", RegisterInput{"a@example.com", "N", "short"}, "password"},
		{"nine char password", RegisterInput{"a@example.com", "N", "123456789"}, "password"},
		{"password too long", RegisterInput{"a@example.com", "N", strings.Repeat("p", 129)}, "password"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Register(context.Background(), tc.in)
			ae := requireCode(t, err, 422, "validation_failed")
			if _, ok := ae.Details[tc.field]; !ok {
				t.Errorf("expected a %q field error, got %v", tc.field, ae.Details)
			}
		})
	}
	if len(store.users) != 0 {
		t.Errorf("invalid registrations created %d users", len(store.users))
	}
}

func TestRegisterAcceptsUnicodePasswordCountedInRunes(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	// 10 runes but 30 bytes: must be accepted.
	_, err := svc.Register(context.Background(), RegisterInput{Email: "u@example.com", DisplayName: "U", Password: strings.Repeat("语", 10)})
	if err != nil {
		t.Fatalf("10-rune password rejected: %v", err)
	}
}

func TestRegistrationClosedStillAllowsFirstAdmin(t *testing.T) {
	svc, _, _ := newTestService(t, false)

	first := mustRegister(t, svc, "owner@example.com")
	if first.Role != user.RoleAdmin {
		t.Fatalf("bootstrap user should be admin, got %q", first.Role)
	}

	_, err := svc.Register(context.Background(), RegisterInput{Email: "late@example.com", DisplayName: "Late", Password: goodPassword})
	requireCode(t, err, 403, "registration_closed")
}

func TestLoginSuccessCreatesSession(t *testing.T) {
	svc, store, clock := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")

	res, err := svc.Login(context.Background(), LoginInput{Email: " OWNER@example.com", Password: goodPassword}, ClientMeta{UserAgent: "ua", IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Token == "" || len(res.Token) < 40 {
		t.Errorf("token looks too short: %q", res.Token)
	}
	if want := clock.Now().Add(24 * time.Hour); !res.ExpiresAt.Equal(want) {
		t.Errorf("expires = %v, want %v", res.ExpiresAt, want)
	}
	if store.sessionCount() != 1 {
		t.Errorf("sessions = %d", store.sessionCount())
	}
}

func TestSessionTokenIsNotStoredRaw(t *testing.T) {
	svc, store, _ := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")
	res, err := svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	for key, sess := range store.sessions {
		if strings.Contains(key, res.Token) || strings.Contains(string(sess.TokenHash), res.Token) {
			t.Fatal("raw session token found in store")
		}
		if len(sess.TokenHash) != 32 {
			t.Errorf("token hash length = %d, want 32", len(sess.TokenHash))
		}
	}
}

func TestLoginFailuresAreIndistinguishable(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")

	_, errWrong := svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: "wrong-password-1"}, ClientMeta{})
	_, errUnknown := svc.Login(context.Background(), LoginInput{Email: "nobody@example.com", Password: "wrong-password-1"}, ClientMeta{})

	a := requireCode(t, errWrong, 401, "invalid_credentials")
	b := requireCode(t, errUnknown, 401, "invalid_credentials")
	if a.Message != b.Message {
		t.Errorf("messages differ and could enable account enumeration: %q vs %q", a.Message, b.Message)
	}
}

func TestLoginValidation(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	_, err := svc.Login(context.Background(), LoginInput{}, ClientMeta{})
	ae := requireCode(t, err, 422, "validation_failed")
	if ae.Details["email"] == "" || ae.Details["password"] == "" {
		t.Errorf("details = %v", ae.Details)
	}
}

func TestLoginDisabledAccount(t *testing.T) {
	svc, store, _ := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")
	store.setActive(u.ID, false)

	_, err := svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})
	requireCode(t, err, 403, "account_disabled")

	_, err = svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: "wrong-password-1"}, ClientMeta{})
	requireCode(t, err, 401, "invalid_credentials") // wrong password must not reveal the disabled state
}

func TestLoginRateLimitAfterRepeatedFailures(t *testing.T) {
	svc, _, clock := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")
	bad := LoginInput{Email: "owner@example.com", Password: "wrong-password-1"}

	for i := 0; i < loginMaxFailures; i++ {
		_, err := svc.Login(context.Background(), bad, ClientMeta{})
		requireCode(t, err, 401, "invalid_credentials")
	}

	_, err := svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})
	requireCode(t, err, 429, "too_many_attempts")

	mustRegister(t, svc, "other@example.com")
	if _, err := svc.Login(context.Background(), LoginInput{Email: "other@example.com", Password: goodPassword}, ClientMeta{}); err != nil {
		t.Errorf("unrelated account locked out: %v", err)
	}

	clock.Advance(loginWindow + time.Second)
	if _, err := svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{}); err != nil {
		t.Errorf("login should work after window: %v", err)
	}
}

func TestSuccessfulLoginResetsFailureCounter(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")
	bad := LoginInput{Email: "owner@example.com", Password: "wrong-password-1"}

	for round := 0; round < 3; round++ {
		for i := 0; i < loginMaxFailures-1; i++ {
			svc.Login(context.Background(), bad, ClientMeta{})
		}
		if _, err := svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{}); err != nil {
			t.Fatalf("round %d: unexpected lockout: %v", round, err)
		}
	}
}

func TestAuthenticateLogoutAndExpiry(t *testing.T) {
	svc, _, clock := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")
	ctx := context.Background()

	res, err := svc.Login(ctx, LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}

	u, err := svc.Authenticate(ctx, res.Token)
	if err != nil || u.Email != "owner@example.com" {
		t.Fatalf("authenticate: %v %+v", err, u)
	}
	if u.PasswordHash != "" {
		t.Error("authenticated user must not carry the password hash")
	}

	if _, err := svc.Authenticate(ctx, ""); err == nil {
		t.Error("empty token accepted")
	}
	if _, err := svc.Authenticate(ctx, "not-a-real-token"); err == nil {
		t.Error("garbage token accepted")
	}

	if err := svc.Logout(ctx, res.Token); err != nil {
		t.Fatal(err)
	}
	if err := svc.Logout(ctx, res.Token); err != nil {
		t.Fatalf("second logout should be a no-op: %v", err)
	}
	_, err = svc.Authenticate(ctx, res.Token)
	requireCode(t, err, 401, "unauthenticated")

	res2, _ := svc.Login(ctx, LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})
	clock.Advance(24*time.Hour + time.Second)
	_, err = svc.Authenticate(ctx, res2.Token)
	requireCode(t, err, 401, "unauthenticated")
}

func TestDisabledUserSessionStopsWorking(t *testing.T) {
	svc, store, _ := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")
	res, _ := svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})

	store.setActive(u.ID, false)
	_, err := svc.Authenticate(context.Background(), res.Token)
	requireCode(t, err, 401, "unauthenticated")
}

func TestPurgeExpiredSessions(t *testing.T) {
	svc, store, clock := newTestService(t, true)
	mustRegister(t, svc, "owner@example.com")
	svc.Login(context.Background(), LoginInput{Email: "owner@example.com", Password: goodPassword}, ClientMeta{})

	clock.Advance(25 * time.Hour)
	n, err := svc.PurgeExpiredSessions(context.Background())
	if err != nil || n != 1 || store.sessionCount() != 0 {
		t.Fatalf("purged=%d err=%v remaining=%d", n, err, store.sessionCount())
	}
}

func TestNewServiceRejectsBadTTL(t *testing.T) {
	if _, err := NewService(newFakeStore(), NewHasher(testParams), Config{}); err == nil {
		t.Fatal("expected error for zero TTL")
	}
}

// Every authenticated request is a heartbeat (the basis of the admin's connection status), recorded through the store and not on failed...
func TestAuthenticateRecordsAHeartbeat(t *testing.T) {
	svc, store, clock := newTestService(t, true)
	ctx := context.Background()
	mustRegister(t, svc, "a@example.com")
	res, err := svc.Login(ctx, LoginInput{Email: "a@example.com", Password: goodPassword}, ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	token := res.Token
	if _, err := svc.Authenticate(ctx, "not-a-real-token"); err == nil {
		t.Fatal("a bad token authenticated")
	}
	if len(store.touched) != 0 {
		t.Fatalf("a failed authentication recorded a heartbeat: %v", store.touched)
	}
	if _, err := svc.Authenticate(ctx, token); err != nil {
		t.Fatal(err)
	}
	if len(store.touched) != 1 {
		t.Fatalf("no heartbeat recorded: %v", store.touched)
	}
	first := clock.now

	clock.Advance(sessionTouchEvery / 2)
	_, _ = svc.Authenticate(ctx, token)
	for _, ts := range store.touched {
		if !ts.Equal(first) {
			t.Errorf("heartbeat rewritten inside the throttle window: %v", ts)
		}
	}
	clock.Advance(sessionTouchEvery)
	_, _ = svc.Authenticate(ctx, token)
	for _, ts := range store.touched {
		if !ts.Equal(clock.now) {
			t.Errorf("heartbeat not refreshed after the throttle window: %v want %v", ts, clock.now)
		}
	}
}

func TestAdminCreatedAccountsBypassClosedRegistration(t *testing.T) {
	svc, _, _ := newTestService(t, false)
	ctx := context.Background()
	if needs, _ := svc.NeedsSetup(ctx); !needs {
		t.Fatal("empty server should need setup")
	}
	admin := mustRegister(t, svc, "admin@example.com")
	if admin.Role != user.RoleAdmin {
		t.Fatalf("first account role = %s", admin.Role)
	}
	if needs, _ := svc.NeedsSetup(ctx); needs {
		t.Fatal("server with a user must not need setup")
	}
	in := RegisterInput{Email: "bob@example.com", DisplayName: "Bob", Password: goodPassword}
	_, err := svc.Register(ctx, in)
	requireCode(t, err, 403, "registration_closed")
	u, err := svc.CreateByAdmin(ctx, in)
	if err != nil || u.Role != user.RoleUser {
		t.Fatalf("CreateByAdmin: %v role=%s", err, u.Role)
	}
}
