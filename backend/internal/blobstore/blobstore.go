// Package blobstore keeps file contents on the host filesystem.

package blobstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	idLen    = 32
	dirPerm  = 0o700
	filePerm = 0o600
	copyBuf  = 256 << 10
)

// ErrNotFound is returned when an object does not exist on disk.
var ErrNotFound = errors.New("blobstore: object not found")

// ErrInvalidID is returned for identifiers that this store never generates.
var ErrInvalidID = errors.New("blobstore: invalid object id")

// Store is a filesystem-backed object store rooted at one directory.
type Store struct {
	root    string
	objects string
	tmp     string
}

func Open(root string) (*Store, error) {
	if root == "" || !filepath.IsAbs(root) {
		return nil, fmt.Errorf("blobstore: root %q must be an absolute path", root)
	}
	s := &Store{root: filepath.Clean(root)}
	s.objects = filepath.Join(s.root, "objects")
	s.tmp = filepath.Join(s.root, "tmp")
	for _, d := range []string{s.root, s.objects, s.tmp} {
		if err := os.MkdirAll(d, dirPerm); err != nil {
			return nil, fmt.Errorf("blobstore: create %s: %w", d, err)
		}
	}
	probe, err := os.CreateTemp(s.tmp, "probe-*")
	if err != nil {
		return nil, fmt.Errorf("blobstore: storage directory %s is not writable by uid %d: %w "+
			"(host directory ownership must match the container user; see docs/troubleshooting.md)", s.root, os.Getuid(), err)
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return s, nil
}

func (s *Store) Root() string { return s.root }

func NewID() (string, error) {
	var b [idLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("blobstore: generate id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func ValidID(id string) bool {
	if len(id) != idLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (s *Store) path(id string) (string, error) {
	if !ValidID(id) {
		return "", ErrInvalidID
	}
	return filepath.Join(s.objects, id[0:2], id[2:4], id), nil
}

// PutResult describes a stored object.
type PutResult struct {
	ID     string
	Size   int64
	SHA256 []byte
}

func (s *Store) Put(ctx context.Context, r io.Reader) (PutResult, error) {
	id, err := NewID()
	if err != nil {
		return PutResult{}, err
	}
	final, err := s.path(id)
	if err != nil {
		return PutResult{}, err
	}
	tmp, err := os.CreateTemp(s.tmp, "up-*")
	if err != nil {
		return PutResult{}, fmt.Errorf("blobstore: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(tmp, h), &ctxReader{ctx: ctx, r: r}, make([]byte, copyBuf))
	if err != nil {
		return PutResult{}, err
	}
	if err := tmp.Sync(); err != nil {
		return PutResult{}, fmt.Errorf("blobstore: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return PutResult{}, fmt.Errorf("blobstore: close: %w", err)
	}
	if err := os.Chmod(tmpName, filePerm); err != nil {
		return PutResult{}, fmt.Errorf("blobstore: chmod: %w", err)
	}
	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return PutResult{}, fmt.Errorf("blobstore: create object dir: %w", err)
	}
	if err := os.Rename(tmpName, final); err != nil {
		return PutResult{}, fmt.Errorf("blobstore: commit: %w", err)
	}
	committed = true
	_ = syncDir(dir) // persist the rename; failure is not fatal for correctness of the data itself
	return PutResult{ID: id, Size: n, SHA256: h.Sum(nil)}, nil
}

// Blob is a readable stored object.
type Blob interface {
	io.Reader
	io.ReaderAt
	io.Seeker
	io.Closer
}

// Open returns a handle for reading.
func (s *Store) Open(id string) (Blob, error) {
	return s.OpenFile(id)
}

func (s *Store) OpenFile(id string) (*os.File, error) {
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("blobstore: open: %w", err)
	}
	return f, nil
}

// Delete removes an object.
func (s *Store) Delete(id string) error {
	p, err := s.path(id)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("blobstore: delete: %w", err)
	}
	return nil
}

func (s *Store) Exists(id string) bool {
	p, err := s.path(id)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func (s *Store) CleanTemp(maxAge time.Duration) (int, error) {
	entries, err := os.ReadDir(s.tmp)
	if err != nil {
		return 0, fmt.Errorf("blobstore: read tmp: %w", err)
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if os.Remove(filepath.Join(s.tmp, e.Name())) == nil {
			removed++
		}
	}
	return removed, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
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

// Staged is an object that has been fully written to a temporary file but is not yet part of the store.
type Staged struct {
	store *Store
	path  string

	Size int64

	SHA256 []byte

	StoredSize int64
	done       bool
}

type WrapFunc func(dst io.Writer) (io.WriteCloser, error)

func (s *Store) Stage(ctx context.Context, r io.Reader, wrap WrapFunc) (*Staged, error) {
	tmp, err := os.CreateTemp(s.tmp, "up-*")
	if err != nil {
		return nil, fmt.Errorf("blobstore: create temp file: %w", err)
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	var dst io.Writer = tmp
	var wc io.WriteCloser
	if wrap != nil {
		if wc, err = wrap(tmp); err != nil {
			return nil, err
		}
		dst = wc
	}
	h := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(dst, h), &ctxReader{ctx: ctx, r: r}, make([]byte, copyBuf))
	if err != nil {
		return nil, err
	}
	if wc != nil {
		if err := wc.Close(); err != nil {
			return nil, fmt.Errorf("blobstore: finish encryption: %w", err)
		}
	}
	if err := tmp.Sync(); err != nil {
		return nil, fmt.Errorf("blobstore: sync: %w", err)
	}
	st, err := tmp.Stat()
	if err != nil {
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("blobstore: close: %w", err)
	}
	if err := os.Chmod(name, filePerm); err != nil {
		return nil, fmt.Errorf("blobstore: chmod: %w", err)
	}
	ok = true
	return &Staged{store: s, path: name, Size: n, SHA256: h.Sum(nil), StoredSize: st.Size()}, nil
}

func (st *Staged) Commit(id string) error {
	if st.done {
		return errors.New("blobstore: staged object already finished")
	}
	final, err := st.store.path(id)
	if err != nil {
		return err
	}
	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return fmt.Errorf("blobstore: create object dir: %w", err)
	}
	if err := os.Rename(st.path, final); err != nil {
		return fmt.Errorf("blobstore: commit: %w", err)
	}
	st.done = true
	_ = syncDir(dir)
	return nil
}

// Discard removes the staged file.
func (st *Staged) Discard() {
	if !st.done {
		st.done = true
		_ = os.Remove(st.path)
	}
}

func (s *Store) Stored(id string) (int64, error) {
	p, err := s.path(id)
	if err != nil {
		return 0, err
	}
	fi, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func (s *Store) Replace(id string, st *Staged) error {
	final, err := s.path(id)
	if err != nil {
		return err
	}
	if err := os.Rename(st.path, final); err != nil {
		return fmt.Errorf("blobstore: replace: %w", err)
	}
	st.done = true
	_ = syncDir(filepath.Dir(final))
	return nil
}

// WalkIDs calls fn for every object id on disk with its size and modification time.
func (s *Store) WalkIDs(fn func(id string, size int64, mod time.Time) error, bad func(path string)) error {
	return filepath.WalkDir(s.objects, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !ValidID(d.Name()) {
			if bad != nil {
				bad(p)
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return fn(d.Name(), info.Size(), info.ModTime())
	})
}

func (s *Store) TempDir() string { return s.tmp }
