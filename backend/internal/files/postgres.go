package files

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/personal-cloud/personal-cloud/backend/internal/activity"
)

const (
	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"
	pgInvalidText         = "22P02"
)

// PostgresStore implements Store.
type PostgresStore struct {
	pool         *pgxpool.Pool
	defaultQuota int64
	keepVersions int // max versions kept per file (current included); 0 = unlimited
}

// Option configures a PostgresStore.
type Option func(*PostgresStore)

func WithVersionLimit(n int) Option { return func(s *PostgresStore) { s.keepVersions = n } }

var _ Store = (*PostgresStore)(nil)

func NewPostgresStore(pool *pgxpool.Pool, defaultQuota int64, opts ...Option) *PostgresStore {
	s := &PostgresStore{pool: pool, defaultQuota: defaultQuota}
	for _, o := range opts {
		o(s)
	}
	return s
}

func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case pgInvalidText:
			return ErrNotFound
		case pgForeignKeyViolation:

			return ErrNotFound
		case pgUniqueViolation:
			return ErrNameConflict
		}
	}
	return err
}

// inTx runs fn in a transaction that holds the owner's advisory lock.
func (s *PostgresStore) inTx(ctx context.Context, owner string, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('files:' || $1::text, 0))`, owner); err != nil {
		return mapErr(fmt.Errorf("owner lock: %w", err))
	}
	if g := guardFrom(ctx); g != nil {
		if err := g(ctx, tx, owner); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

const folderCols = `id::text, parent_id::text, name, created_at, updated_at`
const fileCols = `id::text, folder_id::text, name, mime_type, size_bytes, storage_id, checksum_sha256, created_at, updated_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanFolder(r rowScanner) (Folder, error) {
	var f Folder
	err := r.Scan(&f.ID, &f.ParentID, &f.Name, &f.CreatedAt, &f.UpdatedAt)
	return f, err
}

func scanFile(r rowScanner) (File, error) {
	var f File
	var sum []byte
	if err := r.Scan(&f.ID, &f.FolderID, &f.Name, &f.MimeType, &f.Size, &f.StorageID, &sum, &f.CreatedAt, &f.UpdatedAt); err != nil {
		return File{}, err
	}
	f.SHA256 = hex.EncodeToString(sum)
	return f, nil
}

func (s *PostgresStore) GetFolder(ctx context.Context, owner, id string) (Folder, error) {
	f, err := scanFolder(s.pool.QueryRow(ctx,
		`SELECT `+folderCols+` FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, id, owner))
	if err != nil {
		return Folder{}, mapErr(err)
	}
	return f, nil
}

func (s *PostgresStore) Breadcrumbs(ctx context.Context, owner, folderID string) ([]Crumb, error) {
	rows, err := s.pool.Query(ctx, `
		WITH RECURSIVE anc AS (
			SELECT id, parent_id, name, 1 AS depth FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL
			UNION ALL
			SELECT f.id, f.parent_id, f.name, a.depth + 1
			FROM folders f JOIN anc a ON f.id = a.parent_id WHERE f.owner_id = $2::uuid
		)
		SELECT id::text, name FROM anc ORDER BY depth DESC`, folderID, owner)
	if err != nil {
		return nil, mapErr(fmt.Errorf("breadcrumbs: %w", err))
	}
	defer rows.Close()
	crumbs := []Crumb{}
	for rows.Next() {
		var c Crumb
		if err := rows.Scan(&c.ID, &c.Name); err != nil {
			return nil, fmt.Errorf("scan crumb: %w", err)
		}
		crumbs = append(crumbs, c)
	}
	return crumbs, rows.Err()
}

func (s *PostgresStore) ListFolders(ctx context.Context, owner string, parent *string) ([]Folder, error) {
	q := `SELECT ` + folderCols + ` FROM folders WHERE owner_id = $1::uuid AND deleted_at IS NULL AND `
	args := []any{owner}
	if parent == nil {
		q += `parent_id IS NULL`
	} else {
		q += `parent_id = $2::uuid`
		args = append(args, *parent)
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY lower(name), name`, args...)
	if err != nil {
		return nil, mapErr(fmt.Errorf("list folders: %w", err))
	}
	defer rows.Close()
	out := []Folder{}
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, fmt.Errorf("scan folder: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListFiles(ctx context.Context, owner string, parent *string) ([]File, error) {
	q := `SELECT ` + fileCols + ` FROM files WHERE owner_id = $1::uuid AND deleted_at IS NULL AND `
	args := []any{owner}
	if parent == nil {
		q += `folder_id IS NULL`
	} else {
		q += `folder_id = $2::uuid`
		args = append(args, *parent)
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY lower(name), name`, args...)
	if err != nil {
		return nil, mapErr(fmt.Errorf("list files: %w", err))
	}
	defer rows.Close()
	out := []File{}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, fmt.Errorf("scan file: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetFile(ctx context.Context, owner, id string) (File, error) {
	f, err := scanFile(s.pool.QueryRow(ctx,
		`SELECT `+fileCols+` FROM files WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, id, owner))
	if err != nil {
		return File{}, mapErr(err)
	}
	return f, nil
}

func (s *PostgresStore) Usage(ctx context.Context, owner string) (Usage, error) {
	// A plain read: it must not queue behind the owner's write lock, because the UI polls it while uploads are being committed.
	var u Usage
	if err := ensureQuotaRow(ctx, s.pool, owner); err != nil {
		return u, err
	}
	err := s.pool.QueryRow(ctx, `
		SELECT q.used_bytes, COALESCE(q.limit_bytes, $2),
		       (SELECT count(*) FROM files   WHERE owner_id = $1::uuid AND deleted_at IS NULL),
		       (SELECT count(*) FROM folders WHERE owner_id = $1::uuid AND deleted_at IS NULL)
		FROM storage_quotas q WHERE q.user_id = $1::uuid`,
		owner, s.defaultQuota).Scan(&u.UsedBytes, &u.LimitBytes, &u.FileCount, &u.FolderCount)
	if err != nil {
		return Usage{}, mapErr(fmt.Errorf("read usage: %w", err))
	}
	return u, nil
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func ensureQuotaRow(ctx context.Context, tx execer, owner string) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO storage_quotas (user_id) VALUES ($1::uuid) ON CONFLICT (user_id) DO NOTHING`, owner); err != nil {
		return mapErr(fmt.Errorf("ensure quota row: %w", err))
	}
	return nil
}

func requireFolder(ctx context.Context, tx pgx.Tx, owner string, parent *string) error {
	if parent == nil {
		return nil
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, *parent, owner).Scan(&one)
	return mapErr(err)
}

// nameTaken reports whether name (case-insensitive) is used by any file or folder directly inside parent.
func nameTaken(ctx context.Context, tx pgx.Tx, owner string, parent *string, name, exceptFile, exceptFolder string) (bool, error) {
	fileQ := `SELECT EXISTS (SELECT 1 FROM files WHERE owner_id = $1::uuid AND lower(name) = lower($2) AND deleted_at IS NULL AND id <> COALESCE(NULLIF($3, '')::uuid, '00000000-0000-0000-0000-000000000000'::uuid) AND `
	dirQ := `SELECT EXISTS (SELECT 1 FROM folders WHERE owner_id = $1::uuid AND lower(name) = lower($2) AND deleted_at IS NULL AND id <> COALESCE(NULLIF($3, '')::uuid, '00000000-0000-0000-0000-000000000000'::uuid) AND `
	args := func(except string) []any { return []any{owner, name, except} }
	var inFiles, inFolders bool
	if parent == nil {
		if err := tx.QueryRow(ctx, fileQ+`folder_id IS NULL)`, args(exceptFile)...).Scan(&inFiles); err != nil {
			return false, mapErr(err)
		}
		if err := tx.QueryRow(ctx, dirQ+`parent_id IS NULL)`, args(exceptFolder)...).Scan(&inFolders); err != nil {
			return false, mapErr(err)
		}
	} else {
		a := func(except string) []any { return append(args(except), *parent) }
		if err := tx.QueryRow(ctx, fileQ+`folder_id = $4::uuid)`, a(exceptFile)...).Scan(&inFiles); err != nil {
			return false, mapErr(err)
		}
		if err := tx.QueryRow(ctx, dirQ+`parent_id = $4::uuid)`, a(exceptFolder)...).Scan(&inFolders); err != nil {
			return false, mapErr(err)
		}
	}
	return inFiles || inFolders, nil
}

// freeName returns name if it is unused in parent, otherwise the first "name (n).ext" that is.
func freeName(ctx context.Context, tx pgx.Tx, owner string, parent *string, name string) (string, error) {
	taken, err := nameTaken(ctx, tx, owner, parent, name, "", "")
	if err != nil || !taken {
		return name, err
	}
	stem, _ := splitName(name)
	prefix := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(stem)) + ` (%`
	parentCondFile, parentCondDir := `folder_id IS NULL`, `parent_id IS NULL`
	args := []any{owner, prefix}
	if parent != nil {
		parentCondFile, parentCondDir = `folder_id = $3::uuid`, `parent_id = $3::uuid`
		args = append(args, *parent)
	}
	rows, err := tx.Query(ctx, `
		SELECT lower(name) FROM files   WHERE owner_id = $1::uuid AND deleted_at IS NULL AND `+parentCondFile+` AND lower(name) LIKE $2 ESCAPE '\'
		UNION
		SELECT lower(name) FROM folders WHERE owner_id = $1::uuid AND deleted_at IS NULL AND `+parentCondDir+` AND lower(name) LIKE $2 ESCAPE '\'`, args...)
	if err != nil {
		return "", mapErr(fmt.Errorf("existing names: %w", err))
	}
	used := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return "", fmt.Errorf("scan name: %w", err)
		}
		used[n] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	for n := 1; n <= len(used)+1; n++ {
		if c := conflictName(name, n); !used[strings.ToLower(c)] {
			return c, nil
		}
	}
	return "", fmt.Errorf("no free name found for %q", name)
}

func folderDepth(ctx context.Context, tx pgx.Tx, owner string, id *string) (int, error) {
	if id == nil {
		return 0, nil
	}
	var n int
	err := tx.QueryRow(ctx, `
		WITH RECURSIVE anc AS (
			SELECT id, parent_id FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid
			UNION ALL
			SELECT f.id, f.parent_id FROM folders f JOIN anc a ON f.id = a.parent_id WHERE f.owner_id = $2::uuid
		) SELECT count(*) FROM anc`, *id, owner).Scan(&n)
	return n, mapErr(err)
}

func subtreeHeight(ctx context.Context, tx pgx.Tx, owner, id string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		WITH RECURSIVE sub AS (
			SELECT id, 1 AS d FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid
			UNION ALL
			SELECT f.id, s.d + 1 FROM folders f JOIN sub s ON f.parent_id = s.id WHERE f.owner_id = $2::uuid AND f.deleted_at IS NULL
		) SELECT COALESCE(max(d), 0) FROM sub`, id, owner).Scan(&n)
	return n, mapErr(err)
}

func (s *PostgresStore) CreateFolder(ctx context.Context, owner string, parent *string, name string) (Folder, error) {
	var out Folder
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		if err := requireFolder(ctx, tx, owner, parent); err != nil {
			return err
		}
		depth, err := folderDepth(ctx, tx, owner, parent)
		if err != nil {
			return err
		}
		if depth+1 > MaxFolderDepth {
			return ErrTooDeep
		}
		taken, err := nameTaken(ctx, tx, owner, parent, name, "", "")
		if err != nil {
			return err
		}
		if taken {
			return ErrNameConflict
		}
		out, err = scanFolder(tx.QueryRow(ctx,
			`INSERT INTO folders (owner_id, parent_id, name) VALUES ($1::uuid, $2::uuid, $3) RETURNING `+folderCols,
			owner, parent, name))
		if err != nil {
			return mapErr(err)
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.FolderCreated, FolderID: out.ID, ItemName: out.Name})
	})
	return out, err
}

func (s *PostgresStore) UpdateFolder(ctx context.Context, owner, id string, newName *string, parent ParentRef) (Folder, error) {
	var out Folder
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		cur, err := scanFolder(tx.QueryRow(ctx,
			`SELECT `+folderCols+` FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, id, owner))
		if err != nil {
			return mapErr(err)
		}
		name, target := cur.Name, cur.ParentID
		if newName != nil {
			name = *newName
		}
		if parent.Set {
			target = parent.ID
		}
		moving := parent.Set && !samePtr(cur.ParentID, target)
		if name == cur.Name && !moving {
			out = cur
			return nil
		}
		if moving {
			if err := requireFolder(ctx, tx, owner, target); err != nil {
				return err
			}
			if target != nil {
				// The destination must not be the folder itself or lie below it.
				var inside bool
				if err := tx.QueryRow(ctx, `
					WITH RECURSIVE anc AS (
						SELECT id, parent_id FROM folders WHERE id = $1::uuid AND owner_id = $3::uuid
						UNION ALL
						SELECT f.id, f.parent_id FROM folders f JOIN anc a ON f.id = a.parent_id WHERE f.owner_id = $3::uuid
					) SELECT EXISTS (SELECT 1 FROM anc WHERE id = $2::uuid)`, *target, id, owner).Scan(&inside); err != nil {
					return mapErr(err)
				}
				if inside {
					return ErrInvalidMove
				}
			}
			depth, err := folderDepth(ctx, tx, owner, target)
			if err != nil {
				return err
			}
			height, err := subtreeHeight(ctx, tx, owner, id)
			if err != nil {
				return err
			}
			if depth+height > MaxFolderDepth {
				return ErrTooDeep
			}
		}
		taken, err := nameTaken(ctx, tx, owner, target, name, "", id)
		if err != nil {
			return err
		}
		if taken {
			return ErrNameConflict
		}
		out, err = scanFolder(tx.QueryRow(ctx,
			`UPDATE folders SET name = $3, parent_id = $4::uuid, updated_at = now()
			 WHERE id = $1::uuid AND owner_id = $2::uuid RETURNING `+folderCols,
			id, owner, name, target))
		if err != nil {
			return mapErr(err)
		}
		ev := activity.FolderRenamed
		if moving && name == cur.Name {
			ev = activity.FolderMoved
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: ev, FolderID: id, ItemName: name,
			Detail: map[string]any{"from": cur.Name}})
	})
	return out, err
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

const subtreeCTE = `
	WITH RECURSIVE tree AS (
		SELECT id FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid
		UNION ALL
		SELECT f.id FROM folders f JOIN tree t ON f.parent_id = t.id WHERE f.owner_id = $2::uuid
	)`

func refund(ctx context.Context, tx pgx.Tx, owner string, bytes int64) error {
	if bytes == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx,
		`UPDATE storage_quotas SET used_bytes = GREATEST(used_bytes - $2, 0), updated_at = now() WHERE user_id = $1::uuid`,
		owner, bytes); err != nil {
		return mapErr(fmt.Errorf("refund quota: %w", err))
	}
	return nil
}

func (s *PostgresStore) CreateFile(ctx context.Context, nf NewFile, policy ConflictPolicy) (File, error) {
	var out File
	err := s.inTx(ctx, nf.OwnerID, func(tx pgx.Tx) error {
		if err := requireFolder(ctx, tx, nf.OwnerID, nf.FolderID); err != nil {
			return err
		}
		name := nf.Name
		if policy == ConflictRename {
			var err error
			if name, err = freeName(ctx, tx, nf.OwnerID, nf.FolderID, name); err != nil {
				return err
			}
		} else {
			taken, err := nameTaken(ctx, tx, nf.OwnerID, nf.FolderID, name, "", "")
			if err != nil {
				return err
			}
			if taken {
				return ErrNameConflict
			}
		}
		if err := ensureQuotaRow(ctx, tx, nf.OwnerID); err != nil {
			return err
		}
		// Atomic check-and-charge.
		tag, err := tx.Exec(ctx, `
			UPDATE storage_quotas SET used_bytes = used_bytes + $2, updated_at = now()
			WHERE user_id = $1::uuid AND used_bytes + $2 <= COALESCE(limit_bytes, $3)`,
			nf.OwnerID, nf.Size, s.defaultQuota)
		if err != nil {
			return mapErr(fmt.Errorf("charge quota: %w", err))
		}
		if tag.RowsAffected() == 0 {
			return ErrQuotaExceeded
		}
		out, err = scanFile(tx.QueryRow(ctx, `
			INSERT INTO files (owner_id, folder_id, name, mime_type, size_bytes, storage_id, checksum_sha256)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7) RETURNING `+fileCols,
			nf.OwnerID, nf.FolderID, name, nf.MimeType, nf.Size, nf.StorageID, nf.SHA256))
		if err != nil {
			return mapErr(err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO file_versions (file_id, owner_id, version_number, storage_id, size_bytes, checksum_sha256, mime_type)
			VALUES ($1::uuid, $2::uuid, 1, $3, $4, $5, $6)`,
			out.ID, nf.OwnerID, nf.StorageID, nf.Size, nf.SHA256, nf.MimeType); err != nil {
			return mapErr(fmt.Errorf("record first version: %w", err))
		}
		ev := nf.Activity
		if ev == "" {
			ev = activity.FileUploaded
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: nf.OwnerID, Name: ev, FileID: out.ID, ItemName: out.Name,
			Detail: nf.ActivityDetail})
	})
	return out, err
}

func (s *PostgresStore) UpdateFile(ctx context.Context, owner, id string, newName *string, parent ParentRef) (File, error) {
	var out File
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		cur, err := scanFile(tx.QueryRow(ctx,
			`SELECT `+fileCols+` FROM files WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, id, owner))
		if err != nil {
			return mapErr(err)
		}
		name, target := cur.Name, cur.FolderID
		if newName != nil {
			name = *newName
		}
		if parent.Set {
			target = parent.ID
		}
		moving := parent.Set && !samePtr(cur.FolderID, target)
		if name == cur.Name && !moving {
			out = cur
			return nil
		}
		if moving {
			if err := requireFolder(ctx, tx, owner, target); err != nil {
				return err
			}
		}
		taken, err := nameTaken(ctx, tx, owner, target, name, id, "")
		if err != nil {
			return err
		}
		if taken {
			return ErrNameConflict
		}
		out, err = scanFile(tx.QueryRow(ctx,
			`UPDATE files SET name = $3, folder_id = $4::uuid, updated_at = now()
			 WHERE id = $1::uuid AND owner_id = $2::uuid RETURNING `+fileCols,
			id, owner, name, target))
		if err != nil {
			return mapErr(err)
		}
		ev := activity.FileRenamed
		if moving && name == cur.Name {
			ev = activity.FileMoved
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: ev, FileID: id, ItemName: name,
			Detail: map[string]any{"from": cur.Name}})
	})
	return out, err
}

func (s *PostgresStore) PendingDeletions(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT storage_id FROM blob_deletions ORDER BY enqueued_at, storage_id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("pending deletions: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan deletion: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *PostgresStore) ForgetDeletions(ctx context.Context, storageIDs []string) error {
	if len(storageIDs) == 0 {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM blob_deletions WHERE storage_id = ANY($1)`, storageIDs); err != nil {
		return fmt.Errorf("forget deletions: %w", err)
	}
	return nil
}

const (
	DefaultSearchLimit = 50
	MaxSearchLimit     = 200
)

var extRe = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

var likeEscape = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func folderPaths(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, owner string) (func(parent *string) string, error) {
	rows, err := q.Query(ctx, `SELECT id::text, parent_id::text, name FROM folders WHERE owner_id = $1::uuid AND deleted_at IS NULL`, owner)
	if err != nil {
		return nil, mapErr(fmt.Errorf("load folders: %w", err))
	}
	defer rows.Close()
	type node struct {
		parent *string
		name   string
	}
	nodes := map[string]node{}
	for rows.Next() {
		var id string
		var n node
		if err := rows.Scan(&id, &n.parent, &n.name); err != nil {
			return nil, err
		}
		nodes[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return func(parent *string) string {
		if parent == nil {
			return "/"
		}
		var parts []string
		for cur, i := parent, 0; cur != nil && i <= MaxFolderDepth; i++ {
			n, ok := nodes[*cur]
			if !ok {
				break
			}
			parts = append([]string{n.name}, parts...)
			cur = n.parent
		}
		return "/" + strings.Join(parts, "/")
	}, nil
}

func buildSearch(owner string, q SearchQuery) (string, []any, error) {
	args := []any{owner}
	bind := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }

	var fileConds, dirConds []string
	fileConds = append(fileConds, "f.owner_id = $1::uuid", "f.deleted_at IS NULL")
	dirConds = append(dirConds, "d.owner_id = $1::uuid", "d.deleted_at IS NULL")

	if t := strings.TrimSpace(q.Text); t != "" {
		p := bind("%" + likeEscape.Replace(t) + "%")
		fileConds = append(fileConds, "f.name ILIKE "+p+` ESCAPE '\'`)
		dirConds = append(dirConds, "d.name ILIKE "+p+` ESCAPE '\'`)
	}
	if q.ModifiedAt != nil {
		p := bind(*q.ModifiedAt)
		fileConds = append(fileConds, "f.updated_at >= "+p)
		dirConds = append(dirConds, "d.updated_at >= "+p)
	}
	if q.ModifiedTo != nil {
		p := bind(*q.ModifiedTo)
		fileConds = append(fileConds, "f.updated_at < "+p)
		dirConds = append(dirConds, "d.updated_at < "+p)
	}
	includeFolders := q.Ext == ""
	includeFiles := true
	switch q.Category {
	case "":
	case "folder":
		includeFiles = false
	default:
		cond, ok := categorySQL(q.Category, "f.mime_type", "f.name")
		if !ok {
			return "", nil, ErrInvalidCriteria
		}
		fileConds = append(fileConds, cond)
		includeFolders = false
	}
	if q.Ext != "" {
		e := strings.ToLower(strings.TrimPrefix(q.Ext, "."))
		if !extRe.MatchString(e) {
			return "", nil, ErrInvalidCriteria
		}
		fileConds = append(fileConds, "lower(f.name) LIKE "+bind("%."+e))
	}

	prefix := ""
	switch {
	case q.Scope.Set && q.Scope.ID != nil && q.Recursive:
		id := bind(*q.Scope.ID)
		prefix = `WITH RECURSIVE tree AS (
			SELECT id FROM folders WHERE id = ` + id + `::uuid AND owner_id = $1::uuid AND deleted_at IS NULL
			UNION ALL
			SELECT c.id FROM folders c JOIN tree t ON c.parent_id = t.id WHERE c.owner_id = $1::uuid AND c.deleted_at IS NULL) `
		fileConds = append(fileConds, "f.folder_id IN (SELECT id FROM tree)")
		dirConds = append(dirConds, "d.parent_id IN (SELECT id FROM tree)")
	case q.Scope.Set && q.Scope.ID != nil:
		id := bind(*q.Scope.ID)
		fileConds = append(fileConds, "f.folder_id = "+id+"::uuid")
		dirConds = append(dirConds, "d.parent_id = "+id+"::uuid")
	case q.Scope.Set && !q.Recursive: // top level only
		fileConds = append(fileConds, "f.folder_id IS NULL")
		dirConds = append(dirConds, "d.parent_id IS NULL")
	}

	var parts []string
	if includeFiles {
		parts = append(parts, `SELECT 'file' AS kind, f.id::text AS id, f.folder_id::text AS parent_id, f.name, f.mime_type,
			f.size_bytes, f.created_at, f.updated_at FROM files f WHERE `+strings.Join(fileConds, " AND "))
	}
	if includeFolders {
		parts = append(parts, `SELECT 'folder' AS kind, d.id::text AS id, d.parent_id::text AS parent_id, d.name AS name,
			''::text AS mime_type, 0::bigint AS size_bytes, d.created_at AS created_at, d.updated_at AS updated_at FROM folders d WHERE `+strings.Join(dirConds, " AND "))
	}
	if len(parts) == 0 {
		return prefix + `SELECT 'file' AS kind, ''::text AS id, NULL::text AS parent_id, ''::text AS name, ''::text AS mime_type,
			0::bigint AS size_bytes, now() AS created_at, now() AS updated_at WHERE false`, args, nil
	}
	return prefix + strings.Join(parts, " UNION ALL "), args, nil
}

func (s *PostgresStore) Search(ctx context.Context, owner string, q SearchQuery) (SearchResult, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	// Whitelisted: the sort key is never user text.
	col := map[string]string{"": "lower(name)", "name": "lower(name)", "size": "size_bytes", "modified": "updated_at"}[q.Sort]
	if col == "" {
		return SearchResult{}, ErrInvalidCriteria
	}
	dir := "ASC"
	if q.Desc {
		dir = "DESC"
	}
	if q.Scope.Set && q.Scope.ID != nil {
		if _, err := s.GetFolder(ctx, owner, *q.Scope.ID); err != nil {
			return SearchResult{}, err
		}
	}
	base, args, err := buildSearch(owner, q)
	if err != nil {
		return SearchResult{}, err
	}
	res := SearchResult{Items: []SearchItem{}, Limit: limit, Offset: q.Offset}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM (`+base+`) r`, args...).Scan(&res.Total); err != nil {
		return SearchResult{}, mapErr(fmt.Errorf("count results: %w", err))
	}
	// Folders before files on a size sort would be arbitrary; keep a stable tiebreak on kind then id so pages never overlap.
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`%s SELECT * FROM (%s) r ORDER BY %s %s, kind, id LIMIT %d OFFSET %d`,
		"", base, col, dir, limit, q.Offset), args...)
	if err != nil {
		return SearchResult{}, mapErr(fmt.Errorf("search: %w", err))
	}
	defer rows.Close()
	for rows.Next() {
		var it SearchItem
		if err := rows.Scan(&it.Kind, &it.ID, &it.ParentID, &it.Name, &it.MimeType, &it.Size, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return SearchResult{}, fmt.Errorf("scan result: %w", err)
		}
		res.Items = append(res.Items, it)
	}
	if err := rows.Err(); err != nil {
		return SearchResult{}, err
	}
	rows.Close()
	if err := s.decorate(ctx, owner, res.Items); err != nil {
		return SearchResult{}, err
	}
	return res, nil
}

func (s *PostgresStore) decorate(ctx context.Context, owner string, items []SearchItem) error {
	if len(items) == 0 {
		return nil
	}
	path, err := folderPaths(ctx, s.pool, owner)
	if err != nil {
		return err
	}
	for i := range items {
		if items[i].Kind == "folder" {
			items[i].Category = "folder"
		} else {
			items[i].Category = Classify(items[i].MimeType, items[i].Name)
		}
		items[i].Path = path(items[i].ParentID)
	}
	return nil
}

func (s *PostgresStore) Recent(ctx context.Context, owner string, limit int) ([]SearchItem, error) {
	if limit <= 0 || limit > MaxSearchLimit {
		limit = DefaultSearchLimit
	}
	rows, err := s.pool.Query(ctx, `SELECT 'file', id::text, folder_id::text, name, mime_type, size_bytes, created_at, updated_at
		FROM files WHERE owner_id = $1::uuid AND deleted_at IS NULL ORDER BY updated_at DESC, id LIMIT $2`, owner, limit)
	if err != nil {
		return nil, mapErr(fmt.Errorf("recent: %w", err))
	}
	defer rows.Close()
	out := []SearchItem{}
	for rows.Next() {
		var it SearchItem
		if err := rows.Scan(&it.Kind, &it.ID, &it.ParentID, &it.Name, &it.MimeType, &it.Size, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, s.decorate(ctx, owner, out)
}

func (s *PostgresStore) TrashFile(ctx context.Context, owner, id string) error {
	return s.inTx(ctx, owner, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, `
			UPDATE files SET deleted_at = now(), trash_id = gen_random_uuid(), trash_root = true
			WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL RETURNING name`, id, owner).Scan(&name)
		if err != nil {
			return mapErr(err)
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.FileTrashed, FileID: id, ItemName: name})
	})
}

// liveSubtreeCTE walks only live folders, so folders that were trashed earlier keep their own (older) trash batch.
const liveSubtreeCTE = `
	WITH RECURSIVE tree AS (
		SELECT id FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL
		UNION ALL
		SELECT f.id FROM folders f JOIN tree t ON f.parent_id = t.id WHERE f.owner_id = $2::uuid AND f.deleted_at IS NULL
	)`

func (s *PostgresStore) TrashFolder(ctx context.Context, owner, id string) (int64, error) {
	var n int64
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		var name, batch string
		if err := tx.QueryRow(ctx, `SELECT name, gen_random_uuid()::text FROM folders
			WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, id, owner).Scan(&name, &batch); err != nil {
			return mapErr(err)
		}

		tag, err := tx.Exec(ctx, liveSubtreeCTE+`
			UPDATE files SET deleted_at = now(), trash_id = $3::uuid, trash_root = false
			WHERE owner_id = $2::uuid AND deleted_at IS NULL AND folder_id IN (SELECT id FROM tree)`, id, owner, batch)
		if err != nil {
			return mapErr(fmt.Errorf("trash files: %w", err))
		}
		n = tag.RowsAffected()
		if _, err := tx.Exec(ctx, liveSubtreeCTE+`
			UPDATE folders SET deleted_at = now(), trash_id = $3::uuid, trash_root = (id = $1::uuid)
			WHERE owner_id = $2::uuid AND id IN (SELECT id FROM tree)`, id, owner, batch); err != nil {
			return mapErr(fmt.Errorf("trash folders: %w", err))
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.FolderTrashed, FolderID: id,
			ItemName: name, Detail: map[string]any{"files": n}})
	})
	return n, err
}

// pathOf renders the folder chain above parent as "/A/B".
func pathOf(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, owner string, parent *string) (string, error) {
	if parent == nil {
		return "/", nil
	}
	var p string
	err := q.QueryRow(ctx, `
		WITH RECURSIVE anc AS (
			SELECT id, parent_id, name, 1 AS depth FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid
			UNION ALL
			SELECT f.id, f.parent_id, f.name, a.depth + 1 FROM folders f JOIN anc a ON f.id = a.parent_id WHERE f.owner_id = $2::uuid
		) SELECT COALESCE('/' || string_agg(name, '/' ORDER BY depth DESC), '/') FROM anc`, *parent, owner).Scan(&p)
	return p, mapErr(err)
}

func (s *PostgresStore) ListTrash(ctx context.Context, owner string) ([]TrashEntry, error) {
	type raw struct {
		e      TrashEntry
		parent *string
	}
	var rows []raw
	fr, err := s.pool.Query(ctx, `
		SELECT id::text, folder_id::text, name, mime_type, size_bytes, deleted_at
		FROM files WHERE owner_id = $1::uuid AND trash_root ORDER BY deleted_at DESC, id LIMIT 1000`, owner)
	if err != nil {
		return nil, mapErr(fmt.Errorf("list trashed files: %w", err))
	}
	for fr.Next() {
		r := raw{e: TrashEntry{Kind: TrashFileKind, FileCount: 1}}
		if err := fr.Scan(&r.e.ID, &r.parent, &r.e.Name, &r.e.MimeType, &r.e.Size, &r.e.DeletedAt); err != nil {
			fr.Close()
			return nil, fmt.Errorf("scan trashed file: %w", err)
		}
		rows = append(rows, r)
	}
	fr.Close()
	if err := fr.Err(); err != nil {
		return nil, err
	}
	dr, err := s.pool.Query(ctx, `
		SELECT d.id::text, d.parent_id::text, d.name, d.deleted_at,
		       (SELECT count(*) FROM files f WHERE f.trash_id = d.trash_id),
		       (SELECT COALESCE(sum(v.size_bytes), 0) FROM file_versions v JOIN files f ON f.id = v.file_id WHERE f.trash_id = d.trash_id)
		FROM folders d WHERE d.owner_id = $1::uuid AND d.trash_root ORDER BY d.deleted_at DESC, d.id LIMIT 1000`, owner)
	if err != nil {
		return nil, mapErr(fmt.Errorf("list trashed folders: %w", err))
	}
	for dr.Next() {
		r := raw{e: TrashEntry{Kind: TrashFolderKind}}
		if err := dr.Scan(&r.e.ID, &r.parent, &r.e.Name, &r.e.DeletedAt, &r.e.FileCount, &r.e.Size); err != nil {
			dr.Close()
			return nil, fmt.Errorf("scan trashed folder: %w", err)
		}
		rows = append(rows, r)
	}
	dr.Close()
	if err := dr.Err(); err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0, len(rows))
	for _, r := range rows {
		if r.e.OriginalPath, err = pathOf(ctx, s.pool, owner, r.parent); err != nil {
			return nil, err
		}
		out = append(out, r.e)
	}

	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].DeletedAt.After(out[j-1].DeletedAt); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

func (s *PostgresStore) RestoreTrash(ctx context.Context, owner string, kind TrashKind, id string) (Restored, error) {
	res := Restored{Kind: kind, ID: id}
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		table, parentCol := "files", "folder_id"
		if kind == TrashFolderKind {
			table, parentCol = "folders", "parent_id"
		}
		var name, trashID string
		var parent *string
		err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT name, %s::text, trash_id::text FROM %s
			WHERE id = $1::uuid AND owner_id = $2::uuid AND trash_root`, parentCol, table), id, owner).Scan(&name, &parent, &trashID)
		if err != nil {
			return mapErr(err)
		}
		// The original folder must still exist and be live.
		target := parent
		if parent != nil {
			var one int
			if err := tx.QueryRow(ctx, `SELECT 1 FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`,
				*parent, owner).Scan(&one); err != nil {
				if mapErr(err) != ErrNotFound {
					return mapErr(err)
				}
				target, res.Relocated = nil, true
			}
		}
		if kind == TrashFolderKind && target != nil {
			depth, err := folderDepth(ctx, tx, owner, target)
			if err != nil {
				return err
			}
			var height int
			if err := tx.QueryRow(ctx, `
				WITH RECURSIVE sub AS (
					SELECT id, 1 AS d FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid
					UNION ALL
					SELECT f.id, s.d + 1 FROM folders f JOIN sub s ON f.parent_id = s.id WHERE f.owner_id = $2::uuid AND f.trash_id = $3::uuid
				) SELECT COALESCE(max(d), 0) FROM sub`, id, owner, trashID).Scan(&height); err != nil {
				return mapErr(err)
			}
			if depth+height > MaxFolderDepth {
				target, res.Relocated = nil, true
			}
		}
		newName, err := freeName(ctx, tx, owner, target, name)
		if err != nil {
			return err
		}
		res.Name, res.ParentID, res.Renamed = newName, target, newName != name

		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET name = $3, %s = $4::uuid, deleted_at = NULL, trash_id = NULL,
			trash_root = false, updated_at = now() WHERE id = $1::uuid AND owner_id = $2::uuid`, table, parentCol),
			id, owner, newName, target); err != nil {
			return mapErr(fmt.Errorf("restore %s: %w", kind, err))
		}
		ev, detail := activity.FileRestored, map[string]any{}
		fileID, folderID := id, ""
		if kind == TrashFolderKind {
			if _, err := tx.Exec(ctx, `UPDATE folders SET deleted_at = NULL, trash_id = NULL, trash_root = false
				WHERE owner_id = $1::uuid AND trash_id = $2::uuid`, owner, trashID); err != nil {
				return mapErr(fmt.Errorf("restore subfolders: %w", err))
			}
			tag, err := tx.Exec(ctx, `UPDATE files SET deleted_at = NULL, trash_id = NULL, trash_root = false
				WHERE owner_id = $1::uuid AND trash_id = $2::uuid`, owner, trashID)
			if err != nil {
				return mapErr(fmt.Errorf("restore contents: %w", err))
			}
			ev, fileID, folderID = activity.FolderRestored, "", id
			detail["files"] = tag.RowsAffected()
		}
		detail["relocated"], detail["renamed"] = res.Relocated, res.Renamed
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: ev, FileID: fileID, FolderID: folderID,
			ItemName: newName, Detail: detail})
	})
	return res, err
}

func purgeFilesTx(ctx context.Context, tx pgx.Tx, owner string, fileIDs []string) (int64, error) {
	if len(fileIDs) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO blob_deletions (storage_id)
		SELECT storage_id FROM file_versions WHERE owner_id = $1::uuid AND file_id = ANY($2::uuid[])
		ON CONFLICT DO NOTHING`, owner, fileIDs); err != nil {
		return 0, mapErr(fmt.Errorf("queue blob deletions: %w", err))
	}
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(size_bytes), 0) FROM file_versions
		WHERE owner_id = $1::uuid AND file_id = ANY($2::uuid[])`, owner, fileIDs).Scan(&total); err != nil {
		return 0, mapErr(fmt.Errorf("measure versions: %w", err))
	}
	if _, err := tx.Exec(ctx, `DELETE FROM files WHERE owner_id = $1::uuid AND id = ANY($2::uuid[])`, owner, fileIDs); err != nil {
		return 0, mapErr(fmt.Errorf("delete files: %w", err))
	}
	return total, refund(ctx, tx, owner, total)
}

func idsOf(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// purgeEntryTx deletes one trash root (and, for a folder, everything beneath it - including items trashed separately earlier, which would...
func purgeEntryTx(ctx context.Context, tx pgx.Tx, owner string, kind TrashKind, id, reason string) (int64, error) {
	detail := map[string]any{}
	if reason != "" {
		detail["reason"] = reason
	}
	if kind == TrashFileKind {
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM files WHERE id = $1::uuid AND owner_id = $2::uuid AND trash_root`, id, owner).Scan(&name); err != nil {
			return 0, mapErr(err)
		}
		if _, err := purgeFilesTx(ctx, tx, owner, []string{id}); err != nil {
			return 0, err
		}
		return 1, activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.FileDeleted, FileID: id, ItemName: name, Detail: detail})
	}
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND trash_root`, id, owner).Scan(&name); err != nil {
		return 0, mapErr(err)
	}
	fileIDs, err := idsOf(ctx, tx, subtreeCTE+`
		SELECT id::text FROM files WHERE owner_id = $2::uuid AND folder_id IN (SELECT id FROM tree)`, id, owner)
	if err != nil {
		return 0, err
	}
	if _, err := purgeFilesTx(ctx, tx, owner, fileIDs); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid`, id, owner); err != nil {
		return 0, mapErr(fmt.Errorf("delete folder: %w", err))
	}
	detail["files"] = len(fileIDs)
	return int64(len(fileIDs)), activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.FolderDeleted, FolderID: id, ItemName: name, Detail: detail})
}

func (s *PostgresStore) PurgeTrash(ctx context.Context, owner string, kind TrashKind, id string) (int64, error) {
	var n int64
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		var err error
		n, err = purgeEntryTx(ctx, tx, owner, kind, id, "")
		return err
	})
	return n, err
}

func (s *PostgresStore) EmptyTrash(ctx context.Context, owner string) (int64, error) {
	var total int64
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		folders, err := idsOf(ctx, tx, `SELECT id::text FROM folders WHERE owner_id = $1::uuid AND trash_root`, owner)
		if err != nil {
			return err
		}
		for _, id := range folders {
			n, err := purgeEntryTx(ctx, tx, owner, TrashFolderKind, id, "")
			if err == ErrNotFound {
				continue
			}
			if err != nil {
				return err
			}
			total += n
		}
		files, err := idsOf(ctx, tx, `SELECT id::text FROM files WHERE owner_id = $1::uuid AND trash_root`, owner)
		if err != nil {
			return err
		}
		for _, id := range files {
			if _, err := purgeEntryTx(ctx, tx, owner, TrashFileKind, id, ""); err != nil {
				return err
			}
			total++
		}
		return nil
	})
	return total, err
}

func (s *PostgresStore) PurgeExpiredTrash(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT owner_id::text FROM (
			SELECT owner_id FROM files   WHERE trash_root AND deleted_at < $1
			UNION ALL
			SELECT owner_id FROM folders WHERE trash_root AND deleted_at < $1
		) t LIMIT $2`, cutoff, limit)
	if err != nil {
		return 0, fmt.Errorf("find expired trash: %w", err)
	}
	var owners []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			rows.Close()
			return 0, err
		}
		owners = append(owners, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	purged := 0
	for _, owner := range owners {
		err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
			folders, err := idsOf(ctx, tx, `SELECT id::text FROM folders WHERE owner_id = $1::uuid AND trash_root AND deleted_at < $2 LIMIT $3`, owner, cutoff, limit)
			if err != nil {
				return err
			}
			for _, id := range folders {
				if _, err := purgeEntryTx(ctx, tx, owner, TrashFolderKind, id, "trash_retention"); err != nil && err != ErrNotFound {
					return err
				}
				purged++
			}
			files, err := idsOf(ctx, tx, `SELECT id::text FROM files WHERE owner_id = $1::uuid AND trash_root AND deleted_at < $2 LIMIT $3`, owner, cutoff, limit)
			if err != nil {
				return err
			}
			for _, id := range files {
				if _, err := purgeEntryTx(ctx, tx, owner, TrashFileKind, id, "trash_retention"); err != nil && err != ErrNotFound {
					return err
				}
				purged++
			}
			return nil
		})
		if err != nil {
			return purged, err
		}
	}
	return purged, nil
}

func (s *PostgresStore) DiscardFile(ctx context.Context, owner, id string) error {
	return s.inTx(ctx, owner, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM files WHERE id = $1::uuid AND owner_id = $2::uuid`, id, owner).Scan(&one); err != nil {
			return mapErr(err)
		}
		_, err := purgeFilesTx(ctx, tx, owner, []string{id})
		return err
	})
}

func (s *PostgresStore) LogActivity(ctx context.Context, e activity.Event) error {
	return activity.Insert(ctx, s.pool, e)
}

func (s *PostgresStore) GetLiveFile(ctx context.Context, id string) (File, error) {
	f, err := scanFile(s.pool.QueryRow(ctx,
		`SELECT `+fileCols+` FROM files WHERE id = $1::uuid AND deleted_at IS NULL`, id))
	return f, mapErr(err)
}

func (s *PostgresStore) FileOwner(ctx context.Context, id string) (string, error) {
	var o string
	err := s.pool.QueryRow(ctx, `SELECT owner_id::text FROM files WHERE id = $1::uuid AND deleted_at IS NULL`, id).Scan(&o)
	return o, mapErr(err)
}

func (s *PostgresStore) FolderOwner(ctx context.Context, id string) (string, error) {
	var o string
	err := s.pool.QueryRow(ctx, `SELECT owner_id::text FROM folders WHERE id = $1::uuid AND deleted_at IS NULL`, id).Scan(&o)
	return o, mapErr(err)
}

func (s *PostgresStore) GetOwner(ctx context.Context, id string) (OwnerInfo, error) {
	var o OwnerInfo
	err := s.pool.QueryRow(ctx, `SELECT id::text, display_name FROM users WHERE id = $1::uuid AND is_active`, id).
		Scan(&o.ID, &o.DisplayName)
	return o, mapErr(err)
}

func (s *PostgresStore) ListOwners(ctx context.Context) ([]OwnerInfo, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, display_name FROM users WHERE is_active
		ORDER BY lower(display_name), created_at`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []OwnerInfo{}
	for rows.Next() {
		var o OwnerInfo
		if err := rows.Scan(&o.ID, &o.DisplayName); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

var _ = strings.TrimSpace

const versionCols = `v.version_number, v.size_bytes, v.mime_type, v.checksum_sha256, v.created_at, v.restored_from, v.storage_id,
	(v.version_number = f.current_version)`

func scanVersion(r rowScanner) (Version, error) {
	var v Version
	var sum []byte
	if err := r.Scan(&v.Number, &v.Size, &v.MimeType, &sum, &v.CreatedAt, &v.RestoredFrom, &v.StorageID, &v.IsCurrent); err != nil {
		return Version{}, err
	}
	v.SHA256 = hex.EncodeToString(sum)
	return v, nil
}

// Every version query joins files on (id, owner) and requires the file to be live: another user's file, a trashed file and a missing file all...
func (s *PostgresStore) ListVersions(ctx context.Context, owner, fileID string) ([]Version, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+versionCols+`
		FROM file_versions v JOIN files f ON f.id = v.file_id AND f.owner_id = v.owner_id
		WHERE f.id = $1::uuid AND f.owner_id = $2::uuid AND f.deleted_at IS NULL
		ORDER BY v.version_number DESC`, fileID, owner)
	if err != nil {
		return nil, mapErr(fmt.Errorf("list versions: %w", err))
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, fmt.Errorf("scan version: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

func (s *PostgresStore) GetVersion(ctx context.Context, owner, fileID string, number int) (Version, error) {
	v, err := scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionCols+`
		FROM file_versions v JOIN files f ON f.id = v.file_id AND f.owner_id = v.owner_id
		WHERE f.id = $1::uuid AND f.owner_id = $2::uuid AND f.deleted_at IS NULL AND v.version_number = $3`,
		fileID, owner, number))
	return v, mapErr(err)
}

// pruneVersionsTx enforces the per-file version limit.
func (s *PostgresStore) pruneVersionsTx(ctx context.Context, tx pgx.Tx, owner, fileID string) error {
	if s.keepVersions <= 0 {
		return nil
	}
	return deleteVersionsWhere(ctx, tx, owner, `file_id = $2::uuid AND version_number IN (
		SELECT version_number FROM file_versions WHERE file_id = $2::uuid ORDER BY version_number DESC OFFSET $3)`,
		fileID, s.keepVersions)
}

func deleteVersionsWhere(ctx context.Context, tx pgx.Tx, owner, cond string, args ...any) error {
	all := append([]any{owner}, args...)
	var total int64
	if _, err := tx.Exec(ctx, `INSERT INTO blob_deletions (storage_id) SELECT storage_id FROM file_versions
		WHERE owner_id = $1::uuid AND `+cond+` ON CONFLICT DO NOTHING`, all...); err != nil {
		return mapErr(fmt.Errorf("queue version blobs: %w", err))
	}
	if err := tx.QueryRow(ctx, `WITH d AS (DELETE FROM file_versions WHERE owner_id = $1::uuid AND `+cond+` RETURNING size_bytes)
		SELECT COALESCE(sum(size_bytes), 0) FROM d`, all...).Scan(&total); err != nil {
		return mapErr(fmt.Errorf("delete versions: %w", err))
	}
	return refund(ctx, tx, owner, total)
}

func (s *PostgresStore) AddVersion(ctx context.Context, owner, fileID string, nv NewVersion) (File, Version, error) {
	var out File
	var ver Version
	err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
		var cur int
		var name string
		if err := tx.QueryRow(ctx, `SELECT current_version, name FROM files
			WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, fileID, owner).Scan(&cur, &name); err != nil {
			return mapErr(err)
		}
		if err := ensureQuotaRow(ctx, tx, owner); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE storage_quotas SET used_bytes = used_bytes + $2, updated_at = now()
			WHERE user_id = $1::uuid AND used_bytes + $2 <= COALESCE(limit_bytes, $3)`, owner, nv.Size, s.defaultQuota)
		if err != nil {
			return mapErr(fmt.Errorf("charge quota: %w", err))
		}
		if tag.RowsAffected() == 0 {
			return ErrQuotaExceeded
		}
		next := cur + 1
		if _, err := tx.Exec(ctx, `INSERT INTO file_versions
			(file_id, owner_id, version_number, storage_id, size_bytes, checksum_sha256, mime_type, restored_from)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8)`,
			fileID, owner, next, nv.StorageID, nv.Size, nv.SHA256, nv.MimeType, nv.RestoredFrom); err != nil {
			return mapErr(fmt.Errorf("insert version: %w", err))
		}
		out, err = scanFile(tx.QueryRow(ctx, `UPDATE files SET current_version = $3, storage_id = $4, size_bytes = $5,
			checksum_sha256 = $6, mime_type = $7, updated_at = now()
			WHERE id = $1::uuid AND owner_id = $2::uuid RETURNING `+fileCols,
			fileID, owner, next, nv.StorageID, nv.Size, nv.SHA256, nv.MimeType))
		if err != nil {
			return mapErr(fmt.Errorf("point file at new version: %w", err))
		}
		if err := s.pruneVersionsTx(ctx, tx, owner, fileID); err != nil {
			return err
		}
		ev, detail := activity.FileVersionAdded, map[string]any{"version": next}
		if nv.RestoredFrom != nil {
			ev, detail["restored_from"] = activity.FileVersionRestored, *nv.RestoredFrom
		}
		if err := activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: ev, FileID: fileID, ItemName: name, Detail: detail}); err != nil {
			return err
		}
		ver, err = scanVersion(tx.QueryRow(ctx, `SELECT `+versionCols+`
			FROM file_versions v JOIN files f ON f.id = v.file_id WHERE v.file_id = $1::uuid AND v.version_number = $2`, fileID, next))
		return mapErr(err)
	})
	return out, ver, err
}

func (s *PostgresStore) DeleteVersion(ctx context.Context, owner, fileID string, number int) error {
	return s.inTx(ctx, owner, func(tx pgx.Tx) error {
		var cur int
		var name string
		if err := tx.QueryRow(ctx, `SELECT current_version, name FROM files
			WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, fileID, owner).Scan(&cur, &name); err != nil {
			return mapErr(err)
		}
		if number == cur {
			return ErrCurrentVersion
		}
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM file_versions WHERE file_id = $1::uuid AND version_number = $2`, fileID, number).Scan(&one); err != nil {
			return mapErr(err)
		}
		if err := deleteVersionsWhere(ctx, tx, owner, `file_id = $2::uuid AND version_number = $3`, fileID, number); err != nil {
			return err
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.FileVersionDeleted, FileID: fileID,
			ItemName: name, Detail: map[string]any{"version": number}})
	})
}

func (s *PostgresStore) PruneOldVersions(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT v.owner_id::text FROM file_versions v JOIN files f ON f.id = v.file_id
		WHERE v.created_at < $1 AND v.version_number < f.current_version LIMIT $2`, cutoff, limit)
	if err != nil {
		return 0, fmt.Errorf("find old versions: %w", err)
	}
	var owners []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			rows.Close()
			return 0, err
		}
		owners = append(owners, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, owner := range owners {
		err := s.inTx(ctx, owner, func(tx pgx.Tx) error {
			var c int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM file_versions v JOIN files f ON f.id = v.file_id
				WHERE v.owner_id = $1::uuid AND v.created_at < $2 AND v.version_number < f.current_version`, owner, cutoff).Scan(&c); err != nil {
				return mapErr(err)
			}
			n += c
			return deleteVersionsWhere(ctx, tx, owner, `created_at < $2 AND version_number < (SELECT current_version FROM files WHERE id = file_versions.file_id)`, cutoff)
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func (s *PostgresStore) UndoVersion(ctx context.Context, owner, fileID string, number int) error {
	return s.inTx(ctx, owner, func(tx pgx.Tx) error {
		var cur int
		if err := tx.QueryRow(ctx, `SELECT current_version FROM files WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`,
			fileID, owner).Scan(&cur); err != nil {
			return mapErr(err)
		}
		if cur != number {
			return ErrNotFound // only the newest version can be undone
		}
		var prev Version
		var sum []byte
		if err := tx.QueryRow(ctx, `SELECT version_number, storage_id, size_bytes, checksum_sha256, mime_type FROM file_versions
			WHERE file_id = $1::uuid AND version_number < $2 ORDER BY version_number DESC LIMIT 1`, fileID, number).
			Scan(&prev.Number, &prev.StorageID, &prev.Size, &sum, &prev.MimeType); err != nil {
			return mapErr(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE files SET current_version = $3, storage_id = $4, size_bytes = $5, checksum_sha256 = $6,
			mime_type = $7, updated_at = now() WHERE id = $1::uuid AND owner_id = $2::uuid`,
			fileID, owner, prev.Number, prev.StorageID, prev.Size, sum, prev.MimeType); err != nil {
			return mapErr(fmt.Errorf("repoint file: %w", err))
		}
		return deleteVersionsWhere(ctx, tx, owner, `file_id = $2::uuid AND version_number = $3`, fileID, number)
	})
}
