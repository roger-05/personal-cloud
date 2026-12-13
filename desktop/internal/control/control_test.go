package control

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/personal-cloud/personal-cloud/desktop/internal/engine"
	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

func start(t *testing.T) (string, *Server, *engine.Engine) {
	t.Helper()
	dir := t.TempDir()
	db, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	eng, err := engine.New(engine.Config{Root: t.TempDir(), DB: db, DeviceName: "t", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{}, 1)
	s, err := Start(dir, eng, func() { stopped <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return dir, s, eng
}

func TestOnlyHoldersOfTheTokenMayControlTheClient(t *testing.T) {
	dir, _, eng := start(t)
	b, _ := os.ReadFile(filepath.Join(dir, "control.json"))
	var i info
	_ = json.Unmarshal(b, &i)
	if !strings.HasPrefix(i.Addr, "127.0.0.1:") {
		t.Fatalf("must listen on loopback only: %s", i.Addr)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "control.json")); fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("control.json is readable by others: %v", fi.Mode())
	}
	do := func(token, origin string) int {
		req, _ := http.NewRequest("POST", "http://"+i.Addr+"/pause", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := do("", ""); c != 401 {
		t.Errorf("no token: %d", c)
	}
	if c := do("guess", ""); c != 401 {
		t.Errorf("wrong token: %d", c)
	}
	if eng.Paused() {
		t.Fatal("an unauthenticated request paused the client")
	}
	// A web page in the user's browser cannot drive it even if it learned the token.
	if c := do(i.Token, "http://evil.example"); c != 401 {
		t.Errorf("browser origin: %d", c)
	}
	if c := do(i.Token, ""); c != 200 || !eng.Paused() {
		t.Errorf("valid request: %d paused=%v", c, eng.Paused())
	}
}

func TestClientRoundTripAndSingleInstance(t *testing.T) {
	dir, _, eng := start(t)
	c, err := Dial(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.Status()
	if err != nil || st.State != "starting" {
		t.Fatalf("status: %+v %v", st, err)
	}
	if err := c.Pause(); err != nil || !eng.Paused() {
		t.Errorf("pause: %v", err)
	}
	if err := c.Resume(); err != nil || eng.Paused() {
		t.Errorf("resume: %v", err)
	}
	if cs, err := c.Conflicts(false); err != nil || cs == nil || len(cs) != 0 {
		t.Errorf("conflicts: %v %v", cs, err)
	}
	if err := c.Resolve(99, "keep-local"); err == nil {
		t.Error("resolving a conflict that does not exist must fail")
	}
	if _, err := Start(dir, eng, func() {}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second daemon for the same configuration must be refused: %v", err)
	}
}

func TestStaleControlFileMeansNotRunning(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "control.json"), []byte(`{"addr":"127.0.0.1:1","token":"x","pid":1}`), 0o600)
	c, err := Dial(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(); err != ErrNotRunning {
		t.Errorf("got %v", err)
	}
	if _, err := Dial(t.TempDir()); err != ErrNotRunning {
		t.Errorf("no file: %v", err)
	}
	_ = context.Background
}
