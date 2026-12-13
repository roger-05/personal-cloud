package syncapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/personal-cloud/personal-cloud/backend/internal/user"
)

// Store reads the change feed and manages device credentials.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

const tokenPrefix = "pcd_"

func hashToken(t string) []byte { h := sha256.Sum256([]byte(t)); return h[:] }

// CreateDevice registers a device and returns its secret.
func (s *Store) CreateDevice(ctx context.Context, owner, name, platform, clientVersion string) (Device, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Device{}, "", fmt.Errorf("generate device token: %w", err)
	}
	token := tokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	var d Device
	err := s.pool.QueryRow(ctx, `INSERT INTO sync_devices (owner_id, name, platform, client_version, token_hash)
		VALUES ($1::uuid, $2, $3, $4, $5)
		RETURNING id::text, name, platform, client_version, created_at, last_seen_at, revoked_at`,
		owner, name, platform, clientVersion, hashToken(token)).
		Scan(&d.ID, &d.Name, &d.Platform, &d.ClientVersion, &d.CreatedAt, &d.LastSeenAt, &d.RevokedAt)
	return d, token, err
}

func (s *Store) Authenticate(ctx context.Context, token string) (Device, user.User, error) {
	var d Device
	var u user.User
	var role string
	err := s.pool.QueryRow(ctx, `SELECT d.id::text, d.name, d.platform, d.client_version, d.created_at, d.last_seen_at,
			u.id::text, u.email, u.display_name, u.role, u.is_active, u.created_at
		FROM sync_devices d JOIN users u ON u.id = d.owner_id
		WHERE d.token_hash = $1 AND d.revoked_at IS NULL AND u.is_active`, hashToken(token)).
		Scan(&d.ID, &d.Name, &d.Platform, &d.ClientVersion, &d.CreatedAt, &d.LastSeenAt,
			&u.ID, &u.Email, &u.DisplayName, &role, &u.IsActive, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Device{}, user.User{}, ErrBadToken
	}
	if err != nil {
		return Device{}, user.User{}, err
	}
	u.Role = user.Role(role)
	// Recording "last seen" must not turn every request into a write.
	_, _ = s.pool.Exec(ctx, `UPDATE sync_devices SET last_seen_at = now()
		WHERE id = $1::uuid AND (last_seen_at IS NULL OR last_seen_at < now() - interval '1 minute')`, d.ID)
	return d, u, nil
}

func (s *Store) DeviceActive(ctx context.Context, id string) bool {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sync_devices d JOIN users u ON u.id = d.owner_id
		WHERE d.id = $1::uuid AND d.revoked_at IS NULL AND u.is_active)`, id).Scan(&ok)
	return err == nil && ok
}

func (s *Store) ListDevices(ctx context.Context, owner string) ([]Device, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, name, platform, client_version, created_at, last_seen_at, revoked_at
		FROM sync_devices WHERE owner_id = $1::uuid AND revoked_at IS NULL ORDER BY created_at DESC`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Name, &d.Platform, &d.ClientVersion, &d.CreatedAt, &d.LastSeenAt, &d.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) RevokeDevice(ctx context.Context, owner, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE sync_devices SET revoked_at = now()
		WHERE id = $1::uuid AND owner_id = $2::uuid AND revoked_at IS NULL`, id, owner)
	if err != nil {
		return false, mapUUID(err)
	}
	return tag.RowsAffected() == 1, nil
}

const fileEntryCols = `id::text, folder_id::text, name, sync_rev, current_version, size_bytes,
	encode(checksum_sha256, 'hex'), updated_at, deleted_at IS NOT NULL`
const folderEntryCols = `id::text, parent_id::text, name, sync_rev, updated_at, deleted_at IS NOT NULL`

func (s *Store) Head(ctx context.Context, owner string) (int64, error) {
	var seq int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT last_seq FROM sync_cursors WHERE owner_id = $1::uuid), 0)`, owner).Scan(&seq)
	return seq, err
}

func (s *Store) Changes(ctx context.Context, owner string, cursor int64, limit int) (ChangePage, error) {
	var last, minSeq int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(max(last_seq), 0), COALESCE(max(min_seq), 0)
		FROM sync_cursors WHERE owner_id = $1::uuid`, owner).Scan(&last, &minSeq)
	if err != nil {
		return ChangePage{}, err
	}
	if cursor > last {
		return ChangePage{}, ErrCursorAhead
	}
	if cursor < minSeq {
		return ChangePage{}, ErrCursorExpired
	}

	rows, err := s.pool.Query(ctx, `SELECT seq, kind, item_id::text FROM sync_changes
		WHERE owner_id = $1::uuid AND seq > $2 ORDER BY seq LIMIT $3`, owner, cursor, limit+1)
	if err != nil {
		return ChangePage{}, err
	}
	type change struct {
		seq      int64
		kind, id string
	}
	var cs []change
	for rows.Next() {
		var c change
		if err := rows.Scan(&c.seq, &c.kind, &c.id); err != nil {
			rows.Close()
			return ChangePage{}, err
		}
		cs = append(cs, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ChangePage{}, err
	}

	page := ChangePage{Entries: []Entry{}, Cursor: cursor}
	if len(cs) > limit {
		page.HasMore = true
		cs = cs[:limit]
	}
	if len(cs) == 0 {
		return page, nil
	}
	var fileIDs, folderIDs []string
	for _, c := range cs {
		if c.kind == "file" {
			fileIDs = append(fileIDs, c.id)
		} else {
			folderIDs = append(folderIDs, c.id)
		}
	}
	current, err := s.entriesByID(ctx, owner, fileIDs, folderIDs)
	if err != nil {
		return ChangePage{}, err
	}
	for _, c := range cs {
		e, ok := current[c.id]
		if !ok || e.Deleted {
			rev := int64(0)
			if ok {
				rev = e.Revision
			}
			e = Entry{Kind: c.kind, ID: c.id, Revision: rev, Deleted: true}
		}
		page.Entries = append(page.Entries, e)
		page.Cursor = c.seq
	}
	return page, nil
}

// entriesByID loads the current state of the given items, deleted or not.
func (s *Store) entriesByID(ctx context.Context, owner string, fileIDs, folderIDs []string) (map[string]Entry, error) {
	out := map[string]Entry{}
	if len(fileIDs) > 0 {
		rows, err := s.pool.Query(ctx, `SELECT `+fileEntryCols+` FROM files
			WHERE owner_id = $1::uuid AND id = ANY($2::uuid[])`, owner, fileIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			e := Entry{Kind: "file"}
			var mod time.Time
			if err := rows.Scan(&e.ID, &e.ParentID, &e.Name, &e.Revision, &e.Version, &e.Size, &e.SHA256, &mod, &e.Deleted); err != nil {
				rows.Close()
				return nil, err
			}
			e.ModifiedAt = &mod
			out[e.ID] = e
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(folderIDs) > 0 {
		rows, err := s.pool.Query(ctx, `SELECT `+folderEntryCols+` FROM folders
			WHERE owner_id = $1::uuid AND id = ANY($2::uuid[])`, owner, folderIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			e := Entry{Kind: "folder"}
			var mod time.Time
			if err := rows.Scan(&e.ID, &e.ParentID, &e.Name, &e.Revision, &mod, &e.Deleted); err != nil {
				rows.Close()
				return nil, err
			}
			e.ModifiedAt = &mod
			out[e.ID] = e
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Entry returns one item's current state.
func (s *Store) Entry(ctx context.Context, owner, id string) (Entry, error) {
	m, err := s.entriesByID(ctx, owner, []string{id}, []string{id})
	if err != nil {
		return Entry{}, mapUUID(err)
	}
	if e, ok := m[id]; ok {
		if e.Deleted {
			return Entry{Kind: e.Kind, ID: id, Revision: e.Revision, Deleted: true}, nil
		}
		return e, nil
	}
	return Entry{ID: id, Deleted: true}, nil
}

// Tree lists the live items in pages ordered by id, for devices that must re-read everything (first run, expired cursor, periodic...
func (s *Store) Tree(ctx context.Context, owner, after string, limit int) (TreePage, error) {
	head, err := s.Head(ctx, owner)
	if err != nil {
		return TreePage{}, err
	}
	var afterArg any
	if after != "" {
		afterArg = after
	}
	rows, err := s.pool.Query(ctx, `
		SELECT kind, id, parent, name, rev, version, size, sha, modified FROM (
			SELECT 'folder' AS kind, id::text AS id, parent_id::text AS parent, name, sync_rev AS rev,
			       0 AS version, 0::bigint AS size, ''::text AS sha, updated_at AS modified, id AS sort_id
			FROM folders WHERE owner_id = $1::uuid AND deleted_at IS NULL
			UNION ALL
			SELECT 'file', id::text, folder_id::text, name, sync_rev, current_version, size_bytes,
			       encode(checksum_sha256, 'hex'), updated_at, id
			FROM files WHERE owner_id = $1::uuid AND deleted_at IS NULL
		) t WHERE ($2::uuid IS NULL OR sort_id > $2::uuid)
		ORDER BY sort_id LIMIT $3`, owner, afterArg, limit+1)
	if err != nil {
		return TreePage{}, mapUUID(err)
	}
	defer rows.Close()
	page := TreePage{Entries: []Entry{}, Cursor: head}
	for rows.Next() {
		var e Entry
		var mod time.Time
		if err := rows.Scan(&e.Kind, &e.ID, &e.ParentID, &e.Name, &e.Revision, &e.Version, &e.Size, &e.SHA256, &mod); err != nil {
			return TreePage{}, err
		}
		e.ModifiedAt = &mod
		page.Entries = append(page.Entries, e)
	}
	if err := rows.Err(); err != nil {
		return TreePage{}, err
	}
	if len(page.Entries) > limit {
		page.Entries = page.Entries[:limit]
		page.NextAfter = page.Entries[limit-1].ID
	}
	return page, nil
}

// PruneTombstones forgets deletions older than the retention period and raises each affected owner's min_seq so devices that are further...
func (s *Store) PruneTombstones(ctx context.Context, cutoff time.Time) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `
		WITH gone AS (
			DELETE FROM sync_changes c
			WHERE c.created_at < $1
			  AND NOT EXISTS (SELECT 1 FROM files   f WHERE f.id = c.item_id AND f.deleted_at IS NULL)
			  AND NOT EXISTS (SELECT 1 FROM folders d WHERE d.id = c.item_id AND d.deleted_at IS NULL)
			RETURNING c.owner_id, c.seq
		), bumped AS (
			UPDATE sync_cursors sc SET min_seq = GREATEST(sc.min_seq, g.top)
			FROM (SELECT owner_id, max(seq) AS top FROM gone GROUP BY owner_id) g
			WHERE sc.owner_id = g.owner_id
			RETURNING 1
		)
		SELECT count(*) FROM gone`, cutoff).Scan(&n)
	return n, err
}

// mapUUID turns "malformed uuid" driver errors into a not-found style error the handlers report as 404 instead of 500.
func mapUUID(err error) error {
	if err == nil {
		return nil
	}
	if isInvalidText(err) {
		return errNotFound
	}
	return err
}
