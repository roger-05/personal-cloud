package database

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestEmbeddedMigrationsAreWellFormed(t *testing.T) {
	ms, err := loadMigrations(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 2 {
		t.Fatalf("expected at least 2 migrations, got %d", len(ms))
	}
	for i, m := range ms {
		if i > 0 && m.Version <= ms[i-1].Version {
			t.Errorf("migrations not strictly ordered: %d after %d", m.Version, ms[i-1].Version)
		}
		if strings.TrimSpace(m.SQL) == "" {
			t.Errorf("migration %s is empty", m.Name)
		}
	}
	if ms[0].Name != "0001_create_users" || ms[1].Name != "0002_create_sessions" {
		t.Errorf("unexpected order: %s, %s", ms[0].Name, ms[1].Name)
	}
}

func TestLoadMigrationsSortsNumerically(t *testing.T) {
	fsys := fstest.MapFS{
		"m/10_ten.sql": {Data: []byte("SELECT 10;")},
		"m/2_two.sql":  {Data: []byte("SELECT 2;")},
		"m/README.md":  {Data: []byte("ignored")},
	}
	ms, err := loadMigrations(fsys, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Version != 2 || ms[1].Version != 10 {
		t.Fatalf("unexpected: %+v", ms)
	}
}

func TestLoadMigrationsRejectsDuplicatesAndBadNames(t *testing.T) {
	dup := fstest.MapFS{
		"m/1_a.sql":  {Data: []byte("x")},
		"m/01_b.sql": {Data: []byte("x")},
	}
	if _, err := loadMigrations(dup, "m"); err == nil {
		t.Error("expected duplicate version error")
	}
	for _, name := range []string{"m/nounderscore.sql", "m/abc_x.sql", "m/0_zero.sql"} {
		if _, err := loadMigrations(fstest.MapFS{name: {Data: []byte("x")}}, "m"); err == nil {
			t.Errorf("expected error for %s", name)
		}
	}
}

func TestPhase2MigrationCreatesStorageTables(t *testing.T) {
	ms, err := loadMigrations(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 3 || ms[2].Name != "0003_create_files" {
		t.Fatalf("expected 0003_create_files as the third migration, got %+v", ms)
	}
	for _, want := range []string{"CREATE TABLE folders", "CREATE TABLE files", "CREATE TABLE storage_quotas", "CREATE TABLE blob_deletions"} {
		if !strings.Contains(ms[2].SQL, want) {
			t.Errorf("migration 0003 is missing %q", want)
		}
	}
}
