package admin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/audit"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/files"
	"github.com/roger-05/personal-cloud/backend/internal/httpx"
	"github.com/roger-05/personal-cloud/backend/internal/ids"
	"github.com/roger-05/personal-cloud/backend/internal/objstore"
	"github.com/roger-05/personal-cloud/backend/internal/presence"
	"github.com/roger-05/personal-cloud/backend/internal/syncapi"
	"github.com/roger-05/personal-cloud/backend/internal/user"
)

type Handler struct {
	auth         *auth.Service
	pool         *pgxpool.Pool
	presence     *presence.Service
	activity     *activity.Store
	defaultQuota int64
	ext          Ext
	log          *slog.Logger
}

func NewHandler(a *auth.Service, pool *pgxpool.Pool, p *presence.Service, act *activity.Store, defaultQuota int64, ext Ext, log *slog.Logger) *Handler {
	return &Handler{auth: a, pool: pool, presence: p, activity: act, defaultQuota: defaultQuota, ext: ext, log: log}
}

type userView struct {
	user.User
	Connection     presence.Connection `json:"connection"`
	Storage        files.Usage         `json:"storage"`
	LastActivityAt *time.Time          `json:"last_activity_at"`
}

func (h *Handler) storageByUser(ctx context.Context) (map[string]files.Usage, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT u.id::text, COALESCE(q.used_bytes, 0), COALESCE(q.limit_bytes, $1),
		       (SELECT count(*) FROM files   f WHERE f.owner_id = u.id AND f.deleted_at IS NULL),
		       (SELECT count(*) FROM folders d WHERE d.owner_id = u.id AND d.deleted_at IS NULL)
		FROM users u LEFT JOIN storage_quotas q ON q.user_id = u.id`, h.defaultQuota)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]files.Usage{}
	for rows.Next() {
		var id string
		var u files.Usage
		if err := rows.Scan(&id, &u.UsedBytes, &u.LimitBytes, &u.FileCount, &u.FolderCount); err != nil {
			return nil, err
		}
		out[id] = u
	}
	return out, rows.Err()
}

func (h *Handler) views(ctx context.Context, users []user.User) ([]userView, error) {
	conn, err := h.presence.All(ctx)
	if err != nil {
		return nil, err
	}
	stor, err := h.storageByUser(ctx)
	if err != nil {
		return nil, err
	}
	last, err := h.activity.LastActivity(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]userView, 0, len(users))
	for _, u := range users {
		v := userView{User: u, Connection: conn[u.ID], Storage: stor[u.ID]}
		if v.Connection.Status == "" {
			v.Connection.Status = presence.Disconnected
		}
		if t, ok := last[u.ID]; ok {
			t := t
			v.LastActivityAt = &t
		}
		out = append(out, v)
	}
	return out, nil
}

func (h *Handler) ListUsers(w http.ResponseWriter, r *http.Request) error {
	users, err := h.auth.ListUsers(r.Context())
	if err != nil {
		return err
	}
	v, err := h.views(r.Context(), users)
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": v})
	return nil
}

func (h *Handler) GetUser(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	target, err := h.targetUser(r)
	if err != nil {
		return err
	}
	views, err := h.views(r.Context(), []user.User{target})
	if err != nil {
		return apperror.Internal(err)
	}
	sessions, err := h.presence.Sessions(r.Context(), id)
	if err != nil {
		return apperror.Internal(err)
	}
	devices, err := h.presence.Devices(r.Context(), id)
	if err != nil {
		return apperror.Internal(err)
	}
	recent, _, err := h.activity.ListAll(r.Context(), activity.AdminFilter{UserID: id, Limit: 20})
	if err != nil {
		return apperror.Internal(err)
	}
	if caller, ok := auth.UserFromContext(r.Context()); ok {
		redactPrivate(recent, caller.ID)
	}

	// Opening a user's detail exposes session addresses and devices, so it is an administrative action in its own right.
	if caller, ok := auth.UserFromContext(r.Context()); ok && caller.ID != id {
		ctx := activity.WithActor(r.Context(), activity.Actor{ID: caller.ID, Admin: true})
		if err := activity.Insert(ctx, h.pool, activity.Event{
			OwnerID: id, Name: activity.AdminUserViewed, ItemName: target.DisplayName,
		}); err != nil {
			h.log.Warn("could not record admin view", "user_id", id, "error", err)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user": views[0], "sessions": sessions, "devices": devices, "recent_activity": recent,
	})
	return nil
}

// Activity is the cross-user audit feed.
func (h *Handler) Activity(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var f activity.AdminFilter
	if v := q.Get("user_id"); v != "" {
		if !ids.Valid(v) {
			return apperror.Validation(map[string]string{"user_id": "must be a user id"})
		}
		f.UserID = v
	}
	if v := q.Get("admin_only"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return apperror.Validation(map[string]string{"admin_only": "must be true or false"})
		}
		f.AdminOnly = b
	}
	switch t := q.Get("type"); t {
	case "":
	case "file", "folder", "share", "admin":
		f.Prefix = t + "."
	default:
		return apperror.Validation(map[string]string{"type": "must be file, folder, share or admin"})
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
	entries, next, err := h.activity.ListAll(r.Context(), f)
	if caller, ok := auth.UserFromContext(r.Context()); ok && err == nil {
		redactPrivate(entries, caller.ID)
	}
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries, "next_before": next})
	return nil
}

// Maintenance tracks the background maintenance loop for the dashboard.
type Maintenance struct {
	mu       sync.Mutex
	last     time.Time
	interval time.Duration
}

func NewMaintenance(interval time.Duration) *Maintenance { return &Maintenance{interval: interval} }

func (m *Maintenance) Done() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.last = time.Now()
	m.mu.Unlock()
}

func (m *Maintenance) status() (time.Time, time.Duration) {
	if m == nil {
		return time.Time{}, 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last, m.interval
}

type Ext struct {
	Audit       *audit.Store
	Uploads     *files.Uploads
	Blobs       *objstore.Store
	Sync        *syncapi.Store
	StorageDir  string
	Version     string
	Started     time.Time
	Maintenance *Maintenance
	Features    Features
}

// Features reports which protections are switched on.
type Features struct {
	EncryptionAtRest bool   `json:"encryption_at_rest"`
	EncryptionKeyID  string `json:"encryption_key_id,omitempty"`
	Deduplication    bool   `json:"deduplication"`
	RateLimiting     bool   `json:"rate_limiting"`
	HSTS             bool   `json:"hsts"`
	SessionIdleTTL   int64  `json:"session_idle_ttl_seconds"`
	SecureCookies    bool   `json:"secure_cookies"`
	HTTPSOrigin      bool   `json:"https_origin"`
}

func (h *Handler) caller(r *http.Request) user.User {
	u, _ := auth.UserFromContext(r.Context())
	return u
}

func (h *Handler) record(r *http.Request, name string, ok bool, target string, detail map[string]any) {
	if h.ext.Audit == nil {
		return
	}
	c := h.caller(r)
	h.ext.Audit.Record(r.Context(), audit.Event{Name: name, Success: ok, ActorID: c.ID, ActorLabel: c.Email,
		TargetUserID: target, IP: httpx.ClientIP(r), Detail: detail})
}

func (h *Handler) targetUser(r *http.Request) (user.User, error) {
	id := r.PathValue("id")
	if !ids.Valid(id) {
		return user.User{}, apperror.NotFound("not_found", "User not found")
	}
	return h.auth.GetUser(r.Context(), id)
}

// UpdateUser changes an account: PATCH /admin/users/{id} {is_active?, quota_bytes?}.
func (h *Handler) UpdateUser(w http.ResponseWriter, r *http.Request) error {
	target, err := h.targetUser(r)
	if err != nil {
		return err
	}
	var req struct {
		IsActive   *bool           `json:"is_active"`
		QuotaBytes json.RawMessage `json:"quota_bytes"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.IsActive == nil && req.QuotaBytes == nil {
		return apperror.Validation(map[string]string{"": "provide is_active and/or quota_bytes"})
	}
	caller := h.caller(r)
	if req.IsActive != nil {
		if !*req.IsActive && caller.ID == target.ID {
			return apperror.Conflict("cannot_disable_self", "You cannot disable your own account")
		}
		if *req.IsActive != target.IsActive {
			if _, err := h.auth.SetUserActive(r.Context(), target.ID, *req.IsActive); err != nil {
				return err
			}
			name := audit.AdminUserEnabled
			if !*req.IsActive {
				name = audit.AdminUserDisabled
				h.revokeDevices(r.Context(), target.ID) // a disabled account must not keep syncing
			}
			h.record(r, name, true, target.ID, map[string]any{"email": target.Email})
		}
	}
	if req.QuotaBytes != nil {
		var limit *int64
		if string(req.QuotaBytes) != "null" {
			var v int64
			if err := json.Unmarshal(req.QuotaBytes, &v); err != nil || v < 0 {
				return apperror.Validation(map[string]string{"quota_bytes": "must be a non-negative integer or null"})
			}
			limit = &v
		}
		if _, err := h.pool.Exec(r.Context(), `INSERT INTO storage_quotas (user_id, limit_bytes) VALUES ($1::uuid, $2)
			ON CONFLICT (user_id) DO UPDATE SET limit_bytes = $2, updated_at = now()`, target.ID, limit); err != nil {
			return apperror.Internal(err)
		}
		d := map[string]any{"email": target.Email}
		if limit != nil {
			d["quota_bytes"] = *limit
		} else {
			d["quota_bytes"] = "default"
		}
		h.record(r, audit.AdminQuotaChanged, true, target.ID, d)
	}
	users, err := h.auth.ListUsers(r.Context())
	if err != nil {
		return err
	}
	for _, u := range users {
		if u.ID == target.ID {
			v, err := h.views(r.Context(), []user.User{u})
			if err != nil {
				return apperror.Internal(err)
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"user": v[0]})
			return nil
		}
	}
	return apperror.NotFound("not_found", "User not found")
}

func (h *Handler) revokeDevices(ctx context.Context, userID string) int {
	if h.ext.Sync == nil {
		return 0
	}
	devs, err := h.ext.Sync.ListDevices(ctx, userID)
	if err != nil {
		return 0
	}
	n := 0
	for _, d := range devs {
		if ok, err := h.ext.Sync.RevokeDevice(ctx, userID, d.ID); err == nil && ok {
			n++
		}
	}
	return n
}

func (h *Handler) RevokeSessions(w http.ResponseWriter, r *http.Request) error {
	target, err := h.targetUser(r)
	if err != nil {
		return err
	}
	n, err := h.auth.RevokeUserSessions(r.Context(), target.ID)
	if err != nil {
		return err
	}
	h.record(r, audit.AdminSessionsRevoke, true, target.ID, map[string]any{"email": target.Email, "sessions": n})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"revoked_sessions": n})
	return nil
}

type deviceRow struct {
	presence.DeviceInfo
	OwnerID    string `json:"owner_id"`
	OwnerEmail string `json:"owner_email"`
	OwnerName  string `json:"owner_name"`
}

func (h *Handler) Devices(w http.ResponseWriter, r *http.Request) error {
	users, err := h.auth.ListUsers(r.Context())
	if err != nil {
		return err
	}
	out := []deviceRow{}
	for _, u := range users {
		devs, err := h.presence.Devices(r.Context(), u.ID)
		if err != nil {
			return apperror.Internal(err)
		}
		for _, d := range devs {
			out = append(out, deviceRow{DeviceInfo: d, OwnerID: u.ID, OwnerEmail: u.Email, OwnerName: u.DisplayName})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"devices": out})
	return nil
}

func (h *Handler) RevokeDevice(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !ids.Valid(id) || h.ext.Sync == nil {
		return apperror.NotFound("not_found", "Device not found")
	}
	var owner string
	if err := h.pool.QueryRow(r.Context(), `SELECT owner_id::text FROM sync_devices WHERE id = $1::uuid AND revoked_at IS NULL`, id).Scan(&owner); err != nil {
		return apperror.NotFound("not_found", "Device not found")
	}
	if ok, err := h.ext.Sync.RevokeDevice(r.Context(), owner, id); err != nil {
		return apperror.Internal(err)
	} else if !ok {
		return apperror.NotFound("not_found", "Device not found")
	}
	h.record(r, audit.AdminDeviceRevoke, true, owner, map[string]any{"device_id": id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) Audit(w http.ResponseWriter, r *http.Request) error {
	if h.ext.Audit == nil {
		return apperror.NotFound("not_found", "Audit log is not enabled")
	}
	q := r.URL.Query()
	f := audit.Filter{EventPrefix: q.Get("event"), ActorID: q.Get("actor_id"), IP: q.Get("ip")}
	if v := q.Get("success"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return apperror.Validation(map[string]string{"success": "must be true or false"})
		}
		f.Success = &b
	}
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return apperror.Validation(map[string]string{"before": "must be a cursor from a previous page"})
		}
		f.BeforeID = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return apperror.Validation(map[string]string{"limit": "must be a positive integer"})
		}
		f.Limit = n
	}
	entries, next, err := h.ext.Audit.List(r.Context(), f)
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries, "next": next})
	return nil
}

// Alert is something the administrator should look at.
type Alert struct {
	Level   string `json:"level"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (h *Handler) Health(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	alerts := []Alert{}
	out := map[string]any{}

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	out["server"] = map[string]any{
		"version": h.ext.Version, "started_at": h.ext.Started, "uptime_seconds": int64(time.Since(h.ext.Started).Seconds()),
		"go_version": runtime.Version(), "goroutines": runtime.NumGoroutine(), "cpus": runtime.NumCPU(),
		"memory_alloc_bytes": ms.Alloc, "memory_sys_bytes": ms.Sys,
	}

	db := map[string]any{}
	t0 := time.Now()
	pingErr := h.pool.Ping(ctx)
	lat := time.Since(t0)
	db["ok"] = pingErr == nil
	db["latency_ms"] = float64(lat.Microseconds()) / 1000
	if pingErr != nil {
		alerts = append(alerts, Alert{"critical", "database_down", "The database did not answer: " + pingErr.Error()})
	} else {
		var ver *int64
		var size int64
		_ = h.pool.QueryRow(ctx, `SELECT max(version) FROM schema_migrations`).Scan(&ver)
		_ = h.pool.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&size)
		db["schema_version"], db["size_bytes"] = ver, size
		if lat > time.Second {
			alerts = append(alerts, Alert{"warning", "database_slow", "Database latency is over one second"})
		}
	}
	st := h.pool.Stat()
	db["connections"] = map[string]any{"open": st.TotalConns(), "idle": st.IdleConns(), "max": st.MaxConns()}
	out["database"] = db

	stor := map[string]any{}
	if free, total, err := diskUsage(h.ext.StorageDir); err == nil {
		stor["disk_free_bytes"], stor["disk_total_bytes"] = free, total
		if total > 0 {
			pct := float64(free) / float64(total) * 100
			stor["disk_free_percent"] = pct
			switch {
			case pct < 5:
				alerts = append(alerts, Alert{"critical", "disk_nearly_full", "Less than 5% of the storage disk is free; uploads will start failing"})
			case pct < 10:
				alerts = append(alerts, Alert{"warning", "disk_low", "Less than 10% of the storage disk is free"})
			}
		}
	}
	if h.ext.Blobs != nil {
		if s, err := h.ext.Blobs.Stats(ctx); err == nil {
			stor["objects"] = s
			if s.GarbageObjects > 1000 {
				alerts = append(alerts, Alert{"warning", "garbage_backlog", "Many unreferenced objects are waiting to be removed; check the maintenance loop"})
			}
		}
	}
	var pending int
	_ = h.pool.QueryRow(ctx, `SELECT count(*) FROM blob_deletions`).Scan(&pending)
	stor["pending_deletions"] = pending
	if pending > 1000 {
		alerts = append(alerts, Alert{"warning", "deletion_backlog", "A large number of file deletions are waiting to be applied"})
	}
	var usedTotal int64
	_ = h.pool.QueryRow(ctx, `SELECT COALESCE(sum(used_bytes), 0) FROM storage_quotas`).Scan(&usedTotal)
	stor["users_used_bytes"] = usedTotal
	rows, err := h.pool.Query(ctx, `SELECT u.id::text, u.display_name, q.used_bytes, q.limit_bytes FROM storage_quotas q
		JOIN users u ON u.id = q.user_id ORDER BY q.used_bytes DESC LIMIT 10`)
	if err == nil {
		type top struct {
			ID    string `json:"id"`
			Name  string `json:"display_name"`
			Used  int64  `json:"used_bytes"`
			Limit int64  `json:"limit_bytes"`
		}
		tops := []top{}
		for rows.Next() {
			var t top
			var lim *int64
			if rows.Scan(&t.ID, &t.Name, &t.Used, &lim) == nil {
				t.Limit = h.defaultQuota
				if lim != nil {
					t.Limit = *lim
				}
				tops = append(tops, t)
				if t.Limit > 0 && float64(t.Used) > 0.9*float64(t.Limit) {
					alerts = append(alerts, Alert{"warning", "quota_nearly_full", t.Name + " is using over 90% of their quota"})
				}
			}
		}
		rows.Close()
		stor["top_users"] = tops
	}
	out["storage"] = stor

	if h.ext.Uploads != nil {
		if us, err := h.ext.Uploads.Stats(ctx); err == nil {
			out["uploads"] = us
		}
	}

	var total, active, admins int
	_ = h.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE is_active), count(*) FILTER (WHERE role = 'admin' AND is_active) FROM users`).Scan(&total, &active, &admins)
	online, devices, devOnline := 0, 0, 0
	if conns, err := h.presence.All(ctx); err == nil {
		for _, c := range conns {
			if c.ActiveSessions > 0 || c.ActiveDevices > 0 {
				online++
			}
			devices += c.Devices
			devOnline += c.ActiveDevices
		}
	}
	out["users"] = map[string]any{"total": total, "active": active, "admins": admins, "online": online}
	out["devices"] = map[string]any{"registered": devices, "connected": devOnline}

	sec := map[string]any{"features": h.ext.Features}
	if h.ext.Audit != nil {
		if sm, err := h.ext.Audit.Summarise(ctx); err == nil {
			sec["last_24h"] = sm
			if sm.FailedLogins24h >= 20 {
				alerts = append(alerts, Alert{"warning", "failed_logins", "There were " + strconv.Itoa(sm.FailedLogins24h) + " failed sign-ins in the last 24 hours"})
			}
		}
	}
	if !h.ext.Features.HTTPSOrigin {
		alerts = append(alerts, Alert{"warning", "no_https", "The server is configured for plain HTTP. Fine on a trusted LAN or inside Tailscale/WireGuard; use HTTPS (Caddy) otherwise"})
	}
	out["security"] = sec

	last, every := h.ext.Maintenance.status()
	m := map[string]any{"last_run_at": nil}
	if !last.IsZero() {
		m["last_run_at"] = last
		if every > 0 && time.Since(last) > 3*every {
			alerts = append(alerts, Alert{"warning", "maintenance_stale", "Background maintenance has not run recently"})
		}
	}
	out["maintenance"] = m
	out["alerts"] = alerts
	out["checked_at"] = time.Now().UTC()
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *Handler) VerifyStorage(w http.ResponseWriter, r *http.Request) error {
	if h.ext.Blobs == nil {
		return apperror.NotFound("not_found", "Storage verification is not available")
	}
	problems := []objstore.Problem{}
	n, err := h.ext.Blobs.Verify(r.Context(), false, func(p objstore.Problem) {
		if len(problems) < 200 {
			problems = append(problems, p)
		}
	})
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"checked": n, "problems": problems, "ok": len(problems) == 0})
	return nil
}

var _ = activity.AdminUserViewed

// redactPrivate removes what would reveal the contents of somebody else's storage from the administrator's activity feed: the names of their files,
// folders and links. The feed still shows that something happened, to whom, when and by whom. Administrators see their own entries in full.
func redactPrivate(entries []activity.AdminEntry, caller string) {
	for i := range entries {
		e := &entries[i]
		if e.OwnerID == caller {
			continue
		}
		if strings.HasPrefix(e.Event, "file.") || strings.HasPrefix(e.Event, "folder.") || strings.HasPrefix(e.Event, "share.") {
			e.ItemName = ""
			e.Detail = json.RawMessage("{}")
		}
	}
}
