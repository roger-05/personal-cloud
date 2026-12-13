package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRoundTripAndPrivateFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg")
	if _, err := Load(dir); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("empty dir: %v", err)
	}
	c := Config{ServerURL: "https://x.example", Folder: "/data/cloud", DeviceID: "d1", DeviceName: "laptop", Account: "a@b.c", Ignore: []string{"*.iso"}}
	if err := Save(dir, c); err != nil {
		t.Fatal(err)
	}
	if err := SaveToken(dir, "pcd_secret"); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || got.ServerURL != c.ServerURL || got.Ignore[0] != "*.iso" || got.Account != "a@b.c" {
		t.Fatalf("load: %+v %v", got, err)
	}
	if tok, err := LoadToken(dir); err != nil || tok != "pcd_secret" {
		t.Fatalf("token: %q %v", tok, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if strings.Contains(string(raw), "pcd_secret") {
		t.Error("the token must not be written to config.json")
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{dir, filepath.Join(dir, "token"), filepath.Join(dir, "config.json")} {
			if fi, _ := os.Stat(p); fi.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s is accessible to other users: %v", p, fi.Mode())
			}
		}
	}
	Remove(dir)
	if _, err := LoadToken(dir); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("token survived Remove: %v", err)
	}
}

func TestDamagedOrIncompleteConfigIsRefusedNotGuessed(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "config.json"), []byte("{not json"), 0o600)
	if _, err := Load(dir); err == nil || errors.Is(err, ErrNotConfigured) {
		t.Errorf("damaged file must be reported as damaged: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"server_url":"https://x"}`), 0o600)
	if _, err := Load(dir); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("incomplete file: %v", err)
	}
}

func TestHomeOverride(t *testing.T) {
	t.Setenv("PCSYNC_HOME", t.TempDir())
	d, err := Dir()
	if err != nil || !filepath.IsAbs(d) {
		t.Errorf("%q %v", d, err)
	}
}
