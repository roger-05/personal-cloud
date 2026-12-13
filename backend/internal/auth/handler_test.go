package auth

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/httpx"
)

const testCookie = "__Host-pc_session"

type testServer struct {
	handler http.Handler
	svc     *Service
	store   *fakeStore
}

func newTestServer(t *testing.T, registrationOpen bool) *testServer {
	t.Helper()
	svc, store, _ := newTestService(t, registrationOpen)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewHandler(svc, CookieConfig{Name: testCookie, Secure: true}, log)

	requireAuth := RequireAuth(svc, testCookie, log)
	requireAdmin := RequireAdmin(log)

	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/auth/register", httpx.Handler(log, h.Register))
	mux.Handle("POST /api/v1/auth/login", httpx.Handler(log, h.Login))
	mux.Handle("POST /api/v1/auth/logout", httpx.Handler(log, h.Logout))
	mux.Handle("GET /api/v1/auth/me", requireAuth(httpx.Handler(log, h.Me)))
	mux.Handle("PATCH /api/v1/auth/me", requireAuth(httpx.Handler(log, h.UpdateMe)))
	mux.Handle("POST /api/v1/auth/change-password", requireAuth(httpx.Handler(log, h.ChangePassword)))
	mux.Handle("GET /api/v1/admin/users", requireAuth(requireAdmin(httpx.Handler(log, h.AdminListUsers))))

	return &testServer{
		handler: httpx.Chain(mux, httpx.RequestID, httpx.OriginCheck("http://localhost:3000", log)),
		svc:     svc,
		store:   store,
	}
}

func (ts *testServer) do(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	ts.handler.ServeHTTP(rr, req)
	return rr
}

func sessionCookie(t *testing.T, rr *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rr.Result().Cookies() {
		if c.Name == testCookie {
			return c
		}
	}
	t.Fatalf("no %s cookie in response (status %d): %s", testCookie, rr.Code, rr.Body.String())
	return nil
}

func registerBody(email string) string {
	return `{"email":"` + email + `","display_name":"Test","password":"` + goodPassword + `"}`
}

func errorCode(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not the JSON error envelope: %v: %s", err, rr.Body.String())
	}
	return body.Error.Code
}

func TestRegisterSignsInWithSecureCookie(t *testing.T) {
	ts := newTestServer(t, true)

	rr := ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("owner@example.com"))
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}

	c := sessionCookie(t, rr)
	if !c.HttpOnly {
		t.Error("session cookie must be HttpOnly")
	}
	if !c.Secure {
		t.Error("session cookie must be Secure")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", c.SameSite)
	}
	if c.Path != "/" {
		t.Errorf("Path = %q, want / (required by the __Host- prefix)", c.Path)
	}
	if c.Domain != "" {
		t.Errorf("Domain = %q, must be empty for the __Host- prefix", c.Domain)
	}
	if c.MaxAge <= 0 || c.Value == "" {
		t.Errorf("cookie not populated: %+v", c)
	}

	// Response body must carry the user but never the password hash.
	body := rr.Body.String()
	if !strings.Contains(body, `"role":"admin"`) {
		t.Errorf("first user should be admin: %s", body)
	}
	for _, leaked := range []string{"argon2", "password", "hash"} {
		if strings.Contains(strings.ToLower(body), leaked) {
			t.Errorf("response leaks %q: %s", leaked, body)
		}
	}
}

func TestRegisterRejectsBadRequests(t *testing.T) {
	ts := newTestServer(t, true)

	cases := []struct {
		name, body string
		status     int
		code       string
	}{
		{"malformed json", `{"email":`, 400, "invalid_json"},
		{"unknown field (mass assignment)", `{"email":"a@example.com","display_name":"A","password":"` + goodPassword + `","role":"admin"}`, 400, "invalid_json"},
		{"validation", `{"email":"nope","display_name":"A","password":"short"}`, 422, "validation_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := ts.do(http.MethodPost, "/api/v1/auth/register", tc.body)
			if rr.Code != tc.status || errorCode(t, rr) != tc.code {
				t.Fatalf("got %d/%s, want %d/%s", rr.Code, errorCode(t, rr), tc.status, tc.code)
			}
			if len(rr.Result().Cookies()) != 0 {
				t.Error("failed registration must not set a cookie")
			}
		})
	}
}

func TestRequestsWithoutJSONContentTypeAreRejected(t *testing.T) {
	ts := newTestServer(t, true)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("email=a&password=b"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	ts.handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestCrossOriginPostIsRejected(t *testing.T) {
	ts := newTestServer(t, true)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(registerBody("a@example.com")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	rr := httptest.NewRecorder()
	ts.handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden || errorCode(t, rr) != "origin_not_allowed" {
		t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
	}
	if len(ts.store.users) != 0 {
		t.Error("cross-origin request must not create a user")
	}
}

func TestLoginMeLogoutFlow(t *testing.T) {
	ts := newTestServer(t, true)
	ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("owner@example.com"))

	rr := ts.do(http.MethodPost, "/api/v1/auth/login", `{"email":"owner@example.com","password":"`+goodPassword+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("login status = %d: %s", rr.Code, rr.Body.String())
	}
	cookie := sessionCookie(t, rr)

	rr = ts.do(http.MethodGet, "/api/v1/auth/me", "", cookie)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "owner@example.com") {
		t.Fatalf("me: %d %s", rr.Code, rr.Body.String())
	}

	rr = ts.do(http.MethodPost, "/api/v1/auth/logout", "", cookie)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d", rr.Code)
	}
	cleared := sessionCookie(t, rr)
	if cleared.MaxAge >= 0 || cleared.Value != "" || !cleared.HttpOnly || !cleared.Secure {
		t.Errorf("logout cookie not properly cleared: %+v", cleared)
	}

	// The old cookie value is now useless even if an attacker kept a copy.
	rr = ts.do(http.MethodGet, "/api/v1/auth/me", "", cookie)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("reused cookie after logout: status = %d", rr.Code)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	ts := newTestServer(t, true)
	ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("owner@example.com"))

	rr := ts.do(http.MethodPost, "/api/v1/auth/login", `{"email":"owner@example.com","password":"definitely-wrong"}`)
	if rr.Code != http.StatusUnauthorized || errorCode(t, rr) != "invalid_credentials" {
		t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
	}
	if len(rr.Result().Cookies()) != 0 {
		t.Error("failed login must not set a cookie")
	}
}

func TestLogoutWithoutSessionIsOK(t *testing.T) {
	ts := newTestServer(t, true)
	rr := ts.do(http.MethodPost, "/api/v1/auth/logout", "")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestRequireAuth(t *testing.T) {
	ts := newTestServer(t, true)

	t.Run("no cookie", func(t *testing.T) {
		rr := ts.do(http.MethodGet, "/api/v1/auth/me", "")
		if rr.Code != http.StatusUnauthorized || errorCode(t, rr) != "unauthenticated" {
			t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
		}
	})
	t.Run("forged cookie", func(t *testing.T) {
		rr := ts.do(http.MethodGet, "/api/v1/auth/me", "", &http.Cookie{Name: testCookie, Value: "forged-token-value"})
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rr.Code)
		}
	})
	t.Run("cookie under a different name is ignored", func(t *testing.T) {
		reg := ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("owner@example.com"))
		valid := sessionCookie(t, reg)
		rr := ts.do(http.MethodGet, "/api/v1/auth/me", "", &http.Cookie{Name: "pc_session", Value: valid.Value})
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rr.Code)
		}
	})
}

func TestExpiredSessionIsRejectedOverHTTP(t *testing.T) {
	ts := newTestServer(t, true)
	reg := ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("owner@example.com"))
	cookie := sessionCookie(t, reg)

	ts.svc.clock = func() time.Time { return time.Now().Add(48 * time.Hour) }
	rr := ts.do(http.MethodGet, "/api/v1/auth/me", "", cookie)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestAdminRoleEnforcement(t *testing.T) {
	ts := newTestServer(t, true)

	adminReg := ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("admin@example.com"))
	adminCookie := sessionCookie(t, adminReg)
	userReg := ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("user@example.com"))
	userCookie := sessionCookie(t, userReg)

	t.Run("anonymous gets 401", func(t *testing.T) {
		if rr := ts.do(http.MethodGet, "/api/v1/admin/users", ""); rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rr.Code)
		}
	})
	t.Run("regular user gets 403", func(t *testing.T) {
		rr := ts.do(http.MethodGet, "/api/v1/admin/users", "", userCookie)
		if rr.Code != http.StatusForbidden || errorCode(t, rr) != "forbidden" {
			t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
		}
	})
	t.Run("admin gets the user list without hashes", func(t *testing.T) {
		rr := ts.do(http.MethodGet, "/api/v1/admin/users", "", adminCookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
		}
		var body struct {
			Users []map[string]any `json:"users"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Users) != 2 {
			t.Fatalf("users = %d", len(body.Users))
		}
		for _, u := range body.Users {
			if _, has := u["password_hash"]; has {
				t.Error("password hash exposed in admin listing")
			}
		}
	})
}

func TestRegistrationDisabledOverHTTP(t *testing.T) {
	ts := newTestServer(t, false)

	if rr := ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("owner@example.com")); rr.Code != http.StatusCreated {
		t.Fatalf("bootstrap admin should still register: %d %s", rr.Code, rr.Body.String())
	}
	rr := ts.do(http.MethodPost, "/api/v1/auth/register", registerBody("late@example.com"))
	if rr.Code != http.StatusForbidden || errorCode(t, rr) != "registration_closed" {
		t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
	}
}
