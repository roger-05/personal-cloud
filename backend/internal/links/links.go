// Package links serves files that stay where they are on the server, read-only.
// Administrators choose what to link. A link is private to its owner until shared.
package links

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/files"
	"github.com/roger-05/personal-cloud/backend/internal/httpx"
	"github.com/roger-05/personal-cloud/backend/internal/ids"
	"github.com/roger-05/personal-cloud/backend/internal/user"
)

type Handler struct {
	pool *pgxpool.Pool
	base string // LINK_DIR; empty disables the feature
}

func NewHandler(pool *pgxpool.Pool, base string) *Handler { return &Handler{pool: pool, base: base} }

type Link struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	CanManage bool   `json:"can_manage"`
	Name      string `json:"name"`
	Dir       bool   `json:"dir"`
	SizeBytes int64  `json:"size_bytes"`
	Available bool   `json:"available"`
}

type Entry struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size_bytes"`
}

type Sharee struct {
	ID          string    `json:"id"`
	DisplayName string    `json:"display_name"`
	CreatedAt   time.Time `json:"created_at"`
}

type linkRow struct {
	ID        string
	Path      string
	CanManage bool
}

var errMissing = apperror.New(http.StatusNotFound, "not_found", "Not found")

// clean accepts a relative path with no "..", hidden names or backslashes. "" means the root.
func clean(p string) (string, error) {
	if p == "" || p == "." {
		return ".", nil
	}
	if !fs.ValidPath(p) || strings.Contains(p, "\\") {
		return "", errMissing
	}
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".") {
			return "", errMissing
		}
	}
	return p, nil
}

// lookup stats p inside root and refuses symlinks at every step.
func lookup(root *os.Root, p string) (fs.FileInfo, error) {
	info, err := root.Stat(".")
	if err != nil || private(root, ".", info) {
		return nil, errMissing
	}
	if p == "." {
		return info, nil
	}
	parts := strings.Split(p, "/")
	for i := range parts {
		sub := path.Join(parts[:i+1]...)
		info, err = root.Lstat(sub)
		if err != nil || info.Mode()&fs.ModeSymlink != 0 || (info.IsDir() && private(root, sub, info)) {
			return nil, errMissing
		}
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, errMissing
	}
	return info, nil
}

// private reports whether dir is the app's own install, storage or secrets directory.
func private(root *os.Root, dir string, info fs.FileInfo) bool {
	if _, err := root.Stat(path.Join(dir, "infrastructure/scripts/pc-backup.sh")); err == nil {
		return true
	}
	for _, p := range []string{os.Getenv("STORAGE_DIR"), "/run/pc-secrets"} {
		if other, err := os.Stat(p); err == nil && os.SameFile(info, other) {
			return true
		}
	}
	return false
}

func (h *Handler) root() (*os.Root, error) {
	if h.base == "" {
		return nil, apperror.New(http.StatusForbidden, "links_not_enabled", "Linking is not set up on this server")
	}
	return os.OpenRoot(h.base)
}

func currentUser(r *http.Request) (user.User, error) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return user.User{}, apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	return u, nil
}

func (h *Handler) admin(r *http.Request) (string, error) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || !u.IsAdmin() {
		return "", apperror.Forbidden("forbidden", "Only an administrator can manage linked folders")
	}
	return u.ID, nil
}

func (h *Handler) accessiblePath(r *http.Request, id string) (string, bool, error) {
	if !ids.Valid(id) {
		return "", false, errMissing
	}
	u, err := currentUser(r)
	if err != nil {
		return "", false, err
	}
	var linked string
	var canManage bool
	err = h.pool.QueryRow(r.Context(), `SELECT l.path, l.owner_id = $2::uuid
		FROM links l
		WHERE l.id = $1::uuid
		  AND (l.owner_id = $2::uuid OR EXISTS (
			SELECT 1 FROM link_shares s WHERE s.link_id = l.id AND s.grantee_id = $2::uuid
		  ) OR EXISTS (
			SELECT 1 FROM link_space_shares a WHERE a.owner_id = l.owner_id AND a.grantee_id = $2::uuid
		  ))`, id, u.ID).Scan(&linked, &canManage)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, errMissing
	}
	if err != nil {
		return "", false, err
	}
	return linked, canManage, nil
}

// requireOwner returns the caller's id if they own the link.
func (h *Handler) requireOwner(r *http.Request, id string) (string, error) {
	if !ids.Valid(id) {
		return "", errMissing
	}
	u, err := currentUser(r)
	if err != nil {
		return "", err
	}
	var ownerID string
	err = h.pool.QueryRow(r.Context(), `SELECT owner_id::text FROM links WHERE id = $1::uuid`, id).Scan(&ownerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errMissing
	}
	if err != nil {
		return "", err
	}
	if ownerID != u.ID {
		return "", errMissing
	}
	return ownerID, nil
}

func displayName(p string) string {
	if p == "." {
		return "Everything"
	}
	return path.Base(p)
}

func contentType(name string) string {
	if ct := mime.TypeByExtension(strings.ToLower(path.Ext(name))); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

func list(root *os.Root, p string) ([]Entry, error) {
	f, err := root.Open(p)
	if err != nil {
		return nil, errMissing
	}
	defer f.Close()
	items, err := f.ReadDir(-1)
	if err != nil {
		return nil, errMissing
	}
	out := []Entry{}
	for _, it := range items {
		info, err := it.Info()
		if err != nil || strings.HasPrefix(it.Name(), ".") || !(info.IsDir() || info.Mode().IsRegular()) {
			continue
		}
		if info.IsDir() && private(root, path.Join(p, it.Name()), info) {
			continue
		}
		e := Entry{Name: it.Name(), Dir: info.IsDir()}
		if !e.Dir {
			e.Size = info.Size()
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	u, err := currentUser(r)
	if err != nil {
		return err
	}
	rows, err := h.pool.Query(r.Context(), `SELECT l.id::text, l.path, l.owner_id = $1::uuid
		FROM links l
		WHERE l.owner_id = $1::uuid OR EXISTS (
			SELECT 1 FROM link_shares s WHERE s.link_id = l.id AND s.grantee_id = $1::uuid
		) OR EXISTS (
			SELECT 1 FROM link_space_shares a WHERE a.owner_id = l.owner_id AND a.grantee_id = $1::uuid
		)
		ORDER BY l.path`, u.ID)
	if err != nil {
		return err
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[linkRow])
	if err != nil {
		return err
	}
	links := make([]Link, 0, len(found))
	if len(found) > 0 {
		root, err := h.root()
		if err != nil {
			return err
		}
		defer root.Close()
		for _, row := range found {
			link := Link{ID: row.ID, Path: row.Path, CanManage: row.CanManage, Name: displayName(row.Path)}
			if info, err := lookup(root, row.Path); err == nil {
				link.Dir, link.SizeBytes, link.Available = info.IsDir(), info.Size(), true
			}
			links = append(links, link)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"links": links})
	return nil
}

func (h *Handler) Describe(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	linked, canManage, err := h.accessiblePath(r, id)
	if err != nil {
		return err
	}
	root, err := h.root()
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := lookup(root, linked)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"link": Link{
		ID: id, Path: linked, CanManage: canManage, Name: displayName(linked), Dir: info.IsDir(), SizeBytes: info.Size(), Available: true,
	}})
	return nil
}

// Browse lists the offered directory, for choosing what to link.
func (h *Handler) Browse(w http.ResponseWriter, r *http.Request) error {
	if _, err := h.admin(r); err != nil {
		return err
	}
	p, err := clean(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	root, err := h.root()
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := lookup(root, p); err != nil {
		return err
	}
	entries, err := list(root, p)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries})
	return nil
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) error {
	user, err := h.admin(r)
	if err != nil {
		return err
	}
	var in struct {
		Path string `json:"path"`
	}
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p, err := clean(in.Path)
	if err != nil {
		return err
	}
	root, err := h.root()
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := lookup(root, p); err != nil {
		return err
	}
	var l Link
	err = h.pool.QueryRow(r.Context(), `INSERT INTO links (owner_id, path) VALUES ($1::uuid, $2)
		ON CONFLICT (owner_id, path) DO UPDATE SET path = EXCLUDED.path RETURNING id::text, path`, user, p).Scan(&l.ID, &l.Path)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, l)
	return nil
}

func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) error {
	userID, err := h.admin(r)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	if !ids.Valid(id) {
		return errMissing
	}
	tag, err := h.pool.Exec(r.Context(), `DELETE FROM links WHERE id = $1::uuid AND owner_id = $2::uuid`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errMissing
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) Shares(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if _, err := h.requireOwner(r, id); err != nil {
		return err
	}
	rows, err := h.pool.Query(r.Context(), `SELECT u.id::text, u.display_name, s.created_at
		FROM link_shares s JOIN users u ON u.id = s.grantee_id
		WHERE s.link_id = $1::uuid ORDER BY u.display_name`, id)
	if err != nil {
		return err
	}
	people, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Sharee])
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": people})
	return nil
}

func (h *Handler) UpdateShares(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	ownerID, err := h.requireOwner(r, id)
	if err != nil {
		return err
	}
	var in struct {
		UserIDs []string `json:"user_ids"`
	}
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(in.UserIDs))
	keep := make([]string, 0, len(in.UserIDs))
	for _, userID := range in.UserIDs {
		if !ids.Valid(userID) || userID == ownerID {
			return apperror.Validation(map[string]string{"user_ids": "must contain other user ids"})
		}
		if _, ok := seen[userID]; ok {
			return apperror.Validation(map[string]string{"user_ids": "must not contain duplicates"})
		}
		seen[userID] = struct{}{}
		keep = append(keep, userID)
		var allowed bool
		if err := h.pool.QueryRow(r.Context(), `SELECT is_active OR EXISTS (
				SELECT 1 FROM link_shares s WHERE s.link_id = $2::uuid AND s.grantee_id = users.id
			) FROM users WHERE id = $1::uuid`, userID, id).Scan(&allowed); errors.Is(err, pgx.ErrNoRows) {
			return apperror.Validation(map[string]string{"user_ids": "contains an unknown user"})
		} else if err != nil {
			return err
		} else if !allowed {
			return apperror.Validation(map[string]string{"user_ids": "cannot share with a disabled user"})
		}
	}

	tx, err := h.pool.Begin(r.Context())
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	if _, err := tx.Exec(r.Context(), `DELETE FROM link_shares WHERE link_id = $1::uuid AND grantee_id <> ALL($2::uuid[])`, id, keep); err != nil {
		return err
	}
	for _, userID := range keep {
		if _, err := tx.Exec(r.Context(), `INSERT INTO link_shares (link_id, grantee_id) VALUES ($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`, id, userID); err != nil {
			return err
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// AllShares lists the people who can open every Local link of the person asking.
func (h *Handler) AllShares(w http.ResponseWriter, r *http.Request) error {
	u, err := currentUser(r)
	if err != nil {
		return err
	}
	rows, err := h.pool.Query(r.Context(), `SELECT u.id::text, u.display_name, a.created_at
		FROM link_space_shares a JOIN users u ON u.id = a.grantee_id
		WHERE a.owner_id = $1::uuid ORDER BY u.display_name`, u.ID)
	if err != nil {
		return err
	}
	people, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Sharee])
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": people})
	return nil
}

// ShareAll opens every Local link, present and future, to more people.
func (h *Handler) ShareAll(w http.ResponseWriter, r *http.Request) error {
	ownerID, err := h.admin(r)
	if err != nil {
		return err
	}
	var in struct {
		UserIDs []string `json:"user_ids"`
	}
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	tx, err := h.pool.Begin(r.Context())
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	for _, userID := range in.UserIDs {
		if !ids.Valid(userID) || userID == ownerID {
			return apperror.Validation(map[string]string{"user_ids": "must contain other user ids"})
		}
		var active bool
		if err := tx.QueryRow(r.Context(), `SELECT is_active FROM users WHERE id = $1::uuid`, userID).Scan(&active); errors.Is(err, pgx.ErrNoRows) {
			return apperror.Validation(map[string]string{"user_ids": "contains an unknown user"})
		} else if err != nil {
			return err
		} else if !active {
			return apperror.Validation(map[string]string{"user_ids": "cannot share with a disabled user"})
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO link_space_shares (owner_id, grantee_id)
			VALUES ($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`, ownerID, userID); err != nil {
			return err
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// RevokeAll removes one person's access to everything. Items shared with them one by one stay shared.
func (h *Handler) RevokeAll(w http.ResponseWriter, r *http.Request) error {
	ownerID, err := h.admin(r)
	if err != nil {
		return err
	}
	userID := r.PathValue("user_id")
	if !ids.Valid(userID) {
		return errMissing
	}
	tag, err := h.pool.Exec(r.Context(), `DELETE FROM link_space_shares WHERE owner_id = $1::uuid AND grantee_id = $2::uuid`, ownerID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errMissing
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// resolve finds the requested item inside a link the caller can access. The caller closes root.
func (h *Handler) resolve(r *http.Request) (root *os.Root, p string, info fs.FileInfo, err error) {
	linked, _, err := h.accessiblePath(r, r.PathValue("id"))
	if err != nil {
		return nil, "", nil, err
	}
	sub, err := clean(r.URL.Query().Get("path"))
	if err != nil {
		return nil, "", nil, err
	}
	root, err = h.root()
	if err != nil {
		return nil, "", nil, err
	}
	p = path.Join(linked, sub)
	info, err = lookup(root, p)
	if err != nil {
		root.Close()
		return nil, "", nil, err
	}
	return root, p, info, nil
}

// Content lists a directory or sends a file within one link.
func (h *Handler) Content(w http.ResponseWriter, r *http.Request) error {
	root, p, info, err := h.resolve(r)
	if err != nil {
		return err
	}
	defer root.Close()
	if info.IsDir() {
		entries, err := list(root, p)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries})
		return nil
	}
	f, err := root.Open(p)
	if err != nil {
		return errMissing
	}
	defer f.Close()
	return send(w, r, info, f)
}

func (h *Handler) Preview(w http.ResponseWriter, r *http.Request) error {
	root, p, info, err := h.resolve(r)
	if err != nil {
		return err
	}
	defer root.Close()
	if info.IsDir() {
		return errMissing
	}
	f, err := root.Open(p)
	if err != nil {
		return errMissing
	}
	defer f.Close()
	preview, err := files.PreviewFromReaderAt(info.Name(), contentType(info.Name()), f, info.Size())
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"preview": preview})
	return nil
}

// send shows media and PDFs in the browser; everything else (HTML, SVG, ...) is a download.
func send(w http.ResponseWriter, r *http.Request, info fs.FileInfo, f *os.File) error {
	ct := contentType(info.Name())
	disposition := "attachment"
	if r.URL.Query().Get("download") != "1" {
		verified, valid, err := files.InlineMIME(info.Name(), ct, f)
		if err != nil {
			return apperror.Internal(err)
		}
		if valid {
			ct, disposition = verified, "inline"
		} else {
			ct = "application/octet-stream"
		}
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": info.Name()}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if disposition == "inline" {
		w.Header().Set("Cache-Control", "private, no-cache, no-transform")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		if ct == "application/pdf" {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'self'")
		} else {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'self'")
		}
	} else {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	// Large files outlast the server's default write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Hour))
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	return nil
}
