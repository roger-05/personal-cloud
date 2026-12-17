// Package config loads and validates application configuration from environment variables.

package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Argon2 holds the Argon2id cost parameters used for password hashing.
type Argon2 struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
}

type Config struct {
	Env               string
	HTTPAddr          string
	AppOrigin         string
	AdditionalOrigins []string
	DatabaseURL       string
	DBMaxConns        int32
	MigrateOnStart    bool
	LogLevel          string
	LogFormat         string
	CookieSecure      bool
	SessionTTL        time.Duration
	AllowRegistration bool
	Argon2            Argon2
	StorageDir        string
	UserQuotaBytes    int64

	VersionRetentionCount int           // max versions kept per file, current included; 0 = unlimited
	VersionRetentionAge   time.Duration // non-current versions older than this are purged; 0 = never
	TrashRetention        time.Duration // trashed items older than this are permanently deleted; 0 = never
	ActivityRetention     time.Duration // activity log entries older than this are purged; 0 = never
	ShareDefaultExpiry    time.Duration // applied when a share request omits expires_at; 0 = never expires
	ShareMaxExpiry        time.Duration // longest allowed share lifetime; 0 = no cap

	PresenceWebIdle time.Duration

	Dedup bool

	EncryptionKeyFile string
	// SharingKeySecretFile holds the secret that protects stored sharing keys. Empty: one is created inside STORAGE_DIR on first start.
	SharingKeySecretFile string

	TrustedProxies []*net.IPNet

	RateLimitPerMin     int
	AuthRateLimitPerMin int
	// SessionIdleTTL expires a web session that has not been used for this long (in addition to SessionTTL); 0 = no idle expiry.
	SessionIdleTTL time.Duration
	// HSTS sends Strict-Transport-Security (only meaningful over HTTPS).
	HSTS bool

	UploadSessionTTL      time.Duration
	UploadMaxChunk        int64
	UploadMaxSessionsUser int
	AuditRetention        time.Duration
}

// SessionCookieName returns the cookie name.
func (c Config) SessionCookieName() string {
	if c.CookieSecure {
		return "__Host-pc_session"
	}
	return "pc_session"
}

func Load(getenv func(string) string) (Config, error) {
	l := &loader{get: getenv}

	cfg := Config{
		Env:               l.str("APP_ENV", "development"),
		HTTPAddr:          l.str("HTTP_ADDR", ":8080"),
		AppOrigin:         l.str("APP_ORIGIN", "http://localhost:3000"),
		LogLevel:          l.str("LOG_LEVEL", "info"),
		LogFormat:         l.str("LOG_FORMAT", "json"),
		CookieSecure:      l.boolean("COOKIE_SECURE", true),
		SessionTTL:        l.duration("SESSION_TTL", 30*24*time.Hour),
		AllowRegistration: l.boolean("ALLOW_REGISTRATION", false),
		MigrateOnStart:    l.boolean("MIGRATE_ON_START", true),
		DBMaxConns:        int32(l.integer("DB_MAX_CONNS", 10)),
		Argon2: Argon2{
			MemoryKiB:   uint32(l.integer("ARGON2_MEMORY_KIB", 64*1024)),
			Iterations:  uint32(l.integer("ARGON2_ITERATIONS", 3)),
			Parallelism: uint8(l.integer("ARGON2_PARALLELISM", 2)),
		},
	}
	cfg.DatabaseURL = l.databaseURL()
	cfg.StorageDir = l.storageDir()
	cfg.UserQuotaBytes = l.byteSize("USER_QUOTA", 10<<30)
	cfg.VersionRetentionCount = l.integer("VERSION_RETENTION_COUNT", 20)
	cfg.VersionRetentionAge = l.duration("VERSION_RETENTION_AGE", 0)
	cfg.TrashRetention = l.duration("TRASH_RETENTION", 30*24*time.Hour)
	cfg.ActivityRetention = l.duration("ACTIVITY_RETENTION", 90*24*time.Hour)
	cfg.ShareDefaultExpiry = l.duration("SHARE_DEFAULT_EXPIRY", 7*24*time.Hour)
	cfg.ShareMaxExpiry = l.duration("SHARE_MAX_EXPIRY", 0)
	cfg.PresenceWebIdle = l.duration("PRESENCE_WEB_IDLE", 2*time.Minute)
	if cfg.PresenceWebIdle < 90*time.Second {
		// The app pings about every 60s and heartbeats are recorded at most every 30s; a shorter window would flap live users to disconnected.
		l.errs = append(l.errs, errors.New("PRESENCE_WEB_IDLE: must be at least 90s"))
	}

	cfg.Dedup = l.boolean("DEDUP_ENABLED", true)
	cfg.EncryptionKeyFile = l.str("ENCRYPTION_KEY_FILE", "")
	cfg.SharingKeySecretFile = l.str("SHARING_KEY_SECRET_FILE", "")
	cfg.TrustedProxies = l.cidrs("TRUSTED_PROXIES", "127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7")
	cfg.RateLimitPerMin = l.integer("RATE_LIMIT_PER_MIN", 1200)
	cfg.AuthRateLimitPerMin = l.integer("AUTH_RATE_LIMIT_PER_MIN", 20)
	cfg.SessionIdleTTL = l.duration("SESSION_IDLE_TTL", 0)
	cfg.UploadSessionTTL = l.duration("UPLOAD_SESSION_TTL", 24*time.Hour)
	cfg.UploadMaxChunk = l.byteSize("UPLOAD_MAX_CHUNK", 8<<20)
	cfg.UploadMaxSessionsUser = l.integer("UPLOAD_MAX_SESSIONS_PER_USER", 20)
	cfg.AuditRetention = l.duration("AUDIT_RETENTION", 365*24*time.Hour)
	if cfg.RateLimitPerMin < 0 || cfg.AuthRateLimitPerMin < 0 {
		l.errs = append(l.errs, errors.New("RATE_LIMIT_PER_MIN / AUTH_RATE_LIMIT_PER_MIN: must not be negative (0 disables)"))
	}
	if cfg.SessionIdleTTL < 0 || cfg.UploadSessionTTL < time.Hour || cfg.AuditRetention < 0 {
		l.errs = append(l.errs, errors.New("SESSION_IDLE_TTL/AUDIT_RETENTION must not be negative; UPLOAD_SESSION_TTL must be at least 1h"))
	}
	// The Next.js layer silently truncates proxied bodies above 10 MB, so a chunk must stay below it.
	if cfg.UploadMaxChunk < 64<<10 || cfg.UploadMaxChunk > 9<<20 {
		l.errs = append(l.errs, errors.New("UPLOAD_MAX_CHUNK: must be between 64KiB and 9MiB"))
	}
	if cfg.UploadMaxSessionsUser < 1 {
		l.errs = append(l.errs, errors.New("UPLOAD_MAX_SESSIONS_PER_USER: must be at least 1"))
	}

	if cfg.Env != "development" && cfg.Env != "production" {
		l.errs = append(l.errs, fmt.Errorf("APP_ENV: must be development or production, got %q", cfg.Env))
	}

	origin, err := normalizeOrigin(cfg.AppOrigin)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("APP_ORIGIN: %w", err))
	}
	cfg.AppOrigin = origin
	for _, raw := range strings.Split(l.str("APP_ALLOWED_ORIGINS", ""), ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		allowed, err := normalizeOrigin(raw)
		if err != nil {
			l.errs = append(l.errs, fmt.Errorf("APP_ALLOWED_ORIGINS: %w", err))
			continue
		}
		if allowed != cfg.AppOrigin && !contains(cfg.AdditionalOrigins, allowed) {
			cfg.AdditionalOrigins = append(cfg.AdditionalOrigins, allowed)
		}
	}
	cfg.HSTS = l.boolean("HSTS_ENABLED", strings.HasPrefix(cfg.AppOrigin, "https://"))

	if cfg.SessionTTL <= 0 {
		l.errs = append(l.errs, errors.New("SESSION_TTL: must be positive"))
	}
	if cfg.VersionRetentionCount < 0 {
		l.errs = append(l.errs, errors.New("VERSION_RETENTION_COUNT: must be 0 (unlimited) or at least 1"))
	}
	for k, d := range map[string]time.Duration{
		"VERSION_RETENTION_AGE": cfg.VersionRetentionAge, "TRASH_RETENTION": cfg.TrashRetention,
		"ACTIVITY_RETENTION": cfg.ActivityRetention, "SHARE_DEFAULT_EXPIRY": cfg.ShareDefaultExpiry,
		"SHARE_MAX_EXPIRY": cfg.ShareMaxExpiry,
	} {
		if d < 0 {
			l.errs = append(l.errs, fmt.Errorf("%s: must not be negative (use 0 to disable)", k))
		}
	}
	if cfg.ShareMaxExpiry > 0 && cfg.ShareDefaultExpiry > cfg.ShareMaxExpiry {
		l.errs = append(l.errs, errors.New("SHARE_DEFAULT_EXPIRY: must not exceed SHARE_MAX_EXPIRY"))
	}
	if cfg.ShareMaxExpiry > 0 && cfg.ShareDefaultExpiry == 0 {
		l.errs = append(l.errs, errors.New("SHARE_DEFAULT_EXPIRY: cannot be 0 (never) while SHARE_MAX_EXPIRY is set"))
	}
	if cfg.DBMaxConns < 1 {
		l.errs = append(l.errs, errors.New("DB_MAX_CONNS: must be at least 1"))
	}

	// Lower bounds follow the OWASP minimum for Argon2id (19 MiB, t=2, p=1).
	a := l.rawArgon2
	if a.mem < 19*1024 || a.mem > 1<<20 {
		l.errs = append(l.errs, errors.New("ARGON2_MEMORY_KIB: must be between 19456 and 1048576"))
	}
	if a.iter < 2 || a.iter > 20 {
		l.errs = append(l.errs, errors.New("ARGON2_ITERATIONS: must be between 2 and 20"))
	}
	if a.par < 1 || a.par > 16 {
		l.errs = append(l.errs, errors.New("ARGON2_PARALLELISM: must be between 1 and 16"))
	}

	if len(l.errs) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %w", errors.Join(l.errs...))
	}
	return cfg, nil
}

func (l *loader) storageDir() string {
	dir := l.str("STORAGE_DIR", "./data/storage")
	abs, err := filepath.Abs(dir)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("STORAGE_DIR: %w", err))
		return dir
	}
	return abs
}

func (l *loader) byteSize(key string, def int64) int64 {
	v := strings.TrimSpace(l.get(key))
	if v == "" {
		return def
	}
	n, err := ParseByteSize(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: %w", key, err))
		return def
	}
	return n
}

var byteUnits = map[string]int64{
	"": 1, "b": 1,
	"kb": 1000, "mb": 1000 * 1000, "gb": 1000 * 1000 * 1000, "tb": 1000 * 1000 * 1000 * 1000,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
}

// ParseByteSize parses "123", "10GiB", "1.5 TB" (decimal and binary units).
func ParseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	num, unit := s[:i], strings.ToLower(strings.TrimSpace(s[i:]))
	mult, ok := byteUnits[unit]
	if num == "" || !ok {
		return 0, fmt.Errorf("invalid size %q (examples: 10GiB, 500MB, 1073741824)", s)
	}
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f <= 0 || f*float64(mult) >= float64(math.MaxInt64)/2 {
		return 0, fmt.Errorf("invalid size %q: must be positive and below 4 EiB", s)
	}
	n := int64(f * float64(mult))
	if n <= 0 {
		return 0, fmt.Errorf("invalid size %q: must be at least 1 byte", s)
	}
	return n, nil
}

type argon2Raw struct{ mem, iter, par int }

type loader struct {
	get       func(string) string
	errs      []error
	rawArgon2 argon2Raw
}

func (l *loader) str(key, def string) string {
	if v := strings.TrimSpace(l.get(key)); v != "" {
		return v
	}
	return def
}

func (l *loader) boolean(key string, def bool) bool {
	v := strings.TrimSpace(l.get(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: invalid boolean %q", key, v))
		return def
	}
	return b
}

func (l *loader) integer(key string, def int) int {
	v := strings.TrimSpace(l.get(key))
	n := def
	if v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			l.errs = append(l.errs, fmt.Errorf("%s: invalid integer %q", key, v))
			n = def
		} else {
			n = parsed
		}
	}
	// Remember raw Argon2 values so range checks happen before narrowing casts.
	switch key {
	case "ARGON2_MEMORY_KIB":
		l.rawArgon2.mem = n
	case "ARGON2_ITERATIONS":
		l.rawArgon2.iter = n
	case "ARGON2_PARALLELISM":
		l.rawArgon2.par = n
	}
	return n
}

func (l *loader) duration(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(l.get(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: invalid duration %q (example: 720h)", key, v))
		return def
	}
	return d
}

// databaseURL returns DATABASE_URL if set, otherwise builds one from DB_* parts.
func (l *loader) databaseURL() string {
	if v := strings.TrimSpace(l.get("DATABASE_URL")); v != "" {
		return v
	}
	password := l.get("DB_PASSWORD")
	if password == "" {
		l.errs = append(l.errs, errors.New("set DATABASE_URL, or DB_PASSWORD (with optional DB_HOST, DB_PORT, DB_USER, DB_NAME, DB_SSLMODE)"))
		return ""
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(l.str("DB_USER", "personalcloud"), password),
		Host:     l.str("DB_HOST", "localhost") + ":" + l.str("DB_PORT", "5432"),
		Path:     "/" + l.str("DB_NAME", "personalcloud"),
		RawQuery: url.Values{"sslmode": []string{l.str("DB_SSLMODE", "disable")}}.Encode(),
	}
	return u.String()
}

func normalizeOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL %q", raw)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("must look like http://host[:port], got %q", raw)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("must be an origin only (no path, query or credentials), got %q", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

func contains(values []string, value string) bool {
	for _, existing := range values {
		if existing == value {
			return true
		}
	}
	return false
}

func (l *loader) cidrs(key, def string) []*net.IPNet {
	v := strings.TrimSpace(l.get(key))
	if v == "" {
		v = def
	}
	if strings.EqualFold(v, "none") {
		return nil
	}
	var out []*net.IPNet
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "/") {
			if ip := net.ParseIP(part); ip != nil {
				if ip.To4() != nil {
					part += "/32"
				} else {
					part += "/128"
				}
			}
		}
		_, n, err := net.ParseCIDR(part)
		if err != nil {
			l.errs = append(l.errs, fmt.Errorf("%s: invalid network %q", key, part))
			continue
		}
		out = append(out, n)
	}
	return out
}
