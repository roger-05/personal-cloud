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

// Actor is the signed-in user as the policy sees them.
type Actor struct {
	ID    string
	Admin bool
}

func (a Actor) CanModify(owner string) bool {
	return a.ID != "" && (a.Admin || a.ID == owner)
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

// Access is the result of authorising one request: the owner whose rows the request may touch, and a context that attributes audit entries to...
type Access struct {
	Ctx   context.Context
	Actor Actor
	Owner string
}

func (s *Service) FileOwner(ctx context.Context, id string) (string, error) {
	if !ids.Valid(id) {
		return "", mapError(ErrNotFound)
	}
	o, err := s.store.FileOwner(ctx, id)
	return o, mapError(err)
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

func (s *Service) Owners(ctx context.Context) ([]OwnerInfo, error) {
	o, err := s.store.ListOwners(ctx)
	return o, mapError(err)
}

func (h *Handler) access(r *http.Request, a Actor, owner string, write bool) (Access, error) {
	if write && !a.CanModify(owner) {
		return Access{}, errForbidden
	}
	return Access{Ctx: withActor(r.Context(), a), Actor: a, Owner: owner}, nil
}

// forFile authorises a request about one existing file.
func (h *Handler) forFile(r *http.Request, id string, write bool) (Access, error) {
	a, err := actorOf(r)
	if err != nil {
		return Access{}, err
	}
	o, err := h.svc.FileOwner(r.Context(), id)
	if err != nil {
		return Access{}, err
	}
	return h.access(r, a, o, write)
}

func (h *Handler) forFolder(r *http.Request, id string, write bool) (Access, error) {
	a, err := actorOf(r)
	if err != nil {
		return Access{}, err
	}
	o, err := h.svc.FolderOwner(r.Context(), id)
	if err != nil {
		return Access{}, err
	}
	return h.access(r, a, o, write)
}

// forSpace authorises a request about an owner's top level.
func (h *Handler) forSpace(r *http.Request, ownerID string, write bool) (Access, error) {
	a, err := actorOf(r)
	if err != nil {
		return Access{}, err
	}
	if ownerID == "" || ownerID == "me" || ownerID == a.ID {
		return h.access(r, a, a.ID, write)
	}
	if !ids.Valid(ownerID) {
		return Access{}, apperror.Validation(map[string]string{"owner_id": "must be a user id"})
	}
	if _, err := h.svc.Owner(r.Context(), ownerID); err != nil {
		return Access{}, err
	}
	return h.access(r, a, ownerID, write)
}

func (h *Handler) forParent(r *http.Request, parent *string, ownerID string, write bool) (Access, error) {
	if parent == nil {
		return h.forSpace(r, ownerID, write)
	}
	if !ids.Valid(*parent) {
		return Access{}, apperror.Validation(map[string]string{"parent_id": "must be a folder id or null"})
	}
	return h.forFolder(r, *parent, write)
}

// checkMoveTarget validates the destination of a move.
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
	if !acc.Actor.CanModify(po) {
		return errForbidden
	}
	return apperror.BadRequest("cross_owner_move", "Items cannot be moved into another user's space")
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
