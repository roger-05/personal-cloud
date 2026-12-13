package database

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Upgrading from the previous schema (0001-0006) to the latest must keep every user, file and session.
func TestUpgradeFromPreviousReleaseKeepsData(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("pc_upgrade_%d", os.Getpid())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	cfg, _ := pgxpool.ParseConfig(dsn)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ms, err := loadMigrations(migrationsFS, "migrations")
	must(err)
	last := len(ms) - 1
	must(pool.QueryRow(ctx, "SELECT 1").Scan(new(int)))
	_, err = pool.Exec(ctx, `CREATE TABLE schema_migrations (version bigint PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`)
	must(err)
	for _, m := range ms[:last] {
		_, err := pool.Exec(ctx, m.SQL)
		must(err)
		_, err = pool.Exec(ctx, `INSERT INTO schema_migrations (version, name) VALUES ($1, $2)`, m.Version, m.Name)
		must(err)
	}

	var uid string
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('a@x.io','A','hash') RETURNING id::text`).Scan(&uid))
	for i := 0; i < 25; i++ {
		_, err = pool.Exec(ctx, `INSERT INTO files (owner_id, name, size_bytes, storage_id, checksum_sha256) VALUES ($1::uuid, $2, $3, $4, $5)`,
			uid, fmt.Sprintf("f%d.txt", i), 100+i, fmt.Sprintf("%032x", i), []byte(strings.Repeat("c", 32)))
		must(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO sessions (user_id, token_hash, expires_at) VALUES ($1::uuid, $2, now() + interval '1 hour')`, uid, []byte(strings.Repeat("s", 32)))
	must(err)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	must(Migrate(ctx, pool, log))
	must(Migrate(ctx, pool, log))

	count := func(q string) (n int) {
		t.Helper()
		must(pool.QueryRow(ctx, q).Scan(&n))
		return
	}
	if n := count(`SELECT count(*) FROM users`); n != 1 {
		t.Errorf("users = %d", n)
	}
	if n := count(`SELECT count(*) FROM files`); n != 25 {
		t.Errorf("files = %d", n)
	}
	if n := count(`SELECT coalesce(sum(size_bytes),0) FROM files`); n != 25*100+300 {
		t.Errorf("total size = %d", n)
	}
	if n := count(`SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("sessions = %d", n)
	}
	if n := count(`SELECT count(*) FROM schema_migrations`); n != len(ms) {
		t.Errorf("applied migrations = %d, want %d", n, len(ms))
	}
}
