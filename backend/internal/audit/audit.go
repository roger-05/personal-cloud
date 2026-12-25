// Package audit records security-relevant events: sign-ins and failures, rate limiting, and administrative actions that change who can do...

package audit

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	AuthLogin           = "auth.login"
	AuthLogout          = "auth.logout"
	AuthRegister        = "auth.register"
	AuthPasswordChanged = "auth.password_changed"
	AuthResetRequested  = "auth.reset_requested"
	AuthPasswordReset   = "auth.password_reset"
	AdminTempPassword   = "admin.temp_password"
	AdminResetDismissed = "admin.reset_dismissed"
	SecurityRateLimited = "security.rate_limited"
	SecurityOrigin      = "security.origin_blocked"
	AdminUserEnabled    = "admin.user_enabled"
	AdminUserDisabled   = "admin.user_disabled"
	AdminSessionsRevoke = "admin.sessions_revoked"
	AdminDeviceRevoke   = "admin.device_revoked"
	AdminQuotaChanged   = "admin.quota_changed"
	AdminShareGranted   = "admin.share_granted"
	AdminShareRevoked   = "admin.share_revoked"
	AdminKeyRegenerated = "admin.key_regenerated"
	ShareKeyGenerated   = "share.key_generated"
	SystemBackup        = "system.backup"
	SystemRestore       = "system.restore"
)

var nameRE = regexp.MustCompile(`^[a-z_]+\.[a-z_]+$`)

// Event is one record to write.
type Event struct {
	Name         string
	Success      bool
	ActorID      string
	ActorLabel   string
	TargetUserID string
	IP           string
	Detail       map[string]any
}

// Recorder is what handlers depend on.
type Recorder interface {
	Record(ctx context.Context, e Event)
}

// Nop discards events.
type Nop struct{}

func (Nop) Record(context.Context, Event) {}

// Store persists events in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
	log  *slog.Logger
}

func NewStore(pool *pgxpool.Pool, log *slog.Logger) *Store { return &Store{pool: pool, log: log} }

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' ' // no control characters, so a hostile value cannot forge log lines
		}
		return r
	}, s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Record writes an event.
func (s *Store) Record(ctx context.Context, e Event) {
	if !nameRE.MatchString(e.Name) {
		s.log.Error("audit: invalid event name", "name", e.Name)
		return
	}
	detail := map[string]any{}
	for k, v := range e.Detail {
		if str, ok := v.(string); ok {
			v = clip(str, 200)
		}
		detail[clip(k, 40)] = v
	}
	raw, _ := json.Marshal(detail)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var actor, target any
	if e.ActorID != "" {
		actor = e.ActorID
	}
	if e.TargetUserID != "" {
		target = e.TargetUserID
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO audit_log (event, success, actor_id, actor_label, target_user_id, ip, detail)
		VALUES ($1, $2, $3::uuid, $4, $5::uuid, $6, $7::jsonb)`,
		e.Name, e.Success, actor, clip(e.ActorLabel, 254), target, clip(e.IP, 64), string(raw))
	if err != nil {
		s.log.Error("audit write failed", "event", e.Name, "error", err)
	}
}

// Entry is a stored event.
type Entry struct {
	ID           int64          `json:"id"`
	At           time.Time      `json:"at"`
	Event        string         `json:"event"`
	Success      bool           `json:"success"`
	ActorID      *string        `json:"actor_id"`
	ActorLabel   string         `json:"actor_label"`
	TargetUserID *string        `json:"target_user_id"`
	IP           string         `json:"ip"`
	Detail       map[string]any `json:"detail"`
}

// Filter narrows List.
type Filter struct {
	EventPrefix string
	Success     *bool
	ActorID     string
	IP          string
	BeforeID    int64
	Limit       int
}

// List returns entries newest first, plus the cursor for the next page (0 = end).
func (s *Store) List(ctx context.Context, f Filter) ([]Entry, int64, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	q := `SELECT id, at, event, success, actor_id::text, actor_label, target_user_id::text, ip, detail
		FROM audit_log WHERE ($1 = 0 OR id < $1)
		AND ($2 = '' OR event = $2 OR event LIKE $2 || '%')
		AND ($3::boolean IS NULL OR success = $3)
		AND ($4 = '' OR actor_id::text = $4)
		AND ($5 = '' OR ip = $5)
		ORDER BY id DESC LIMIT $6`
	rows, err := s.pool.Query(ctx, q, f.BeforeID, strings.ReplaceAll(strings.ReplaceAll(f.EventPrefix, "%", ""), "_", `\_`), f.Success, f.ActorID, f.IP, f.Limit+1)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var raw []byte
		if err := rows.Scan(&e.ID, &e.At, &e.Event, &e.Success, &e.ActorID, &e.ActorLabel, &e.TargetUserID, &e.IP, &raw); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(raw, &e.Detail)
		out = append(out, e)
	}
	var next int64
	if len(out) > f.Limit {
		out = out[:f.Limit]
		next = out[len(out)-1].ID
	}
	return out, next, rows.Err()
}

// Prune deletes entries older than keep.
func (s *Store) Prune(ctx context.Context, keep time.Duration) (int64, error) {
	if keep <= 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM audit_log WHERE at < now() - make_interval(secs => $1)`, keep.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Summary counts recent events for the dashboard.
type Summary struct {
	FailedLogins24h int `json:"failed_logins_24h"`
	Logins24h       int `json:"logins_24h"`
	RateLimited24h  int `json:"rate_limited_24h"`
	AdminActions24h int `json:"admin_actions_24h"`
}

func (s *Store) Summarise(ctx context.Context) (Summary, error) {
	var sm Summary
	err := s.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE event = 'auth.login' AND NOT success),
		count(*) FILTER (WHERE event = 'auth.login' AND success),
		count(*) FILTER (WHERE event = 'security.rate_limited'),
		count(*) FILTER (WHERE event LIKE 'admin.%')
		FROM audit_log WHERE at > now() - interval '24 hours'`).Scan(&sm.FailedLogins24h, &sm.Logins24h, &sm.RateLimited24h, &sm.AdminActions24h)
	if errors.Is(err, pgx.ErrNoRows) {
		return sm, nil
	}
	return sm, err
}
