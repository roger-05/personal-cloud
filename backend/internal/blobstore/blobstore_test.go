package blobstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "storage"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPutOpenRoundTrip(t *testing.T) {
	s := newStore(t)
	data := bytes.Repeat([]byte("personal cloud "), 100_000)
	res, err := s.Put(context.Background(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if res.Size != int64(len(data)) {
		t.Errorf("size = %d", res.Size)
	}
	want := sha256.Sum256(data)
	if !bytes.Equal(res.SHA256, want[:]) {
		t.Error("sha256 mismatch")
	}
	f, err := s.Open(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, _ := io.ReadAll(f)
	if !bytes.Equal(got, data) {
		t.Error("content mismatch")
	}
}

func TestIDsAreUniqueAndWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id, err := NewID()
		if err != nil || !ValidID(id) || seen[id] {
			t.Fatalf("bad or duplicate id %q (%v)", id, err)
		}
		seen[id] = true
	}
}

func TestPathTraversalIDsAreRejected(t *testing.T) {
	s := newStore(t)
	// A real object outside the store that a traversal would reach.
	outside := filepath.Join(filepath.Dir(s.Root()), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		"", "../secret.txt", "../../secret.txt", "..", ".", "/etc/passwd",
		strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("A", 32),
		strings.Repeat("g", 32), "aaaa/../../../secret.txt" + strings.Repeat("a", 8),
		strings.Repeat("a", 30) + "\x00a", strings.Repeat("a", 31) + "/",
	}
	for _, id := range bad {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true", id)
		}
		if _, err := s.Open(id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Open(%q) err = %v, want ErrInvalidID", id, err)
		}
		if err := s.Delete(id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Delete(%q) err = %v, want ErrInvalidID", id, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("file outside the store was touched")
	}
}

func TestFailedPutLeavesNothingBehind(t *testing.T) {
	s := newStore(t)
	boom := errors.New("client went away")
	r := io.MultiReader(strings.NewReader("partial"), errReader{boom})
	if _, err := s.Put(context.Background(), r); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if n := countFiles(t, s.Root()); n != 0 {
		t.Fatalf("%d files left behind", n)
	}
}

func TestCancelledContextAbortsPut(t *testing.T) {
	s := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Put(ctx, strings.NewReader("data")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if n := countFiles(t, s.Root()); n != 0 {
		t.Fatalf("%d files left behind", n)
	}
}

func TestDeleteIsIdempotent(t *testing.T) {
	s := newStore(t)
	res, _ := s.Put(context.Background(), strings.NewReader("x"))
	if !s.Exists(res.ID) {
		t.Fatal("object should exist")
	}
	for i := 0; i < 2; i++ {
		if err := s.Delete(res.ID); err != nil {
			t.Fatal(err)
		}
	}
	if s.Exists(res.ID) {
		t.Fatal("object should be gone")
	}
	if _, err := s.Open(res.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestPermissionsArePrivate(t *testing.T) {
	s := newStore(t)
	res, _ := s.Put(context.Background(), strings.NewReader("x"))
	p, _ := s.path(res.ID)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("object mode = %o, want 600", info.Mode().Perm())
	}
	dirInfo, _ := os.Stat(filepath.Dir(p))
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %o, want 700", dirInfo.Mode().Perm())
	}
}

func TestCleanTempOnlyRemovesOldFiles(t *testing.T) {
	s := newStore(t)
	oldF := filepath.Join(s.tmp, "up-old")
	newF := filepath.Join(s.tmp, "up-new")
	for _, f := range []string{oldF, newF} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldF, past, past); err != nil {
		t.Fatal(err)
	}
	n, err := s.CleanTemp(24 * time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("removed %d, err %v", n, err)
	}
	if _, err := os.Stat(newF); err != nil {
		t.Error("recent temp file must be kept")
	}
}

func TestOpenRejectsUnwritableOrRelativeRoot(t *testing.T) {
	if _, err := Open("relative/path"); err == nil {
		t.Error("relative root must be rejected")
	}
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	for _, d := range []string{"objects", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"tmp", "objects"} {
		p := filepath.Join(dir, d)
		if err := os.Chmod(p, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Errorf("expected a clear 'not writable' error, got %v", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func countFiles(t *testing.T, root string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}
