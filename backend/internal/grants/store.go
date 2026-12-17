// Package grants stores and answers "who besides the owner may see this?": folder shares, whole-space shares, and sharing keys.
package grants

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/ids"
)

const (
	ViaShare = "share"
	ViaKey   = "key"

	MaxGranteesPerCall = 50
)

var (
	ErrInvalidKey = apperror.NotFound("invalid_key", "That sharing key is not valid")
	errNoFolder   = apperror.NotFound("not_found", "Folder not found")
	errNoUser     = apperror.NotFound("not_found", "User not found")
)

type Store struct {
	pool *pgxpool.Pool
	seal *Sealer
}

func NewStore(pool *pgxpool.Pool, seal *Sealer) *Store { return &Store{pool: pool, seal: seal} }

// ---- policy lookups (used by the files package on every request) ----

// SpaceAccess reports whether grantee may read all of owner's space (a redeemed key, or "all folders" shared with them).
func (s *Store) SpaceAccess(ctx context.Context, grantee, owner string) (bool, error) {
	if !ids.Valid(grantee) || !ids.Valid(owner) {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM space_grants g JOIN users o ON o.id = g.owner_id AND o.is_active
		WHERE g.owner_id = $1::uuid AND g.grantee_id = $2::uuid)`, owner, grantee).Scan(&ok)
	return ok, err
}

// FolderAccess reports whether grantee may read the folder through a share on it or on any live ancestor. base is the highest shared folder
// on the way up; it is where the grantee's view of the tree begins.
func (s *Store) FolderAccess(ctx context.Context, grantee, owner, folderID string) (base string, ok bool, err error) {
	if !ids.Valid(grantee) || !ids.Valid(owner) || !ids.Valid(folderID) {
		return "", false, nil
	}
	err = s.pool.QueryRow(ctx, `
		WITH RECURSIVE anc AS (
			SELECT id, parent_id, 1 AS depth FROM folders
			WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL
			UNION ALL
			SELECT f.id, f.parent_id, a.depth + 1 FROM folders f JOIN anc a ON f.id = a.parent_id
			WHERE f.owner_id = $2::uuid AND f.deleted_at IS NULL AND a.depth < 64)
		SELECT s.folder_id::text FROM folder_shares s JOIN anc ON anc.id = s.folder_id
		JOIN users o ON o.id = s.owner_id AND o.is_active
		WHERE s.owner_id = $2::uuid AND s.grantee_id = $3::uuid
		ORDER BY anc.depth DESC LIMIT 1`, folderID, owner, grantee).Scan(&base)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return base, true, nil
}

// ---- people ----

type Person struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email,omitempty"` // administrator views only
}

// Directory lists the people a user can share with: display names only, never email addresses.
func (s *Store) Directory(ctx context.Context, except string) ([]Person, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, display_name FROM users
		WHERE is_active AND id <> $1::uuid ORDER BY lower(display_name), id`, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Person{}
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.DisplayName); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) checkGrantees(ctx context.Context, tx pgx.Tx, owner string, grantees []string) error {
	if len(grantees) == 0 || len(grantees) > MaxGranteesPerCall {
		return apperror.Validation(map[string]string{"user_ids": fmt.Sprintf("give between 1 and %d users", MaxGranteesPerCall)})
	}
	seen := map[string]bool{}
	for _, g := range grantees {
		if !ids.Valid(g) {
			return apperror.Validation(map[string]string{"user_ids": "must be user ids"})
		}
		if g == owner {
			return apperror.Validation(map[string]string{"user_ids": "you already own your own files"})
		}
		seen[g] = true
	}
	list := make([]string, 0, len(seen))
	for g := range seen {
		list = append(list, g)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM users WHERE is_active AND id = ANY($1::uuid[])`, list).Scan(&n); err != nil {
		return err
	}
	if n != len(list) {
		return errNoUser
	}
	return nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// ---- granting and revoking ----

// ShareFolder shares one of owner's live folders with the given users. It is idempotent.
func (s *Store) ShareFolder(ctx context.Context, by, owner, folderID string, grantees []string) error {
	if !ids.Valid(folderID) {
		return errNoFolder
	}
	grantees = dedupe(grantees)
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, folderID, owner).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoFolder
		}
		if err != nil {
			return err
		}
		if err := s.checkGrantees(ctx, tx, owner, grantees); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO folder_shares (owner_id, folder_id, grantee_id, created_by)
			SELECT $1::uuid, $2::uuid, g, $4::uuid FROM unnest($3::uuid[]) AS g
			ON CONFLICT (folder_id, grantee_id) DO NOTHING`, owner, folderID, grantees, by)
		return err
	})
}

// ShareAll opens all of owner's folders (and the top level) to the given users.
func (s *Store) ShareAll(ctx context.Context, by, owner string, grantees []string) error {
	grantees = dedupe(grantees)
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.checkGrantees(ctx, tx, owner, grantees); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO space_grants (owner_id, grantee_id, via, created_by)
			SELECT $1::uuid, g, 'share', $3::uuid FROM unnest($2::uuid[]) AS g
			ON CONFLICT (owner_id, grantee_id, via) DO NOTHING`, owner, grantees, by)
		return err
	})
}

func (s *Store) RevokeFolderShare(ctx context.Context, owner, folderID, grantee string) (bool, error) {
	if !ids.Valid(folderID) || !ids.Valid(grantee) {
		return false, nil
	}
	t, err := s.pool.Exec(ctx, `DELETE FROM folder_shares WHERE owner_id = $1::uuid AND folder_id = $2::uuid AND grantee_id = $3::uuid`, owner, folderID, grantee)
	return t.RowsAffected() > 0, err
}

// RevokeSpace removes one user's whole-space access of the given kind (ViaShare or ViaKey) and nothing else.
func (s *Store) RevokeSpace(ctx context.Context, owner, grantee, via string) (bool, error) {
	if !ids.Valid(grantee) || (via != ViaShare && via != ViaKey) {
		return false, nil
	}
	t, err := s.pool.Exec(ctx, `DELETE FROM space_grants WHERE owner_id = $1::uuid AND grantee_id = $2::uuid AND via = $3`, owner, grantee, via)
	return t.RowsAffected() > 0, err
}

// ---- owner's and grantee's views ----

type Sharee struct {
	Person
	Via       string    `json:"via"`
	CreatedAt time.Time `json:"created_at"`
}

type SharedFolder struct {
	FolderID string   `json:"folder_id"`
	Name     string   `json:"name"`
	Users    []Sharee `json:"users"`
}

type Mine struct {
	Folders    []SharedFolder `json:"folders"`
	AllFolders []Sharee       `json:"all_folders"`
	KeyHolders []Sharee       `json:"key_holders"`
}

func (s *Store) Mine(ctx context.Context, owner string) (Mine, error) {
	m := Mine{Folders: []SharedFolder{}, AllFolders: []Sharee{}, KeyHolders: []Sharee{}}
	rows, err := s.pool.Query(ctx, `
		SELECT f.id::text, f.name, u.id::text, u.display_name, s.created_at
		FROM folder_shares s JOIN folders f ON f.id = s.folder_id AND f.deleted_at IS NULL
		JOIN users u ON u.id = s.grantee_id AND u.is_active
		WHERE s.owner_id = $1::uuid ORDER BY lower(f.name), f.id, lower(u.display_name), u.id`, owner)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	idx := map[string]int{}
	for rows.Next() {
		var fid, name string
		var sh Sharee
		if err := rows.Scan(&fid, &name, &sh.ID, &sh.DisplayName, &sh.CreatedAt); err != nil {
			return m, err
		}
		sh.Via = ViaShare
		i, ok := idx[fid]
		if !ok {
			i = len(m.Folders)
			idx[fid] = i
			m.Folders = append(m.Folders, SharedFolder{FolderID: fid, Name: name, Users: []Sharee{}})
		}
		m.Folders[i].Users = append(m.Folders[i].Users, sh)
	}
	if err := rows.Err(); err != nil {
		return m, err
	}
	rows.Close()

	r2, err := s.pool.Query(ctx, `SELECT u.id::text, u.display_name, g.via, g.created_at FROM space_grants g
		JOIN users u ON u.id = g.grantee_id AND u.is_active WHERE g.owner_id = $1::uuid
		ORDER BY lower(u.display_name), u.id`, owner)
	if err != nil {
		return m, err
	}
	defer r2.Close()
	for r2.Next() {
		var sh Sharee
		if err := r2.Scan(&sh.ID, &sh.DisplayName, &sh.Via, &sh.CreatedAt); err != nil {
			return m, err
		}
		if sh.Via == ViaKey {
			m.KeyHolders = append(m.KeyHolders, sh)
		} else {
			m.AllFolders = append(m.AllFolders, sh)
		}
	}
	return m, r2.Err()
}

type FolderRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type WithMe struct {
	Owner   Person      `json:"owner"`
	All     bool        `json:"all"`
	Via     []string    `json:"via"`
	Folders []FolderRef `json:"folders"`
}

// WithMe lists what other people have opened to me, grouped by owner.
func (s *Store) WithMe(ctx context.Context, me string) ([]WithMe, error) {
	byOwner := map[string]*WithMe{}
	order := []string{}
	get := func(id, name string) *WithMe {
		w, ok := byOwner[id]
		if !ok {
			w = &WithMe{Owner: Person{ID: id, DisplayName: name}, Via: []string{}, Folders: []FolderRef{}}
			byOwner[id] = w
			order = append(order, id)
		}
		return w
	}
	rows, err := s.pool.Query(ctx, `SELECT o.id::text, o.display_name, g.via FROM space_grants g
		JOIN users o ON o.id = g.owner_id AND o.is_active WHERE g.grantee_id = $1::uuid
		ORDER BY lower(o.display_name), o.id, g.via`, me)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, via string
		if err := rows.Scan(&id, &name, &via); err != nil {
			return nil, err
		}
		w := get(id, name)
		w.All = true
		w.Via = append(w.Via, via)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	r2, err := s.pool.Query(ctx, `SELECT o.id::text, o.display_name, f.id::text, f.name FROM folder_shares s
		JOIN users o ON o.id = s.owner_id AND o.is_active
		JOIN folders f ON f.id = s.folder_id AND f.deleted_at IS NULL
		WHERE s.grantee_id = $1::uuid ORDER BY lower(o.display_name), o.id, lower(f.name), f.id`, me)
	if err != nil {
		return nil, err
	}
	defer r2.Close()
	for r2.Next() {
		var id, name string
		var f FolderRef
		if err := r2.Scan(&id, &name, &f.ID, &f.Name); err != nil {
			return nil, err
		}
		w := get(id, name)
		w.Folders = append(w.Folders, f)
	}
	if err := r2.Err(); err != nil {
		return nil, err
	}
	out := make([]WithMe, 0, len(order))
	for _, id := range order {
		out = append(out, *byOwner[id])
	}
	return out, nil
}

// ---- keys ----

type KeyInfo struct {
	Key         string    `json:"key"`
	GeneratedAt time.Time `json:"generated_at"`
}

// GetKey returns the owner's current key, or nil if they have never generated one.
func (s *Store) GetKey(ctx context.Context, user string) (*KeyInfo, error) {
	var blob []byte
	var at time.Time
	err := s.pool.QueryRow(ctx, `SELECT key_enc, generated_at FROM sharing_keys WHERE user_id = $1::uuid`, user).Scan(&blob, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	k, err := s.seal.Open(user, blob)
	if err != nil {
		// The secret that protects stored keys was replaced (for example after a restore onto a new machine). The key cannot be shown any more,
		// but it still works until its owner generates a new one, which they can do at any time.
		return nil, nil
	}
	return &KeyInfo{Key: k, GeneratedAt: at}, nil
}

// RegenerateKey replaces the user's key (creating the first one if needed). In the same transaction every access granted through the old key
// is deleted, so the old key stops working at once. Access granted by explicit shares is untouched.
func (s *Store) RegenerateKey(ctx context.Context, user, by string) (KeyInfo, error) {
	key, err := GenerateKey()
	if err != nil {
		return KeyInfo{}, err
	}
	blob, err := s.seal.Seal(user, key)
	if err != nil {
		return KeyInfo{}, err
	}
	var at time.Time
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1::uuid FOR UPDATE`, user); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO sharing_keys (user_id, key_hash, key_enc, generated_by)
			VALUES ($1::uuid, $2, $3, $4::uuid)
			ON CONFLICT (user_id) DO UPDATE SET key_hash = EXCLUDED.key_hash, key_enc = EXCLUDED.key_enc,
				generated_by = EXCLUDED.generated_by, generated_at = now()
			RETURNING generated_at`, user, hashKey(key), blob, by).Scan(&at); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM space_grants WHERE owner_id = $1::uuid AND via = 'key'`, user)
		return err
	})
	if err != nil {
		return KeyInfo{}, err
	}
	return KeyInfo{Key: key, GeneratedAt: at}, nil
}

// Redeem turns somebody else's key into access to that person's whole space. Every failure looks the same.
func (s *Store) Redeem(ctx context.Context, grantee, raw string) (Person, error) {
	key, ok := normalizeKey(raw)
	if !ok {
		return Person{}, ErrInvalidKey
	}
	want := hashKey(key)
	var owner Person
	var got []byte
	err := s.pool.QueryRow(ctx, `SELECT u.id::text, u.display_name, k.key_hash FROM sharing_keys k
		JOIN users u ON u.id = k.user_id AND u.is_active WHERE k.key_hash = $1`, want).Scan(&owner.ID, &owner.DisplayName, &got)
	if errors.Is(err, pgx.ErrNoRows) {
		return Person{}, ErrInvalidKey
	}
	if err != nil {
		return Person{}, err
	}
	if subtle.ConstantTimeCompare(got, want) != 1 || owner.ID == grantee {
		return Person{}, ErrInvalidKey
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO space_grants (owner_id, grantee_id, via, created_by)
		VALUES ($1::uuid, $2::uuid, 'key', $2::uuid) ON CONFLICT (owner_id, grantee_id, via) DO NOTHING`, owner.ID, grantee)
	return owner, err
}

// ---- administrator views (relationships only: never a key, never a file) ----

type Relation struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"` // "folder" or "space"
	Via       string     `json:"via"`
	Owner     Person     `json:"owner"`
	Folder    *FolderRef `json:"folder"` // nil when the whole space is open
	Grantee   Person     `json:"grantee"`
	CreatedAt time.Time  `json:"created_at"`
}

func (s *Store) AdminList(ctx context.Context) ([]Relation, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.id::text, 'folder', 'share', o.id::text, o.display_name, o.email, f.id::text, f.name, g.id::text, g.display_name, g.email, s.created_at
		FROM folder_shares s JOIN users o ON o.id = s.owner_id JOIN users g ON g.id = s.grantee_id
		JOIN folders f ON f.id = s.folder_id AND f.deleted_at IS NULL
		UNION ALL
		SELECT p.id::text, 'space', p.via, o.id::text, o.display_name, o.email, NULL, NULL, g.id::text, g.display_name, g.email, p.created_at
		FROM space_grants p JOIN users o ON o.id = p.owner_id JOIN users g ON g.id = p.grantee_id
		ORDER BY 5, 4, 12 DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Relation{}
	for rows.Next() {
		var r Relation
		var fid, fname *string
		if err := rows.Scan(&r.ID, &r.Kind, &r.Via, &r.Owner.ID, &r.Owner.DisplayName, &r.Owner.Email, &fid, &fname,
			&r.Grantee.ID, &r.Grantee.DisplayName, &r.Grantee.Email, &r.CreatedAt); err != nil {
			return nil, err
		}
		if fid != nil && fname != nil {
			r.Folder = &FolderRef{ID: *fid, Name: *fname}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AdminRevoke deletes one relationship by id and returns what it was, for the audit trail.
func (s *Store) AdminRevoke(ctx context.Context, kind, id string) (Relation, bool, error) {
	if !ids.Valid(id) {
		return Relation{}, false, nil
	}
	var r Relation
	var err error
	switch kind {
	case "folder":
		r.Kind, r.Via = "folder", ViaShare
		var fid, fname string
		err = s.pool.QueryRow(ctx, `WITH d AS (DELETE FROM folder_shares WHERE id = $1::uuid RETURNING owner_id, folder_id, grantee_id)
			SELECT d.owner_id::text, d.grantee_id::text, d.folder_id::text, COALESCE(f.name, '') FROM d LEFT JOIN folders f ON f.id = d.folder_id`, id).
			Scan(&r.Owner.ID, &r.Grantee.ID, &fid, &fname)
		r.Folder = &FolderRef{ID: fid, Name: fname}
	case "space":
		r.Kind = "space"
		err = s.pool.QueryRow(ctx, `DELETE FROM space_grants WHERE id = $1::uuid RETURNING owner_id::text, grantee_id::text, via`, id).
			Scan(&r.Owner.ID, &r.Grantee.ID, &r.Via)
	default:
		return Relation{}, false, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Relation{}, false, nil
	}
	return r, err == nil, err
}

// AdminGrant records a grant on behalf of owner: one folder of theirs, or their whole space when folderID is nil.
func (s *Store) AdminGrant(ctx context.Context, admin, owner, grantee string, folderID *string) error {
	if !ids.Valid(owner) || !ids.Valid(grantee) {
		return apperror.Validation(map[string]string{"user": "must be user ids"})
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1::uuid AND is_active)`, owner).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errNoUser
	}
	if folderID == nil {
		return s.ShareAll(ctx, admin, owner, []string{grantee})
	}
	return s.ShareFolder(ctx, admin, owner, *folderID, []string{grantee})
}
