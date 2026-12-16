package files

// Soft delete, restore, and permanent removal, plus the queue of blobs awaiting deletion.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
)

const subtreeCTE = `
	WITH RECURSIVE tree AS (
		SELECT id FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid
		UNION ALL
		SELECT f.id FROM folders f JOIN tree t ON f.parent_id = t.id WHERE f.owner_id = $2::uuid
	)`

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

// trashListSQL lists trash roots (files and folders) newest first, with each entry's original folder path resolved
// in the same statement. The path walk ignores deleted_at on purpose: a folder trashed after its contents is
// still the place those contents came from. Ties sort files before folders, then by id.
const trashListSQL = `
	WITH RECURSIVE paths AS (
		SELECT id, '/' || name AS path FROM folders WHERE owner_id = $1::uuid AND parent_id IS NULL
		UNION ALL
		SELECT f.id, p.path || '/' || f.name FROM folders f JOIN paths p ON f.parent_id = p.id WHERE f.owner_id = $1::uuid
	), roots AS (
		(SELECT 'file' AS kind, 0 AS ord, f.id::text AS id, f.name, f.mime_type, f.size_bytes::bigint AS size, 1::bigint AS files,
		        f.deleted_at, COALESCE(p.path, '/') AS path
		   FROM files f LEFT JOIN paths p ON p.id = f.folder_id
		  WHERE f.owner_id = $1::uuid AND f.trash_root ORDER BY f.deleted_at DESC, f.id LIMIT 1000)
		UNION ALL
		(SELECT 'folder', 1, d.id::text, d.name, ''::text,
		        (SELECT COALESCE(sum(v.size_bytes), 0) FROM file_versions v JOIN files f ON f.id = v.file_id WHERE f.trash_id = d.trash_id)::bigint,
		        (SELECT count(*) FROM files f WHERE f.trash_id = d.trash_id),
		        d.deleted_at, COALESCE(p.path, '/')
		   FROM folders d LEFT JOIN paths p ON p.id = d.parent_id
		  WHERE d.owner_id = $1::uuid AND d.trash_root ORDER BY d.deleted_at DESC, d.id LIMIT 1000)
	)
	SELECT kind, id, name, mime_type, size, files, deleted_at, path FROM roots ORDER BY deleted_at DESC, ord, id`

func (s *PostgresStore) ListTrash(ctx context.Context, owner string) ([]TrashEntry, error) {
	rows, err := s.pool.Query(ctx, trashListSQL, owner)
	if err != nil {
		return nil, mapErr(fmt.Errorf("list trash: %w", err))
	}
	defer rows.Close()
	out := []TrashEntry{}
	for rows.Next() {
		var e TrashEntry
		var kind string
		if err := rows.Scan(&kind, &e.ID, &e.Name, &e.MimeType, &e.Size, &e.FileCount, &e.DeletedAt, &e.OriginalPath); err != nil {
			return nil, fmt.Errorf("scan trash entry: %w", err)
		}
		e.Kind = TrashKind(kind)
		out = append(out, e)
	}
	return out, rows.Err()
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
