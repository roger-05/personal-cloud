package database

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

var upgrade8Seq atomic.Int64

// Migration 0008 only adds tables: existing users, folders and files survive untouched, nobody is granted anything, and the constraints that
// keep the sharing model honest are enforced by the database itself.
func TestPhase8MigrationIsAdditiveAndConstrained(t *testing.T) {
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
	schema := fmt.Sprintf("pc_upgrade8_%d_%d", os.Getpid(), upgrade8Seq.Add(1))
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
	if len(ms) < 8 || !strings.HasPrefix(ms[7].Name, "0008_") {
		t.Fatalf("expected 0008 as the eighth migration: %+v", ms)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range ms[:7] {
		_, err := pool.Exec(ctx, m.SQL)
		must(err)
	}
	var alice, bob, folder string
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('a@x.io','A','h') RETURNING id::text`).Scan(&alice))
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('b@x.io','B','h') RETURNING id::text`).Scan(&bob))
	must(pool.QueryRow(ctx, `INSERT INTO folders (owner_id, name) VALUES ($1::uuid, 'Docs') RETURNING id::text`, alice).Scan(&folder))

	_, err = pool.Exec(ctx, ms[7].SQL)
	must(err)

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		must(pool.QueryRow(ctx, q, args...).Scan(&n))
		return n
	}
	if n := count(`SELECT count(*) FROM users`); n != 2 {
		t.Errorf("users: %d", n)
	}
	if n := count(`SELECT count(*) FROM folders WHERE id = $1::uuid AND owner_id = $2::uuid`, folder, alice); n != 1 {
		t.Errorf("the existing folder changed: %d", n)
	}
	for _, tbl := range []string{"folder_shares", "space_grants", "sharing_keys"} {
		if n := count(`SELECT count(*) FROM ` + tbl); n != 0 {
			t.Errorf("%s starts with %d rows: an upgrade must grant nobody anything", tbl, n)
		}
	}

	// You cannot share with yourself, twice with the same person, or with a kind of grant that does not exist.
	if _, err := pool.Exec(ctx, `INSERT INTO folder_shares (owner_id, folder_id, grantee_id) VALUES ($1::uuid, $2::uuid, $1::uuid)`, alice, folder); err == nil {
		t.Error("a self-share was accepted")
	}
	_, err = pool.Exec(ctx, `INSERT INTO folder_shares (owner_id, folder_id, grantee_id) VALUES ($1::uuid, $2::uuid, $3::uuid)`, alice, folder, bob)
	must(err)
	if _, err := pool.Exec(ctx, `INSERT INTO folder_shares (owner_id, folder_id, grantee_id) VALUES ($1::uuid, $2::uuid, $3::uuid)`, alice, folder, bob); err == nil {
		t.Error("a duplicate share was accepted")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO space_grants (owner_id, grantee_id, via) VALUES ($1::uuid, $2::uuid, 'admin')`, alice, bob); err == nil {
		t.Error("an unknown grant kind was accepted")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO space_grants (owner_id, grantee_id, via) VALUES ($1::uuid, $1::uuid, 'key')`, alice); err == nil {
		t.Error("a self-grant was accepted")
	}
	_, err = pool.Exec(ctx, `INSERT INTO space_grants (owner_id, grantee_id, via) VALUES ($1::uuid, $2::uuid, 'key')`, alice, bob)
	must(err)

	// Grants die with the folder and with either user, so nothing can outlive what it points at.
	_, err = pool.Exec(ctx, `DELETE FROM folders WHERE id = $1::uuid`, folder)
	must(err)
	if n := count(`SELECT count(*) FROM folder_shares`); n != 0 {
		t.Errorf("a share outlived its folder: %d", n)
	}
	_, err = pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, bob)
	must(err)
	if n := count(`SELECT count(*) FROM space_grants`); n != 0 {
		t.Errorf("a grant outlived its grantee: %d", n)
	}
}
