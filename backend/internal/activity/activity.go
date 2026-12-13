package activity

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/auth"
	"github.com/personal-cloud/personal-cloud/backend/internal/httpx"
)

const (
	FileUploaded        = "file.uploaded"
	FileDownloaded      = "file.downloaded"
	FileRenamed         = "file.renamed"
	FileMoved           = "file.moved"
	FileCopied          = "file.copied"
	FileVersionAdded    = "file.version_added"
	FileVersionRestored = "file.version_restored"
	FileVersionDeleted  = "file.version_deleted"
	FileTrashed         = "file.trashed"
	FileRestored        = "file.restored"
	FileDeleted         = "file.deleted"
	FolderCreated       = "folder.created"
	FolderRenamed       = "folder.renamed"
	FolderMoved         = "folder.moved"
	FolderTrashed       = "folder.trashed"
	FolderRestored      = "folder.restored"
	FolderDeleted       = "folder.deleted"
	ShareCreated        = "share.created"
	ShareUpdated        = "share.updated"
	ShareRevoked        = "share.revoked"
	ShareOpened         = "share.opened"
	ShareDownloaded     = "share.downloaded"
	ShareUnlockFailed   = "share.unlock_failed"

	AdminUserViewed = "admin.user_viewed"
)

// Event is one thing to record.
type Event struct {
	OwnerID  string
	Name     string
	FileID   string
	FolderID string
	ShareID  string
	ItemName string
	Detail   map[string]any
}

// Actor identifies who is performing the current request.
type Actor struct {
	ID    string
	Admin bool
}

type actorKey struct{}

func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

func ActorFrom(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(Actor)
	return a, ok && a.ID != ""
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func Insert(ctx context.Context, q execer, e Event) error {
	detail := []byte("{}")
	if len(e.Detail) > 0 {
		b, err := json.Marshal(e.Detail)
		if err != nil {
			return fmt.Errorf("activity: marshal detail: %w", err)
		}
		detail = b
	}
	// The actor is recorded only when somebody other than the data's owner acted; NULL keeps its old meaning ("the owner did it").
	var actorID *string
	adminAction := false
	if a, ok := ActorFrom(ctx); ok && a.ID != e.OwnerID {
		actorID = &a.ID
		adminAction = a.Admin
	}
	_, err := q.Exec(ctx, `
		INSERT INTO activity_log (owner_id, event, file_id, folder_id, share_id, item_name, detail, actor_id, admin_action)
		VALUES ($1::uuid, $2, $3::uuid, $4::uuid, $5::uuid, $6, $7::jsonb, $8::uuid, $9)`,
		e.OwnerID, e.Name, nullable(e.FileID), nullable(e.FolderID), nullable(e.ShareID), e.ItemName, detail, actorID, adminAction)
	if err != nil {
		return fmt.Errorf("activity: insert %s: %w", e.Name, err)
	}
	return nil
}

func InsertTx(ctx context.Context, tx pgx.Tx, e Event) error { return Insert(ctx, tx, e) }

// Entry is one log line as shown to its owner.
type Entry struct {
	ID        int64           `json:"id"`
	Event     string          `json:"event"`
	FileID    *string         `json:"file_id"`
	FolderID  *string         `json:"folder_id"`
	ShareID   *string         `json:"share_id"`
	ItemName  string          `json:"item_name"`
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"created_at"`

	ActorID     *string `json:"actor_id"`
	ActorName   *string `json:"actor_name"`
	AdminAction bool    `json:"admin_action"`
}

// Filter narrows a listing.
type Filter struct {
	FileID  string
	ShareID string
	Prefix  string
	Before  int64 // return entries with id < Before (cursor); 0 = newest
	Limit   int
}

const MaxLimit = 200

// Store reads and prunes the log.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) List(ctx context.Context, owner string, f Filter) ([]Entry, int64, error) {
	limit := f.Limit
	if limit <= 0 || limit > MaxLimit {
		limit = 50
	}
	q := `SELECT l.id, l.event, l.file_id::text, l.folder_id::text, l.share_id::text, l.item_name, l.detail, l.created_at,
	             l.actor_id::text, a.display_name, l.admin_action
	      FROM activity_log l LEFT JOIN users a ON a.id = l.actor_id WHERE l.owner_id = $1::uuid`
	args := []any{owner}
	add := func(cond string, v any) {
		args = append(args, v)
		q += fmt.Sprintf(" AND "+cond, len(args))
	}
	if f.FileID != "" {
		add("l.file_id = $%d::uuid", f.FileID)
	}
	if f.ShareID != "" {
		add("l.share_id = $%d::uuid", f.ShareID)
	}
	if f.Prefix != "" {
		add("l.event LIKE $%d", f.Prefix+"%")
	}
	if f.Before > 0 {
		add("l.id < $%d", f.Before)
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, q+fmt.Sprintf(" ORDER BY l.id DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("activity: list: %w", err)
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.Event, &e.FileID, &e.FolderID, &e.ShareID, &e.ItemName, &e.Detail, &e.CreatedAt,
			&e.ActorID, &e.ActorName, &e.AdminAction); err != nil {
			return nil, 0, fmt.Errorf("activity: scan: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var next int64
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

func (s *Store) Purge(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM activity_log WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("activity: purge: %w", err)
	}
	return tag.RowsAffected(), nil
}

// AdminEntry is a log line as an administrator sees it: whose data it concerns as well as who acted.
type AdminEntry struct {
	Entry
	OwnerID   string `json:"owner_id"`
	OwnerName string `json:"owner_name"`
}

// AdminFilter narrows the administrator's cross-user listing.
type AdminFilter struct {
	UserID    string
	AdminOnly bool // only actions an administrator took on someone else's data
	Prefix    string
	Before    int64
	Limit     int
}

// ListAll returns entries across all users, newest first, with the cursor for the next page (0 when there is none).
func (s *Store) ListAll(ctx context.Context, f AdminFilter) ([]AdminEntry, int64, error) {
	limit := f.Limit
	if limit <= 0 || limit > MaxLimit {
		limit = 50
	}
	q := `SELECT l.id, l.event, l.file_id::text, l.folder_id::text, l.share_id::text, l.item_name, l.detail, l.created_at,
	             l.actor_id::text, a.display_name, l.admin_action, l.owner_id::text, o.display_name
	      FROM activity_log l
	      JOIN users o ON o.id = l.owner_id
	      LEFT JOIN users a ON a.id = l.actor_id
	      WHERE true`
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		q += fmt.Sprintf(" AND "+cond, len(args))
	}
	if f.UserID != "" {
		args = append(args, f.UserID)
		q += fmt.Sprintf(" AND (l.owner_id = $%d::uuid OR l.actor_id = $%d::uuid)", len(args), len(args))
	}
	if f.AdminOnly {
		q += " AND l.admin_action"
	}
	if f.Prefix != "" {
		add("l.event LIKE $%d", f.Prefix+"%")
	}
	if f.Before > 0 {
		add("l.id < $%d", f.Before)
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, q+fmt.Sprintf(" ORDER BY l.id DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("activity: list all: %w", err)
	}
	defer rows.Close()
	out := []AdminEntry{}
	for rows.Next() {
		var e AdminEntry
		if err := rows.Scan(&e.ID, &e.Event, &e.FileID, &e.FolderID, &e.ShareID, &e.ItemName, &e.Detail, &e.CreatedAt,
			&e.ActorID, &e.ActorName, &e.AdminAction, &e.OwnerID, &e.OwnerName); err != nil {
			return nil, 0, fmt.Errorf("activity: scan all: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var next int64
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

// LastActivity returns, per user id, the time of the newest entry the user caused: their own actions on their data (actor NULL) or actions on...
func (s *Store) LastActivity(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(actor_id, owner_id)::text, max(created_at)
		FROM activity_log
		WHERE event NOT IN ('share.opened', 'share.downloaded', 'share.unlock_failed')
		GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("activity: last activity: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var t time.Time
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

// Handler serves the owner's activity feed.
type Handler struct {
	store     *Store
	fileOwner func(ctx context.Context, fileID string) (string, error)
}

// Option configures a Handler.
type Option func(*Handler)

// WithFileOwner lets the per-file feed look up whose file it is, so that an administrator can read the history of any user's file.
func WithFileOwner(f func(ctx context.Context, fileID string) (string, error)) Option {
	return func(h *Handler) { h.fileOwner = f }
}

func NewHandler(s *Store, opts ...Option) *Handler {
	h := &Handler{store: s}
	for _, o := range opts {
		o(h)
	}
	return h
}

var idRe = func(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f'):
			return false
		}
	}
	return true
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request, fileID string) error {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	// A file's history belongs to the file's owner; only they and administrators may read it (other users can see the file, not who has been...
	owner := u.ID
	if fileID != "" && h.fileOwner != nil {
		o, err := h.fileOwner(r.Context(), fileID)
		if err != nil {
			return err
		}
		if o != u.ID && !u.IsAdmin() {
			return apperror.Forbidden("forbidden", "Only the owner or an administrator can see a file's activity")
		}
		owner = o
	}
	q := r.URL.Query()
	f := Filter{FileID: fileID}
	if v := q.Get("file_id"); v != "" && fileID == "" {
		if !idRe(v) {
			return apperror.Validation(map[string]string{"file_id": "must be a file id"})
		}
		f.FileID = v
	}
	if v := q.Get("share_id"); v != "" {
		if !idRe(v) {
			return apperror.Validation(map[string]string{"share_id": "must be a share id"})
		}
		f.ShareID = v
	}
	switch t := q.Get("type"); t {
	case "":
	case "file", "folder", "share":
		f.Prefix = t + "."
	default:
		return apperror.Validation(map[string]string{"type": "must be file, folder or share"})
	}
	var err error
	if v := q.Get("limit"); v != "" {
		if f.Limit, err = strconv.Atoi(v); err != nil || f.Limit < 1 {
			return apperror.Validation(map[string]string{"limit": "must be a positive integer"})
		}
	}
	if v := strings.TrimSpace(q.Get("before")); v != "" {
		if f.Before, err = strconv.ParseInt(v, 10, 64); err != nil || f.Before < 1 {
			return apperror.Validation(map[string]string{"before": "must be an entry id"})
		}
	}
	entries, next, err := h.store.List(r.Context(), owner, f)
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries, "next_before": next})
	return nil
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error { return h.list(w, r, "") }

func (h *Handler) ForFile(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !idRe(id) {
		return apperror.NotFound("not_found", "Not found")
	}
	return h.list(w, r, id)
}
