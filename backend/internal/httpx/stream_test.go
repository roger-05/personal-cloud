package httpx

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type slowBody struct {
	chunks int
	gap    time.Duration
	sent   int
}

func (s *slowBody) Read(p []byte) (int, error) {
	if s.sent >= s.chunks {
		return 0, io.EOF
	}
	if s.sent > 0 {
		time.Sleep(s.gap)
	}
	s.sent++
	return copy(p, "0123456789"), nil
}

func startServer(t *testing.T, readTimeout time.Duration, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadTimeout: readTimeout, WriteTimeout: readTimeout}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String()
}

func TestRollingReadBodyOutlivesServerReadTimeout(t *testing.T) {
	// Server ReadTimeout is 300ms; the upload takes ~1s but never stalls.
	url := startServer(t, 300*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := RollingReadBody(w, r.Body, 500*time.Millisecond)
		n, err := io.Copy(io.Discard, body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		ExtendWriteDeadline(w, time.Second)
		w.Write([]byte(strings.Repeat("x", int(n)%7+1)))
	}))
	resp, err := http.Post(url, "application/octet-stream", &slowBody{chunks: 6, gap: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
}

func TestRollingReadBodyStillCutsOffStalledClients(t *testing.T) {
	done := make(chan error, 1)
	url := startServer(t, 5*time.Second, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, RollingReadBody(w, r.Body, 250*time.Millisecond))
		done <- err
	}))
	go http.Post(url, "application/octet-stream", &slowBody{chunks: 2, gap: 2 * time.Second})
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled upload should have failed")
		}
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("expected a timeout error, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stalled upload was never cut off")
	}
}

func TestRollingResponseWriterOutlivesWriteTimeout(t *testing.T) {
	url := startServer(t, 300*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := RollingResponseWriter(w, time.Second)
		for i := 0; i < 6; i++ {
			rw.Write([]byte("chunk"))
			http.NewResponseController(w).Flush()
			time.Sleep(200 * time.Millisecond)
		}
	}))
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || len(b) != 30 {
		t.Fatalf("download cut short: %d bytes, err %v", len(b), err)
	}
}

func TestStreamHelpersTolerateRecorders(t *testing.T) {
	rr := httptest.NewRecorder()
	body := RollingReadBody(rr, io.NopCloser(strings.NewReader("abc")), time.Second)
	if b, err := io.ReadAll(body); err != nil || string(b) != "abc" {
		t.Fatalf("read: %q %v", b, err)
	}
	RollingResponseWriter(rr, time.Second).Write([]byte("ok"))
	ExtendWriteDeadline(rr, time.Second)
	if rr.Body.String() != "ok" {
		t.Fatal("write lost")
	}
}
