package database

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var upgrade41Seq atomic.Int64

// Migration 0006 must be purely additive: existing sessions and audit rows survive with safe values, and removing an actor never erases an...
func TestPhase41MigrationIsAdditiveOverExistingData(t *testing.T) {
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
	schema := fmt.Sprintf("pc_upgrade41_%d_%d", os.Getpid(), upgrade41Seq.Add(1))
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

	ms, err := loadMigrations(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 6 || !strings.HasPrefix(ms[5].Name, "0006_") {
		t.Fatalf("expected 0006 as the sixth migration: %+v", ms)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range ms[:5] {
		_, err := pool.Exec(ctx, m.SQL)
		must(err)
	}

	var alice, bob string
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('a@x.io','A','h') RETURNING id::text`).Scan(&alice))
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('b@x.io','B','h') RETURNING id::text`).Scan(&bob))
	_, err = pool.Exec(ctx, `INSERT INTO sessions (user_id, token_hash, expires_at) VALUES ($1::uuid, $2, $3)`,
		alice, []byte(strings.Repeat("s", 32)), time.Now().Add(time.Hour))
	must(err)
	_, err = pool.Exec(ctx, `INSERT INTO activity_log (owner_id, event, item_name) VALUES ($1::uuid, 'file.uploaded', 'old.txt')`, alice)
	must(err)

	_, err = pool.Exec(ctx, ms[5].SQL)
	must(err)

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		must(pool.QueryRow(ctx, q, args...).Scan(&n))
		return n
	}
	// Existing rows are untouched and get safe defaults.
	if n := count(`SELECT count(*) FROM sessions WHERE user_id = $1::uuid AND last_seen_at > now() - interval '1 minute'`, alice); n != 1 {
		t.Errorf("an existing session must start as recently seen: %d", n)
	}
	if n := count(`SELECT count(*) FROM activity_log WHERE event = 'file.uploaded' AND item_name = 'old.txt' AND actor_id IS NULL AND NOT admin_action`); n != 1 {
		t.Errorf("an existing audit row must read as 'the owner acted': %d", n)
	}

	_, err = pool.Exec(ctx, `INSERT INTO activity_log (owner_id, event, item_name, actor_id, admin_action)
		VALUES ($1::uuid, 'file.downloaded', 'old.txt', $2::uuid, false)`, alice, bob)
	must(err)
	if n := count(`SELECT count(*) FROM activity_log WHERE actor_id = $1::uuid`, bob); n != 1 {
		t.Fatalf("actor row: %d", n)
	}
	_, err = pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, bob)
	must(err)
	if n := count(`SELECT count(*) FROM activity_log WHERE owner_id = $1::uuid`, alice); n != 2 {
		t.Errorf("deleting an actor erased the owner's history: %d rows left, want 2", n)
	}
	if n := count(`SELECT count(*) FROM activity_log WHERE actor_id IS NOT NULL`); n != 0 {
		t.Errorf("a dangling actor id remained: %d", n)
	}
}
