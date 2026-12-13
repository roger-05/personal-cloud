package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DB_PASSWORD": "s3cret"}))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.HTTPAddr != ":8080" || cfg.AppOrigin != "http://localhost:3000" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if !cfg.CookieSecure || cfg.AllowRegistration || !cfg.MigrateOnStart {
		t.Errorf("secure defaults expected: %+v", cfg)
	}
	if cfg.SessionTTL != 30*24*time.Hour {
		t.Errorf("session ttl = %v", cfg.SessionTTL)
	}
	if cfg.Argon2.MemoryKiB != 65536 || cfg.Argon2.Iterations != 3 || cfg.Argon2.Parallelism != 2 {
		t.Errorf("argon2 defaults: %+v", cfg.Argon2)
	}
	if cfg.SessionCookieName() != "__Host-pc_session" {
		t.Errorf("cookie name = %q", cfg.SessionCookieName())
	}
}

func TestLoadAdditionalOrigins(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"DB_PASSWORD":         "s3cret",
		"APP_ORIGIN":          "https://cloud.example/",
		"APP_ALLOWED_ORIGINS": " http://localhost:3000, https://cloud.example, http://127.0.0.1:3000, http://localhost:3000 ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://localhost:3000", "http://127.0.0.1:3000"}
	if strings.Join(cfg.AdditionalOrigins, ",") != strings.Join(want, ",") {
		t.Fatalf("additional origins = %v, want %v", cfg.AdditionalOrigins, want)
	}
}

func TestInsecureCookieNameHasNoHostPrefix(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DB_PASSWORD": "x", "COOKIE_SECURE": "false"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SessionCookieName() != "pc_session" {
		t.Errorf("cookie name = %q", cfg.SessionCookieName())
	}
}

func TestDatabaseURLBuiltFromPartsEscapesPassword(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"DB_HOST": "db", "DB_USER": "u", "DB_PASSWORD": "p@ss/w:rd#1", "DB_NAME": "n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := "postgres://u:p%40ss%2Fw%3Ard%231@db:5432/n?sslmode=disable"
	if cfg.DatabaseURL != want {
		t.Errorf("got %q want %q", cfg.DatabaseURL, want)
	}
}

func TestDatabaseURLTakesPrecedence(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DATABASE_URL": "postgres://a:b@h/d"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://a:b@h/d" {
		t.Errorf("got %q", cfg.DatabaseURL)
	}
}

func TestLoadRequiresDatabaseCredentials(t *testing.T) {
	if _, err := Load(env(nil)); err == nil || !strings.Contains(err.Error(), "DB_PASSWORD") {
		t.Fatalf("expected DB_PASSWORD error, got %v", err)
	}
}

func TestLoadReportsAllProblemsAtOnce(t *testing.T) {
	_, err := Load(env(map[string]string{
		"DB_PASSWORD":        "x",
		"COOKIE_SECURE":      "maybe",
		"SESSION_TTL":        "-1h",
		"APP_ORIGIN":         "localhost:3000/app",
		"ARGON2_MEMORY_KIB":  "16",
		"ARGON2_PARALLELISM": "300",
		"APP_ENV":            "staging",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"COOKIE_SECURE", "SESSION_TTL", "APP_ORIGIN", "ARGON2_MEMORY_KIB", "ARGON2_PARALLELISM", "APP_ENV"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %s: %v", want, err)
		}
	}
}

func TestNormalizeOrigin(t *testing.T) {
	good := map[string]string{
		"http://localhost:3000":  "http://localhost:3000",
		"https://cloud.example/": "https://cloud.example",
		"https://cloud.example":  "https://cloud.example",
	}
	for in, want := range good {
		got, err := normalizeOrigin(in)
		if err != nil || got != want {
			t.Errorf("normalizeOrigin(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ftp://x", "http://x/path", "http://u:p@x", "http://x?q=1", "x"} {
		if _, err := normalizeOrigin(bad); err == nil {
			t.Errorf("normalizeOrigin(%q) should fail", bad)
		}
	}
}

func TestParseByteSize(t *testing.T) {
	good := map[string]int64{
		"1":       1,
		"1024":    1024,
		"10GiB":   10 << 30,
		"10 gib":  10 << 30,
		"500MB":   500_000_000,
		"1.5KiB":  1536,
		"2TiB":    2 << 40,
		" 3 MiB ": 3 << 20,
	}
	for in, want := range good {
		got, err := ParseByteSize(in)
		if err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "0", "-5", "10XB", "GiB", "1e3", "99999999999999999999TiB", "0.0000001B"} {
		if _, err := ParseByteSize(in); err == nil {
			t.Errorf("ParseByteSize(%q) should fail", in)
		}
	}
}

func TestStorageConfigDefaultsAndOverrides(t *testing.T) {
	m := map[string]string{"DB_PASSWORD": "x"}
	cfg, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UserQuotaBytes != 10<<30 {
		t.Errorf("default quota = %d", cfg.UserQuotaBytes)
	}
	if !filepath.IsAbs(cfg.StorageDir) {
		t.Errorf("StorageDir must be absolute, got %q", cfg.StorageDir)
	}
	m["STORAGE_DIR"], m["USER_QUOTA"] = "/srv/pc", "2GiB"
	cfg, err = Load(env(m))
	if err != nil || cfg.StorageDir != "/srv/pc" || cfg.UserQuotaBytes != 2<<30 {
		t.Fatalf("override failed: %+v %v", cfg, err)
	}
	m["USER_QUOTA"] = "lots"
	if _, err := Load(env(m)); err == nil {
		t.Fatal("invalid USER_QUOTA must be rejected")
	}
}

func TestRetentionDefaultsAndOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DB_PASSWORD": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VersionRetentionCount != 20 || cfg.VersionRetentionAge != 0 || cfg.TrashRetention != 30*24*time.Hour ||
		cfg.ActivityRetention != 90*24*time.Hour || cfg.ShareDefaultExpiry != 7*24*time.Hour || cfg.ShareMaxExpiry != 0 {
		t.Errorf("defaults: %+v", cfg)
	}
	cfg, err = Load(env(map[string]string{"DB_PASSWORD": "x", "VERSION_RETENTION_COUNT": "0", "TRASH_RETENTION": "0",
		"VERSION_RETENTION_AGE": "720h", "SHARE_MAX_EXPIRY": "168h", "SHARE_DEFAULT_EXPIRY": "24h"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VersionRetentionCount != 0 || cfg.TrashRetention != 0 || cfg.VersionRetentionAge != 720*time.Hour || cfg.ShareMaxExpiry != 168*time.Hour {
		t.Errorf("overrides: %+v", cfg)
	}
}

func TestRetentionRejectsNonsense(t *testing.T) {
	for name, kv := range map[string]map[string]string{
		"negative count":          {"VERSION_RETENTION_COUNT": "-1"},
		"negative trash":          {"TRASH_RETENTION": "-1h"},
		"garbage duration":        {"TRASH_RETENTION": "soon"},
		"default beyond max":      {"SHARE_DEFAULT_EXPIRY": "720h", "SHARE_MAX_EXPIRY": "24h"},
		"never default under cap": {"SHARE_DEFAULT_EXPIRY": "0", "SHARE_MAX_EXPIRY": "24h"},
	} {
		kv["DB_PASSWORD"] = "x"
		if _, err := Load(env(kv)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPresenceWebIdle(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DB_PASSWORD": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PresenceWebIdle != 2*time.Minute {
		t.Errorf("default = %v", cfg.PresenceWebIdle)
	}
	cfg, err = Load(env(map[string]string{"DB_PASSWORD": "x", "PRESENCE_WEB_IDLE": "5m"}))
	if err != nil || cfg.PresenceWebIdle != 5*time.Minute {
		t.Errorf("override: %v %v", cfg.PresenceWebIdle, err)
	}
	// Shorter than the heartbeat cadence would make live users flap.
	for _, bad := range []string{"30s", "0s", "-1m", "soon"} {
		if _, err := Load(env(map[string]string{"DB_PASSWORD": "x", "PRESENCE_WEB_IDLE": bad})); err == nil {
			t.Errorf("PRESENCE_WEB_IDLE=%q was accepted", bad)
		} else if !strings.Contains(err.Error(), "PRESENCE_WEB_IDLE") {
			t.Errorf("error for %q does not name the variable: %v", bad, err)
		}
	}
}
