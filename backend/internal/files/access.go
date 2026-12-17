package files

import (
	"context"
	"io"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/ids"
)

// Actor is the signed-in user as the policy sees them. Administrators are ordinary users here: the role gives no access to anyone's files.
type Actor struct {
	ID    string
	Admin bool
}

// CanModify reports whether the actor owns the space. Ownership is the only thing that allows a change; shared access is read-only.
func (a Actor) CanModify(owner string) bool {
	return a.ID != "" && a.ID == owner
}

func (a Actor) Permissions(owner string) Permissions {
	m := a.CanModify(owner)
	return Permissions{CanModify: m, CanUpload: m}
}

var errForbidden = apperror.Forbidden("forbidden", "You can only change or delete your own files and folders")

func actorOf(r *http.Request) (Actor, error) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return Actor{}, apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	return Actor{ID: u.ID, Admin: u.IsAdmin()}, nil
}

func withActor(ctx context.Context, a Actor) context.Context {
	return activity.WithActor(ctx, activity.Actor{ID: a.ID, Admin: a.Admin})
}

// Grants answers whether somebody other than the owner has been given read access. A nil Grants means nobody has.
type Grants interface {
	// SpaceAccess: the owner's whole space is open to grantee (redeemed key, or "all folders" shared).
	SpaceAccess(ctx context.Context, grantee, owner string) (bool, error)
	// FolderAccess: grantee may read the folder through a share on it or an ancestor; base is the topmost shared ancestor.
	FolderAccess(ctx context.Context, grantee, owner, folderID string) (base string, ok bool, err error)
}

// WithGrants lets the handler honour shared access. Without it the policy is owner-only.
func (h *Handler) WithGrants(g Grants) *Handler { h.grants = g; return h }

// mode is how much of an owner's data a request needs.
type mode int

const (
	// modeRead is satisfied by the owner or by anybody the owner has shared the item with.
	modeRead mode = iota
	// modeOwner is for changes, and for the parts of a file that are never shared (versions, trash, history): the owner only.
	modeOwner
)

// Access is the result of authorising one request: the owner whose rows the request may touch, and a context that attributes audit entries to the actor.
type Access struct {
	Ctx   context.Context
	Actor Actor
	Owner string
	// Base is the shared folder a grantee's view starts at; names and ids above it are never shown to them. Empty for owners and whole-space access.
	Base string
}

func (s *Service) FileOwner(ctx context.Context, id string) (string, error) {
	if !ids.Valid(id) {
		return "", mapError(ErrNotFound)
	}
	o, err := s.store.FileOwner(ctx, id)
	return o, mapError(err)
}

// FileFolder returns the folder a live file sits in (nil for the top level).
func (s *Service) FileFolder(ctx context.Context, id string) (*string, error) {
	if !ids.Valid(id) {
		return nil, mapError(ErrNotFound)
	}
	f, err := s.store.GetLiveFile(ctx, id)
	if err != nil {
		return nil, mapError(err)
	}
	return f.FolderID, nil
}

func (s *Service) FolderOwner(ctx context.Context, id string) (string, error) {
	if !ids.Valid(id) {
		return "", mapError(ErrNotFound)
	}
	o, err := s.store.FolderOwner(ctx, id)
	return o, mapError(err)
}

// Owner returns a user's public profile; users that do not exist or are disabled are not found.
func (s *Service) Owner(ctx context.Context, id string) (OwnerInfo, error) {
	if !ids.Valid(id) {
		return OwnerInfo{}, mapError(ErrNotFound)
	}
	o, err := s.store.GetOwner(ctx, id)
	return o, mapError(err)
}

var errHidden = apperror.NotFound("not_found", "Not found")

// authorize is the one place that decides whether actor may touch something in owner's space. folderID is the folder the item is in or is
// (nil for the top level). Strangers get "not found", so ids cannot be probed; somebody who can see the item but may not change it gets 403.
func (h *Handler) authorize(ctx context.Context, a Actor, owner string, folderID *string, m mode) (base string, err error) {
	if a.ID == "" {
		return "", apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	if a.ID == owner {
		return "", nil
	}
	if h.grants == nil {
		return "", errHidden
	}
	if ok, gerr := h.grants.SpaceAccess(ctx, a.ID, owner); gerr != nil {
		return "", apperror.Internal(gerr)
	} else if !ok {
		if folderID == nil {
			return "", errHidden
		}
		b, ok, gerr := h.grants.FolderAccess(ctx, a.ID, owner, *folderID)
		if gerr != nil {
			return "", apperror.Internal(gerr)
		}
		if !ok {
			return "", errHidden
		}
		base = b
	}
	if m == modeOwner {
		return "", errForbidden
	}
	return base, nil
}

func (h *Handler) access(r *http.Request, a Actor, owner string, folderID *string, m mode) (Access, error) {
	base, err := h.authorize(r.Context(), a, owner, folderID, m)
	if err != nil {
		return Access{}, err
	}
	return Access{Ctx: withActor(r.Context(), a), Actor: a, Owner: owner, Base: base}, nil
}

// forFile authorises a request about one existing file.
func (h *Handler) forFile(r *http.Request, id string, m mode) (Access, error) {
	a, err := actorOf(r)
	if err != nil {
		return Access{}, err
	}
	o, err := h.svc.FileOwner(r.Context(), id)
	if err != nil {
		return Access{}, err
	}
	var folder *string
	if a.ID != o {
		if folder, err = h.svc.FileFolder(r.Context(), id); err != nil {
			return Access{}, err
		}
	}
	return h.access(r, a, o, folder, m)
}

func (h *Handler) forFolder(r *http.Request, id string, m mode) (Access, error) {
	a, err := actorOf(r)
	if err != nil {
		return Access{}, err
	}
	o, err := h.svc.FolderOwner(r.Context(), id)
	if err != nil {
		return Access{}, err
	}
	return h.access(r, a, o, &id, m)
}

// forSpace authorises a request about an owner's top level (and, for reads, everything under it): the owner, or somebody the whole space is open to.
func (h *Handler) forSpace(r *http.Request, ownerID string, m mode) (Access, error) {
	a, err := actorOf(r)
	if err != nil {
		return Access{}, err
	}
	if ownerID == "" || ownerID == "me" || ownerID == a.ID {
		return h.access(r, a, a.ID, nil, m)
	}
	if !ids.Valid(ownerID) {
		return Access{}, apperror.Validation(map[string]string{"owner_id": "must be a user id"})
	}
	if _, err := h.svc.Owner(r.Context(), ownerID); err != nil {
		return Access{}, errHidden
	}
	return h.access(r, a, ownerID, nil, m)
}

func (h *Handler) forParent(r *http.Request, parent *string, ownerID string, m mode) (Access, error) {
	if parent == nil {
		return h.forSpace(r, ownerID, m)
	}
	if !ids.Valid(*parent) {
		return Access{}, apperror.Validation(map[string]string{"parent_id": "must be a folder id or null"})
	}
	return h.forFolder(r, *parent, m)
}

// checkMoveTarget validates the destination of a move: it must be one of the caller's own folders.
func (h *Handler) checkMoveTarget(r *http.Request, acc Access, p ParentRef) error {
	if !p.Set || p.ID == nil || !ids.Valid(*p.ID) {
		return nil
	}
	po, err := h.svc.FolderOwner(r.Context(), *p.ID)
	if err != nil {
		return err
	}
	if po == acc.Owner {
		return nil
	}
	return errHidden
}

// A Guard is a precondition evaluated inside the same transaction, under the same per-owner lock, as the mutation that follows it.
type Guard func(ctx context.Context, tx pgx.Tx, owner string) error

type guardKey struct{}

func WithGuard(ctx context.Context, g Guard) context.Context {
	return context.WithValue(ctx, guardKey{}, g)
}

func guardFrom(ctx context.Context) Guard {
	g, _ := ctx.Value(guardKey{}).(Guard)
	return g
}

// RequireFileVersion fails with ErrVersionConflict unless the live file is still at content version v, and with ErrNotFound if it is gone or...
func RequireFileVersion(id string, v int) Guard {
	return func(ctx context.Context, tx pgx.Tx, owner string) error {
		var cur int
		err := tx.QueryRow(ctx, `SELECT current_version FROM files
			WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, id, owner).Scan(&cur)
		if err != nil {
			return mapErr(err)
		}
		if cur != v {
			return ErrVersionConflict
		}
		return nil
	}
}

// RequireRevision fails with ErrRevisionConflict unless the live file or folder (kind is "file" or "folder") is still at revision rev.
func RequireRevision(kind, id string, rev int64) Guard {
	table := "files"
	if kind == "folder" {
		table = "folders"
	}
	return func(ctx context.Context, tx pgx.Tx, owner string) error {
		var cur int64
		err := tx.QueryRow(ctx, `SELECT sync_rev FROM `+table+`
			WHERE id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL`, id, owner).Scan(&cur)
		if err != nil {
			return mapErr(err)
		}
		if cur != rev {
			return ErrRevisionConflict
		}
		return nil
	}
}

// RequireFolderEmpty fails with ErrFolderNotEmpty if anything live is inside the folder.
func RequireFolderEmpty(id string) Guard {
	return func(ctx context.Context, tx pgx.Tx, owner string) error {
		var exists bool
		err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM files   WHERE folder_id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL)
			OR EXISTS (SELECT 1 FROM folders WHERE parent_id = $1::uuid AND owner_id = $2::uuid AND deleted_at IS NULL)`,
			id, owner).Scan(&exists)
		if err != nil {
			return mapErr(err)
		}
		if exists {
			return ErrFolderNotEmpty
		}
		return nil
	}
}

// inflight tracks bytes that uploads have received but not yet committed.
type inflight struct {
	mu    sync.Mutex
	bytes map[string]int64
}

func newInflight() *inflight { return &inflight{bytes: map[string]int64{}} }

func (t *inflight) add(owner string, delta int64) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.bytes[owner] + delta
	if v <= 0 {
		delete(t.bytes, owner)
		return 0
	}
	t.bytes[owner] = v
	return v
}

func (t *inflight) total(owner string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.bytes[owner]
}

// guardedReader counts bytes as they stream in, aborting with ErrQuotaExceeded as soon as committed usage plus everything this user has in...
type guardedReader struct {
	ctx     context.Context
	src     io.Reader
	tracker *inflight
	owner   string
	refresh func(ctx context.Context) (used, limit int64, err error)

	used, limit int64
	mine        int64
	head        []byte
}

func (g *guardedReader) Read(p []byte) (int, error) {
	n, err := g.src.Read(p)
	if n > 0 {
		if room := SniffLen - len(g.head); room > 0 {
			g.head = append(g.head, p[:min(room, n)]...)
		}
		g.mine += int64(n)
		total := g.tracker.add(g.owner, int64(n))
		if g.used+total > g.limit {
			// The snapshot may be stale (other uploads committed or files were deleted meanwhile).
			if used, limit, rerr := g.refresh(g.ctx); rerr == nil {
				g.used, g.limit = used, limit
			}
			if g.used+total > g.limit {
				return n, ErrQuotaExceeded
			}
		}
	}
	return n, err
}

func (g *guardedReader) release() {
	if g.mine > 0 {
		g.tracker.add(g.owner, -g.mine)
		g.mine = 0
	}
}
