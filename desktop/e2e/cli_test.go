package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "pcsync")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/pcsync")
	cmd.Dir = ".."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building pcsync: %v\n%s", err, out)
	}
	return bin
}

type cli struct {
	t    *testing.T
	bin  string
	home string
	env  []string
}

func (c *cli) run(args ...string) (string, error) {
	cmd := exec.Command(c.bin, args...)
	cmd.Env = append(os.Environ(), c.env...)
	cmd.Env = append(cmd.Env, "PCSYNC_HOME="+c.home)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func (c *cli) status() map[string]any {
	c.t.Helper()
	out, err := c.run("status", "--json")
	if err != nil {
		c.t.Fatalf("status: %v\n%s", err, out)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		c.t.Fatalf("status output is not JSON: %v\n%s", err, out)
	}
	return m
}

func TestCommandLineClientEndToEnd(t *testing.T) {
	srv := startServer(t)
	acct := srv.register("cli@example.com", "a long passphrase 123")
	c := &cli{t: t, bin: buildCLI(t), home: t.TempDir()}
	folder := filepath.Join(t.TempDir(), "My Cloud")

	c.env = []string{"PCSYNC_PASSWORD=wrong password"}
	if out, err := c.run("login", "--server", srv.URL, "--folder", folder, "--email", "cli@example.com"); err == nil || !strings.Contains(out, "sign-in failed") {
		t.Fatalf("a wrong password must fail clearly: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(c.home, "token")); err == nil {
		t.Fatal("a failed sign-in left a credential behind")
	}
	if out, err := c.run("login", "--server", "http://192.0.2.10:8080", "--folder", folder, "--email", "x@y.z"); err == nil || !strings.Contains(out, "unencrypted") {
		t.Fatalf("plain HTTP to a remote host must be refused: %v\n%s", err, out)
	}
	if out, err := c.run("login", "--server", srv.URL, "--folder", filepath.Join(c.home, "inside"), "--email", "x@y.z"); err == nil || !strings.Contains(out, "configuration directory") {
		t.Fatalf("a folder inside the configuration directory must be refused: %v\n%s", err, out)
	}
	c.env = []string{"PCSYNC_PASSWORD=a long passphrase 123"}
	if out, err := c.run("login", "--server", srv.URL, "--folder", folder, "--email", "cli@example.com", "--device-name", "cli test box"); err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}

	cfg, _ := os.ReadFile(filepath.Join(c.home, "config.json"))
	token, _ := os.ReadFile(filepath.Join(c.home, "token"))
	if strings.Contains(string(cfg), "passphrase") || strings.Contains(string(cfg), strings.TrimSpace(string(token))) {
		t.Error("config.json must contain neither the password nor the token")
	}
	if !strings.HasPrefix(string(token), "pcd_") {
		t.Errorf("unexpected token: %q", token)
	}
	if runtime.GOOS != "windows" {
		for _, f := range []string{"token", "config.json"} {
			if fi, err := os.Stat(filepath.Join(c.home, f)); err != nil || fi.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s must not be readable by other users: %v %v", f, fi.Mode(), err)
			}
		}
	}
	if out, err := c.run("login", "--server", srv.URL, "--folder", filepath.Join(t.TempDir(), "other"), "--email", "cli@example.com"); err == nil || !strings.Contains(out, "already set up") {
		t.Fatalf("a second, different setup must not silently replace the first: %v\n%s", err, out)
	}

	// ---- not running yet ----
	if out, err := c.run("status"); err != nil || !strings.Contains(out, "not running") || !strings.Contains(out, folder) {
		t.Fatalf("status before start: %v\n%s", err, out)
	}
	if out, err := c.run("pause"); err == nil || !strings.Contains(out, "not running") {
		t.Fatalf("pause with nothing running: %v\n%s", err, out)
	}

	run := exec.Command(c.bin, "run")
	run.Env = append(os.Environ(), c.env...)
	run.Env = append(run.Env, "PCSYNC_HOME="+c.home)
	var runOut bytes.Buffer
	run.Stdout, run.Stderr = &runOut, &runOut
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- run.Wait() }()
	t.Cleanup(func() { _ = run.Process.Kill() })

	waitFor(t, 30*time.Second, "the client to report idle", func() bool {
		out, err := c.run("status", "--json")
		return err == nil && strings.Contains(out, `"state":"idle"`)
	})
	if out, err := (&cli{t: t, bin: c.bin, home: c.home, env: c.env}).run("run"); err == nil || !strings.Contains(out, "already running") {
		t.Fatalf("a second client on the same configuration must be refused: %v\n%s", err, out)
	}

	if err := os.WriteFile(filepath.Join(folder, "from-cli.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "the file to reach the server", func() bool { return acct.serverTree(srv.URL)["from-cli.txt"] == sha("hello") })

	out, err := c.run("status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{srv.URL, "cli@example.com", "cli test box", folder, "State:", "1 uploaded"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}

	if out, err := c.run("pause"); err != nil {
		t.Fatalf("pause: %v\n%s", err, out)
	}
	if st := c.status()["state"]; st != "paused" {
		t.Fatalf("state after pause = %v", st)
	}
	os.WriteFile(filepath.Join(folder, "while-paused.txt"), []byte("later"), 0o644)
	time.Sleep(2 * time.Second)
	if _, ok := acct.serverTree(srv.URL)["while-paused.txt"]; ok {
		t.Fatal("a paused client uploaded a file")
	}
	if out, err := c.run("resume"); err != nil {
		t.Fatalf("resume: %v\n%s", err, out)
	}
	waitFor(t, 20*time.Second, "the paused change to sync after resume", func() bool { return acct.serverTree(srv.URL)["while-paused.txt"] == sha("later") })
	if out, err := c.run("sync", "--deep"); err != nil {
		t.Fatalf("sync: %v\n%s", err, out)
	}
	if out, err := c.run("conflicts"); err != nil || !strings.Contains(out, "no conflicts") {
		t.Fatalf("conflicts: %v\n%s", err, out)
	}

	if out, err := c.run("logout"); err == nil || !strings.Contains(out, "stop") {
		t.Fatalf("logout while running must ask to stop first: %v\n%s", err, out)
	}
	if out, err := c.run("stop"); err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("pcsync run exited with %v\n%s", err, runOut.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("pcsync run did not exit after `pcsync stop`")
	}
	if _, err := os.Stat(filepath.Join(folder, "from-cli.txt")); err != nil {
		t.Error("stopping must leave the files alone")
	}
	var devs struct {
		Devices []struct{ Name string } `json:"devices"`
	}
	acct.webCall("GET", "/sync/devices", nil, &devs)
	if n := countNamed(devs.Devices, "cli test box"); n != 1 {
		t.Fatalf("expected the device to be listed once, got %d", n)
	}
	if out, err := c.run("logout", "--purge"); err != nil {
		t.Fatalf("logout: %v\n%s", err, out)
	}
	acct.webCall("GET", "/sync/devices", nil, &devs)
	if n := countNamed(devs.Devices, "cli test box"); n != 0 {
		t.Error("logout must revoke the device on the server")
	}
	if _, err := os.Stat(filepath.Join(c.home, "token")); err == nil {
		t.Error("logout left the token on disk")
	}
	if _, err := os.Stat(filepath.Join(folder, "while-paused.txt")); err != nil {
		t.Error("logout must never delete the user's files")
	}
}

func countNamed(devs []struct{ Name string }, name string) int {
	n := 0
	for _, d := range devs {
		if d.Name == name {
			n++
		}
	}
	return n
}
