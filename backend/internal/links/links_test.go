package links

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathsStayInside(t *testing.T) {
	for _, bad := range []string{"..", "../x", "/etc", "a/../../x", ".env", "a/.ssh", `a\b`} {
		if _, err := clean(bad); err == nil {
			t.Errorf("clean(%q) accepted", bad)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("ok.txt", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, bad := range []string{"out", "out/passwd", "alias"} {
		if _, err := lookup(root, bad); err == nil {
			t.Errorf("lookup(%q) followed a symlink", bad)
		}
	}
	entries, err := list(root, ".")
	if err != nil || len(entries) != 1 || entries[0].Name != "ok.txt" {
		t.Fatalf("list = %v, %v", entries, err)
	}
}
