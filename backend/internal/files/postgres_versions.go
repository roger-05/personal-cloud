package files

// File version history.

import (
	"context"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
)

// pointFileAt makes the file row mirror the given version (the current-version columns are denormalized onto files).
func pointFileAt(ctx context.Context, tx pgx.Tx, owner, fileID string, number int, storageID string, size int64, sum []byte, mime string) (File, error) {
	f, err := scanFile(tx.QueryRow(ctx, `UPDATE files SET current_version = $3, storage_id = $4, size_bytes = $5,
		checksum_sha256 = $6, mime_type = $7, updated_at = now()
		WHERE id = $1::uuid AND owner_id = $2::uuid RETURNING `+fileCols,
		fileID, owner, number, storageID, size, sum, mime))
	if err != nil {
		return File{}, mapErr(fmt.Errorf("point file at version %d: %w", number, err))
	}
	return f, nil
}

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
		if err := s.charge(ctx, tx, owner, nv.Size); err != nil {
			return err
		}
		next := cur + 1
		if _, err := tx.Exec(ctx, `INSERT INTO file_versions
			(file_id, owner_id, version_number, storage_id, size_bytes, checksum_sha256, mime_type, restored_from)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8)`,
			fileID, owner, next, nv.StorageID, nv.Size, nv.SHA256, nv.MimeType, nv.RestoredFrom); err != nil {
			return mapErr(fmt.Errorf("insert version: %w", err))
		}
		var err error
		if out, err = pointFileAt(ctx, tx, owner, fileID, next, nv.StorageID, nv.Size, nv.SHA256, nv.MimeType); err != nil {
			return err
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
		if _, err := pointFileAt(ctx, tx, owner, fileID, prev.Number, prev.StorageID, prev.Size, sum, prev.MimeType); err != nil {
			return err
		}
		return deleteVersionsWhere(ctx, tx, owner, `file_id = $2::uuid AND version_number = $3`, fileID, number)
	})
}
