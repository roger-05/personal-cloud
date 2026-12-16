// Package engine is the bidirectional synchronization engine.

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/roger-05/personal-cloud/desktop/internal/api"
	"github.com/roger-05/personal-cloud/desktop/internal/state"
	"github.com/roger-05/personal-cloud/desktop/internal/watch"
)

// Config configures an Engine.
type Config struct {
	Root       string
	ServerURL  string
	Account    string // display only
	DeviceID   string
	DeviceName string

	Client *api.Client
	DB     *state.DB
	Log    *slog.Logger

	Ignore []string

	Debounce    time.Duration // quiet period before filesystem events are acted on (default 500ms)
	MaxDebounce time.Duration
	Settle      time.Duration
	PollEvery   time.Duration
	RescanEvery time.Duration
	DeepEvery   time.Duration // rescan that re-reads every file (default 24h; 0 = default, <0 = never)
	Workers     int

	// NoWatch disables filesystem notifications, leaving only the periodic rescan.
	NoWatch bool

	AcceptFolder bool
}

func (c *Config) defaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	def(&c.Debounce, 500*time.Millisecond)
	def(&c.MaxDebounce, 5*time.Second)
	def(&c.Settle, time.Second)
	def(&c.PollEvery, 60*time.Second)
	def(&c.RescanEvery, 5*time.Minute)
	def(&c.DeepEvery, 24*time.Hour)
	if c.Workers <= 0 {
		c.Workers = 4
	}
	if c.Log == nil {
		c.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
}

// ErrFolderIdentity means the synchronized folder is not the one this database was built for (typically an unmounted drive or a restored...
var ErrFolderIdentity = errors.New("the synchronized folder is not the one this device was set up with (was a drive unmounted, or the folder replaced or restored?). Nothing was changed. If this is intended, start again with --accept-folder")

// Counters are lifetime totals for this run.
type Counters struct {
	Uploaded, Downloaded, DeletedRemote, DeletedLocal, Moved, Conflicts, Errors int64
}

// Transfer is one file in flight.
type Transfer struct {
	Path      string
	Direction string
	Total     int64
	done      atomic.Int64
}

type TransferInfo struct {
	Path      string `json:"path"`
	Direction string `json:"direction"`
	Done      int64  `json:"done"`
	Total     int64  `json:"total"`
}

type LogEntry struct {
	At    time.Time `json:"at"`
	Level string    `json:"level"`
	Msg   string    `json:"msg"`
}

type FailureInfo struct {
	Path      string    `json:"path"`
	Op        string    `json:"op"`
	Attempts  int       `json:"attempts"`
	NextRetry time.Time `json:"next_retry"`
	Error     string    `json:"error"`
}

// Status is a snapshot for display.
type Status struct {
	State        string         `json:"state"`
	Server       string         `json:"server"`
	Account      string         `json:"account"`
	Device       string         `json:"device"`
	Folder       string         `json:"folder"`
	Connected    bool           `json:"connected"`
	LastSync     *time.Time     `json:"last_sync"`
	LastError    string         `json:"last_error,omitempty"`
	WatchWarning string         `json:"watch_warning,omitempty"`
	Cursor       string         `json:"cursor"`
	Pending      map[string]int `json:"pending"`
	PendingTotal int            `json:"pending_total"`
	Active       []TransferInfo `json:"active"`
	Counters     Counters       `json:"counters"`
	Failures     []FailureInfo  `json:"failures"`
	Conflicts    int            `json:"unresolved_conflicts"`
	Recent       []LogEntry     `json:"recent"`
}

// Engine synchronizes one folder with one account.
type Engine struct {
	cfg    Config
	root   string
	db     *state.DB
	cl     *api.Client
	log    *slog.Logger
	scan   *Scanner
	ignore func(string) bool

	wake chan struct{}
	kick chan struct{}

	cycleMu sync.Mutex

	mu           sync.Mutex
	dirty        map[string]struct{}
	touched      map[string]struct{}
	needPull     bool
	needFull     bool
	needDeep     bool
	pullAgain    bool
	paused       bool
	state        string
	lastSync     time.Time
	lastErr      string
	wsUp         bool
	watchWarn    string
	counters     Counters
	active       map[*Transfer]struct{}
	pending      map[OpKind]int
	recent       []LogEntry
	cancelCycle  context.CancelFunc
	cycleRefused map[string]bool
}

// New prepares an engine.
func New(cfg Config) (*Engine, error) {
	cfg.defaults()
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	ign := IgnoreFunc(cfg.Ignore)
	e := &Engine{
		cfg: cfg, root: root, db: cfg.DB, cl: cfg.Client, log: cfg.Log, ignore: ign,
		wake: make(chan struct{}, 1), kick: make(chan struct{}, 1),
		dirty: map[string]struct{}{}, touched: map[string]struct{}{},
		active: map[*Transfer]struct{}{}, pending: map[OpKind]int{}, state: "starting",
		cycleRefused: map[string]bool{},
	}
	e.scan = NewScanner(root, cfg.DB, ign, cfg.Settle)
	return e, nil
}

func (e *Engine) Scanner() *Scanner { return e.scan }

func (e *Engine) abs(rel string) string { return filepath.Join(e.root, filepath.FromSlash(rel)) }

func (e *Engine) metaDir(parts ...string) string {
	return filepath.Join(append([]string{e.root, MetaDir}, parts...)...)
}

func (e *Engine) event(level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	switch level {
	case "warn":
		e.log.Warn(msg)
	case "error":
		e.log.Error(msg)
	default:
		e.log.Info(msg)
	}
	e.mu.Lock()
	e.recent = append(e.recent, LogEntry{At: time.Now(), Level: level, Msg: msg})
	if len(e.recent) > 100 {
		e.recent = e.recent[len(e.recent)-100:]
	}
	e.mu.Unlock()
}

func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) markDirty(paths []string) {
	e.mu.Lock()
	for _, p := range paths {
		if p == watch.RescanAll {
			e.needFull = true
		} else {
			e.dirty[p] = struct{}{}
		}
	}
	e.mu.Unlock()
	e.signal()
}

func (e *Engine) requestPull() {
	e.mu.Lock()
	e.needPull = true
	e.mu.Unlock()
	e.signal()
}

type flags struct {
	dirty      []string
	pull, full bool
	deep       bool
}

func (e *Engine) takeFlags() flags {
	e.mu.Lock()
	defer e.mu.Unlock()
	f := flags{pull: e.needPull, full: e.needFull, deep: e.needDeep}
	for p := range e.dirty {
		f.dirty = append(f.dirty, p)
	}
	e.dirty = map[string]struct{}{}
	e.needPull, e.needFull, e.needDeep = false, false, false
	return f
}

func (e *Engine) hasWork() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.needPull || e.needFull || len(e.dirty) > 0
}

func (e *Engine) addTouched(paths ...string) {
	e.mu.Lock()
	for _, p := range paths {
		e.touched[p] = struct{}{}
	}
	e.mu.Unlock()
}

func (e *Engine) takeTouched() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.touched))
	for p := range e.touched {
		out = append(out, p)
	}
	e.touched = map[string]struct{}{}
	return out
}

func (e *Engine) setState(s string) {
	e.mu.Lock()
	if e.paused && s != "paused" {
		s = "paused"
	}
	e.state = s
	e.mu.Unlock()
}

func (e *Engine) Pause() {
	e.mu.Lock()
	e.paused = true
	e.state = "paused"
	cancel := e.cancelCycle
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	e.event("info", "synchronization paused")
}

func (e *Engine) Resume() {
	e.mu.Lock()
	e.paused = false
	e.state = "idle"
	e.needPull, e.needFull = true, true
	e.mu.Unlock()
	e.event("info", "synchronization resumed")
	e.signal()
}

func (e *Engine) SyncNow(deep bool) {
	_ = e.db.ClearAllFailures()
	e.mu.Lock()
	e.needPull, e.needFull = true, true
	e.needDeep = e.needDeep || deep
	e.mu.Unlock()
	select {
	case e.kick <- struct{}{}:
	default:
	}
	e.signal()
}

func (e *Engine) Paused() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.paused
}

func (e *Engine) Status() Status {
	e.mu.Lock()
	s := Status{
		State: e.state, Server: e.cfg.ServerURL, Account: e.cfg.Account, Device: e.cfg.DeviceName, Folder: e.root,
		Connected: e.wsUp, LastError: e.lastErr, WatchWarning: e.watchWarn, Counters: e.counters,
		Pending: map[string]int{}, Recent: append([]LogEntry(nil), e.recent...),
	}
	if !e.lastSync.IsZero() {
		t := e.lastSync
		s.LastSync = &t
	}
	for k, n := range e.pending {
		s.Pending[string(k)] = n
		s.PendingTotal += n
	}
	for t := range e.active {
		s.Active = append(s.Active, TransferInfo{Path: t.Path, Direction: t.Direction, Done: t.done.Load(), Total: t.Total})
	}
	e.mu.Unlock()
	sort.Slice(s.Active, func(i, j int) bool { return s.Active[i].Path < s.Active[j].Path })
	s.Cursor = describeCursor(e.db)
	if fs, err := e.db.Failures(); err == nil {
		for _, f := range fs {
			s.Failures = append(s.Failures, FailureInfo{Path: f.Path, Op: f.Op, Attempts: f.Attempts, NextRetry: f.NextTryAt, Error: f.LastError})
		}
	}
	if cs, err := e.db.ListConflicts(true); err == nil {
		s.Conflicts = len(cs)
	}
	return s
}

func (e *Engine) setPending(ops []Op) {
	m := map[OpKind]int{}
	for _, o := range ops {
		switch o.Kind {
		case OpAdopt, OpForget:
			continue
		}
		m[o.Kind]++
	}
	e.mu.Lock()
	e.pending = m
	e.mu.Unlock()
}

func (e *Engine) beginTransfer(path, dir string, total int64) *Transfer {
	t := &Transfer{Path: path, Direction: dir, Total: total}
	e.mu.Lock()
	e.active[t] = struct{}{}
	e.mu.Unlock()
	return t
}

func (e *Engine) endTransfer(t *Transfer) {
	e.mu.Lock()
	delete(e.active, t)
	e.mu.Unlock()
}

func (e *Engine) prepare() error {
	fi, err := os.Stat(e.root)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("the synchronized folder %s is not available: %v", e.root, err)
	}
	for _, d := range []string{e.metaDir("tmp"), e.metaDir("trash")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	want, err := e.db.Meta("folder_marker")
	if err != nil {
		return err
	}
	markerPath := e.metaDir("marker")
	have, _ := os.ReadFile(markerPath)
	switch {
	case want == "":
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		id := hex.EncodeToString(b)
		if err := os.WriteFile(markerPath, []byte(id), 0o644); err != nil {
			return err
		}
		return e.db.SetMeta("folder_marker", id)
	case string(have) == want:
		return nil
	case e.cfg.AcceptFolder:
		if err := os.WriteFile(markerPath, []byte(want), 0o644); err != nil {
			return err
		}
		e.event("warn", "the synchronized folder was accepted as the one this device uses")
		return nil
	default:
		return ErrFolderIdentity
	}
}

// Run synchronizes until ctx ends.
func (e *Engine) Run(ctx context.Context) error {
	if err := e.prepare(); err != nil {
		e.fail("error", err.Error())
		return err
	}
	e.cleanOldTrash()
	e.mu.Lock()
	e.needPull, e.needFull = true, true
	e.mu.Unlock()

	authFailed := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		err := e.cl.Watch(ctx, func(ev api.Event) { e.requestPull() }, func(up bool) {
			e.mu.Lock()
			e.wsUp = up
			e.mu.Unlock()
			if up {
				e.requestPull()
			}
		})
		if err != nil {
			select {
			case authFailed <- err:
			default:
			}
		}
	}()
	go func() {
		defer wg.Done()
		if e.cfg.NoWatch {
			e.mu.Lock()
			e.watchWarn = "filesystem events are disabled; changes are found by periodic rescans"
			e.mu.Unlock()
			return
		}
		w, err := watch.New(e.root, e.ignore, e.cfg.Debounce, e.cfg.MaxDebounce, e.log)
		if err == nil {
			err = w.Start(ctx)
		}
		if err != nil {
			e.mu.Lock()
			e.watchWarn = "filesystem events unavailable (" + err.Error() + "); relying on periodic rescans"
			e.mu.Unlock()
			e.event("warn", "%s", e.watchWarn)
			return
		}
		go func() {
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if d := w.Degraded(); d != "" {
						e.mu.Lock()
						e.watchWarn = d
						e.mu.Unlock()
					}
				}
			}
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case batch := <-w.Events():
				e.markDirty(batch)
			}
		}
	}()
	defer wg.Wait()

	rescan := time.NewTicker(e.cfg.RescanEvery)
	poll := time.NewTicker(e.cfg.PollEvery)
	defer rescan.Stop()
	defer poll.Stop()
	var deep <-chan time.Time
	if e.cfg.DeepEvery > 0 {
		t := time.NewTicker(e.cfg.DeepEvery)
		defer t.Stop()
		deep = t.C
	}
	retry := time.NewTimer(time.Hour)
	defer retry.Stop()

	e.setState("idle")
	e.signal()
	offline := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-authFailed:
			e.fail("error", err.Error())
			e.event("error", "this device is no longer authorised: %v (sign in again with `pcsync login`)", err)
			return err
		case <-e.wake:
		case <-rescan.C:
			e.mu.Lock()
			e.needFull = true
			e.mu.Unlock()
		case <-poll.C:
			e.requestPull()
		case <-deep:
			e.mu.Lock()
			e.needFull, e.needDeep = true, true
			e.mu.Unlock()
		case <-retry.C:
			e.mu.Lock()
			e.needFull = true
			e.mu.Unlock()
		}
		if e.Paused() {
			continue
		}
		if !e.hasWork() {
			continue
		}
		err := e.cycle(ctx)
		switch {
		case err == nil:
			offline = 0
			if next, ok := e.nextRetry(); ok {
				if !retry.Stop() {
					select {
					case <-retry.C:
					default:
					}
				}
				retry.Reset(max(time.Until(next), 200*time.Millisecond))
			}
		case ctx.Err() != nil:
			return nil
		case e.Paused() && errors.Is(err, context.Canceled):
			// Paused mid-cycle: not an error.
		case api.IsTransient(err):
			offline++
			wait := min(time.Duration(1<<min(offline, 6))*time.Second, 60*time.Second)
			e.mu.Lock()
			e.state, e.lastErr = "offline", err.Error()
			e.needPull, e.needFull = true, true
			e.mu.Unlock()
			e.event("warn", "cannot reach the server (%v); retrying in %s", err, wait)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			case <-e.kick:
			}
			e.signal()
		case api.IsStatus(err, 401):
			e.fail("error", "the server rejected this device's token")
			return err
		default:
			e.mu.Lock()
			e.state, e.lastErr = "error", err.Error()
			e.counters.Errors++
			e.needPull = true
			e.mu.Unlock()
			e.event("error", "synchronization failed: %v", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(10 * time.Second):
			}
			e.signal()
		}
	}
}

func (e *Engine) nextRetry() (time.Time, bool) {
	fs, err := e.db.Failures()
	if err != nil || len(fs) == 0 {
		return time.Time{}, false
	}
	next := fs[0].NextTryAt
	for _, f := range fs[1:] {
		if f.NextTryAt.Before(next) {
			next = f.NextTryAt
		}
	}
	return next, true
}

// cycle runs passes of pull, scan, plan and execute until nothing is left to do or nothing more can be done.
func (e *Engine) cycle(parent context.Context) error {
	e.cycleMu.Lock()
	defer e.cycleMu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	e.mu.Lock()
	e.cancelCycle = cancel
	e.cycleRefused = map[string]bool{}
	e.mu.Unlock()
	defer func() { cancel(); e.mu.Lock(); e.cancelCycle = nil; e.mu.Unlock() }()

	e.setState("syncing")
	fl := e.takeFlags()
	stuck := 0
	for pass := 0; pass < 1000; pass++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if fl.pull {
			if _, err := e.pull(ctx); err != nil {
				return err
			}
			fl.pull = false
		}
		baseRows, err := e.db.LoadBase()
		if err != nil {
			return err
		}
		baseByPath := make(map[string]state.Base, len(baseRows))
		for _, b := range baseRows {
			baseByPath[b.Path] = b
		}
		var unsettled int
		if fl.full {
			unsettled, err = e.scan.Full(ctx, baseByPath, fl.deep)
			fl.full, fl.deep, fl.dirty = false, false, nil
		} else if len(fl.dirty) > 0 {
			unsettled, err = e.scan.Paths(ctx, fl.dirty, baseByPath)
			fl.dirty = nil
		}
		if err != nil {
			return err
		}
		if unsettled > 0 {
			time.AfterFunc(e.cfg.Settle+100*time.Millisecond, func() { e.mu.Lock(); e.needFull = true; e.mu.Unlock(); e.signal() })
		}
		rows, err := e.db.LoadRemote()
		if err != nil {
			return err
		}
		frozen := map[string]bool{}
		now := time.Now()
		if fs, err := e.db.Failures(); err == nil {
			for _, f := range fs {
				if f.NextTryAt.After(now) {
					frozen[f.Path] = true
				}
			}
		}
		ops := Plan(Input{Base: baseRows, Live: liveItems(rows), Local: e.scan.Snapshot(), Frozen: frozen})
		e.setPending(ops)
		if len(ops) == 0 {
			break
		}
		n, err := e.execute(ctx, ops)
		if err != nil {
			return err
		}
		fl.dirty = append(fl.dirty, e.takeTouched()...)
		e.mu.Lock()
		if e.pullAgain {
			fl.pull, e.pullAgain = true, false
		}
		e.mu.Unlock()
		if n == 0 {
			if !fl.pull && len(fl.dirty) == 0 {
				break
			}
			if stuck++; stuck >= 3 {
				break
			}
		} else {
			stuck = 0
		}
	}
	e.mu.Lock()
	e.pending = map[OpKind]int{}
	e.lastSync = time.Now()
	if e.state == "syncing" || e.state == "offline" || e.state == "error" {
		e.state = "idle"
		e.lastErr = ""
	}
	e.mu.Unlock()
	return nil
}

func (e *Engine) cleanOldTrash() {
	entries, err := os.ReadDir(e.metaDir("trash"))
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	for _, ent := range entries {
		if fi, err := ent.Info(); err == nil && fi.ModTime().Before(cutoff) && strings.HasPrefix(ent.Name(), "2") {
			_ = os.RemoveAll(e.metaDir("trash", ent.Name()))
		}
	}
	tmp, _ := os.ReadDir(e.metaDir("tmp"))
	for _, ent := range tmp {
		if fi, err := ent.Info(); err == nil && fi.ModTime().Before(time.Now().Add(-7*24*time.Hour)) {
			_ = os.Remove(e.metaDir("tmp", ent.Name()))
		}
	}
}

// fail records a failure state and its message for the status display.
func (e *Engine) fail(state, msg string) {
	e.mu.Lock()
	e.state, e.lastErr = state, msg
	e.mu.Unlock()
}
