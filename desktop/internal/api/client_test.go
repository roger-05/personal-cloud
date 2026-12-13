package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func newTestClient(t *testing.T, h http.Handler) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	hc, tcfg, err := NewHTTPClient("")
	if err != nil {
		t.Fatal(err)
	}
	return New(srv.URL, "pcd_token", hc, tcfg)
}

func TestServerErrorsCarryTheirCodeAndAreNotTransient(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		io.WriteString(w, `{"error":{"code":"version_conflict","message":"changed","details":{"current_version":"4"}}}`)
	}))
	_, _, err := c.PutContent(context.Background(), "id", 1, "sha", strings.NewReader("x"), 1, nil)
	if !IsCode(err, "version_conflict") || !IsStatus(err, 409) {
		t.Fatalf("err = %v", err)
	}
	var ae *Error
	if !errors.As(err, &ae) || ae.Details["current_version"] != "4" {
		t.Errorf("details lost: %+v", ae)
	}
	if IsTransient(err) {
		t.Error("a 409 says nothing about reachability")
	}
}

func TestTransientClassification(t *testing.T) {
	for status, want := range map[int]bool{502: true, 503: true, 504: true, 429: true, 408: true, 500: false, 404: false, 401: false, 422: false} {
		if got := IsTransient(&Error{Status: status}); got != want {
			t.Errorf("HTTP %d transient = %v, want %v", status, got, want)
		}
	}
	if IsTransient(context.Canceled) {
		t.Error("a cancelled context is the caller giving up, not a network failure")
	}
	if !IsTransient(io.ErrUnexpectedEOF) {
		t.Error("a connection that broke mid-body is transient")
	}

	hc, tcfg, _ := NewHTTPClient("")
	c := New("http://127.0.0.1:1", "t", hc, tcfg)
	if _, err := c.Info(context.Background()); !IsTransient(err) {
		t.Errorf("connection refused must be transient: %v", err)
	}
}

func TestDownloadResumesOnlyWhileTheContentIsUnchanged(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 5000)
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	var current atomic.Value
	current.Store(data)
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := current.Load().([]byte)
		s := sha256.Sum256(d)
		w.Header().Set("ETag", `"`+hex.EncodeToString(s[:])+`"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(d))
	}))
	ctx := context.Background()

	body, resumed, size, err := c.Download(ctx, "id", 0, sha)
	if err != nil || resumed || size != int64(len(data)) {
		t.Fatalf("full: resumed=%v size=%d err=%v", resumed, size, err)
	}
	got, _ := io.ReadAll(body)
	body.Close()
	if !bytes.Equal(got, data) {
		t.Fatal("full content differs")
	}

	body, resumed, size, err = c.Download(ctx, "id", 30000, sha)
	if err != nil || !resumed || size != int64(len(data)) {
		t.Fatalf("resume: resumed=%v size=%d err=%v", resumed, size, err)
	}
	tail, _ := io.ReadAll(body)
	body.Close()
	if !bytes.Equal(tail, data[30000:]) {
		t.Fatal("resumed tail differs")
	}

	// The file changed: the server must not hand out a tail of the NEW content.
	current.Store([]byte("brand new content"))
	body, resumed, _, err = c.Download(ctx, "id", 30000, sha)
	if err != nil || resumed {
		t.Fatalf("stale resume: resumed=%v err=%v (must restart from zero)", resumed, err)
	}
	all, _ := io.ReadAll(body)
	body.Close()
	if string(all) != "brand new content" {
		t.Errorf("got %q", all)
	}
}

func TestAStalledDownloadIsCutOffAndReportedAsTransient(t *testing.T) {
	release := make(chan struct{})
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer close(release)
	c.IdleTimeout = 300 * time.Millisecond
	body, _, _, err := c.Download(context.Background(), "id", 0, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	start := time.Now()
	_, err = io.ReadAll(body)
	if err == nil || !IsTransient(err) {
		t.Fatalf("stall must be a transient error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("stall detection took %v", time.Since(start))
	}
}

func TestValidateServerURL(t *testing.T) {
	ok := map[string]string{
		"https://cloud.example.com":        "https://cloud.example.com",
		"https://cloud.example.com/":       "https://cloud.example.com",
		"http://localhost:8080":            "http://localhost:8080",
		"http://127.0.0.1:8080/":           "http://127.0.0.1:8080",
		"  https://cloud.example.com:8443": "https://cloud.example.com:8443",
	}
	for in, want := range ok {
		got, err := ValidateServerURL(in, false)
		if err != nil || got != want {
			t.Errorf("%q -> %q, %v (want %q)", in, got, err, want)
		}
	}
	for _, in := range []string{"", "cloud.example.com", "ftp://x", "http://192.168.1.10:8080", "http://cloud.example.com", "https://"} {
		if _, err := ValidateServerURL(in, false); err == nil {
			t.Errorf("%q must be refused", in)
		}
	}
	if _, err := ValidateServerURL("http://192.168.1.10:8080", true); err != nil {
		t.Errorf("--allow-insecure must permit it: %v", err)
	}
}

func TestWatchReconnectsAndReportsStateAndStopsOnRevokedToken(t *testing.T) {
	var connects atomic.Int32
	up := websocket.Upgrader{}
	mode := atomic.Int32{}
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 1 {
			http.Error(w, `{"error":{"code":"unauthenticated"}}`, 401)
			return
		}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		n := connects.Add(1)
		conn.WriteJSON(map[string]any{"type": "hello", "cursor": n})
		conn.WriteJSON(map[string]any{"type": "changed", "cursor": n + 100})
		conn.Close() // the server goes away; the client must come back
	}))

	var events atomic.Int32
	var ups, downs atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- c.Watch(ctx, func(Event) { events.Add(1) }, func(up bool) {
			if up {
				ups.Add(1)
			} else {
				downs.Add(1)
			}
		})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for connects.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if connects.Load() < 3 || events.Load() < 6 || ups.Load() < 3 || downs.Load() < 2 {
		t.Fatalf("connects=%d events=%d up=%d down=%d", connects.Load(), events.Load(), ups.Load(), downs.Load())
	}
	mode.Store(1)
	select {
	case err := <-done:
		if !IsStatus(err, 401) {
			t.Errorf("Watch ended with %v, want a 401 error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Watch kept retrying a revoked token forever")
	}
}

// Real deployments are HTTPS.
func TestWebSocketConnectsOverTLSEvenAfterHTTPRequestsEnabledHTTP2(t *testing.T) {
	up := websocket.Upgrader{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/sync/ws" {
			conn, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.WriteJSON(map[string]any{"type": "hello", "cursor": 7})
			time.Sleep(300 * time.Millisecond)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cursor":7}`))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, tcfg, err := NewHTTPClient(caFile)
	if err != nil {
		t.Fatal(err)
	}
	c := New(srv.URL, "pcd_token", hc, tcfg)

	if _, err := c.Info(context.Background()); err != nil {
		t.Fatalf("https request with the private CA: %v", err)
	}
	got := make(chan Event, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		_ = c.Watch(ctx, func(e Event) {
			select {
			case got <- e:
			default:
			}
		}, func(bool) {})
	}()
	select {
	case ev := <-got:
		if ev.Type != "hello" || ev.Cursor != 7 {
			t.Errorf("event: %+v", ev)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the WebSocket never connected over TLS")
	}

	// And a certificate the client was not told to trust is refused (never skipped).
	hc2, tcfg2, _ := NewHTTPClient("")
	if _, err := New(srv.URL, "t", hc2, tcfg2).Info(context.Background()); err == nil {
		t.Error("an untrusted certificate must be rejected")
	}
}
