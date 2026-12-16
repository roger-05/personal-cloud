package files

// Search and recent files.

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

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
