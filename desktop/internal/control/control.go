// Package control is the local interface between the `pcsync` command line and a running synchronization daemon: a small HTTP API on...

package control

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/personal-cloud/personal-cloud/desktop/internal/engine"
	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

type info struct {
	Addr  string `json:"addr"`
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

func infoPath(dir string) string { return filepath.Join(dir, "control.json") }

// Server serves the control API.
type Server struct {
	dir   string
	token string
	srv   *http.Server
}

func Start(dir string, eng *engine.Engine, stop func()) (*Server, error) {
	if c, err := Dial(dir); err == nil {
		if _, err := c.Status(); err == nil {
			return nil, fmt.Errorf("another pcsync is already running for this configuration (pid %d)", c.pid)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tok := make([]byte, 24)
	_, _ = rand.Read(tok)
	s := &Server{dir: dir, token: hex.EncodeToString(tok)}

	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, code int, err error) {
		write(w, code, map[string]string{"error": err.Error()})
	}
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) { write(w, 200, eng.Status()) })
	mux.HandleFunc("POST /pause", func(w http.ResponseWriter, r *http.Request) { eng.Pause(); write(w, 200, eng.Status()) })
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) { eng.Resume(); write(w, 200, eng.Status()) })
	mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
		eng.SyncNow(r.URL.Query().Get("deep") == "1")
		write(w, 202, map[string]string{"status": "started"})
	})
	mux.HandleFunc("GET /conflicts", func(w http.ResponseWriter, r *http.Request) {
		cs, err := eng.Conflicts(r.URL.Query().Get("all") != "1")
		if err != nil {
			fail(w, 500, err)
			return
		}
		if cs == nil {
			cs = []state.Conflict{}
		}
		write(w, 200, cs)
	})
	mux.HandleFunc("POST /conflicts/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		var body struct {
			Action string `json:"action"`
		}
		if err != nil || json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body) != nil {
			fail(w, 400, errors.New("bad request"))
			return
		}
		if err := eng.ResolveConflict(id, body.Action); err != nil {
			fail(w, 409, err)
			return
		}
		write(w, 200, map[string]string{"status": "resolved"})
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		write(w, 202, map[string]string{"status": "stopping"})
		go stop()
	})

	auth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 || r.Header.Get("Origin") != "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	s.srv = &http.Server{Handler: auth(mux), ReadHeaderTimeout: 5 * time.Second}
	b, _ := json.Marshal(info{Addr: ln.Addr().String(), Token: s.token, PID: os.Getpid()})
	if err := os.MkdirAll(dir, 0o700); err != nil {
		ln.Close()
		return nil, err
	}
	if err := os.WriteFile(infoPath(dir), b, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	_ = os.Remove(infoPath(s.dir))
}

// ErrNotRunning means no daemon answers for this configuration.
var ErrNotRunning = errors.New("pcsync is not running (start it with `pcsync run`)")

// Client talks to a running daemon.
type Client struct {
	addr, token string
	pid         int
	hc          *http.Client
}

// Dial reads the published address.
func Dial(dir string) (*Client, error) {
	b, err := os.ReadFile(infoPath(dir))
	if err != nil {
		return nil, ErrNotRunning
	}
	var i info
	if json.Unmarshal(b, &i) != nil || i.Addr == "" {
		return nil, ErrNotRunning
	}
	return &Client{addr: i.Addr, token: i.Token, pid: i.PID, hc: &http.Client{Timeout: 30 * time.Second}}, nil
}

func (c *Client) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://"+c.addr+path, body)
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return ErrNotRunning
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return errors.New(e.Error)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (c *Client) Status() (engine.Status, error) {
	var s engine.Status
	return s, c.do("GET", "/status", nil, &s)
}
func (c *Client) Pause() error  { return c.do("POST", "/pause", nil, nil) }
func (c *Client) Resume() error { return c.do("POST", "/resume", nil, nil) }
func (c *Client) Sync(deep bool) error {
	q := "/sync"
	if deep {
		q += "?deep=1"
	}
	return c.do("POST", q, nil, nil)
}
func (c *Client) Stop() error { return c.do("POST", "/stop", nil, nil) }
func (c *Client) Conflicts(all bool) ([]state.Conflict, error) {
	var cs []state.Conflict
	q := "/conflicts"
	if all {
		q += "?all=1"
	}
	return cs, c.do("GET", q, nil, &cs)
}
func (c *Client) Resolve(id int64, action string) error {
	return c.do("POST", fmt.Sprintf("/conflicts/%d/resolve", id), map[string]string{"action": action}, nil)
}
