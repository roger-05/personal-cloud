package syncapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/auth"
	"github.com/personal-cloud/personal-cloud/backend/internal/httpx"
)

const ProtocolVersion = 1

// TombstoneRetention is how long the feed remembers that an item was deleted.
const TombstoneRetention = 90 * 24 * time.Hour

// Entry is one file or folder as a device needs to see it.
type Entry struct {
	Kind       string     `json:"kind"`
	ID         string     `json:"id"`
	ParentID   *string    `json:"parent_id"`
	Name       string     `json:"name"`
	Revision   int64      `json:"revision"`
	Version    int        `json:"version"`
	Size       int64      `json:"size_bytes"`
	SHA256     string     `json:"sha256"`
	ModifiedAt *time.Time `json:"modified_at,omitempty"`
	Deleted    bool       `json:"deleted"`
}

// Device is a registered desktop client.
type Device struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Platform      string     `json:"platform"`
	ClientVersion string     `json:"client_version"`
	CreatedAt     time.Time  `json:"created_at"`
	LastSeenAt    *time.Time `json:"last_seen_at"`
	RevokedAt     *time.Time `json:"revoked_at"`
}

// ChangePage is one page of the change feed.
type ChangePage struct {
	Entries []Entry `json:"entries"`
	Cursor  int64   `json:"cursor"` // pass back as ?cursor= to continue
	HasMore bool    `json:"has_more"`
}

// TreePage is one page of the full live tree.
type TreePage struct {
	Entries   []Entry `json:"entries"`
	NextAfter string  `json:"next_after"`
	// Cursor is the feed position read BEFORE listing began.
	Cursor int64 `json:"cursor"`
}

var (
	ErrCursorExpired = errors.New("syncapi: cursor is older than the retained history")
	ErrCursorAhead   = errors.New("syncapi: cursor is newer than the server's history")
	ErrBadToken      = errors.New("syncapi: invalid device token")
)

var errNotFound = errors.New("syncapi: not found")

func isInvalidText(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "22P02"
}

type deviceKey struct{}

// DeviceFromContext returns the device authenticated by RequireDevice.
func DeviceFromContext(ctx context.Context) (Device, bool) {
	d, ok := ctx.Value(deviceKey{}).(Device)
	return d, ok
}

// RequireDevice authenticates "Authorization: Bearer pcd_..." device tokens
// and stores both the device and its owner in the request context (the owner
// the same way RequireAuth does, so shared helpers keep working).
func RequireDevice(st *Store, log *slog.Logger) httpx.Middleware {
	unauth := apperror.Unauthorized("unauthenticated", "A valid device token is required")
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := r.Header.Get("Authorization")
			token, ok := strings.CutPrefix(h, "Bearer ")
			if !ok || !strings.HasPrefix(token, tokenPrefix) {
				httpx.WriteError(w, r, log, unauth)
				return
			}
			d, u, err := st.Authenticate(r.Context(), token)
			if err != nil {
				if err == ErrBadToken {
					httpx.WriteError(w, r, log, unauth)
				} else {
					httpx.WriteError(w, r, log, apperror.Internal(err))
				}
				return
			}
			ctx := auth.ContextWithUser(r.Context(), u)
			ctx = context.WithValue(ctx, deviceKey{}, d)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
