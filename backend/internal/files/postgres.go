package files

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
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

// charge adds bytes to the owner's usage, failing with ErrQuotaExceeded if that would pass their limit.
func (s *PostgresStore) charge(ctx context.Context, tx pgx.Tx, owner string, bytes int64) error {
	if err := ensureQuotaRow(ctx, tx, owner); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE storage_quotas SET used_bytes = used_bytes + $2, updated_at = now()
		WHERE user_id = $1::uuid AND used_bytes + $2 <= COALESCE(limit_bytes, $3)`,
		owner, bytes, s.defaultQuota)
	if err != nil {
		return mapErr(fmt.Errorf("charge quota: %w", err))
	}
	if tag.RowsAffected() == 0 {
		return ErrQuotaExceeded
	}
	return nil
}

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
