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

var upgrade4Seq atomic.Int64

// Existing installations already hold files.
func TestPhase4MigrationBackfillsExistingTrees(t *testing.T) {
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
	schema := fmt.Sprintf("pc_upgrade4_%d_%d", os.Getpid(), upgrade4Seq.Add(1))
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
	if len(ms) < 5 || !strings.HasPrefix(ms[4].Name, "0005_") {
		t.Fatalf("expected 0005 as the fifth migration: %+v", ms)
	}
	for _, m := range ms[:4] {
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply %s: %v", m.Name, err)
		}
	}

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var alice, bob, dir string
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('a@x.io','A','h') RETURNING id::text`).Scan(&alice))
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('b@x.io','B','h') RETURNING id::text`).Scan(&bob))
	must(pool.QueryRow(ctx, `INSERT INTO folders (owner_id, name) VALUES ($1::uuid,'Docs') RETURNING id::text`, alice).Scan(&dir))
	sum := make([]byte, 32)
	add := func(owner string, folder any, name, sid string) string {
		var id string
		must(pool.QueryRow(ctx, `INSERT INTO files (owner_id, folder_id, name, size_bytes, storage_id, checksum_sha256)
			VALUES ($1::uuid, $2::uuid, $3, 1, $4, $5) RETURNING id::text`, owner, folder, name, sid, sum).Scan(&id))
		return id
	}
	add(alice, nil, "root.txt", strings.Repeat("a", 32))
	nested := add(alice, dir, "nested.txt", strings.Repeat("b", 32))
	add(bob, nil, "bob.txt", strings.Repeat("c", 32))

	if _, err := pool.Exec(ctx, ms[4].SQL); err != nil {
		t.Fatalf("apply %s: %v", ms[4].Name, err)
	}

	count := func(q string, args ...any) int {
		var n int
		must(pool.QueryRow(ctx, q, args...).Scan(&n))
		return n
	}
	if n := count(`SELECT count(*) FROM sync_changes WHERE owner_id = $1::uuid`, alice); n != 3 {
		t.Errorf("alice's backfilled changes = %d, want 3 (folder + 2 files)", n)
	}
	if n := count(`SELECT count(*) FROM sync_changes WHERE owner_id = $1::uuid`, bob); n != 1 {
		t.Errorf("bob's backfilled changes = %d, want 1", n)
	}

	if n := count(`SELECT count(*) FROM sync_cursors c WHERE c.last_seq = (SELECT max(seq) FROM sync_changes s WHERE s.owner_id = c.owner_id)`); n != 2 {
		t.Errorf("sync_cursors disagree with sync_changes for %d of 2 owners", 2-n)
	}
	if n := count(`SELECT count(*) FROM (SELECT owner_id FROM sync_changes GROUP BY owner_id, seq HAVING count(*) > 1) d`); n != 0 {
		t.Error("duplicate sequence numbers after backfill")
	}
	if n := count(`SELECT count(*) FROM files WHERE sync_rev <> 1`); n != 0 {
		t.Error("existing files must start at revision 1")
	}

	// The triggers continue the numbering instead of restarting it.
	before := count(`SELECT last_seq FROM sync_cursors WHERE owner_id = $1::uuid`, alice)
	add(alice, nil, "after.txt", strings.Repeat("d", 32))
	if after := count(`SELECT last_seq FROM sync_cursors WHERE owner_id = $1::uuid`, alice); after != before+1 {
		t.Errorf("seq after a new file = %d, want %d", after, before+1)
	}

	_, err = pool.Exec(ctx, `UPDATE files SET name = 'renamed.txt' WHERE id = $1::uuid`, nested)
	must(err)
	if n := count(`SELECT sync_rev FROM files WHERE id = $1::uuid`, nested); n != 2 {
		t.Errorf("sync_rev after one update = %d, want 2", n)
	}
	if n := count(`SELECT count(*) FROM sync_changes WHERE owner_id = $1::uuid`, alice); n != 4 {
		t.Errorf("an update must replace the item's feed row, not add one: %d rows, want 4", n)
	}
	if n := count(`SELECT seq FROM sync_changes WHERE item_id = $1::uuid`, nested); n != before+2 {
		t.Errorf("updated item moved to seq %d, want %d", n, before+2)
	}

	_, err = pool.Exec(ctx, `DELETE FROM files WHERE id = $1::uuid`, nested)
	must(err)
	if n := count(`SELECT seq FROM sync_changes WHERE item_id = $1::uuid`, nested); n != before+3 {
		t.Errorf("a deleted item must be recorded at the head: seq %d, want %d", n, before+3)
	}
	// Deleting a user cascades through files; the triggers must not stop that.
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, bob); err != nil {
		t.Errorf("deleting a user must still work: %v", err)
	}
}
