package sharing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/personal-cloud/personal-cloud/backend/internal/activity"
)

// Store persists shares in PostgreSQL.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && (pg.Code == "22P02" || pg.Code == "23503") {
		return ErrNotFound
	}
	return err
}

const recordCols = `s.id::text, s.owner_id::text, s.file_id::text, s.token, s.password_hash, s.allow_download, s.expires_at,
	s.revoked_at, s.created_at, s.updated_at, s.access_count, s.download_count, s.last_accessed_at, s.failed_attempts,
	s.locked_until, f.name, f.size_bytes, f.mime_type, (f.deleted_at IS NULL)`

const recordFrom = ` FROM shares s JOIN files f ON f.id = s.file_id AND f.owner_id = s.owner_id `

func scanRecord(r interface{ Scan(...any) error }) (record, error) {
	var x record
	err := r.Scan(&x.ID, &x.OwnerID, &x.FileID, &x.Token, &x.PasswordHash, &x.AllowDownload, &x.ExpiresAt,
		&x.RevokedAt, &x.CreatedAt, &x.UpdatedAt, &x.AccessCount, &x.DownloadCount, &x.LastAccessedAt, &x.FailedAttempts,
		&x.LockedUntil, &x.FileName, &x.FileSize, &x.MimeType, &x.FileLive)
	x.HasPassword = x.PasswordHash != nil
	return x, err
}

type newShare struct {
	OwnerID, FileID, Token string
	PasswordHash           *string
	AllowDownload          bool
	ExpiresAt              *time.Time
}

func (s *Store) create(ctx context.Context, n newShare) (record, error) {
	var out record
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var id string
		// The insert only happens for a live file the caller owns.
		err := tx.QueryRow(ctx, `INSERT INTO shares (owner_id, file_id, token, password_hash, allow_download, expires_at)
			SELECT $1::uuid, f.id, $3, $4, $5, $6 FROM files f
			WHERE f.id = $2::uuid AND f.owner_id = $1::uuid AND f.deleted_at IS NULL RETURNING id::text`,
			n.OwnerID, n.FileID, n.Token, n.PasswordHash, n.AllowDownload, n.ExpiresAt).Scan(&id)
		if err != nil {
			return mapErr(err)
		}
		if out, err = scanRecord(tx.QueryRow(ctx, `SELECT `+recordCols+recordFrom+`WHERE s.id = $1::uuid`, id)); err != nil {
			return mapErr(err)
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: n.OwnerID, Name: activity.ShareCreated, FileID: n.FileID,
			ShareID: id, ItemName: out.FileName, Detail: map[string]any{
				"password": n.PasswordHash != nil, "allow_download": n.AllowDownload, "expires_at": n.ExpiresAt}})
	})
	return out, err
}

func (s *Store) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) list(ctx context.Context, owner, fileID string) ([]record, error) {
	q := `SELECT ` + recordCols + recordFrom + `WHERE s.owner_id = $1::uuid`
	args := []any{owner}
	if fileID != "" {
		q += ` AND s.file_id = $2::uuid`
		args = append(args, fileID)
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY s.created_at DESC, s.id LIMIT 1000`, args...)
	if err != nil {
		return nil, mapErr(fmt.Errorf("list shares: %w", err))
	}
	defer rows.Close()
	var out []record
	for rows.Next() {
		x, err := scanRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("scan share: %w", err)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) get(ctx context.Context, owner, id string) (record, error) {
	x, err := scanRecord(s.pool.QueryRow(ctx, `SELECT `+recordCols+recordFrom+`WHERE s.id = $1::uuid AND s.owner_id = $2::uuid`, id, owner))
	return x, mapErr(err)
}

func (s *Store) byToken(ctx context.Context, token string) (record, error) {
	x, err := scanRecord(s.pool.QueryRow(ctx, `SELECT `+recordCols+recordFrom+`WHERE s.token = $1`, token))
	return x, mapErr(err)
}

type shareUpdate struct {
	Password      Optional[*string]
	AllowDownload *bool
	ExpiresAt     Optional[time.Time]
}

func (s *Store) update(ctx context.Context, owner, id string, u shareUpdate) (record, error) {
	var out record
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var revoked *time.Time
		if err := tx.QueryRow(ctx, `SELECT revoked_at FROM shares WHERE id = $1::uuid AND owner_id = $2::uuid FOR UPDATE`, id, owner).Scan(&revoked); err != nil {
			return mapErr(err)
		}
		if revoked != nil {
			return ErrRevoked
		}
		changed := map[string]any{}
		if u.Password.Set {
			var h *string
			if !u.Password.Null {
				h = u.Password.Value
			}
			if _, err := tx.Exec(ctx, `UPDATE shares SET password_hash = $3, failed_attempts = 0, locked_until = NULL, updated_at = now()
				WHERE id = $1::uuid AND owner_id = $2::uuid`, id, owner, h); err != nil {
				return mapErr(err)
			}

			if _, err := tx.Exec(ctx, `DELETE FROM share_sessions WHERE share_id = $1::uuid`, id); err != nil {
				return mapErr(err)
			}
			changed["password"] = h != nil
		}
		if u.AllowDownload != nil {
			if _, err := tx.Exec(ctx, `UPDATE shares SET allow_download = $3, updated_at = now() WHERE id = $1::uuid AND owner_id = $2::uuid`,
				id, owner, *u.AllowDownload); err != nil {
				return mapErr(err)
			}
			changed["allow_download"] = *u.AllowDownload
		}
		if u.ExpiresAt.Set {
			var t *time.Time
			if !u.ExpiresAt.Null {
				t = &u.ExpiresAt.Value
			}
			if _, err := tx.Exec(ctx, `UPDATE shares SET expires_at = $3, updated_at = now() WHERE id = $1::uuid AND owner_id = $2::uuid`, id, owner, t); err != nil {
				return mapErr(err)
			}
			changed["expires_at"] = t
		}
		var err error
		if out, err = scanRecord(tx.QueryRow(ctx, `SELECT `+recordCols+recordFrom+`WHERE s.id = $1::uuid`, id)); err != nil {
			return mapErr(err)
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.ShareUpdated, FileID: out.FileID,
			ShareID: id, ItemName: out.FileName, Detail: changed})
	})
	return out, err
}

func (s *Store) revoke(ctx context.Context, owner, id string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var fileID, name string
		var already bool
		err := tx.QueryRow(ctx, `SELECT s.file_id::text, f.name, s.revoked_at IS NOT NULL FROM shares s
			JOIN files f ON f.id = s.file_id WHERE s.id = $1::uuid AND s.owner_id = $2::uuid FOR UPDATE OF s`, id, owner).Scan(&fileID, &name, &already)
		if err != nil {
			return mapErr(err)
		}
		if already {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE shares SET revoked_at = now(), updated_at = now() WHERE id = $1::uuid`, id); err != nil {
			return mapErr(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM share_sessions WHERE share_id = $1::uuid`, id); err != nil {
			return mapErr(err)
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: owner, Name: activity.ShareRevoked, FileID: fileID, ShareID: id, ItemName: name})
	})
}

func (s *Store) recordAccess(ctx context.Context, x record, event string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		dl := 0
		if event == activity.ShareDownloaded {
			dl = 1
		}
		acc := 1 - dl
		if _, err := tx.Exec(ctx, `UPDATE shares SET access_count = access_count + $2, download_count = download_count + $3,
			last_accessed_at = now() WHERE id = $1::uuid`, x.ID, acc, dl); err != nil {
			return mapErr(err)
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: x.OwnerID, Name: event, FileID: x.FileID, ShareID: x.ID, ItemName: x.FileName})
	})
}

func (s *Store) failPassword(ctx context.Context, x record, lockFor time.Duration, max int) (bool, error) {
	locked := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var attempts int
		if err := tx.QueryRow(ctx, `UPDATE shares SET failed_attempts = failed_attempts + 1 WHERE id = $1::uuid RETURNING failed_attempts`, x.ID).Scan(&attempts); err != nil {
			return mapErr(err)
		}
		if attempts >= max {
			locked = true
			if _, err := tx.Exec(ctx, `UPDATE shares SET failed_attempts = 0, locked_until = now() + $2::interval WHERE id = $1::uuid`,
				x.ID, fmt.Sprintf("%d seconds", int(lockFor.Seconds()))); err != nil {
				return mapErr(err)
			}
		}
		return activity.InsertTx(ctx, tx, activity.Event{OwnerID: x.OwnerID, Name: activity.ShareUnlockFailed, FileID: x.FileID, ShareID: x.ID,
			ItemName: x.FileName, Detail: map[string]any{"locked": locked}})
	})
	return locked, err
}

func (s *Store) resetFailures(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE shares SET failed_attempts = 0, locked_until = NULL WHERE id = $1::uuid AND (failed_attempts <> 0 OR locked_until IS NOT NULL)`, id)
	return err
}

func (s *Store) createSession(ctx context.Context, shareID string, hash []byte, expires time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO share_sessions (token_hash, share_id, expires_at) VALUES ($1, $2::uuid, $3)`, hash, shareID, expires)
	return mapErr(err)
}

func (s *Store) sessionValid(ctx context.Context, shareID string, hash []byte, now time.Time) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM share_sessions WHERE token_hash = $1 AND share_id = $2::uuid AND expires_at > $3)`,
		hash, shareID, now).Scan(&ok)
	return ok, err
}

func (s *Store) PurgeExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM share_sessions WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
