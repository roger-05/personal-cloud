package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/desktop/internal/api"
	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

func shaHex(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// liar is a minimal sync server whose answers a test can falsify.
type liar struct {
	mu          sync.Mutex
	entries     map[string]api.Entry
	content     map[string]string
	feed        []api.Entry
	cursor      int64
	lookupLive  map[string]bool
	contentHits atomic.Int32
}

func newLiar() *liar {
	return &liar{entries: map[string]api.Entry{}, content: map[string]string{}, lookupLive: map[string]bool{}, cursor: 5}
}

func (l *liar) addFile(id, name, body string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.entries[id] = api.Entry{Kind: "file", ID: id, Name: name, Revision: 1, Version: 1, Size: int64(len(body)), SHA256: shaHex(body), ModifiedAt: &now}
	l.content[id] = body
}

func (l *liar) handler() http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /api/v1/sync/tree", func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		var es []api.Entry
		for _, e := range l.entries {
			es = append(es, e)
		}
		write(w, api.TreePage{Entries: es, Cursor: l.cursor})
	})
	mux.HandleFunc("GET /api/v1/sync/changes", func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		es := l.feed
		l.feed = nil
		if len(es) > 0 {
			l.cursor++
		}
		for _, e := range es {
			if !e.Deleted {
				l.entries[e.ID] = e
			}
		}
		write(w, api.ChangePage{Entries: append([]api.Entry{}, es...), Cursor: l.cursor})
	})
	mux.HandleFunc("GET /api/v1/sync/entries/{id}", func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		id := r.PathValue("id")
		e, ok := l.entries[id]
		if !ok || !l.lookupLive[id] {
			write(w, map[string]any{"entry": api.Entry{ID: id, Deleted: true}})
			return
		}
		write(w, map[string]any{"entry": e})
	})
	mux.HandleFunc("GET /api/v1/sync/files/{id}/content", func(w http.ResponseWriter, r *http.Request) {
		l.contentHits.Add(1)
		l.mu.Lock()
		body := l.content[r.PathValue("id")]
		l.mu.Unlock()
		_, _ = io.WriteString(w, body)
	})
	return mux
}

func (l *liar) engine(t *testing.T) (*Engine, string) {
	t.Helper()
	srv := httptest.NewServer(l.handler())
	t.Cleanup(srv.Close)
	root := t.TempDir()
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	hc, tcfg, _ := api.NewHTTPClient("")
	e, err := New(Config{Root: root, ServerURL: srv.URL, DeviceName: "t", Client: api.New(srv.URL, "pcd_x", hc, tcfg), DB: db,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Settle: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.prepare(); err != nil {
		t.Fatal(err)
	}
	return e, root
}

func (e *Engine) syncOnce(t *testing.T) {
	t.Helper()
	e.SyncNow(false)
	if err := e.cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestALocalFileIsOnlyDeletedAfterTheServerConfirmsItIsGone(t *testing.T) {
	l := newLiar()
	l.addFile("f1", "a.txt", "precious content")
	e, root := l.engine(t)
	e.syncOnce(t)
	target := filepath.Join(root, "a.txt")
	if b, _ := os.ReadFile(target); string(b) != "precious content" {
		t.Fatalf("initial download: %q", b)
	}

	// The feed says f1 was deleted, but asking about it directly says it exists: a stale or corrupted feed.
	l.mu.Lock()
	l.feed = []api.Entry{{Kind: "file", ID: "f1", Deleted: true, Revision: 2}}
	l.lookupLive["f1"] = true
	l.mu.Unlock()
	e.syncOnce(t)
	if b, err := os.ReadFile(target); err != nil || string(b) != "precious content" {
		t.Fatalf("the file was deleted on the strength of a feed entry the server itself contradicts (err=%v)", err)
	}
	if n := e.Status().Counters.DeletedLocal; n != 0 {
		t.Errorf("DeletedLocal = %d", n)
	}

	// Once the server confirms, it goes - to the trash folder, not oblivion.
	l.mu.Lock()
	l.lookupLive["f1"] = false
	l.mu.Unlock()
	e.syncOnce(t)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("confirmed deletion was not applied: %v", err)
	}
	found := false
	_ = filepath.WalkDir(filepath.Join(root, MetaDir, "trash"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); string(b) == "precious content" {
				found = true
			}
		}
		return nil
	})
	if !found {
		t.Error("the deleted file's content must be kept in the trash folder")
	}
}

func TestDownloadedBytesThatDoNotMatchTheirChecksumAreNeverInstalled(t *testing.T) {
	l := newLiar()
	l.addFile("f1", "doc.txt", "the genuine content")
	l.mu.Lock()
	l.content["f1"] = "corrupted in transit!!"
	l.mu.Unlock()
	e, root := l.engine(t)
	e.syncOnce(t)
	if _, err := os.Stat(filepath.Join(root, "doc.txt")); !os.IsNotExist(err) {
		t.Fatal("a file whose bytes do not match the announced checksum was installed")
	}
	if n := e.Status().Counters.Downloaded; n != 0 {
		t.Errorf("Downloaded = %d", n)
	}

	entries, _ := os.ReadDir(filepath.Join(root, MetaDir, "tmp"))
	for _, ent := range entries {
		t.Errorf("leftover in tmp: %s", ent.Name())
	}
}

func TestContentAnnouncedAgainWithIdenticalBytesIsNotDownloadedAgain(t *testing.T) {
	l := newLiar()
	l.addFile("f1", "a.txt", "same bytes")
	e, root := l.engine(t)
	e.syncOnce(t)
	if l.contentHits.Load() != 1 {
		t.Fatalf("first sync downloaded %d times", l.contentHits.Load())
	}

	now := time.Now()
	l.mu.Lock()
	l.feed = []api.Entry{{Kind: "file", ID: "f1", Name: "a.txt", Revision: 9, Version: 4, Size: 10, SHA256: shaHex("same bytes"), ModifiedAt: &now}}
	l.mu.Unlock()
	e.syncOnce(t)
	e.syncOnce(t)
	if n := l.contentHits.Load(); n != 1 {
		t.Errorf("identical content was downloaded %d times", n)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(b) != "same bytes" {
		t.Errorf("file damaged: %q", b)
	}
	if b, _ := e.db.LoadBase(); len(b) != 1 || b[0].Version != 4 {
		t.Errorf("the record should now track version 4: %+v", b)
	}
}
