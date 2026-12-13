package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	mrand "math/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/personal-cloud/personal-cloud/backend/internal/blobcrypt"
	"github.com/personal-cloud/personal-cloud/backend/internal/blobstore"
	"github.com/personal-cloud/personal-cloud/backend/internal/database"
)

var schemaSeq atomic.Int64

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	fs   *blobstore.Store
	dir  string
	log  *slog.Logger
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("pc_obj_%d_%d", os.Getpid(), schemaSeq.Add(1))
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, _ := pgxpool.ParseConfig(dsn)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns = 20
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := database.Migrate(ctx, pool, log); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fsStore, err := blobstore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	return &env{t: t, pool: pool, fs: fsStore, dir: dir, log: log}
}

func (e *env) store(opt Options) *Store { return New(e.fs, e.pool, opt, e.log) }

func (e *env) objectFiles() []string {
	var out []string
	e.fs.WalkIDs(func(id string, _ int64, _ time.Time) error { out = append(out, id); return nil }, nil)
	return out
}

func (e *env) count(q string) int {
	var n int
	if err := e.pool.QueryRow(context.Background(), q).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func data(n int) []byte { b := make([]byte, n); rand.Read(b); return b }

func read(t *testing.T, s *Store, id string) []byte {
	t.Helper()
	b, err := s.Open(id)
	if err != nil {
		t.Fatalf("open %s: %v", id, err)
	}
	defer b.Close()
	got, err := io.ReadAll(b)
	if err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return got
}

func put(t *testing.T, s *Store, p []byte) blobstore.PutResult {
	t.Helper()
	r, err := s.Put(context.Background(), bytes.NewReader(p))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(p)
	if r.Size != int64(len(p)) || !bytes.Equal(r.SHA256, sum[:]) {
		t.Fatalf("put result wrong: %+v", r)
	}
	return r
}

func TestDedupSharesOneObjectAndRefCountsSafely(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true})
	content := data(300_000)

	a, b, c := put(t, s, content), put(t, s, content), put(t, s, data(1000))
	if a.ID == b.ID {
		t.Fatal("logical ids must be distinct per reference")
	}
	if got := len(e.objectFiles()); got != 2 {
		t.Fatalf("want 2 physical objects (1 shared + 1 other), got %d", got)
	}
	if e.count(`SELECT count(*) FROM blob_refs`) != 3 {
		t.Fatal("want 3 references")
	}
	if !bytes.Equal(read(t, s, a.ID), content) || !bytes.Equal(read(t, s, b.ID), content) {
		t.Fatal("content mismatch")
	}

	// Deleting one reference must not remove content the other still needs.
	if err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, s, b.ID), content) {
		t.Fatal("shared content lost after deleting one of two references")
	}
	// Idempotent: deleting again is harmless and must not touch the survivor.
	if err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, s, b.ID), content) {
		t.Fatal("second delete of the same id damaged the shared object")
	}
	if err := s.Delete(b.ID); err != nil {
		t.Fatal(err)
	}
	if got := len(e.objectFiles()); got != 1 {
		t.Fatalf("shared object should be gone, files=%d", got)
	}
	if e.count(`SELECT count(*) FROM blob_objects`) != 1 {
		t.Fatal("registry row of removed object remains")
	}
	_ = s.Delete(c.ID)
	if len(e.objectFiles()) != 0 || e.count(`SELECT count(*) FROM blob_refs`) != 0 {
		t.Fatal("storage not empty after deleting everything")
	}
	// Unknown ids are not an error.
	id, _ := blobstore.NewID()
	if err := s.Delete(id); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("../../etc/passwd"); err == nil {
		t.Fatal("invalid id accepted")
	}
}

func TestDedupDisabledStoresEveryCopy(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: false})
	content := data(5000)
	put(t, s, content)
	put(t, s, content)
	if len(e.objectFiles()) != 2 {
		t.Fatal("dedup off must keep separate objects")
	}
}

func TestSameSizeDifferentContentNeverShared(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true})
	a, b := put(t, s, data(4096)), put(t, s, data(4096))
	if len(e.objectFiles()) != 2 {
		t.Fatal("different content must not be merged")
	}
	if bytes.Equal(read(t, s, a.ID), read(t, s, b.ID)) {
		t.Fatal("unexpected equal content")
	}
}

func TestConcurrentPutDeleteNeverLosesReferencedContent(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true})
	contents := [][]byte{data(70_000), data(20_000), data(150_000)}
	var mu sync.Mutex
	live := map[string]int{}
	var wg sync.WaitGroup
	var failed atomic.Bool
	for w := 0; w < 12; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rng := mrand.New(mrand.NewSource(int64(w)))
			var mine []string
			for i := 0; i < 40 && !failed.Load(); i++ {
				if len(mine) > 0 && rng.Intn(2) == 0 {
					k := rng.Intn(len(mine))
					id := mine[k]
					mine = append(mine[:k], mine[k+1:]...)
					mu.Lock()
					delete(live, id)
					mu.Unlock()
					if err := s.Delete(id); err != nil {
						t.Errorf("delete: %v", err)
						failed.Store(true)
					}
					continue
				}
				ci := rng.Intn(len(contents))
				r, err := s.Put(context.Background(), bytes.NewReader(contents[ci]))
				if err != nil {
					t.Errorf("put: %v", err)
					failed.Store(true)
					return
				}
				mine = append(mine, r.ID)
				mu.Lock()
				live[r.ID] = ci
				mu.Unlock()
				// Every reference we hold must be readable RIGHT NOW, even while others delete the other copies.
				b, err := s.Open(r.ID)
				if err != nil {
					t.Errorf("open just-stored object: %v", err)
					failed.Store(true)
					return
				}
				got, _ := io.ReadAll(b)
				b.Close()
				if !bytes.Equal(got, contents[ci]) {
					t.Errorf("content mismatch for %s", r.ID)
					failed.Store(true)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	if failed.Load() {
		return
	}
	for id, ci := range live {
		if !bytes.Equal(read(t, s, id), contents[ci]) {
			t.Fatalf("final read mismatch %s", id)
		}
	}

	s.SweepGarbage(context.Background(), 1000)
	if n := e.count(`SELECT count(*) FROM blob_refs r LEFT JOIN blob_objects o USING (physical_id) WHERE o.physical_id IS NULL`); n != 0 {
		t.Fatalf("%d refs without object", n)
	}
	rows, _ := e.pool.Query(context.Background(), `SELECT physical_id FROM blob_objects`)
	rowIDs := map[string]bool{}
	for rows.Next() {
		var id string
		rows.Scan(&id)
		rowIDs[id] = true
	}
	rows.Close()
	files := e.objectFiles()
	if len(files) != len(rowIDs) {
		t.Fatalf("files on disk %d != registry rows %d", len(files), len(rowIDs))
	}
	for _, f := range files {
		if !rowIDs[f] {
			t.Fatalf("file %s has no row", f)
		}
	}
	for id := range live {
		if err := s.Delete(id); err != nil {
			t.Fatal(err)
		}
	}
	s.SweepGarbage(context.Background(), 1000)
	if len(e.objectFiles()) != 0 || e.count(`SELECT count(*) FROM blob_objects`) != 0 {
		t.Fatal("leak: objects remain after every reference was deleted")
	}
}

func testKeys(t *testing.T) *blobcrypt.Keyring {
	t.Helper()
	k, _ := big.NewInt(0).SetString("1", 10)
	_ = k
	hex1, _ := blobcrypt.GenerateKey()
	kr, err := blobcrypt.ParseKeyFile([]byte(hex1))
	if err != nil {
		t.Fatal(err)
	}
	return kr
}

func TestEncryptionAtRest(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true, Keys: testKeys(t)})
	marker := bytes.Repeat([]byte("TOP-SECRET-MARKER-"), 20_000)
	r1 := put(t, s, marker)
	r2 := put(t, s, marker) // dedup must still work for encrypted objects

	files := e.objectFiles()
	if len(files) != 1 {
		t.Fatalf("encrypted duplicates should share one object, got %d", len(files))
	}
	raw, _ := os.ReadFile(filepath.Join(e.dir, "objects", files[0][:2], files[0][2:4], files[0]))
	if bytes.Contains(raw, []byte("TOP-SECRET-MARKER")) {
		t.Fatal("plaintext found on disk")
	}
	if !bytes.Equal(read(t, s, r1.ID), marker) || !bytes.Equal(read(t, s, r2.ID), marker) {
		t.Fatal("decrypted content mismatch")
	}

	b, _ := s.Open(r1.ID)
	buf := make([]byte, 100)
	if _, err := b.ReadAt(buf, 123_456); err != nil || !bytes.Equal(buf, marker[123_456:123_556]) {
		t.Fatalf("ReadAt: %v", err)
	}
	b.Close()

	want := sha256.Sum256(marker)
	if !bytes.Equal(r1.SHA256, want[:]) {
		t.Fatal("checksum must be over plaintext")
	}
	if e.count(`SELECT count(*) FROM blob_objects WHERE encrypted`) != 1 {
		t.Fatal("object not flagged encrypted")
	}
	// A different keyring cannot read it.
	other := e.store(Options{Dedup: true, Keys: testKeys(t)})
	if _, err := other.Open(r1.ID); err == nil {
		t.Fatal("opened with the wrong key")
	}
	// Tampering on disk is detected, not silently served.
	p := filepath.Join(e.dir, "objects", files[0][:2], files[0][2:4], files[0])
	raw[len(raw)/2] ^= 0xff
	os.WriteFile(p, raw, 0o600)
	b, err := s.Open(r1.ID)
	if err == nil {
		_, err = io.ReadAll(b)
		b.Close()
	}
	if err == nil {
		t.Fatal("tampered ciphertext was served")
	}
}

func TestEncryptionDoesNotDedupAgainstPlaintext(t *testing.T) {
	e := newEnv(t)
	plain := e.store(Options{Dedup: true})
	content := data(10_000)
	put(t, plain, content)
	enc := e.store(Options{Dedup: true, Keys: testKeys(t)})
	r := put(t, enc, content)
	if e.count(`SELECT count(*) FROM blob_objects`) != 2 || e.count(`SELECT count(*) FROM blob_objects WHERE encrypted`) != 1 {
		t.Fatal("new encrypted upload must not be satisfied by a plaintext object")
	}
	_ = r
}

func TestLegacyObjectsWithoutRegistryRowStillWork(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true})
	legacy, err := e.fs.Put(context.Background(), bytes.NewReader([]byte("pre-phase-5 content")))
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, s, legacy.ID); string(got) != "pre-phase-5 content" {
		t.Fatal("legacy read failed")
	}
	if err := s.Delete(legacy.ID); err != nil {
		t.Fatal(err)
	}
	if e.fs.Exists(legacy.ID) {
		t.Fatal("legacy object not deleted")
	}
}

func TestEncryptLegacyConvertsAndRefusesCorruptObjects(t *testing.T) {
	e := newEnv(t)
	plain := e.store(Options{Dedup: true})
	content := data(200_000)
	a := put(t, plain, content)
	b := put(t, plain, content)

	bad := put(t, plain, data(5000))
	badPath := filepath.Join(e.dir, "objects", bad.ID[:2], bad.ID[2:4], bad.ID)
	os.WriteFile(badPath, data(5000), 0o600)

	enc := e.store(Options{Dedup: true, Keys: testKeys(t)})
	n, err := enc.EncryptLegacy(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("want 1 converted (shared object), the corrupt one refused; got %d", n)
	}
	for _, id := range []string{a.ID, b.ID} {
		if !bytes.Equal(read(t, enc, id), content) {
			t.Fatal("content changed by conversion")
		}
	}
	if e.count(`SELECT count(*) FROM blob_objects WHERE encrypted AND state='active'`) != 1 {
		t.Fatal("expected one active encrypted object")
	}

	for _, f := range e.objectFiles() {
		raw, _ := os.ReadFile(filepath.Join(e.dir, "objects", f[:2], f[2:4], f))
		if bytes.Contains(raw, content[:64]) {
			t.Fatal("plaintext copy remains on disk")
		}
	}
}

func TestVerifyFindsMissingAndCorruptObjects(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true, Keys: testKeys(t)})
	good := put(t, s, data(1000))
	gone := put(t, s, data(2000))
	rot := put(t, s, data(3000))
	_ = good
	os.Remove(filepath.Join(e.dir, "objects", gone.ID[:2], gone.ID[2:4], gone.ID))
	rp := filepath.Join(e.dir, "objects", rot.ID[:2], rot.ID[2:4], rot.ID)
	raw, _ := os.ReadFile(rp)
	raw[len(raw)-1] ^= 1
	os.WriteFile(rp, raw, 0o600)

	var probs []Problem
	n, err := s.Verify(context.Background(), true, func(p Problem) { probs = append(probs, p) })
	if err != nil || n != 3 {
		t.Fatalf("verify: n=%d err=%v", n, err)
	}
	kinds := map[string]string{}
	for _, p := range probs {
		kinds[p.PhysicalID] = p.Kind
	}
	if kinds[gone.ID] != "missing" || kinds[rot.ID] != "checksum_mismatch" || len(probs) != 2 {
		t.Fatalf("unexpected problems: %+v", probs)
	}
}

func TestOrphansAreCleanedOnlyAfterGrace(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true, OrphanGrace: time.Hour})
	r := put(t, s, data(500)) // a reference no file version uses (crash between Put and CreateFile)

	if n, _ := s.ReleaseOrphanRefs(context.Background()); n != 0 {
		t.Fatal("fresh reference released inside the grace period")
	}
	e.pool.Exec(context.Background(), `UPDATE blob_refs SET created_at = now() - interval '2 hours'`)
	if n, err := s.ReleaseOrphanRefs(context.Background()); err != nil || n != 1 {
		t.Fatalf("orphan ref not released: n=%d err=%v", n, err)
	}
	if e.fs.Exists(r.ID) {
		t.Fatal("orphan object not removed")
	}

	id, _ := blobstore.NewID()
	orphan := filepath.Join(e.dir, "objects", id[:2], id[2:4], id)
	os.MkdirAll(filepath.Dir(orphan), 0o700)
	os.WriteFile(orphan, []byte("x"), 0o600)
	if n, _ := s.RemoveOrphanFiles(context.Background()); n != 0 {
		t.Fatal("fresh orphan file removed inside grace")
	}
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(orphan, old, old)
	if n, _ := s.RemoveOrphanFiles(context.Background()); n != 1 {
		t.Fatal("old orphan file not removed")
	}
}

func TestStatsReportSavings(t *testing.T) {
	e := newEnv(t)
	s := e.store(Options{Dedup: true})
	c := data(10_000)
	put(t, s, c)
	put(t, s, c)
	put(t, s, c)
	st, err := s.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.LogicalBytes != 30_000 || st.PhysicalBytes != 10_000 || st.SavedBytes != 20_000 || st.SharedObjects != 1 || st.References != 3 {
		t.Fatalf("stats: %+v", st)
	}
}
