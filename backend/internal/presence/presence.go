// Package presence answers "is this user connected right now?".

package presence

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Status string

const (
	Connected    Status = "connected"
	Disconnected Status = "disconnected"
)

// Defaults.
const DefaultWebIdle = 2 * time.Minute

type Config struct {
	WebIdle time.Duration
}

// LiveCounter reports which devices hold an open sync WebSocket (syncapi.Hub).
type LiveCounter interface{ LiveDevices(owner string) []string }

// Connection is one user's connection state.
type Connection struct {
	Status Status `json:"status"`

	LastSeenAt     *time.Time `json:"last_seen_at"`
	ActiveSessions int        `json:"active_sessions"`
	OpenSessions   int        `json:"open_sessions"`
	ActiveDevices  int        `json:"active_devices"`
	Devices        int        `json:"devices"` // registered, not revoked
}

type Service struct {
	pool *pgxpool.Pool
	live LiveCounter
	cfg  Config
	now  func() time.Time
}

func New(pool *pgxpool.Pool, live LiveCounter, cfg Config) *Service {
	if cfg.WebIdle <= 0 {
		cfg.WebIdle = DefaultWebIdle
	}
	return &Service{pool: pool, live: live, cfg: cfg, now: time.Now}
}

const statusSQL = `
SELECT u.id::text, u.is_active,
       COALESCE(w.open, 0), COALESCE(w.active, 0), w.seen,
       COALESCE(d.total, 0), d.seen
FROM users u
LEFT JOIN LATERAL (
    SELECT count(*) AS open,
           count(*) FILTER (WHERE s.last_seen_at > $1) AS active,
           max(s.last_seen_at) AS seen
    FROM sessions s WHERE s.user_id = u.id AND s.expires_at > $2) w ON true
LEFT JOIN LATERAL (
    SELECT count(*) AS total, max(x.last_seen_at) AS seen
    FROM sync_devices x WHERE x.owner_id = u.id AND x.revoked_at IS NULL) d ON true`

func (s *Service) query(ctx context.Context, userID string) (map[string]Connection, error) {
	now := s.now()
	q, args := statusSQL, []any{now.Add(-s.cfg.WebIdle), now}
	if userID != "" {
		q += ` WHERE u.id = $3::uuid`
		args = append(args, userID)
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("presence: query: %w", err)
	}
	defer rows.Close()
	out := map[string]Connection{}
	for rows.Next() {
		var (
			id                 string
			active             bool
			c                  Connection
			webSeen, deviceSee *time.Time
		)
		if err := rows.Scan(&id, &active, &c.OpenSessions, &c.ActiveSessions, &webSeen,
			&c.Devices, &deviceSee); err != nil {
			return nil, fmt.Errorf("presence: scan: %w", err)
		}
		if s.live != nil {
			c.ActiveDevices = len(s.live.LiveDevices(id))
		}
		c.LastSeenAt = newest(webSeen, deviceSee)
		c.Status = Disconnected
		if active && (c.ActiveSessions > 0 || c.ActiveDevices > 0) {
			c.Status = Connected
		}
		out[id] = c
	}
	return out, rows.Err()
}

func newest(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil || a.After(*b):
		return a
	}
	return b
}

func (s *Service) All(ctx context.Context) (map[string]Connection, error) {
	return s.query(ctx, "")
}

func (s *Service) For(ctx context.Context, userID string) (c Connection, ok bool, err error) {
	m, err := s.query(ctx, userID)
	if err != nil {
		return Connection{}, false, err
	}
	c, ok = m[userID]
	return c, ok, nil
}

// SessionInfo is a web session as an administrator sees it.
type SessionInfo struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	UserAgent  string    `json:"user_agent"`
	IPAddress  string    `json:"ip_address"`
	Active     bool      `json:"active"`
}

// DeviceInfo is a registered desktop device.
type DeviceInfo struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Platform      string     `json:"platform"`
	ClientVersion string     `json:"client_version"`
	CreatedAt     time.Time  `json:"created_at"`
	LastSeenAt    *time.Time `json:"last_seen_at"`
	Active        bool       `json:"active"`
}

func (s *Service) Sessions(ctx context.Context, userID string) ([]SessionInfo, error) {
	now := s.now()
	cutoff := now.Add(-s.cfg.WebIdle)
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, created_at, last_seen_at, expires_at, user_agent, ip_address
		FROM sessions WHERE user_id = $1::uuid AND expires_at > $2
		ORDER BY last_seen_at DESC LIMIT 50`, userID, now)
	if err != nil {
		return nil, fmt.Errorf("presence: sessions: %w", err)
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var x SessionInfo
		if err := rows.Scan(&x.ID, &x.CreatedAt, &x.LastSeenAt, &x.ExpiresAt, &x.UserAgent, &x.IPAddress); err != nil {
			return nil, err
		}
		x.Active = x.LastSeenAt.After(cutoff)
		out = append(out, x)
	}
	return out, rows.Err()
}

// Devices lists a user's registered (not revoked) desktop devices.
func (s *Service) Devices(ctx context.Context, userID string) ([]DeviceInfo, error) {
	live := map[string]bool{}
	if s.live != nil {
		for _, id := range s.live.LiveDevices(userID) {
			live[id] = true
		}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, name, platform, client_version, created_at, last_seen_at
		FROM sync_devices WHERE owner_id = $1::uuid AND revoked_at IS NULL
		ORDER BY last_seen_at DESC NULLS LAST, created_at DESC LIMIT 50`, userID)
	if err != nil {
		return nil, fmt.Errorf("presence: devices: %w", err)
	}
	defer rows.Close()
	out := []DeviceInfo{}
	for rows.Next() {
		var x DeviceInfo
		if err := rows.Scan(&x.ID, &x.Name, &x.Platform, &x.ClientVersion, &x.CreatedAt, &x.LastSeenAt); err != nil {
			return nil, err
		}
		x.Active = live[x.ID]
		out = append(out, x)
	}
	return out, rows.Err()
}
