package grants

import (
	"net/http"
	"sync"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/audit"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/httpx"
	"github.com/roger-05/personal-cloud/backend/internal/ids"
)

type Handler struct {
	s     *Store
	audit audit.Recorder
	fail  *attempts
}

func NewHandler(s *Store, rec audit.Recorder) *Handler {
	if rec == nil {
		rec = audit.Nop{}
	}
	return &Handler{s: s, audit: rec, fail: newAttempts(10, 15*time.Minute)}
}

// attempts limits wrong key guesses per user, so a sharing key cannot be brute-forced through the redeem endpoint.
type attempts struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newAttempts(max int, window time.Duration) *attempts {
	return &attempts{max: max, window: window, hits: map[string][]time.Time{}}
}

func (a *attempts) prune(id string, now time.Time) []time.Time {
	kept := a.hits[id][:0]
	for _, t := range a.hits[id] {
		if now.Sub(t) < a.window {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(a.hits, id)
		return nil
	}
	a.hits[id] = kept
	return kept
}

func (a *attempts) blocked(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.prune(id, time.Now())) >= a.max
}

func (a *attempts) record(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.prune(id, now)
	a.hits[id] = append(a.hits[id], now)
}

func me(r *http.Request) (string, error) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return "", apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	return u.ID, nil
}

type usersReq struct {
	FolderID string   `json:"folder_id"`
	UserIDs  []string `json:"user_ids"`
}

// ---- owner and grantee endpoints (any signed-in user, acting only on their own space) ----

func (h *Handler) Directory(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	p, err := h.s.Directory(r.Context(), id)
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": p})
	return nil
}

func (h *Handler) Mine(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	m, err := h.s.Mine(r.Context(), id)
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, m)
	return nil
}

func (h *Handler) WithMe(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	l, err := h.s.WithMe(r.Context(), id)
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"owners": l})
	return nil
}

func (h *Handler) ShareFolder(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	var req usersReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := h.s.ShareFolder(r.Context(), id, id, req.FolderID, req.UserIDs); err != nil {
		return wrap(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) ShareAll(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	var req usersReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := h.s.ShareAll(r.Context(), id, id, req.UserIDs); err != nil {
		return wrap(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) RevokeFolderShare(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	ok, err := h.s.RevokeFolderShare(r.Context(), id, r.PathValue("folder_id"), r.PathValue("user_id"))
	if err != nil {
		return apperror.Internal(err)
	}
	if !ok {
		return apperror.NotFound("not_found", "That share does not exist")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// RevokeSpace handles both DELETE /share/all/{user_id} (via share) and DELETE /share/key-holders/{user_id} (via key).
func (h *Handler) RevokeSpace(via string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := me(r)
		if err != nil {
			return err
		}
		ok, err := h.s.RevokeSpace(r.Context(), id, r.PathValue("user_id"), via)
		if err != nil {
			return apperror.Internal(err)
		}
		if !ok {
			return apperror.NotFound("not_found", "That access does not exist")
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
}

func (h *Handler) GetKey(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	k, err := h.s.GetKey(r.Context(), id)
	if err != nil {
		return apperror.Internal(err)
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"key": k})
	return nil
}

// RegenerateKey creates the caller's key, or replaces it. The request body is ignored: a key can never be chosen.
func (h *Handler) RegenerateKey(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	k, err := h.s.RegenerateKey(r.Context(), id, id)
	if err != nil {
		return apperror.Internal(err)
	}
	h.audit.Record(r.Context(), audit.Event{Name: audit.ShareKeyGenerated, Success: true, ActorID: id, TargetUserID: id, IP: httpx.ClientIP(r)})
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"key": k})
	return nil
}

func (h *Handler) Redeem(w http.ResponseWriter, r *http.Request) error {
	id, err := me(r)
	if err != nil {
		return err
	}
	if h.fail.blocked(id) {
		return apperror.TooManyRequests("too_many_attempts", "Too many wrong keys. Try again later")
	}
	var req struct {
		Key string `json:"key"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	owner, err := h.s.Redeem(r.Context(), id, req.Key)
	if err != nil {
		if err == ErrInvalidKey {
			h.fail.record(id)
			return ErrInvalidKey
		}
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"owner": owner})
	return nil
}

// wrap turns store errors that are not already API errors into 500s.
func wrap(err error) error {
	if _, ok := err.(*apperror.Error); ok {
		return err
	}
	return apperror.Internal(err)
}

// ---- administrator endpoints: relationships only ----

func (h *Handler) AdminList(w http.ResponseWriter, r *http.Request) error {
	l, err := h.s.AdminList(r.Context())
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"relations": l})
	return nil
}

func (h *Handler) adminAudit(r *http.Request, name string, target string, detail map[string]any) {
	c, _ := auth.UserFromContext(r.Context())
	h.audit.Record(r.Context(), audit.Event{Name: name, Success: true, ActorID: c.ID, ActorLabel: c.Email,
		TargetUserID: target, IP: httpx.ClientIP(r), Detail: detail})
}

// AdminGrant opens one folder, or a whole space, from one user to another on the owner's behalf. An administrator cannot use it to open anyone's
// files to themselves: that would be browsing by another route.
func (h *Handler) AdminGrant(w http.ResponseWriter, r *http.Request) error {
	caller, ok := auth.UserFromContext(r.Context())
	if !ok {
		return apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	var req struct {
		OwnerID   string  `json:"owner_id"`
		GranteeID string  `json:"grantee_id"`
		FolderID  *string `json:"folder_id"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if !ids.Valid(req.OwnerID) || !ids.Valid(req.GranteeID) {
		return apperror.Validation(map[string]string{"owner_id": "must be a user id", "grantee_id": "must be a user id"})
	}
	if req.GranteeID == caller.ID && req.OwnerID != caller.ID {
		return apperror.Forbidden("admin_self_grant", "Administrators cannot grant themselves access to another user's files")
	}
	if err := h.s.AdminGrant(r.Context(), caller.ID, req.OwnerID, req.GranteeID, req.FolderID); err != nil {
		return wrap(err)
	}
	d := map[string]any{"owner_id": req.OwnerID, "grantee_id": req.GranteeID, "scope": "all"}
	if req.FolderID != nil {
		d["scope"], d["folder_id"] = "folder", *req.FolderID
	}
	h.adminAudit(r, audit.AdminShareGranted, req.OwnerID, d)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) AdminRevoke(w http.ResponseWriter, r *http.Request) error {
	rel, ok, err := h.s.AdminRevoke(r.Context(), r.PathValue("kind"), r.PathValue("id"))
	if err != nil {
		return apperror.Internal(err)
	}
	if !ok {
		return apperror.NotFound("not_found", "That sharing relationship does not exist")
	}
	d := map[string]any{"owner_id": rel.Owner.ID, "grantee_id": rel.Grantee.ID, "kind": rel.Kind, "via": rel.Via}
	if rel.Folder != nil {
		d["folder_id"] = rel.Folder.ID
	}
	h.adminAudit(r, audit.AdminShareRevoked, rel.Owner.ID, d)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// AdminRegenerateKey replaces another user's key. The new key is not returned: only its owner can read it.
func (h *Handler) AdminRegenerateKey(w http.ResponseWriter, r *http.Request) error {
	caller, ok := auth.UserFromContext(r.Context())
	if !ok {
		return apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	id := r.PathValue("id")
	if !ids.Valid(id) {
		return apperror.NotFound("not_found", "User not found")
	}
	var exists bool
	if err := h.s.pool.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1::uuid)`, id).Scan(&exists); err != nil {
		return apperror.Internal(err)
	}
	if !exists {
		return apperror.NotFound("not_found", "User not found")
	}
	k, err := h.s.RegenerateKey(r.Context(), id, caller.ID)
	if err != nil {
		return apperror.Internal(err)
	}
	h.adminAudit(r, audit.AdminKeyRegenerated, id, map[string]any{"generated_at": k.GeneratedAt})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
