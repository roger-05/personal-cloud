package files

// Folder and file CRUD, name uniqueness, and moves.

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
)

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

func requireFolder(ctx context.Context, tx pgx.Tx, owner string, parent *string) error {
	if parent == nil {
		return nil
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, *parent, owner).Scan(&one)
	return mapErr(err)
}

// parentConds returns the SQL conditions selecting direct children of parent in files and in folders, plus the
// trailing query args. They stay separate for NULL and non-NULL parents so the per-parent and root-only unique
// indexes can serve the lookup (IS NOT DISTINCT FROM cannot use them).
func parentConds(parent *string) (fileCond, dirCond string, args []any) {
	if parent == nil {
		return `folder_id IS NULL`, `parent_id IS NULL`, nil
	}
	return `folder_id = $3::uuid`, `parent_id = $3::uuid`, []any{*parent}
}

// nameTaken reports whether name (case-insensitive) is used by any file or folder directly inside parent.
// exceptFile / exceptFolder exclude one row each (the item being renamed or moved).
func nameTaken(ctx context.Context, tx pgx.Tx, owner string, parent *string, name, exceptFile, exceptFolder string) (bool, error) {
	fileCond, dirCond, extra := parentConds(parent)
	// Except-ids are $4 and $5 when a parent is bound, otherwise $3 and $4.
	exceptFileArg, exceptFolderArg := `$3`, `$4`
	if parent != nil {
		exceptFileArg, exceptFolderArg = `$4`, `$5`
	}
	const live = `owner_id = $1::uuid AND lower(name) = lower($2) AND deleted_at IS NULL AND `
	args := append([]any{owner, name}, extra...)
	args = append(args, exceptFile, exceptFolder)
	var taken bool
	err := tx.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM files   WHERE `+live+fileCond+` AND id IS DISTINCT FROM NULLIF(`+exceptFileArg+`, '')::uuid)
		OR EXISTS (SELECT 1 FROM folders WHERE `+live+dirCond+` AND id IS DISTINCT FROM NULLIF(`+exceptFolderArg+`, '')::uuid)`,
		args...).Scan(&taken)
	return taken, mapErr(err)
}

// freeName returns name if it is unused in parent, otherwise the first "name (n).ext" that is.
func freeName(ctx context.Context, tx pgx.Tx, owner string, parent *string, name string) (string, error) {
	taken, err := nameTaken(ctx, tx, owner, parent, name, "", "")
	if err != nil || !taken {
		return name, err
	}
	stem, _ := splitName(name)
	fileCond, dirCond, extra := parentConds(parent)
	args := append([]any{owner, likeEscape.Replace(strings.ToLower(stem)) + ` (%`}, extra...)
	rows, err := tx.Query(ctx, `
		SELECT lower(name) FROM files   WHERE owner_id = $1::uuid AND deleted_at IS NULL AND `+fileCond+` AND lower(name) LIKE $2 ESCAPE '\'
		UNION
		SELECT lower(name) FROM folders WHERE owner_id = $1::uuid AND deleted_at IS NULL AND `+dirCond+` AND lower(name) LIKE $2 ESCAPE '\'`, args...)
	if err != nil {
		return "", mapErr(fmt.Errorf("existing names: %w", err))
	}
	defer rows.Close()
	used := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return "", fmt.Errorf("scan name: %w", err)
		}
		used[n] = true
	}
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
		if err := s.charge(ctx, tx, nf.OwnerID, nf.Size); err != nil {
			return err
		}
		var err error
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
