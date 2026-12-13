// Package state is the client's local SQLite database.

package state

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const (
	KindFile = "file"
	KindDir  = "dir"
)

// DB wraps the database handle.
type DB struct {
	sql *sql.DB
	mu  sync.Mutex
}

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

-- Mirror of the server's tree as of the last pull.
CREATE TABLE IF NOT EXISTS remote (
  id        TEXT PRIMARY KEY,
  kind      TEXT NOT NULL,
  parent_id TEXT NOT NULL DEFAULT '',
  name      TEXT NOT NULL DEFAULT '',
  revision  INTEGER NOT NULL DEFAULT 0,
  version   INTEGER NOT NULL DEFAULT 0,
  size      INTEGER NOT NULL DEFAULT 0,
  sha256    TEXT NOT NULL DEFAULT '',
  modified  INTEGER NOT NULL DEFAULT 0,
  deleted   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS remote_parent ON remote (parent_id) WHERE deleted = 0;

-- The last state both sides agreed on, per item.
CREATE TABLE IF NOT EXISTS base (
  remote_id TEXT PRIMARY KEY,
  path      TEXT NOT NULL UNIQUE,
  kind      TEXT NOT NULL,
  sha256    TEXT NOT NULL DEFAULT '',
  size      INTEGER NOT NULL DEFAULT 0,
  mtime_ns  INTEGER NOT NULL DEFAULT 0,
  version   INTEGER NOT NULL DEFAULT 0
);

-- (size, mtime) -> checksum, so unchanged files are never re-read.
CREATE TABLE IF NOT EXISTS hashcache (
  path     TEXT PRIMARY KEY,
  size     INTEGER NOT NULL,
  mtime_ns INTEGER NOT NULL,
  sha256   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS conflicts (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  kind        TEXT NOT NULL,
  path        TEXT NOT NULL,
  copy_path   TEXT NOT NULL DEFAULT '',
  remote_id   TEXT NOT NULL DEFAULT '',
  note        TEXT NOT NULL DEFAULT '',
  detected_at INTEGER NOT NULL,
  resolved_at INTEGER,
  resolution  TEXT NOT NULL DEFAULT ''
);

-- Retry bookkeeping for operations that failed.
CREATE TABLE IF NOT EXISTS failures (
  key         TEXT PRIMARY KEY,
  op          TEXT NOT NULL,
  path        TEXT NOT NULL,
  attempts    INTEGER NOT NULL,
  next_try_at INTEGER NOT NULL,
  last_error  TEXT NOT NULL,
  updated_at  INTEGER NOT NULL
);
`

func Open(path string) (*DB, error) {
	dsn := "file:" + path + "?_busy_timeout=15000&_journal_mode=WAL&_synchronous=NORMAL&_foreign_keys=on"
	h, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := h.Exec(schema); err != nil {
		h.Close()
		return nil, fmt.Errorf("initialise state database: %w", err)
	}
	return &DB{sql: h}, nil
}

func (d *DB) Close() error { return d.sql.Close() }

func (d *DB) exec(q string, args ...any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.sql.Exec(q, args...)
	return err
}

func (d *DB) tx(fn func(tx *sql.Tx) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (d *DB) Meta(key string) (string, error) {
	var v string
	err := d.sql.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (d *DB) SetMeta(key, value string) error {
	return d.exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
}

// Remote is one row of the server mirror.
type Remote struct {
	ID       string
	Kind     string
	ParentID string // "" = top level
	Name     string
	Revision int64
	Version  int
	Size     int64
	SHA256   string
	Modified int64
	Deleted  bool
}

func upsertRemote(tx *sql.Tx, r Remote) error {
	_, err := tx.Exec(`INSERT INTO remote (id, kind, parent_id, name, revision, version, size, sha256, modified, deleted)
		VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET kind=excluded.kind, parent_id=excluded.parent_id, name=excluded.name,
			revision=excluded.revision, version=excluded.version, size=excluded.size, sha256=excluded.sha256,
			modified=excluded.modified, deleted=excluded.deleted`,
		r.ID, r.Kind, r.ParentID, r.Name, r.Revision, r.Version, r.Size, r.SHA256, r.Modified, b2i(r.Deleted))
	return err
}

const setCursor = `INSERT INTO meta (key, value) VALUES ('cursor', ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`

// ApplyRemote stores entries and the feed cursor in ONE transaction.
func (d *DB) ApplyRemote(entries []Remote, cursor int64) error {
	return d.tx(func(tx *sql.Tx) error {
		for _, r := range entries {
			if r.Deleted {
				if _, err := tx.Exec(`INSERT INTO remote (id, kind, revision, deleted) VALUES (?,?,?,1)
					ON CONFLICT (id) DO UPDATE SET deleted = 1, revision = excluded.revision`, r.ID, r.Kind, r.Revision); err != nil {
					return err
				}
				continue
			}
			if err := upsertRemote(tx, r); err != nil {
				return err
			}
		}
		_, err := tx.Exec(setCursor, fmt.Sprint(cursor))
		return err
	})
}

// ReplaceRemoteTree installs a complete listing: everything not in it is gone.
func (d *DB) ReplaceRemoteTree(entries []Remote, cursor int64) error {
	return d.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE remote SET deleted = 1`); err != nil {
			return err
		}
		for _, r := range entries {
			if err := upsertRemote(tx, r); err != nil {
				return err
			}
		}
		_, err := tx.Exec(setCursor, fmt.Sprint(cursor))
		return err
	})
}

// PutRemote records what the server just told us about items WE changed, without touching the feed cursor.
func (d *DB) PutRemote(entries ...Remote) error {
	return d.tx(func(tx *sql.Tx) error {
		for _, r := range entries {
			if err := upsertRemote(tx, r); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *DB) MarkRemoteDeleted(id string) error {
	return d.exec(`UPDATE remote SET deleted = 1 WHERE id = ?`, id)
}

func (d *DB) LoadRemote() (map[string]Remote, error) {
	rows, err := d.sql.Query(`SELECT id, kind, parent_id, name, revision, version, size, sha256, modified, deleted FROM remote`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Remote{}
	for rows.Next() {
		var r Remote
		var del int
		if err := rows.Scan(&r.ID, &r.Kind, &r.ParentID, &r.Name, &r.Revision, &r.Version, &r.Size, &r.SHA256, &r.Modified, &del); err != nil {
			return nil, err
		}
		r.Deleted = del != 0
		out[r.ID] = r
	}
	return out, rows.Err()
}

// Base is the last state both sides agreed on.
type Base struct {
	RemoteID string
	Path     string
	Kind     string
	SHA256   string
	Size     int64
	MtimeNs  int64
	Version  int
}

func (d *DB) LoadBase() ([]Base, error) {
	rows, err := d.sql.Query(`SELECT remote_id, path, kind, sha256, size, mtime_ns, version FROM base`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Base
	for rows.Next() {
		var b Base
		if err := rows.Scan(&b.RemoteID, &b.Path, &b.Kind, &b.SHA256, &b.Size, &b.MtimeNs, &b.Version); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (d *DB) BaseByPath(path string) (Base, bool) {
	var b Base
	err := d.sql.QueryRow(`SELECT remote_id, path, kind, sha256, size, mtime_ns, version FROM base WHERE path = ?`, path).
		Scan(&b.RemoteID, &b.Path, &b.Kind, &b.SHA256, &b.Size, &b.MtimeNs, &b.Version)
	return b, err == nil
}

func (d *DB) PutBase(b Base) error {
	return d.tx(func(tx *sql.Tx) error {
		// The path is unique; a stale row for the same path (another id) must go.
		if _, err := tx.Exec(`DELETE FROM base WHERE path = ? AND remote_id <> ?`, b.Path, b.RemoteID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO base (remote_id, path, kind, sha256, size, mtime_ns, version) VALUES (?,?,?,?,?,?,?)
			ON CONFLICT (remote_id) DO UPDATE SET path=excluded.path, kind=excluded.kind, sha256=excluded.sha256,
				size=excluded.size, mtime_ns=excluded.mtime_ns, version=excluded.version`,
			b.RemoteID, b.Path, b.Kind, b.SHA256, b.Size, b.MtimeNs, b.Version)
		return err
	})
}

func (d *DB) DeleteBase(remoteID string) error {
	return d.exec(`DELETE FROM base WHERE remote_id = ?`, remoteID)
}

func (d *DB) MoveBase(remoteID, newPath string) error {
	return d.tx(func(tx *sql.Tx) error {
		var old, kind string
		if err := tx.QueryRow(`SELECT path, kind FROM base WHERE remote_id = ?`, remoteID).Scan(&old, &kind); err != nil {
			return err
		}
		if old == newPath {
			return nil
		}
		type mv struct{ id, path string }
		var moves []mv
		if kind == KindDir {
			rows, err := tx.Query(`SELECT remote_id, path FROM base WHERE path LIKE ? ESCAPE '\'`, likePrefix(old+"/"))
			if err != nil {
				return err
			}
			for rows.Next() {
				var m mv
				if err := rows.Scan(&m.id, &m.path); err != nil {
					rows.Close()
					return err
				}
				moves = append(moves, m)
			}
			rows.Close()

			for _, m := range moves {
				if _, err := tx.Exec(`UPDATE base SET path = ? WHERE remote_id = ?`, "\x00moving/"+m.id, m.id); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(`DELETE FROM base WHERE path = ? AND remote_id <> ?`, newPath, remoteID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE base SET path = ? WHERE remote_id = ?`, newPath, remoteID); err != nil {
			return err
		}
		for _, m := range moves {
			if _, err := tx.Exec(`UPDATE base SET path = ? WHERE remote_id = ?`, newPath+strings.TrimPrefix(m.path, old), m.id); err != nil {
				return err
			}
		}
		return nil
	})
}

func likePrefix(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(p) + "%"
}

func (d *DB) CachedHash(path string, size, mtimeNs int64) (string, bool) {
	var sha string
	err := d.sql.QueryRow(`SELECT sha256 FROM hashcache WHERE path = ? AND size = ? AND mtime_ns = ?`, path, size, mtimeNs).Scan(&sha)
	return sha, err == nil
}

// HashEntry is one cache row.
type HashEntry struct {
	Path    string
	Size    int64
	MtimeNs int64
	SHA256  string
}

func (d *DB) PutHashes(hs []HashEntry) error {
	if len(hs) == 0 {
		return nil
	}
	return d.tx(func(tx *sql.Tx) error {
		for _, h := range hs {
			if _, err := tx.Exec(`INSERT INTO hashcache (path, size, mtime_ns, sha256) VALUES (?,?,?,?)
				ON CONFLICT (path) DO UPDATE SET size=excluded.size, mtime_ns=excluded.mtime_ns, sha256=excluded.sha256`,
				h.Path, h.Size, h.MtimeNs, h.SHA256); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *DB) PruneHashes(exists func(path string) bool) error {
	rows, err := d.sql.Query(`SELECT path FROM hashcache`)
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		if !exists(p) {
			gone = append(gone, p)
		}
	}
	rows.Close()
	return d.tx(func(tx *sql.Tx) error {
		for _, p := range gone {
			if _, err := tx.Exec(`DELETE FROM hashcache WHERE path = ?`, p); err != nil {
				return err
			}
		}
		return nil
	})
}

// Conflict is a preserved disagreement.
type Conflict struct {
	ID         int64
	Kind       string
	Path       string
	CopyPath   string
	RemoteID   string
	Note       string
	DetectedAt time.Time
	ResolvedAt *time.Time
	Resolution string
}

func (d *DB) AddConflict(c Conflict) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	res, err := d.sql.Exec(`INSERT INTO conflicts (kind, path, copy_path, remote_id, note, detected_at) VALUES (?,?,?,?,?,?)`,
		c.Kind, c.Path, c.CopyPath, c.RemoteID, c.Note, time.Now().UnixNano())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func scanConflict(sc interface{ Scan(...any) error }) (Conflict, error) {
	var c Conflict
	var det int64
	var res sql.NullInt64
	if err := sc.Scan(&c.ID, &c.Kind, &c.Path, &c.CopyPath, &c.RemoteID, &c.Note, &det, &res, &c.Resolution); err != nil {
		return Conflict{}, err
	}
	c.DetectedAt = time.Unix(0, det)
	if res.Valid {
		t := time.Unix(0, res.Int64)
		c.ResolvedAt = &t
	}
	return c, nil
}

const conflictCols = `id, kind, path, copy_path, remote_id, note, detected_at, resolved_at, resolution`

func (d *DB) ListConflicts(unresolvedOnly bool) ([]Conflict, error) {
	q := `SELECT ` + conflictCols + ` FROM conflicts`
	if unresolvedOnly {
		q += ` WHERE resolved_at IS NULL`
	}
	rows, err := d.sql.Query(q + ` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conflict
	for rows.Next() {
		c, err := scanConflict(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (d *DB) GetConflict(id int64) (Conflict, error) {
	return scanConflict(d.sql.QueryRow(`SELECT `+conflictCols+` FROM conflicts WHERE id = ?`, id))
}

func (d *DB) ResolveConflict(id int64, resolution string) error {
	return d.exec(`UPDATE conflicts SET resolved_at = ?, resolution = ? WHERE id = ? AND resolved_at IS NULL`,
		time.Now().UnixNano(), resolution, id)
}

// Failure is an operation waiting to be retried.
type Failure struct {
	Key       string
	Op        string
	Path      string
	Attempts  int
	NextTryAt time.Time
	LastError string
}

func (d *DB) RecordFailure(key, op, path string, cause error, now time.Time) (Failure, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	attempts := 1
	_ = d.sql.QueryRow(`SELECT attempts + 1 FROM failures WHERE key = ?`, key).Scan(&attempts)
	delay := min(time.Duration(1<<min(attempts, 9))*time.Second, 5*time.Minute)
	f := Failure{Key: key, Op: op, Path: path, Attempts: attempts, NextTryAt: now.Add(delay), LastError: cause.Error()}
	_, err := d.sql.Exec(`INSERT INTO failures (key, op, path, attempts, next_try_at, last_error, updated_at) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (key) DO UPDATE SET attempts=excluded.attempts, next_try_at=excluded.next_try_at,
			last_error=excluded.last_error, updated_at=excluded.updated_at`,
		f.Key, f.Op, f.Path, f.Attempts, f.NextTryAt.UnixNano(), f.LastError, now.UnixNano())
	return f, err
}

func (d *DB) ClearFailure(key string) error { return d.exec(`DELETE FROM failures WHERE key = ?`, key) }

func (d *DB) ClearAllFailures() error { return d.exec(`DELETE FROM failures`) }

func (d *DB) Failures() ([]Failure, error) {
	rows, err := d.sql.Query(`SELECT key, op, path, attempts, next_try_at, last_error FROM failures ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Failure
	for rows.Next() {
		var f Failure
		var next int64
		if err := rows.Scan(&f.Key, &f.Op, &f.Path, &f.Attempts, &next, &f.LastError); err != nil {
			return nil, err
		}
		f.NextTryAt = time.Unix(0, next)
		out = append(out, f)
	}
	return out, rows.Err()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
