// Package e2e runs complete synchronization scenarios: real desktop engines against the real backend binary and a real PostgreSQL database.

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/desktop/internal/api"
	"github.com/personal-cloud/personal-cloud/desktop/internal/engine"
	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

var (
	serverBin string
	skipAll   string
)

func TestMain(m *testing.M) {
	code := 0
	func() {
		if os.Getenv("TEST_DATABASE_URL") == "" {
			skipAll = "TEST_DATABASE_URL not set"
		} else if _, err := exec.LookPath("psql"); err != nil {
			skipAll = "psql not found on PATH"
		}
		if skipAll == "" {
			dir, err := os.MkdirTemp("", "pcsync-e2e-bin")
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				code = 1
				return
			}
			defer os.RemoveAll(dir)
			backend := os.Getenv("PC_BACKEND_DIR")
			if backend == "" {
				backend = "../../backend"
			}
			serverBin = filepath.Join(dir, "server")
			cmd := exec.Command("go", "build", "-o", serverBin, "./cmd/server")
			cmd.Dir = backend
			cmd.Env = os.Environ()
			if out, err := cmd.CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "building the backend failed: %v\n%s", err, out)
				code = 1
				return
			}
		}
		code = m.Run()
	}()
	os.Exit(code)
}

func requireEnv(t *testing.T) {
	t.Helper()
	if skipAll != "" {
		t.Skip(skipAll)
	}
}

type server struct {
	t    *testing.T
	URL  string
	addr string
}

func psql(t *testing.T, dsn, sql string) {
	t.Helper()
	out, err := exec.Command("psql", dsn, "-v", "ON_ERROR_STOP=1", "-q", "-c", sql).CombinedOutput()
	if err != nil {
		t.Fatalf("psql %q: %v\n%s", sql, err, out)
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func startServer(t *testing.T) *server {
	t.Helper()
	requireEnv(t)
	admin := os.Getenv("TEST_DATABASE_URL")
	rnd := make([]byte, 4)
	_, _ = rand.Read(rnd)
	dbName := "pcsync_e2e_" + hex.EncodeToString(rnd)
	psql(t, admin, "CREATE DATABASE "+dbName)
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + dbName

	addr := freePort(t)
	storage := t.TempDir()
	cmd := exec.Command(serverBin)
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	cmd.Env = append(os.Environ(),
		"APP_ENV=development", "HTTP_ADDR="+addr, "DATABASE_URL="+u.String(), "STORAGE_DIR="+storage,
		"COOKIE_SECURE=false", "APP_ORIGIN=http://"+addr, "LOG_LEVEL=warn", "LOG_FORMAT=text",
		"ARGON2_MEMORY_KIB=19456", "ARGON2_ITERATIONS=2", "ARGON2_PARALLELISM=1", "USER_QUOTA=10GiB",
		// Every scenario registers and signs in fresh users from one address, far faster than the 20/min per-address login budget a real deployment...

		"AUTH_RATE_LIMIT_PER_MIN=0",
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		if t.Failed() {
			t.Logf("server log:\n%s", logs.String())
		}
		psql(t, admin, "DROP DATABASE IF EXISTS "+dbName+" WITH (FORCE)")
	})
	s := &server{t: t, URL: "http://" + addr, addr: addr}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			t.Fatalf("the server exited during start-up:\n%s", logs.String())
		default:
		}
		if resp, err := http.Get(s.URL + "/api/v1/health"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return s
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the server did not become healthy:\n%s", logs.String())
	return nil
}

type account struct {
	t        *testing.T
	srv      *server
	email    string
	password string
	web      *http.Client
}

func (s *server) register(email, password string) *account {
	s.t.Helper()
	jar, _ := cookiejar.New(nil)
	a := &account{t: s.t, srv: s, email: email, password: password, web: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
	if st, b := a.webCall("POST", "/auth/register", map[string]string{"email": email, "display_name": "Test", "password": password}, nil); st != 201 && st != 200 {
		s.t.Fatalf("register: %d %s", st, b)
	}
	if st, b := a.webCall("POST", "/auth/login", map[string]string{"email": email, "password": password}, nil); st != 200 {
		s.t.Fatalf("login: %d %s", st, b)
	}
	return a
}

func (a *account) webCall(method, path string, in, out any) (int, []byte) {
	a.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, a.srv.URL+"/api/v1"+path, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+a.srv.addr)
	resp, err := a.web.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil {
		_ = json.Unmarshal(b, out)
	}
	return resp.StatusCode, b
}

func (a *account) serverTree(via string) map[string]string {
	a.t.Helper()
	tree, _ := a.serverEntries(via)
	return tree
}

func (a *account) serverEntries(via string) (map[string]string, map[string]string) {
	a.t.Helper()
	hc, tcfg, _ := api.NewHTTPClient("")
	_, token, err := api.Login(context.Background(), hc, via, a.email, a.password, "inspector", "test", "test")
	if err != nil {
		a.t.Fatal(err)
	}
	cl := api.New(via, token, hc, tcfg)
	type node struct {
		parent, name, sha string
		dir               bool
	}
	nodes := map[string]node{}
	after := ""
	for {
		p, err := cl.Tree(context.Background(), after, 1000)
		if err != nil {
			a.t.Fatal(err)
		}
		for _, e := range p.Entries {
			n := node{name: e.Name, sha: e.SHA256, dir: e.Kind == "folder"}
			if e.ParentID != nil {
				n.parent = *e.ParentID
			}
			nodes[e.ID] = n
		}
		if p.NextAfter == "" {
			break
		}
		after = p.NextAfter
	}
	var pathOf func(id string) string
	pathOf = func(id string) string {
		n := nodes[id]
		if n.parent == "" {
			return n.name
		}
		return pathOf(n.parent) + "/" + n.name
	}
	out, ids := map[string]string{}, map[string]string{}
	for id, n := range nodes {
		p := pathOf(id)
		out[p], ids[p] = n.sha, id
	}
	_ = cl.Logout(context.Background())
	return out, ids
}

type proxy struct {
	ln       net.Listener
	target   string
	mu       sync.Mutex
	down     bool
	conns    map[net.Conn]struct{}
	cutUp    int64 // client->server: cut a connection after this many bytes (0 = off)
	cutDown  int64
	cutsLeft int
	Cuts     atomic.Int32

	BytesDown atomic.Int64
}

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: target, conns: map[net.Conn]struct{}{}}
	go p.serve()
	t.Cleanup(func() { ln.Close(); p.killAll() })
	return p
}

func (p *proxy) URL() string { return "http://" + p.ln.Addr().String() }

func (p *proxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		down := p.down
		if !down {
			p.conns[c] = struct{}{}
		}
		p.mu.Unlock()
		if down {
			c.Close()
			continue
		}
		go p.handle(c)
	}
}

func (p *proxy) handle(c net.Conn) {
	up, err := net.Dial("tcp", p.target)
	if err != nil {
		c.Close()
		return
	}
	p.mu.Lock()
	p.conns[up] = struct{}{}
	cutUp, cutDown := int64(0), int64(0)
	if p.cutsLeft > 0 {
		p.cutsLeft--
		cutUp, cutDown = p.cutUp, p.cutDown
	}
	p.mu.Unlock()
	var once sync.Once
	closeBoth := func() {
		once.Do(func() {
			c.Close()
			up.Close()
			p.mu.Lock()
			delete(p.conns, c)
			delete(p.conns, up)
			p.mu.Unlock()
		})
	}
	pipe := func(dst, src net.Conn, limit int64, counter *atomic.Int64) {
		defer closeBoth()
		buf := make([]byte, 16<<10)
		var n int64
		for {
			k, err := src.Read(buf)
			if k > 0 {
				if limit > 0 && n+int64(k) > limit {
					k = int(limit - n)
					_, _ = dst.Write(buf[:k])
					if counter != nil {
						counter.Add(int64(k))
					}
					p.Cuts.Add(1)
					return
				}
				if _, werr := dst.Write(buf[:k]); werr != nil {
					return
				}
				if counter != nil {
					counter.Add(int64(k))
				}
				n += int64(k)
			}
			if err != nil {
				return
			}
		}
	}
	go pipe(up, c, cutUp, nil)
	pipe(c, up, cutDown, &p.BytesDown)
}

func (p *proxy) killAll() {
	p.mu.Lock()
	cs := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		cs = append(cs, c)
	}
	p.mu.Unlock()
	for _, c := range cs {
		c.Close()
	}
}

func (p *proxy) Down() {
	p.mu.Lock()
	p.down = true
	p.mu.Unlock()
	p.killAll()
}

func (p *proxy) Up() { p.mu.Lock(); p.down = false; p.mu.Unlock() }

func (p *proxy) CutNext(n int, afterUpload, afterDownload int64) {
	p.mu.Lock()
	p.cutsLeft, p.cutUp, p.cutDown = n, afterUpload, afterDownload
	p.mu.Unlock()
}

type tuning struct {
	poll         time.Duration
	rescan       time.Duration
	deep         time.Duration
	workers      int
	noWatch      bool
	acceptFolder bool
	proxyServer  string // address to use instead of the server's own
}

type device struct {
	t      *testing.T
	name   string
	root   string
	dbPath string
	url    string
	token  string
	tcfg   tuning
	acct   *account
	devID  string

	mu     sync.Mutex
	eng    *engine.Engine
	db     *state.DB
	cancel context.CancelFunc
	done   chan error
}

// newDevice registers a device for the account and prepares (but does not start) an engine for it.
func newDevice(t *testing.T, a *account, name string, tn tuning) *device {
	t.Helper()
	via := a.srv.URL
	if tn.proxyServer != "" {
		via = tn.proxyServer
	}
	hc, _, _ := api.NewHTTPClient("")
	dev, token, err := api.Login(context.Background(), hc, a.srv.URL, a.email, a.password, name, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	d := &device{devID: dev.ID, t: t, name: name, root: t.TempDir(), dbPath: filepath.Join(t.TempDir(), "state.db"), url: via, token: token, tcfg: tn, acct: a}
	t.Cleanup(d.Stop)
	return d
}

func (d *device) Start() {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.eng != nil {
		d.t.Fatal("device already running")
	}
	db, err := state.Open(d.dbPath)
	if err != nil {
		d.t.Fatal(err)
	}
	hc, tcfg, _ := api.NewHTTPClient("")
	cl := api.New(d.url, d.token, hc, tcfg)
	cl.IdleTimeout = 5 * time.Second
	poll, rescan, deep := d.tcfg.poll, d.tcfg.rescan, d.tcfg.deep
	if poll == 0 {
		poll = time.Minute
	}
	if rescan == 0 {
		rescan = time.Minute
	}
	if deep == 0 {
		deep = -1
	}
	eng, err := engine.New(engine.Config{
		Root: d.root, ServerURL: d.url, Account: d.acct.email, DeviceName: d.name, Client: cl, DB: db,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Debounce: 40 * time.Millisecond, MaxDebounce: 400 * time.Millisecond, Settle: 120 * time.Millisecond,
		PollEvery: poll, RescanEvery: rescan, DeepEvery: deep, Workers: max(d.tcfg.workers, 4), NoWatch: d.tcfg.noWatch, AcceptFolder: d.tcfg.acceptFolder,
	})
	if err != nil {
		d.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()
	d.eng, d.db, d.cancel, d.done = eng, db, cancel, done
}

func (d *device) Stop() {
	d.mu.Lock()
	cancel, done, db := d.cancel, d.done, d.db
	d.eng, d.cancel, d.done, d.db = nil, nil, nil, nil
	d.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		d.t.Errorf("%s did not stop within 20s", d.name)
	}
	db.Close()
}

func (d *device) Engine() *engine.Engine { d.mu.Lock(); defer d.mu.Unlock(); return d.eng }

func (d *device) path(rel string) string { return filepath.Join(d.root, filepath.FromSlash(rel)) }

func (d *device) Write(rel, content string) {
	d.t.Helper()
	d.WriteBytes(rel, []byte(content))
}

func (d *device) WriteBytes(rel string, b []byte) {
	d.t.Helper()
	p := d.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) Mkdir(rel string) {
	d.t.Helper()
	if err := os.MkdirAll(d.path(rel), 0o755); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) Read(rel string) (string, bool) {
	b, err := os.ReadFile(d.path(rel))
	if err != nil {
		return "", false
	}
	return string(b), true
}

func (d *device) Remove(rel string) {
	d.t.Helper()
	if err := os.RemoveAll(d.path(rel)); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) Rename(from, to string) {
	d.t.Helper()
	if err := os.MkdirAll(filepath.Dir(d.path(to)), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.Rename(d.path(from), d.path(to)); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) Exists(rel string) bool { _, err := os.Lstat(d.path(rel)); return err == nil }

func (d *device) Tree() map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(d.root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(d.root, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if rel == engine.MetaDir {
			return fs.SkipDir
		}
		if e.IsDir() {
			out[rel] = ""
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		h := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(h[:])
		return nil
	})
	return out
}

func (d *device) Conflicts() []state.Conflict {
	cs, _ := d.Engine().Conflicts(true)
	return cs
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, what)
}

func diff(a, b map[string]string) string {
	var lines []string
	for p, h := range a {
		if bh, ok := b[p]; !ok {
			lines = append(lines, "only in first:  "+p)
		} else if bh != h {
			lines = append(lines, "content differs: "+p)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			lines = append(lines, "only in second: "+p)
		}
	}
	sort.Strings(lines)
	if len(lines) > 12 {
		lines = append(lines[:12], fmt.Sprintf("... and %d more", len(lines)-12))
	}
	return strings.Join(lines, "\n  ")
}

// converge waits until both devices hold identical trees, and reports the difference if they never do.
func converge(t *testing.T, timeout time.Duration, a, b *device) {
	t.Helper()
	var last string
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ta, tb := a.Tree(), b.Tree()
		if last = diff(ta, tb); last == "" {
			time.Sleep(150 * time.Millisecond)
			if diff(a.Tree(), b.Tree()) == "" {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s and %s did not converge within %s:\n  %s", a.name, b.name, timeout, last)
}

func matchesServer(t *testing.T, timeout time.Duration, d *device, acct *account, via string) {
	t.Helper()
	var last string
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if last = diff(d.Tree(), acct.serverTree(via)); last == "" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s does not match the server within %s:\n  %s", d.name, timeout, last)
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

var defaultTuning = tuning{poll: time.Minute, rescan: time.Minute}

func idle(t *testing.T, d *device, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	calm := 0
	for time.Now().Before(deadline) {
		st := d.Engine().Status()
		if st.State == "idle" && st.PendingTotal == 0 && len(st.Active) == 0 && len(st.Failures) == 0 {
			if calm++; calm >= 6 {
				return
			}
		} else {
			calm = 0
		}
		time.Sleep(50 * time.Millisecond)
	}
	st := d.Engine().Status()
	t.Fatalf("%s did not become idle within %s: state=%s pending=%v failures=%+v err=%q", d.name, timeout, st.State, st.Pending, st.Failures, st.LastError)
}

func (d *device) StartExpectingExit(timeout time.Duration) error {
	d.t.Helper()
	d.Start()
	d.mu.Lock()
	done := d.done
	d.mu.Unlock()
	select {
	case err := <-done:
		d.mu.Lock()
		d.db.Close()
		d.eng, d.cancel, d.done, d.db = nil, nil, nil, nil
		d.mu.Unlock()
		return err
	case <-time.After(timeout):
		return nil
	}
}
