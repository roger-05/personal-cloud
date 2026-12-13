package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/personal-cloud/personal-cloud/backend/internal/config"
)

type pinger struct{ err error }

func (p pinger) Ping(context.Context) error { return p.err }

func newTestHandler(p pinger) http.Handler {
	return New(Deps{
		Config:  config.Config{AppOrigin: "http://localhost:3000", CookieSecure: true},
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Pinger:  p,
		Version: "test",
	})
}

func TestHealthEndpoints(t *testing.T) {
	h := newTestHandler(pinger{})

	for _, path := range []string{"/api/v1/health", "/api/v1/health/ready"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusOK {
			t.Errorf("%s: status = %d", path, rr.Code)
		}
		if rr.Header().Get("X-Request-ID") == "" {
			t.Errorf("%s: missing X-Request-ID", path)
		}
		if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing security headers", path)
		}
	}

	rr := httptest.NewRecorder()
	newTestHandler(pinger{err: errors.New("down")}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/health/ready", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("ready with dead DB: status = %d", rr.Code)
	}
}

func TestUnknownRouteReturnsJSON404(t *testing.T) {
	rr := httptest.NewRecorder()
	newTestHandler(pinger{}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/nope", nil))

	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rr.Code)
	}
	if !strings.HasPrefix(rr.Header().Get("Content-Type"), "application/json") || !strings.Contains(rr.Body.String(), `"not_found"`) {
		t.Fatalf("expected JSON error envelope, got %q %q", rr.Header().Get("Content-Type"), rr.Body.String())
	}
}

func TestProtectedRoutesRequireAuthentication(t *testing.T) {
	// Auth service is nil on purpose: requests without a cookie must be rejected before the service is ever touched.
	h := newTestHandler(pinger{})
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/admin/users"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", path, rr.Code)
		}
	}
}
