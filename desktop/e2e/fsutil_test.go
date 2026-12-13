package e2e

import (
	"testing"

	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
	"io/fs"
	"os"
	"path/filepath"
)

func readFile(p string) (string, bool) {
	b, err := os.ReadFile(p)
	return string(b), err == nil
}

func walk(root string, fn func(path string)) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			fn(p)
		}
		return nil
	})
}

func openDB(t *testing.T, d *device) *state.DB {
	t.Helper()
	db, err := state.Open(d.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	return db
}
