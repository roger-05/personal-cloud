// Command pcsync is the Personal Cloud desktop synchronization client.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/personal-cloud/personal-cloud/desktop/internal/api"
	"github.com/personal-cloud/personal-cloud/desktop/internal/config"
	"github.com/personal-cloud/personal-cloud/desktop/internal/control"
	"github.com/personal-cloud/personal-cloud/desktop/internal/engine"
	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

const usage = `pcsync - Personal Cloud desktop synchronization

Usage:
  pcsync login   --server URL --folder DIR [--email E] [--device-name N] [--ca-cert FILE] [--allow-insecure] [--password-stdin]
  pcsync run     [--accept-folder]       synchronize in the foreground until interrupted
  pcsync status  [--json] [--watch]      server, account, folder, progress, errors
  pcsync pause | resume                  pause or resume a running client
  pcsync sync    [--deep]                synchronize now (--deep re-reads every file)
  pcsync conflicts [--all]               list conflicts
  pcsync resolve ID keep-local|keep-remote|keep-both
  pcsync config                          show the saved configuration
  pcsync logout  [--purge]               sign this device out
  pcsync stop                            stop a running client
  pcsync version

The password is read from a prompt, from stdin (--password-stdin) or from
PCSYNC_PASSWORD; it is never stored. Configuration lives in $PCSYNC_HOME or the
per-user configuration directory.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "login":
		err = cmdLogin(args)
	case "run":
		err = cmdRun(args)
	case "status":
		err = cmdStatus(args)
	case "pause", "resume", "stop":
		err = cmdSimple(cmd)
	case "sync":
		err = cmdSync(args)
	case "conflicts":
		err = cmdConflicts(args)
	case "resolve":
		err = cmdResolve(args)
	case "config":
		err = cmdConfig()
	case "logout":
		err = cmdLogout(args)
	case "version", "--version", "-v":
		fmt.Println("pcsync", version, runtime.GOOS+"/"+runtime.GOARCH)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pcsync:", err)
		os.Exit(1)
	}
}

func configDir() (string, error) { return config.Dir() }

func prompt(label string) (string, error) {
	fmt.Fprint(os.Stderr, label)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line), err
}

func readPassword(fromStdin bool) (string, error) {
	if p := os.Getenv("PCSYNC_PASSWORD"); p != "" {
		return p, nil
	}
	if fromStdin {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no password on stdin")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("no terminal to ask for the password: use --password-stdin or PCSYNC_PASSWORD")
	}
	fmt.Fprint(os.Stderr, "Password: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func cmdLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	server := fs.String("server", "", "server address, e.g. https://cloud.example.com")
	folder := fs.String("folder", "", "folder to synchronize")
	email := fs.String("email", os.Getenv("PCSYNC_EMAIL"), "account email")
	name := fs.String("device-name", "", "name shown for this device (default: host name)")
	ca := fs.String("ca-cert", "", "PEM file of an extra certificate authority to trust")
	insecure := fs.Bool("allow-insecure", false, "allow plain http:// to a non-local server")
	stdin := fs.Bool("password-stdin", false, "read the password from standard input")
	_ = fs.Parse(args)

	dir, err := configDir()
	if err != nil {
		return err
	}
	if *server == "" || *folder == "" {
		return errors.New("--server and --folder are required")
	}
	srv, err := api.ValidateServerURL(*server, *insecure)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(*folder)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(root, dir); err == nil && !strings.HasPrefix(rel, "..") {
		return fmt.Errorf("the synchronized folder %s must not contain pcsync's own configuration directory %s", root, dir)
	}
	if rel, err := filepath.Rel(dir, root); err == nil && !strings.HasPrefix(rel, "..") {
		return fmt.Errorf("the synchronized folder must not be inside pcsync's configuration directory")
	}
	if home, _ := os.UserHomeDir(); home != "" && filepath.Clean(home) == root || root == filepath.VolumeName(root)+string(filepath.Separator) {
		return fmt.Errorf("refusing to synchronize %s as a whole: choose a dedicated folder", root)
	}
	if *email == "" {
		if *email, err = prompt("Email: "); err != nil {
			return err
		}
	}
	password, err := readPassword(*stdin)
	if err != nil {
		return err
	}
	if *name == "" {
		*name, _ = os.Hostname()
		if *name == "" {
			*name = "my-" + runtime.GOOS + "-computer"
		}
	}

	// A configuration may only ever be bound to one account and folder: the state database describes exactly that pairing.
	if old, err := config.Load(dir); err == nil && (old.ServerURL != srv || old.Folder != root || old.Account != *email) {
		return fmt.Errorf("this device is already set up for %s on %s (folder %s). Run `pcsync logout --purge` first to switch", old.Account, old.ServerURL, old.Folder)
	}

	hc, _, err := api.NewHTTPClient(*ca)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dev, token, err := api.Login(ctx, hc, srv, *email, password, *name, runtime.GOOS, version)
	if err != nil {
		return fmt.Errorf("sign-in failed: %w", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := config.SaveToken(dir, token); err != nil {
		return err
	}
	if err := config.Save(dir, config.Config{ServerURL: srv, Folder: root, DeviceID: dev.ID, DeviceName: dev.Name,
		Account: *email, CACert: absOrEmpty(*ca), AllowInsecure: *insecure}); err != nil {
		return err
	}
	fmt.Printf("Signed in as %s. This device is %q.\nSynchronizing %s with %s\nStart with: pcsync run\n", *email, dev.Name, root, srv)
	return nil
}

func absOrEmpty(p string) string {
	if p == "" {
		return ""
	}
	a, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return a
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	accept := fs.Bool("accept-folder", false, "accept that the synchronized folder was moved or restored on purpose")
	_ = fs.Parse(args)

	dir, err := configDir()
	if err != nil {
		return err
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return err
	}
	token, err := config.LoadToken(dir)
	if err != nil {
		return err
	}
	hc, tcfg, err := api.NewHTTPClient(cfg.CACert)
	if err != nil {
		return err
	}
	db, err := state.Open(config.DBPath(dir))
	if err != nil {
		return err
	}
	defer db.Close()

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cl := api.New(cfg.ServerURL, token, hc, tcfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	eng, err := engine.New(engine.Config{
		Root: cfg.Folder, ServerURL: cfg.ServerURL, Account: cfg.Account, DeviceID: cfg.DeviceID, DeviceName: cfg.DeviceName,
		Client: cl, DB: db, Log: log, Ignore: cfg.Ignore, NoWatch: cfg.NoWatch, AcceptFolder: *accept,
	})
	if err != nil {
		return err
	}
	ctl, err := control.Start(dir, eng, stop)
	if err != nil {
		return err
	}
	defer ctl.Close()
	log.Info("pcsync started", "server", cfg.ServerURL, "account", cfg.Account, "folder", cfg.Folder, "version", version)
	if err := eng.Run(ctx); err != nil {
		return err
	}
	log.Info("pcsync stopped")
	return nil
}

func dial() (*control.Client, error) {
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	return control.Dial(dir)
}

func cmdSimple(cmd string) error {
	c, err := dial()
	if err != nil {
		return err
	}
	switch cmd {
	case "pause":
		err = c.Pause()
	case "resume":
		err = c.Resume()
	case "stop":
		err = c.Stop()
	}
	if err == nil {
		fmt.Println("ok")
	}
	return err
}

func cmdSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	deep := fs.Bool("deep", false, "re-read every file instead of trusting size and modification time")
	_ = fs.Parse(args)
	c, err := dial()
	if err != nil {
		return err
	}
	if err := c.Sync(*deep); err != nil {
		return err
	}
	fmt.Println("synchronizing now")
	return nil
}

func cmdConflicts(args []string) error {
	fs := flag.NewFlagSet("conflicts", flag.ExitOnError)
	all := fs.Bool("all", false, "include resolved conflicts")
	_ = fs.Parse(args)
	c, err := dial()
	if err != nil {
		return err
	}
	cs, err := c.Conflicts(*all)
	if err != nil {
		return err
	}
	if len(cs) == 0 {
		fmt.Println("no conflicts")
		return nil
	}
	for _, x := range cs {
		st := "OPEN"
		if x.ResolvedAt != nil {
			st = "resolved: " + x.Resolution
		}
		fmt.Printf("#%d [%s] %s\n    %s\n", x.ID, st, x.Path, x.Note)
		if x.CopyPath != "" {
			fmt.Printf("    your copy: %s\n", x.CopyPath)
		}
	}
	if !*all {
		fmt.Println("\nresolve with: pcsync resolve ID keep-local|keep-remote|keep-both")
	}
	return nil
}

func cmdResolve(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: pcsync resolve ID keep-local|keep-remote|keep-both")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return fmt.Errorf("%q is not a conflict number", args[0])
	}
	c, err := dial()
	if err != nil {
		return err
	}
	if err := c.Resolve(id, args[1]); err != nil {
		return err
	}
	fmt.Println("resolved")
	return nil
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	watch := fs.Bool("watch", false, "keep updating")
	_ = fs.Parse(args)
	dir, err := configDir()
	if err != nil {
		return err
	}
	cfg, cerr := config.Load(dir)
	show := func() error {
		c, err := control.Dial(dir)
		var st engine.Status
		if err == nil {
			st, err = c.Status()
		}
		if err != nil {
			if cerr != nil {
				return cerr
			}
			if *asJSON {
				return json.NewEncoder(os.Stdout).Encode(map[string]any{"state": "not running", "server": cfg.ServerURL, "account": cfg.Account, "folder": cfg.Folder})
			}
			fmt.Printf("Server:   %s\nAccount:  %s\nDevice:   %s\nFolder:   %s\nState:    not running (start it with `pcsync run`)\n",
				cfg.ServerURL, cfg.Account, cfg.DeviceName, cfg.Folder)
			return nil
		}
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(st)
		}
		printStatus(os.Stdout, st)
		return nil
	}
	if !*watch {
		return show()
	}
	tty := term.IsTerminal(int(os.Stdout.Fd()))
	for {
		if tty {
			fmt.Print("\033[H\033[2J")
		}
		if err := show(); err != nil {
			return err
		}
		time.Sleep(time.Second)
	}
}

func printStatus(w io.Writer, s engine.Status) {
	rt := "polling only"
	if s.Connected {
		rt = "real-time connected"
	}
	fmt.Fprintf(w, "Server:   %s (%s)\nAccount:  %s\nDevice:   %s\nFolder:   %s\n", s.Server, rt, s.Account, s.Device, s.Folder)
	line := s.State
	if s.PendingTotal > 0 {
		line += fmt.Sprintf(" - %d pending", s.PendingTotal)
	}
	fmt.Fprintf(w, "State:    %s\n", line)
	if s.LastSync != nil {
		fmt.Fprintf(w, "Last sync: %s ago\n", time.Since(*s.LastSync).Round(time.Second))
	}
	for _, t := range s.Active {
		arrow, pct := "v", 0
		if t.Direction == "upload" {
			arrow = "^"
		}
		if t.Total > 0 {
			pct = int(100 * t.Done / t.Total)
		}
		fmt.Fprintf(w, "  %s %s  %d%% (%d / %d bytes)\n", arrow, t.Path, pct, t.Done, t.Total)
	}
	fmt.Fprintf(w, "Totals:   %d uploaded, %d downloaded, %d deleted, %d moved\n",
		s.Counters.Uploaded, s.Counters.Downloaded, s.Counters.DeletedRemote+s.Counters.DeletedLocal, s.Counters.Moved)
	if s.LastError != "" {
		fmt.Fprintf(w, "Error:    %s\n", s.LastError)
	}
	if s.WatchWarning != "" {
		fmt.Fprintf(w, "Warning:  %s\n", s.WatchWarning)
	}
	if len(s.Failures) > 0 {
		fmt.Fprintf(w, "Problems (%d):\n", len(s.Failures))
		for _, f := range s.Failures {
			fmt.Fprintf(w, "  %s %s: %s (attempt %d, retrying in %s)\n", f.Op, f.Path, f.Error, f.Attempts, time.Until(f.NextRetry).Round(time.Second))
		}
	}
	if s.Conflicts > 0 {
		fmt.Fprintf(w, "Conflicts: %d unresolved - run `pcsync conflicts`\n", s.Conflicts)
	}
}

func cmdConfig() error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return err
	}
	fmt.Printf("Configuration directory: %s\nServer:  %s\nAccount: %s\nDevice:  %s (%s)\nFolder:  %s\n", dir, cfg.ServerURL, cfg.Account, cfg.DeviceName, cfg.DeviceID, cfg.Folder)
	if cfg.CACert != "" {
		fmt.Printf("CA certificate: %s\n", cfg.CACert)
	}
	return nil
}

func cmdLogout(args []string) error {
	fs := flag.NewFlagSet("logout", flag.ExitOnError)
	purge := fs.Bool("purge", false, "also forget the synchronization state (the files in your folder are never touched)")
	_ = fs.Parse(args)
	dir, err := configDir()
	if err != nil {
		return err
	}
	if c, err := control.Dial(dir); err == nil {
		if _, err := c.Status(); err == nil {
			return errors.New("pcsync is running; stop it first with `pcsync stop`")
		}
	}
	cfg, cerr := config.Load(dir)
	if token, terr := config.LoadToken(dir); cerr == nil && terr == nil {
		hc, tcfg, err := api.NewHTTPClient(cfg.CACert)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			if err := api.New(cfg.ServerURL, token, hc, tcfg).Logout(ctx); err != nil && !api.IsStatus(err, 401) {
				fmt.Fprintf(os.Stderr, "warning: could not revoke this device on the server (%v); you can revoke it in the web interface\n", err)
			}
			cancel()
		}
	}
	config.Remove(dir)
	if *purge {
		for _, f := range []string{"state.db", "state.db-wal", "state.db-shm"} {
			_ = os.Remove(filepath.Join(dir, f))
		}
	}
	fmt.Println("signed out")
	return nil
}
