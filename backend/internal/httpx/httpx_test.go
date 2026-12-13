package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type errEnvelope struct {
	Error struct {
		Code      string            `json:"code"`
		Message   string            `json:"message"`
		Details   map[string]string `json:"details"`
		RequestID string            `json:"request_id"`
	} `json:"error"`
}

func TestHandlerRendersAppErrors(t *testing.T) {
	h := Chain(Handler(quietLog(), func(w http.ResponseWriter, r *http.Request) error {
		return apperror.Validation(map[string]string{"email": "bad"})
	}), RequestID)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d", rr.Code)
	}
	var body errEnvelope
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "validation_failed" || body.Error.Details["email"] != "bad" || body.Error.RequestID == "" {
		t.Fatalf("unexpected body: %s", rr.Body.String())
	}
}

func TestHandlerHidesInternalErrors(t *testing.T) {
	h := Handler(quietLog(), func(w http.ResponseWriter, r *http.Request) error {
		return errors.New("connection to 10.0.0.5 refused")
	})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "10.0.0.5") {
		t.Fatal("internal error leaked to client")
	}
}

func TestRecoverTurnsPanicInto500(t *testing.T) {
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("kaboom")
	}), RequestID, Recover(quietLog()))

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "kaboom") {
		t.Fatal("panic value leaked to client")
	}
}

func TestRequestIDPropagationAndSanitising(t *testing.T) {
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-ID", "abc-123")
	h.ServeHTTP(rr, req)
	if got := rr.Header().Get("X-Request-ID"); got != "abc-123" {
		t.Errorf("valid id not propagated: %q", got)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-ID", "bad id\r\nX-Evil: 1")
	h.ServeHTTP(rr, req)
	if got := rr.Header().Get("X-Request-ID"); got == "" || strings.ContainsAny(got, " \r\n") {
		t.Errorf("unsafe id accepted: %q", got)
	}
}

func TestOriginCheck(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := OriginCheck("http://localhost:3000", quietLog())(ok)

	cases := []struct {
		name, method, origin string
		want                 int
	}{
		{"GET any origin", http.MethodGet, "http://evil.example", http.StatusNoContent},
		{"POST allowed origin", http.MethodPost, "http://localhost:3000", http.StatusNoContent},
		{"POST no origin (curl)", http.MethodPost, "", http.StatusNoContent},
		{"POST foreign origin", http.MethodPost, "http://evil.example", http.StatusForbidden},
		{"DELETE foreign origin", http.MethodDelete, "http://evil.example", http.StatusForbidden},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d", rr.Code, tc.want)
			}
		})
	}
}

func TestOriginCheckAnyAllowsOnlyConfiguredOrigins(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := OriginCheckAny([]string{"https://cloud.example", "http://localhost:3000"}, quietLog())(ok)
	for _, tc := range []struct {
		origin string
		want   int
	}{
		{"https://cloud.example", http.StatusNoContent},
		{"http://localhost:3000", http.StatusNoContent},
		{"http://127.0.0.1:3000", http.StatusForbidden},
		{"https://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("Origin", tc.origin)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != tc.want {
			t.Errorf("origin %q: status = %d, want %d", tc.origin, rr.Code, tc.want)
		}
	}
}

func TestDecodeJSON(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	do := func(contentType, body string) (payload, error) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		var p payload
		err := DecodeJSON(httptest.NewRecorder(), req, &p)
		return p, err
	}

	if p, err := do("application/json; charset=utf-8", `{"name":"a"}`); err != nil || p.Name != "a" {
		t.Fatalf("valid body failed: %v %+v", err, p)
	}

	bad := []struct{ name, ct, body string }{
		{"no content type", "", `{"name":"a"}`},
		{"form content type", "application/x-www-form-urlencoded", `{"name":"a"}`},
		{"unknown field", "application/json", `{"name":"a","admin":true}`},
		{"trailing data", "application/json", `{"name":"a"}{"name":"b"}`},
		{"malformed", "application/json", `{"name":`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := do(tc.ct, tc.body); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestChainOrder(t *testing.T) {
	var order []string
	mk := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { order = append(order, "handler") }), mk("a"), mk("b"))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if strings.Join(order, ",") != "a,b,handler" {
		t.Fatalf("order = %v", order)
	}
}
