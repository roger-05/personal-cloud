package engine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

// MetaDir is the engine's private directory inside the synchronized folder.
const MetaDir = ".pcsync"

// DefaultIgnore are base-name patterns that are never synchronized: editor swap and lock files, OS metadata, and the engine's own temporary...
var DefaultIgnore = []string{
	".DS_Store", "Thumbs.db", "desktop.ini", ".Trash-*", ".directory",
	"~$*", ".~lock.*#", "*.swp", "*.swx", ".*.swp", "*.tmp~", "*.pcsync-tmp",
}

func IgnoreFunc(extra []string) func(rel string) bool {
	pats := append(append([]string{}, DefaultIgnore...), extra...)
	return func(rel string) bool {
		if rel == MetaDir || strings.HasPrefix(rel, MetaDir+"/") {
			return true
		}
		for _, seg := range strings.Split(rel, "/") {
			for _, p := range pats {
				if ok, _ := path.Match(p, seg); ok {
					return true
				}
			}
		}
		return false
	}
}

// LocalItem is one file or directory found on disk.
type LocalItem struct {
	Path    string
	Kind    string
	Size    int64
	MtimeNs int64
	SHA     string // files only; "" while Unsettled
	// Unsettled files were modified moments ago (or while being read).
	Unsettled bool
}

// Scanner keeps an in-memory picture of the synchronized folder and refreshes it either completely or for just the paths a batch of events...
type Scanner struct {
	root   string
	db     *state.DB
	ignore func(string) bool
	settle time.Duration

	mu    sync.Mutex
	items map[string]*LocalItem

	hashed atomic.Int64
}

func NewScanner(root string, db *state.DB, ignore func(string) bool, settle time.Duration) *Scanner {
	return &Scanner{root: root, db: db, ignore: ignore, settle: settle, items: map[string]*LocalItem{}}
}

func (s *Scanner) HashedFiles() int64 { return s.hashed.Load() }

func (s *Scanner) abs(rel string) string { return filepath.Join(s.root, filepath.FromSlash(rel)) }

func (s *Scanner) Snapshot() map[string]LocalItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]LocalItem, len(s.items))
	for k, v := range s.items {
		out[k] = *v
	}
	return out
}

func (s *Scanner) Full(ctx context.Context, base map[string]state.Base, deep bool) (unsettled int, err error) {
	seen := map[string]struct{}{}
	var pending []state.HashEntry
	err = filepath.WalkDir(s.root, func(p string, d fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			return nil // vanished or unreadable; it is simply not there
		}
		rel, ok := relPath(s.root, p)
		if !ok || rel == "" {
			return nil
		}
		if s.ignore(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		it, unsettledNow := s.stat(ctx, rel, p, d, base, deep, &pending)
		if it == nil {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		seen[rel] = struct{}{}
		if unsettledNow {
			unsettled++
		}
		s.mu.Lock()
		s.items[rel] = it
		s.mu.Unlock()
		return nil
	})
	if err != nil {
		return unsettled, err
	}
	s.mu.Lock()
	for rel := range s.items {
		if _, ok := seen[rel]; !ok {
			delete(s.items, rel)
		}
	}
	s.mu.Unlock()
	return unsettled, s.db.PutHashes(pending)
}

// Paths refreshes only the named paths (and everything below those that are directories).
func (s *Scanner) Paths(ctx context.Context, rels []string, base map[string]state.Base) (unsettled int, err error) {
	var pending []state.HashEntry
	for _, rel := range rels {
		if ctx.Err() != nil {
			return unsettled, ctx.Err()
		}
		if rel == "" || s.ignore(rel) {
			continue
		}
		p := s.abs(rel)
		fi, lerr := os.Lstat(p)
		if lerr != nil || !(fi.IsDir() || fi.Mode().IsRegular()) {
			s.remove(rel)
			continue
		}
		s.ensureAncestors(ctx, rel, base, &pending)
		if !fi.IsDir() {
			it, u := s.stat(ctx, rel, p, fs.FileInfoToDirEntry(fi), base, false, &pending)
			if it != nil {
				s.put(it)
				if u {
					unsettled++
				}
			}
			continue
		}

		seen := map[string]struct{}{rel: {}}
		_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, werr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if werr != nil {
				return nil
			}
			r, ok := relPath(s.root, q)
			if !ok {
				return nil
			}
			if r != rel && s.ignore(r) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			it, u := s.stat(ctx, r, q, d, base, false, &pending)
			if it == nil {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			seen[r] = struct{}{}
			if u {
				unsettled++
			}
			s.put(it)
			return nil
		})
		s.mu.Lock()
		for r := range s.items {
			if strings.HasPrefix(r, rel+"/") {
				if _, ok := seen[r]; !ok {
					delete(s.items, r)
				}
			}
		}
		s.mu.Unlock()
	}
	return unsettled, s.db.PutHashes(pending)
}

func (s *Scanner) put(it *LocalItem) {
	s.mu.Lock()
	s.items[it.Path] = it
	s.mu.Unlock()
}

func (s *Scanner) remove(rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, rel)
	for r := range s.items {
		if strings.HasPrefix(r, rel+"/") {
			delete(s.items, r)
		}
	}
}

// ensureAncestors makes sure every parent directory of rel is in the picture, so a child reported before its parent never looks orphaned.
func (s *Scanner) ensureAncestors(ctx context.Context, rel string, base map[string]state.Base, pending *[]state.HashEntry) {
	for dir := path.Dir(rel); dir != "." && dir != ""; dir = path.Dir(dir) {
		s.mu.Lock()
		_, have := s.items[dir]
		s.mu.Unlock()
		if have {
			continue
		}
		if fi, err := os.Lstat(s.abs(dir)); err == nil && fi.IsDir() && !s.ignore(dir) {
			if it, _ := s.stat(ctx, dir, s.abs(dir), fs.FileInfoToDirEntry(fi), base, false, pending); it != nil {
				s.put(it)
			}
		}
	}
}

// stat describes one directory entry, computing (or reusing) the checksum of files.
func (s *Scanner) stat(ctx context.Context, rel, abs string, d fs.DirEntry, base map[string]state.Base, deep bool, pending *[]state.HashEntry) (*LocalItem, bool) {
	if d.Type()&fs.ModeSymlink != 0 {
		return nil, false
	}
	fi, err := d.Info()
	if err != nil {
		return nil, false
	}
	if fi.IsDir() {
		return &LocalItem{Path: rel, Kind: state.KindDir, MtimeNs: fi.ModTime().UnixNano()}, false
	}
	if !fi.Mode().IsRegular() {
		return nil, false
	}
	it := &LocalItem{Path: rel, Kind: state.KindFile, Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}

	if !deep {
		// A checksum recorded for exactly this size and modification time is certain, even for a file that was written a moment ago (the engine's own...
		if sha, ok := s.db.CachedHash(rel, it.Size, it.MtimeNs); ok {
			it.SHA = sha
			return it, false
		}

		if b, ok := base[rel]; ok && b.Kind == state.KindFile && b.Size == it.Size && b.MtimeNs == it.MtimeNs && b.SHA256 != "" {
			it.SHA = b.SHA256
			*pending = append(*pending, state.HashEntry{Path: rel, Size: it.Size, MtimeNs: it.MtimeNs, SHA256: it.SHA})
			return it, false
		}
	}
	if s.settle > 0 && time.Since(fi.ModTime()) < s.settle {
		it.Unsettled = true
		return it, true
	}
	sha, herr := s.hashFile(ctx, abs)
	if herr != nil {
		return nil, false
	}

	if fi2, err := os.Stat(abs); err != nil || fi2.Size() != it.Size || fi2.ModTime().UnixNano() != it.MtimeNs {
		it.Unsettled = true
		return it, true
	}
	it.SHA = sha
	*pending = append(*pending, state.HashEntry{Path: rel, Size: it.Size, MtimeNs: it.MtimeNs, SHA256: sha})
	return it, false
}

func (s *Scanner) hashFile(ctx context.Context, abs string) (string, error) {
	s.hashed.Add(1)
	return HashFile(ctx, abs)
}

func HashFile(ctx context.Context, abs string) (string, error) {
	f, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx: ctx, r: bufio.NewReaderSize(f, 1<<20)}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func relPath(root, abs string) (string, bool) {
	r, err := filepath.Rel(root, abs)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	if r == "." {
		return "", true
	}
	return filepath.ToSlash(r), true
}
