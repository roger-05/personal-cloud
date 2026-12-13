package httpx

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSafePathHidesShareTokens(t *testing.T) {
	tok := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
	for in, want := range map[string]string{
		"/api/v1/public/shares/" + tok:              "/api/v1/public/shares/[token]",
		"/api/v1/public/shares/" + tok + "/content": "/api/v1/public/shares/[token]/content",
		"/api/v1/public/shares/" + tok + "/unlock":  "/api/v1/public/shares/[token]/unlock",
		"/api/v1/files/0000/content":                "/api/v1/files/0000/content",
		"/api/v1/shares/0000":                       "/api/v1/shares/0000",
	} {
		got := SafePath(in)
		if got != want || strings.Contains(got, tok) {
			t.Errorf("SafePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// WebSocket libraries type-assert http.Hijacker on the writer they are given; the access-log wrapper must therefore implement it itself.
func TestAccessLogWrapperAllowsConnectionHijacking(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hijacked := make(chan error, 1)
	srv := httptest.NewServer(AccessLog(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			hijacked <- errors.New("wrapped writer does not implement http.Hijacker")
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			hijacked <- err
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n\r\n")
		_ = rw.Flush()
		hijacked <- nil
	})))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err == nil {
		resp.Body.Close()
	}
	if herr := <-hijacked; herr != nil {
		t.Fatal(herr)
	}
}
