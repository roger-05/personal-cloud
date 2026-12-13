// Package objstore adds content deduplication, reference counting and optional encryption at rest on top of the filesystem blobstore.

package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/personal-cloud/personal-cloud/backend/internal/blobcrypt"
	"github.com/personal-cloud/personal-cloud/backend/internal/blobstore"
)

// Options configures a Store.
type Options struct {
	Dedup bool
	// Keys enables encryption at rest for new objects.
	Keys *blobcrypt.Keyring
	// OrphanGrace is how old an unreferenced row or file must be before the maintenance pass removes it.
	OrphanGrace time.Duration
}

// Store implements the files.BlobStore interface.
type Store struct {
	fs   *blobstore.Store
	pool *pgxpool.Pool
	opt  Options
	log  *slog.Logger

	scanMu   sync.Mutex
	lastScan time.Time
}

func New(fsStore *blobstore.Store, pool *pgxpool.Pool, opt Options, log *slog.Logger) *Store {
	if opt.OrphanGrace <= 0 {
		opt.OrphanGrace = 24 * time.Hour
	}
	return &Store{fs: fsStore, pool: pool, opt: opt, log: log}
}

func (s *Store) Encrypting() bool { return s.opt.Keys != nil }

func (s *Store) Deduplicating() bool { return s.opt.Dedup }

func (s *Store) Keys() *blobcrypt.Keyring { return s.opt.Keys }

func (s *Store) FS() *blobstore.Store { return s.fs }

const lockSQL = `SELECT pg_advisory_xact_lock(hashtextextended($1, 7))`

func lockKey(sum []byte) string { return fmt.Sprintf("%x", sum) }

func (s *Store) Put(ctx context.Context, r io.Reader) (blobstore.PutResult, error) {
	var wrap blobstore.WrapFunc
	encrypted := s.opt.Keys != nil
	if encrypted {
		wrap = func(dst io.Writer) (io.WriteCloser, error) { return s.opt.Keys.NewWriter(dst) }
	}
	st, err := s.fs.Stage(ctx, r, wrap)
	if err != nil {
		return blobstore.PutResult{}, err
	}
	defer st.Discard()
	return s.register(ctx, st, encrypted)
}

func (s *Store) keyID() *string {
	if s.opt.Keys == nil {
		return nil
	}
	id := s.opt.Keys.ActiveKeyID()
	return &id
}

func (s *Store) register(ctx context.Context, st *blobstore.Staged, encrypted bool) (blobstore.PutResult, error) {
	logical, err := blobstore.NewID()
	if err != nil {
		return blobstore.PutResult{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return blobstore.PutResult{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, lockSQL, lockKey(st.SHA256)); err != nil {
		return blobstore.PutResult{}, err
	}

	if s.opt.Dedup {
		rows, err := tx.Query(ctx, `SELECT physical_id FROM blob_objects
			WHERE sha256 = $1 AND size_bytes = $2 AND encrypted = $3
			ORDER BY (state = 'active') DESC, created_at LIMIT 5 FOR UPDATE`, st.SHA256, st.Size, encrypted)
		if err != nil {
			return blobstore.PutResult{}, err
		}
		var cands []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return blobstore.PutResult{}, err
			}
			cands = append(cands, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return blobstore.PutResult{}, err
		}
		for _, phys := range cands {
			if !s.fs.Exists(phys) { // never point a new reference at a missing object
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE blob_objects SET state = 'active', garbage_since = NULL WHERE physical_id = $1`, phys); err != nil {
				return blobstore.PutResult{}, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO blob_refs (storage_id, physical_id) VALUES ($1, $2)`, logical, phys); err != nil {
				return blobstore.PutResult{}, err
			}
			if err := tx.Commit(ctx); err != nil {
				return blobstore.PutResult{}, err
			}
			return blobstore.PutResult{ID: logical, Size: st.Size, SHA256: st.SHA256}, nil
		}
	}

	// New physical object.
	if err := st.Commit(logical); err != nil {
		return blobstore.PutResult{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = s.fs.Delete(logical)
		}
	}()
	if _, err := tx.Exec(ctx, `INSERT INTO blob_objects (physical_id, sha256, size_bytes, encrypted, key_id)
		VALUES ($1, $2, $3, $4, $5)`, logical, st.SHA256, st.Size, encrypted, s.keyID()); err != nil {
		return blobstore.PutResult{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO blob_refs (storage_id, physical_id) VALUES ($1, $1)`, logical); err != nil {
		return blobstore.PutResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return blobstore.PutResult{}, err
	}
	ok = true
	return blobstore.PutResult{ID: logical, Size: st.Size, SHA256: st.SHA256}, nil
}

type objInfo struct {
	physical  string
	encrypted bool
	known     bool
}

func (s *Store) lookup(ctx context.Context, logical string) (objInfo, error) {
	var oi objInfo
	err := s.pool.QueryRow(ctx, `SELECT o.physical_id, o.encrypted FROM blob_refs r
		JOIN blob_objects o ON o.physical_id = r.physical_id WHERE r.storage_id = $1`, logical).
		Scan(&oi.physical, &oi.encrypted)
	switch {
	case err == nil:
		oi.known = true
		return oi, nil
	case errors.Is(err, pgx.ErrNoRows):
		return objInfo{physical: logical}, nil
	}
	return objInfo{}, err
}

func (s *Store) Open(logical string) (blobstore.Blob, error) {
	if !blobstore.ValidID(logical) {
		return nil, blobstore.ErrInvalidID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	oi, err := s.lookup(ctx, logical)
	if err != nil {
		return nil, fmt.Errorf("objstore: lookup: %w", err)
	}
	f, err := s.fs.OpenFile(oi.physical)
	if err != nil {
		return nil, err
	}
	if !oi.encrypted {
		return f, nil
	}
	if s.opt.Keys == nil {
		f.Close()
		return nil, errors.New("objstore: object is encrypted but no encryption key is configured")
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	r, err := s.opt.Keys.Open(f, fi.Size(), f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return r, nil
}

// Delete drops the reference for logical and removes the physical object once nothing refers to it.
func (s *Store) Delete(logical string) error {
	if !blobstore.ValidID(logical) {
		return blobstore.ErrInvalidID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var phys string
	var sum []byte
	err := s.pool.QueryRow(ctx, `SELECT o.physical_id, o.sha256 FROM blob_refs r
		JOIN blob_objects o ON o.physical_id = r.physical_id WHERE r.storage_id = $1`, logical).Scan(&phys, &sum)
	if errors.Is(err, pgx.ErrNoRows) {
		// No reference.
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blob_objects WHERE physical_id = $1)`, logical).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		return s.fs.Delete(logical)
	}
	if err != nil {
		return err
	}
	if err := s.dropRef(ctx, logical, phys, sum); err != nil {
		return err
	}
	return s.finalize(ctx, phys)
}

func (s *Store) dropRef(ctx context.Context, logical, phys string, sum []byte) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, lockSQL, lockKey(sum)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM blob_refs WHERE storage_id = $1`, logical); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE blob_objects o SET state = 'garbage', garbage_since = now()
		WHERE o.physical_id = $1 AND o.state = 'active'
		  AND NOT EXISTS (SELECT 1 FROM blob_refs r WHERE r.physical_id = o.physical_id)`, phys); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// finalize unlinks phys if (and only if) it is still garbage with zero refs.
func (s *Store) finalize(ctx context.Context, phys string) error {
	var sum []byte
	err := s.pool.QueryRow(ctx, `SELECT sha256 FROM blob_objects WHERE physical_id = $1`, phys).Scan(&sum)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, lockSQL, lockKey(sum)); err != nil {
		return err
	}
	var state string
	var refs int
	err = tx.QueryRow(ctx, `SELECT o.state, (SELECT count(*) FROM blob_refs r WHERE r.physical_id = o.physical_id)
		FROM blob_objects o WHERE o.physical_id = $1 FOR UPDATE`, phys).Scan(&state, &refs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state != "garbage" || refs != 0 {
		return nil
	}
	if err := s.fs.Delete(phys); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM blob_objects WHERE physical_id = $1`, phys); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) CleanTemp(maxAge time.Duration) (int, error) { return s.fs.CleanTemp(maxAge) }

func (s *Store) Maintain(ctx context.Context) {
	if n, err := s.SweepGarbage(ctx, 1000); err != nil {
		s.log.Error("object garbage sweep failed", "error", err)
	} else if n > 0 {
		s.log.Info("unreferenced objects removed", "count", n)
	}
	if n, err := s.ReleaseOrphanRefs(ctx); err != nil {
		s.log.Error("orphan reference scan failed", "error", err)
	} else if n > 0 {
		s.log.Warn("released references that no file version used (interrupted uploads)", "count", n)
	}
	s.scanMu.Lock()
	due := time.Since(s.lastScan) > time.Hour
	if due {
		s.lastScan = time.Now()
	}
	s.scanMu.Unlock()
	if due {
		if n, err := s.RemoveOrphanFiles(ctx); err != nil {
			s.log.Error("orphan file scan failed", "error", err)
		} else if n > 0 {
			s.log.Warn("removed object files that no database row described", "count", n)
		}
	}
}

func (s *Store) SweepGarbage(ctx context.Context, limit int) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT physical_id FROM blob_objects WHERE state = 'garbage' ORDER BY garbage_since LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	n := 0
	for _, id := range ids {
		if err := s.finalize(ctx, id); err != nil {
			s.log.Error("failed to remove object", "physical_id", id, "error", err)
			continue
		}
		var still bool
		_ = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blob_objects WHERE physical_id = $1)`, id).Scan(&still)
		if !still {
			n++
		}
	}
	return n, rows.Err()
}

// ReleaseOrphanRefs drops references older than the grace period that no file or version row uses.
func (s *Store) ReleaseOrphanRefs(ctx context.Context) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.storage_id FROM blob_refs r
		WHERE r.created_at < now() - make_interval(secs => $1)
		  AND NOT EXISTS (SELECT 1 FROM file_versions v WHERE v.storage_id = r.storage_id)
		  AND NOT EXISTS (SELECT 1 FROM files f WHERE f.storage_id = r.storage_id)
		  AND NOT EXISTS (SELECT 1 FROM blob_deletions d WHERE d.storage_id = r.storage_id)
		LIMIT 500`, s.opt.OrphanGrace.Seconds())
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	n := 0
	for _, id := range ids {
		if err := s.Delete(id); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (s *Store) RemoveOrphanFiles(ctx context.Context) (int, error) {
	known := map[string]bool{}
	rows, err := s.pool.Query(ctx, `SELECT physical_id FROM blob_objects`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		known[id] = true
	}
	rows.Close()
	cutoff := time.Now().Add(-s.opt.OrphanGrace)
	var orphans []string
	err = s.fs.WalkIDs(func(id string, _ int64, mod time.Time) error {
		if !known[id] && mod.Before(cutoff) {
			orphans = append(orphans, id)
		}
		return ctx.Err()
	}, nil)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range orphans {
		// Re-check right before unlinking: a row may have appeared meanwhile.
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blob_objects WHERE physical_id = $1)`, id).Scan(&exists); err != nil {
			return n, err
		}
		if exists {
			continue
		}
		if err := s.fs.Delete(id); err == nil {
			n++
		}
	}
	return n, nil
}

// Stats summarises storage use for the administration dashboard.
type Stats struct {
	LogicalBytes    int64 `json:"logical_bytes"`
	PhysicalBytes   int64 `json:"physical_bytes"`
	StoredBytes     int64 `json:"stored_bytes"`
	SavedBytes      int64 `json:"saved_bytes"`
	Objects         int64 `json:"objects"`
	References      int64 `json:"references"`
	SharedObjects   int64 `json:"shared_objects"`
	EncryptedObject int64 `json:"encrypted_objects"`
	PlainObjects    int64 `json:"plaintext_objects"`
	GarbageObjects  int64 `json:"garbage_objects"`
}

func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	err := s.pool.QueryRow(ctx, `
		SELECT
		  COALESCE((SELECT sum(o.size_bytes) FROM blob_refs r JOIN blob_objects o USING (physical_id)), 0),
		  COALESCE(sum(size_bytes), 0),
		  COALESCE(sum(size_bytes + CASE WHEN encrypted THEN 73 + 16 * (size_bytes / 65536 + 1) ELSE 0 END), 0),
		  count(*),
		  (SELECT count(*) FROM blob_refs),
		  (SELECT count(*) FROM (SELECT physical_id FROM blob_refs GROUP BY physical_id HAVING count(*) > 1) x),
		  count(*) FILTER (WHERE encrypted),
		  count(*) FILTER (WHERE NOT encrypted),
		  count(*) FILTER (WHERE state = 'garbage')
		FROM blob_objects`).Scan(&st.LogicalBytes, &st.PhysicalBytes, &st.StoredBytes, &st.Objects, &st.References,
		&st.SharedObjects, &st.EncryptedObject, &st.PlainObjects, &st.GarbageObjects)
	st.SavedBytes = st.LogicalBytes - st.PhysicalBytes
	return st, err
}

// Problem describes one integrity failure found by Verify.
type Problem struct {
	PhysicalID string `json:"physical_id"`
	Kind       string `json:"kind"`
	Detail     string `json:"detail,omitempty"`
}

// Verify checks every object in the registry.
func (s *Store) Verify(ctx context.Context, deep bool, report func(Problem)) (checked int, err error) {
	rows, err := s.pool.Query(ctx, `SELECT physical_id, sha256, size_bytes, encrypted FROM blob_objects ORDER BY physical_id`)
	if err != nil {
		return 0, err
	}
	type row struct {
		id        string
		sum       []byte
		size      int64
		encrypted bool
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.sum, &r.size, &r.encrypted); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, r)
	}
	rows.Close()
	for _, r := range all {
		if err := ctx.Err(); err != nil {
			return checked, err
		}
		checked++
		stored, err := s.fs.Stored(r.id)
		if errors.Is(err, blobstore.ErrNotFound) {
			report(Problem{PhysicalID: r.id, Kind: "missing"})
			continue
		}
		if err != nil {
			report(Problem{PhysicalID: r.id, Kind: "unreadable", Detail: err.Error()})
			continue
		}
		if !r.encrypted && stored != r.size {
			report(Problem{PhysicalID: r.id, Kind: "size_mismatch", Detail: fmt.Sprintf("disk %d, recorded %d", stored, r.size)})
			continue
		}
		if !deep {
			continue
		}
		if p := s.deepCheck(r.id, r.sum, r.size, r.encrypted); p != nil {
			report(*p)
		}
	}
	return checked, nil
}

func (s *Store) deepCheck(id string, sum []byte, size int64, encrypted bool) *Problem {
	f, err := s.fs.OpenFile(id)
	if err != nil {
		return &Problem{PhysicalID: id, Kind: "unreadable", Detail: err.Error()}
	}
	defer f.Close()
	var src io.Reader = f
	if encrypted {
		if s.opt.Keys == nil {
			return &Problem{PhysicalID: id, Kind: "unreadable", Detail: "no encryption key configured"}
		}
		fi, err := f.Stat()
		if err != nil {
			return &Problem{PhysicalID: id, Kind: "unreadable", Detail: err.Error()}
		}
		r, err := s.opt.Keys.Open(f, fi.Size(), nil)
		if err != nil {
			return &Problem{PhysicalID: id, Kind: "unreadable", Detail: err.Error()}
		}
		src = r
	}
	h := newHash()
	n, err := io.Copy(h, src)
	if err != nil {
		return &Problem{PhysicalID: id, Kind: "checksum_mismatch", Detail: err.Error()}
	}
	if n != size || !equal(h.Sum(nil), sum) {
		return &Problem{PhysicalID: id, Kind: "checksum_mismatch", Detail: "content does not match its recorded SHA-256"}
	}
	return nil
}

// EncryptLegacy re-writes up to limit plaintext objects as encrypted ones.
func (s *Store) EncryptLegacy(ctx context.Context, limit int) (converted int, err error) {
	if s.opt.Keys == nil {
		return 0, errors.New("objstore: encryption is not enabled")
	}
	rows, err := s.pool.Query(ctx, `SELECT physical_id, sha256, size_bytes FROM blob_objects
		WHERE NOT encrypted AND state = 'active' ORDER BY created_at LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	type row struct {
		id   string
		sum  []byte
		size int64
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.sum, &r.size); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, r)
	}
	rows.Close()
	for _, r := range todo {
		if err := s.encryptOne(ctx, r.id, r.sum, r.size); err != nil {
			s.log.Error("could not encrypt object", "physical_id", r.id, "error", err)
			continue
		}
		converted++
	}
	return converted, nil
}

func (s *Store) encryptOne(ctx context.Context, old string, sum []byte, size int64) error {
	f, err := s.fs.OpenFile(old)
	if err != nil {
		return err
	}
	st, err := s.fs.Stage(ctx, f, func(dst io.Writer) (io.WriteCloser, error) { return s.opt.Keys.NewWriter(dst) })
	f.Close()
	if err != nil {
		return err
	}
	defer st.Discard()
	if st.Size != size || !equal(st.SHA256, sum) {
		return fmt.Errorf("object %s does not match its recorded checksum; refusing to encrypt a corrupt object", old)
	}
	newID, err := blobstore.NewID()
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, lockSQL, lockKey(sum)); err != nil {
		return err
	}
	var still bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blob_objects WHERE physical_id = $1 AND NOT encrypted AND state = 'active' FOR UPDATE)`, old).Scan(&still); err != nil {
		return err
	}
	if !still {
		return nil
	}
	if err := st.Commit(newID); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = s.fs.Delete(newID)
		}
	}()
	if _, err := tx.Exec(ctx, `INSERT INTO blob_objects (physical_id, sha256, size_bytes, encrypted, key_id) VALUES ($1,$2,$3,true,$4)`,
		newID, sum, size, s.keyID()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE blob_refs SET physical_id = $1 WHERE physical_id = $2`, newID, old); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE blob_objects SET state = 'garbage', garbage_since = now() WHERE physical_id = $1`, old); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	ok = true
	return s.finalize(ctx, old)
}

func HasEncryptedObjects(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var n int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM blob_objects WHERE encrypted LIMIT 1) x`).Scan(&n)
	return n > 0, err
}

var _ = fs.ErrNotExist
var _ = os.Remove
