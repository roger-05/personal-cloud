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

var upgradeSeq atomic.Int64

func TestPhase3MigrationUpgradesPhase2Data(t *testing.T) {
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
	schema := fmt.Sprintf("pc_upgrade_%d_%d", os.Getpid(), upgradeSeq.Add(1))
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
	if len(ms) < 4 || !strings.HasPrefix(ms[3].Name, "0004_") {
		t.Fatalf("expected 0004 as the fourth migration: %+v", ms)
	}
	for _, m := range ms[:3] {
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply %s: %v", m.Name, err)
		}
	}

	var alice, bob, dir string
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('a@example.com','A','x') RETURNING id::text`).Scan(&alice))
	must(pool.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ('b@example.com','B','x') RETURNING id::text`).Scan(&bob))
	must(pool.QueryRow(ctx, `INSERT INTO folders (owner_id, name) VALUES ($1::uuid,'docs') RETURNING id::text`, alice).Scan(&dir))
	sum := make([]byte, 32)
	for i, f := range []struct{ owner, folder, name, sid string }{
		{alice, "", "root.bin", strings.Repeat("a", 32)},
		{alice, dir, "nested.bin", strings.Repeat("b", 32)},
		{bob, "", "bobs.bin", strings.Repeat("c", 32)},
	} {
		sum[0] = byte(i + 1)
		var folder any
		if f.folder != "" {
			folder = f.folder
		}
		_, err := pool.Exec(ctx, `INSERT INTO files (owner_id, folder_id, name, mime_type, size_bytes, storage_id, checksum_sha256)
			VALUES ($1::uuid, $2::uuid, $3, 'application/octet-stream', $4, $5, $6)`, f.owner, folder, f.name, 100*(i+1), f.sid, sum)
		must(err)
	}

	if _, err := pool.Exec(ctx, ms[3].SQL); err != nil {
		t.Fatalf("apply %s on a populated Phase 2 database: %v", ms[3].Name, err)
	}

	var files, versions, mismatched int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM files`).Scan(&files))
	must(pool.QueryRow(ctx, `SELECT count(*) FROM file_versions WHERE version_number = 1`).Scan(&versions))
	must(pool.QueryRow(ctx, `SELECT count(*) FROM files f JOIN file_versions v ON v.file_id = f.id AND v.owner_id = f.owner_id
		WHERE v.version_number = f.current_version AND v.storage_id = f.storage_id AND v.size_bytes = f.size_bytes
		  AND v.checksum_sha256 = f.checksum_sha256 AND v.mime_type = f.mime_type`).Scan(&mismatched))
	if files != 3 || versions != 3 || mismatched != 3 {
		t.Errorf("backfill: files=%d versions=%d faithful=%d, want 3/3/3", files, versions, mismatched)
	}
	var live int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM files WHERE deleted_at IS NULL AND NOT trash_root`).Scan(&live))
	if live != 3 {
		t.Errorf("existing files must be live after the upgrade: %d", live)
	}

	if _, err := pool.Exec(ctx, `UPDATE files SET deleted_at = now() WHERE name = 'root.bin'`); err == nil || !strings.Contains(err.Error(), "files_trash_consistent") {
		t.Errorf("deleted_at without trash_id should violate files_trash_consistent, got: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE files SET deleted_at = now(), trash_id = gen_random_uuid(), trash_root = true WHERE name = 'root.bin'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO files (owner_id, name, mime_type, size_bytes, storage_id, checksum_sha256)
		VALUES ($1::uuid,'root.bin','a/b',1,$2,$3)`, alice, strings.Repeat("d", 32), sum); err != nil {
		t.Errorf("a name held only by a trashed file must be reusable: %v", err)
	}
	// ...but two live files may not share one.
	if _, err := pool.Exec(ctx, `INSERT INTO files (owner_id, name, mime_type, size_bytes, storage_id, checksum_sha256)
		VALUES ($1::uuid,'ROOT.BIN','a/b',1,$2,$3)`, alice, strings.Repeat("e", 32), sum); err == nil || !strings.Contains(err.Error(), "files_owner_root_name_key") {
		t.Errorf("two live files with the same name must be rejected by the name index, got: %v", err)
	}
	// A version cannot point at someone else's file.
	var bobFile string
	must(pool.QueryRow(ctx, `SELECT id::text FROM files WHERE name = 'bobs.bin'`).Scan(&bobFile))
	if _, err := pool.Exec(ctx, `INSERT INTO file_versions (file_id, owner_id, version_number, storage_id, size_bytes, checksum_sha256, mime_type)
		VALUES ($1::uuid,$2::uuid,2,$3,1,$4,'x')`, bobFile, alice, strings.Repeat("f", 32), sum); err == nil || !strings.Contains(err.Error(), "file_versions_file_fk") {
		t.Errorf("a version owned by another user than its file must violate the composite FK, got: %v", err)
	}
	// Share tokens must look like 256-bit base64url values.
	if _, err := pool.Exec(ctx, `INSERT INTO shares (owner_id, file_id, token) VALUES ($1::uuid,$2::uuid,'short')`, bob, bobFile); err == nil || !strings.Contains(err.Error(), "shares_token_format") {
		t.Errorf("a short share token must violate shares_token_format, got: %v", err)
	}
}
