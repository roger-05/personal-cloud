package server

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
	"github.com/roger-05/personal-cloud/backend/internal/admin"
	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/audit"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/config"
	"github.com/roger-05/personal-cloud/backend/internal/files"
	"github.com/roger-05/personal-cloud/backend/internal/grants"
	"github.com/roger-05/personal-cloud/backend/internal/health"
	"github.com/roger-05/personal-cloud/backend/internal/httpx"
	"github.com/roger-05/personal-cloud/backend/internal/links"
	"github.com/roger-05/personal-cloud/backend/internal/sharing"
	"github.com/roger-05/personal-cloud/backend/internal/syncapi"
)

type Deps struct {
	Config   config.Config
	Log      *slog.Logger
	Auth     *auth.Service
	Files    *files.Service
	Links    *links.Handler
	Sharing  *sharing.Service
	Grants   *grants.Store
	Activity *activity.Store
	Pinger   health.Pinger
	Version  string

	Admin *admin.Handler

	Uploads *files.Uploads

	Audit audit.Recorder

	SyncStore *syncapi.Store
	SyncHub   *syncapi.Hub

	SyncPingEvery time.Duration
}

func New(d Deps) http.Handler {
	log := d.Log

	rec := d.Audit
	if rec == nil {
		rec = audit.Nop{}
	}
	healthH := health.New(d.Pinger, d.Version)
	authH := auth.NewHandler(d.Auth, auth.CookieConfig{
		Name:   d.Config.SessionCookieName(),
		Secure: d.Config.CookieSecure,
	}, log).WithAudit(rec)

	filesH := files.NewHandler(d.Files, log)
	var grantsH *grants.Handler
	if d.Grants != nil {
		filesH.WithGrants(d.Grants)
		grantsH = grants.NewHandler(d.Grants, rec)
	}
	sharingH := sharing.NewHandler(d.Sharing, d.Files, d.Config.CookieSecure, log)
	activityH := activity.NewHandler(d.Activity, activity.WithFileOwner(d.Files.FileOwner))

	requireAuth := auth.RequireAuth(d.Auth, d.Config.SessionCookieName(), log)
	requireAdmin := auth.RequireAdmin(log)

	// How a route is protected: pub needs nothing, usr a signed-in user, adm a signed-in administrator.
	pub := func(f httpx.HandlerFunc) http.Handler { return httpx.Handler(log, f) }
	usr := func(f httpx.HandlerFunc) http.Handler { return requireAuth(pub(f)) }
	adm := func(f httpx.HandlerFunc) http.Handler { return requireAuth(requireAdmin(pub(f))) }

	mux := http.NewServeMux()

	mux.Handle("GET /api/v1/health", pub(healthH.Live))
	mux.Handle("GET /api/v1/health/ready", pub(healthH.Ready))
	mux.Handle("POST /api/v1/auth/register", pub(authH.Register))
	mux.Handle("GET /api/v1/setup", pub(authH.SetupStatus))
	mux.Handle("POST /api/v1/auth/login", pub(authH.Login))
	mux.Handle("POST /api/v1/auth/logout", pub(authH.Logout))

	mux.Handle("POST /api/v1/auth/password-reset-request", pub(authH.RequestReset))
	mux.Handle("POST /api/v1/auth/reset-password", pub(authH.ResetPassword))

	mux.Handle("GET /api/v1/auth/me", usr(authH.Me))
	mux.Handle("PATCH /api/v1/auth/me", usr(authH.UpdateMe))
	mux.Handle("POST /api/v1/auth/change-password", usr(authH.ChangePassword))

	mux.Handle("GET /api/v1/folders/{id}", usr(filesH.GetFolder))
	mux.Handle("POST /api/v1/folders", usr(filesH.CreateFolder))
	mux.Handle("PATCH /api/v1/folders/{id}", usr(filesH.UpdateFolder))
	mux.Handle("DELETE /api/v1/folders/{id}", usr(filesH.DeleteFolder))
	mux.Handle("POST /api/v1/files", usr(filesH.Upload))
	mux.Handle("GET /api/v1/files/{id}", usr(filesH.GetFile))
	mux.Handle("GET /api/v1/files/{id}/content", usr(filesH.Download))
	mux.Handle("PATCH /api/v1/files/{id}", usr(filesH.UpdateFile))
	mux.Handle("POST /api/v1/files/{id}/copy", usr(filesH.CopyFile))
	mux.Handle("DELETE /api/v1/files/{id}", usr(filesH.DeleteFile))
	if d.Links != nil {
		mux.Handle("GET /api/v1/links", usr(d.Links.List))
		mux.Handle("POST /api/v1/links", usr(d.Links.Create))
		mux.Handle("GET /api/v1/links/browse", usr(d.Links.Browse))
		mux.Handle("GET /api/v1/links/{id}", usr(d.Links.Describe))
		mux.Handle("GET /api/v1/link-shares", usr(d.Links.AllShares))
		mux.Handle("POST /api/v1/link-shares", usr(d.Links.ShareAll))
		mux.Handle("DELETE /api/v1/link-shares/{user_id}", usr(d.Links.RevokeAll))
		mux.Handle("GET /api/v1/links/{id}/shares", usr(d.Links.Shares))
		mux.Handle("PUT /api/v1/links/{id}/shares", usr(d.Links.UpdateShares))
		mux.Handle("GET /api/v1/links/{id}/content", usr(d.Links.Content))
		mux.Handle("GET /api/v1/links/{id}/preview", usr(d.Links.Preview))
		mux.Handle("DELETE /api/v1/links/{id}", usr(d.Links.Delete))
	}
	mux.Handle("GET /api/v1/storage/usage", usr(filesH.Usage))

	mux.Handle("GET /api/v1/files/{id}/preview", usr(filesH.Preview))
	mux.Handle("GET /api/v1/files/{id}/inline", usr(filesH.Inline))
	mux.Handle("GET /api/v1/files/{id}/versions", usr(filesH.ListVersions))
	mux.Handle("POST /api/v1/files/{id}/versions", usr(filesH.UploadVersion))
	mux.Handle("GET /api/v1/files/{id}/versions/{version}/content", usr(filesH.DownloadVersion))
	mux.Handle("POST /api/v1/files/{id}/versions/{version}/restore", usr(filesH.RestoreVersion))
	mux.Handle("DELETE /api/v1/files/{id}/versions/{version}", usr(filesH.DeleteVersion))
	mux.Handle("GET /api/v1/search", usr(filesH.Search))
	mux.Handle("GET /api/v1/recent", usr(filesH.Recent))
	mux.Handle("GET /api/v1/trash", usr(filesH.ListTrash))
	mux.Handle("DELETE /api/v1/trash", usr(filesH.EmptyTrash))
	mux.Handle("POST /api/v1/trash/{kind}/{id}/restore", usr(filesH.RestoreTrash))
	mux.Handle("DELETE /api/v1/trash/{kind}/{id}", usr(filesH.PurgeTrash))

	if d.Uploads != nil {
		upH := files.NewUploadHandler(filesH, d.Uploads)
		mux.Handle("POST /api/v1/uploads", usr(upH.Create))
		mux.Handle("GET /api/v1/uploads", usr(upH.List))
		mux.Handle("GET /api/v1/uploads/{id}", usr(upH.Get))
		mux.Handle("PATCH /api/v1/uploads/{id}", usr(upH.Append))
		mux.Handle("POST /api/v1/uploads/{id}/complete", usr(upH.Complete))
		mux.Handle("DELETE /api/v1/uploads/{id}", usr(upH.Abort))
	}

	if grantsH != nil {
		mux.Handle("GET /api/v1/share/users", usr(grantsH.Directory))
		mux.Handle("GET /api/v1/share/mine", usr(grantsH.Mine))
		mux.Handle("GET /api/v1/share/with-me", usr(grantsH.WithMe))
		mux.Handle("POST /api/v1/share/folders", usr(grantsH.ShareFolder))
		mux.Handle("DELETE /api/v1/share/folders/{folder_id}/users/{user_id}", usr(grantsH.RevokeFolderShare))
		mux.Handle("POST /api/v1/share/all", usr(grantsH.ShareAll))
		mux.Handle("DELETE /api/v1/share/all/users/{user_id}", usr(grantsH.RevokeSpace(grants.ViaShare)))
		mux.Handle("DELETE /api/v1/share/key-holders/{user_id}", usr(grantsH.RevokeSpace(grants.ViaKey)))
		mux.Handle("GET /api/v1/share/key", usr(grantsH.GetKey))
		mux.Handle("POST /api/v1/share/key", usr(grantsH.RegenerateKey))
		mux.Handle("POST /api/v1/share/key/redeem", usr(grantsH.Redeem))
	}

	mux.Handle("POST /api/v1/files/{id}/shares", usr(sharingH.Create))
	mux.Handle("GET /api/v1/files/{id}/shares", usr(sharingH.ListForFile))
	mux.Handle("GET /api/v1/shares", usr(sharingH.ListAll))
	mux.Handle("GET /api/v1/shares/{id}", usr(sharingH.Get))
	mux.Handle("PATCH /api/v1/shares/{id}", usr(sharingH.Update))
	mux.Handle("DELETE /api/v1/shares/{id}", usr(sharingH.Revoke))
	mux.Handle("GET /api/v1/activity", usr(activityH.List))
	mux.Handle("GET /api/v1/files/{id}/activity", usr(activityH.ForFile))

	mux.Handle("GET /api/v1/public/shares/{token}", pub(sharingH.Meta))
	mux.Handle("POST /api/v1/public/shares/{token}/unlock", pub(sharingH.Unlock))
	mux.Handle("GET /api/v1/public/shares/{token}/preview", pub(sharingH.Preview))
	mux.Handle("GET /api/v1/public/shares/{token}/inline", pub(sharingH.Inline))
	mux.Handle("GET /api/v1/public/shares/{token}/content", pub(sharingH.Download))

	if d.SyncStore != nil && d.SyncHub != nil {
		syncH := syncapi.NewHandler(d.Files, d.SyncStore, d.SyncHub, log, d.SyncPingEvery)
		requireDevice := syncapi.RequireDevice(d.SyncStore, log)
		dev := func(f httpx.HandlerFunc) http.Handler { return requireDevice(pub(f)) }

		mux.Handle("POST /api/v1/sync/devices", usr(syncH.RegisterDevice))
		mux.Handle("GET /api/v1/sync/devices", usr(syncH.ListDevices))
		mux.Handle("DELETE /api/v1/sync/devices/{id}", usr(syncH.RevokeDevice))

		mux.Handle("GET /api/v1/sync/info", dev(syncH.Info))
		mux.Handle("GET /api/v1/sync/changes", dev(syncH.Changes))
		mux.Handle("GET /api/v1/sync/tree", dev(syncH.Tree))
		mux.Handle("GET /api/v1/sync/entries/{id}", dev(syncH.GetEntry))
		mux.Handle("POST /api/v1/sync/folders", dev(syncH.CreateFolder))
		mux.Handle("POST /api/v1/sync/files", dev(syncH.CreateFile))
		mux.Handle("PUT /api/v1/sync/files/{id}/content", dev(syncH.PutContent))
		mux.Handle("GET /api/v1/sync/files/{id}/content", dev(syncH.Content))
		mux.Handle("PATCH /api/v1/sync/items/{id}", dev(syncH.Move))
		mux.Handle("DELETE /api/v1/sync/files/{id}", dev(syncH.DeleteFile))
		mux.Handle("DELETE /api/v1/sync/folders/{id}", dev(syncH.DeleteFolder))
		mux.Handle("DELETE /api/v1/sync/device", dev(syncH.RevokeSelf))
		mux.Handle("GET /api/v1/sync/ws", dev(syncH.WS))
	}

	// Administrator only.
	mux.Handle("GET /api/v1/admin/users", adm(d.Admin.ListUsers))
	mux.Handle("POST /api/v1/admin/users", adm(authH.AdminCreateUser))
	mux.Handle("GET /api/v1/admin/users/{id}", adm(d.Admin.GetUser))
	mux.Handle("GET /api/v1/admin/password-resets", adm(authH.AdminListResets))
	mux.Handle("DELETE /api/v1/admin/password-resets/{id}", adm(authH.AdminDismissReset))
	mux.Handle("POST /api/v1/admin/users/{id}/temporary-password", adm(authH.AdminTempPassword))
	mux.Handle("GET /api/v1/admin/activity", adm(d.Admin.Activity))

	mux.Handle("PATCH /api/v1/admin/users/{id}", adm(d.Admin.UpdateUser))
	mux.Handle("POST /api/v1/admin/users/{id}/revoke-sessions", adm(d.Admin.RevokeSessions))
	mux.Handle("GET /api/v1/admin/devices", adm(d.Admin.Devices))
	mux.Handle("DELETE /api/v1/admin/devices/{id}", adm(d.Admin.RevokeDevice))
	mux.Handle("GET /api/v1/admin/audit", adm(d.Admin.Audit))
	mux.Handle("GET /api/v1/admin/health", adm(d.Admin.Health))
	mux.Handle("GET /api/v1/admin/storage/verify", adm(d.Admin.VerifyStorage))
	if grantsH != nil {
		mux.Handle("GET /api/v1/admin/sharing", adm(grantsH.AdminList))
		mux.Handle("POST /api/v1/admin/sharing", adm(grantsH.AdminGrant))
		mux.Handle("DELETE /api/v1/admin/sharing/{kind}/{id}", adm(grantsH.AdminRevoke))
		mux.Handle("POST /api/v1/admin/users/{id}/sharing-key/regenerate", adm(grantsH.AdminRegenerateKey))
	}

	mux.Handle("/", httpx.Handler(log, func(w http.ResponseWriter, r *http.Request) error {
		return apperror.NotFound("not_found", "Resource not found")
	}))

	resolver := httpx.NewClientIPResolver(d.Config.TrustedProxies)
	limits := newLimits(d.Config)
	var sampler ipSampler
	return httpx.Chain(mux,
		httpx.RequestID,
		resolver.Middleware,
		httpx.Recover(log),
		httpx.AccessLog(log),
		httpx.SecurityHeadersHSTS(d.Config.HSTS),
		httpx.RateLimit(log, limits.classify, func(r *http.Request, ip string) {
			// One audit record per client per minute: a flood must not become a flood of database writes.
			if sampler.allow(ip) {
				rec.Record(r.Context(), audit.Event{Name: audit.SecurityRateLimited, IP: ip,
					Detail: map[string]any{"method": r.Method, "path": httpx.SafePath(r.URL.Path)}})
			}
		}),
		httpx.OriginCheckAny(append([]string{d.Config.AppOrigin}, d.Config.AdditionalOrigins...), log, func(r *http.Request) {
			rec.Record(r.Context(), audit.Event{Name: audit.SecurityOrigin, IP: httpx.ClientIP(r),
				Detail: map[string]any{"origin": r.Header.Get("Origin"), "path": httpx.SafePath(r.URL.Path)}})
		}),
	)
}

// limits holds the per-client-address rate limiters.
type limits struct{ auth, public, sync, general *httpx.RateLimiter }

func newLimits(c config.Config) *limits {
	burst := func(perMin, floor int) int { return max(floor, perMin/4) }
	return &limits{
		auth:    httpx.NewRateLimiter(c.AuthRateLimitPerMin, burst(c.AuthRateLimitPerMin, 5)),
		public:  httpx.NewRateLimiter(c.RateLimitPerMin/4, burst(c.RateLimitPerMin/4, 30)),
		sync:    httpx.NewRateLimiter(c.RateLimitPerMin*10, burst(c.RateLimitPerMin*10, 200)),
		general: httpx.NewRateLimiter(c.RateLimitPerMin, burst(c.RateLimitPerMin, 60)),
	}
}

func (l *limits) classify(r *http.Request) *httpx.RateLimiter {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/api/v1/health"):
		return nil
	case r.Method == http.MethodPost && (p == "/api/v1/auth/login" || p == "/api/v1/auth/register" || p == "/api/v1/auth/change-password" ||
		p == "/api/v1/auth/password-reset-request" || p == "/api/v1/auth/reset-password"):
		return l.auth
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v1/public/shares/") && strings.HasSuffix(p, "/unlock"):
		return l.auth
	case strings.HasPrefix(p, "/api/v1/public/"):
		return l.public
	case strings.HasPrefix(p, "/api/v1/sync/"):
		return l.sync
	default:
		return l.general
	}
}

type ipSampler struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (s *ipSampler) allow(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil || len(s.last) > 10_000 {
		s.last = map[string]time.Time{}
	}
	if t, ok := s.last[ip]; ok && time.Since(t) < time.Minute {
		return false
	}
	s.last[ip] = time.Now()
	return true
}
