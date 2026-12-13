// Package watch turns raw fsnotify events into debounced batches of "this path may have changed".

package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// RescanAll is the path in a batch that means "events were lost; look at everything".
const RescanAll = ""

// Watcher watches a directory tree recursively.
type Watcher struct {
	root     string
	ignore   func(rel string) bool
	debounce time.Duration
	maxWait  time.Duration
	log      *slog.Logger

	fsw  *fsnotify.Watcher
	out  chan []string
	kick chan struct{}

	mu       sync.Mutex
	dirty    map[string]struct{}
	watched  map[string]struct{}
	degraded string
}

// New creates a watcher.
func New(root string, ignore func(rel string) bool, debounce, maxWait time.Duration, log *slog.Logger) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	if ignore == nil {
		ignore = func(string) bool { return false }
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	return &Watcher{
		root: filepath.Clean(root), ignore: ignore, debounce: debounce, maxWait: maxWait, log: log,
		fsw: fsw, out: make(chan []string), kick: make(chan struct{}, 1),
		dirty: map[string]struct{}{}, watched: map[string]struct{}{},
	}, nil
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// Events delivers batches of relative paths (RescanAll means "everything").
func (w *Watcher) Events() <-chan []string { return w.out }

func (w *Watcher) Degraded() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.degraded
}

func (w *Watcher) setDegraded(msg string) {
	w.mu.Lock()
	if w.degraded == "" {
		w.degraded = msg
	}
	w.mu.Unlock()
	w.log.Warn("filesystem watching is incomplete; relying on periodic rescans", "reason", msg)
}

func (w *Watcher) Start(ctx context.Context) error {
	if err := w.addTree(w.root, false); err != nil {
		return err
	}
	go func() { <-ctx.Done(); _ = w.fsw.Close() }()
	go w.readEvents(ctx)
	go w.flushLoop(ctx)
	return nil
}

func (w *Watcher) rel(abs string) (string, bool) {
	r, err := filepath.Rel(w.root, abs)
	if err != nil || r == ".." || len(r) > 2 && r[:3] == ".."+string(filepath.Separator) {
		return "", false
	}
	if r == "." {
		return "", true
	}
	return filepath.ToSlash(r), true
}

func (w *Watcher) mark(rel string) {
	w.mu.Lock()
	w.dirty[rel] = struct{}{}
	w.mu.Unlock()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// addTree watches dir and every directory below it.
func (w *Watcher) addTree(dir string, markExisting bool) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir && !markExisting {
				return err // the root itself must be readable
			}
			return nil
		}
		rel, ok := w.rel(p)
		if !ok || (rel != "" && w.ignore(rel)) {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if markExisting && rel != "" {
			w.mark(rel)
		}
		if d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			w.mu.Lock()
			_, have := w.watched[p]
			w.mu.Unlock()
			if !have {
				if err := w.fsw.Add(p); err != nil {
					if errors.Is(err, os.ErrNotExist) {
						return nil
					}
					w.setDegraded(fmt.Sprintf("cannot watch %s: %v", p, err))
					return nil
				}
				w.mu.Lock()
				w.watched[p] = struct{}{}
				w.mu.Unlock()
			}
		}
		return nil
	})
}

func (w *Watcher) forget(abs string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	prefix := abs + string(filepath.Separator)
	for p := range w.watched {
		if p == abs || len(p) > len(prefix) && p[:len(prefix)] == prefix {
			delete(w.watched, p)
		}
	}
}

func (w *Watcher) readEvents(ctx context.Context) {
	for {
		select {
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			w.handle(ev)
		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				w.log.Warn("filesystem event queue overflowed; scheduling a full rescan")
				w.mark(RescanAll)
				continue
			}
			w.log.Warn("filesystem watcher error", "error", err)
		case <-ctx.Done():
			return
		}
	}
}

func (w *Watcher) handle(ev fsnotify.Event) {
	rel, ok := w.rel(ev.Name)
	if !ok || rel == "" || w.ignore(rel) {
		return
	}
	switch {
	case ev.Has(fsnotify.Create):
		w.mark(rel)
		if fi, err := os.Lstat(ev.Name); err == nil && fi.IsDir() {
			_ = w.addTree(ev.Name, true)
		}
	case ev.Has(fsnotify.Remove), ev.Has(fsnotify.Rename):
		w.forget(ev.Name)
		w.mark(rel)
	case ev.Has(fsnotify.Write):
		w.mark(rel)
	}
}

func (w *Watcher) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.dirty) == 0 {
		return nil
	}
	b := make([]string, 0, len(w.dirty))
	for p := range w.dirty {
		b = append(b, p)
	}
	w.dirty = map[string]struct{}{}
	return b
}

func (w *Watcher) flushLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.kick:
		}
		first := time.Now()
	quiet:
		for {
			t := time.NewTimer(w.debounce)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-w.kick:
				t.Stop()
				if time.Since(first) >= w.maxWait {
					break quiet
				}
			case <-t.C:
				break quiet
			}
		}
		if batch := w.take(); len(batch) > 0 {
			select {
			case w.out <- batch:
			case <-ctx.Done():
				return
			}
		}
	}
}
