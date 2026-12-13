// Package config persists the device's configuration.

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config is the persisted device configuration.
type Config struct {
	ServerURL     string   `json:"server_url"`
	Folder        string   `json:"folder"`
	DeviceID      string   `json:"device_id"`
	DeviceName    string   `json:"device_name"`
	Account       string   `json:"account"`
	CACert        string   `json:"ca_cert,omitempty"`
	AllowInsecure bool     `json:"allow_insecure,omitempty"`
	Ignore        []string `json:"ignore,omitempty"`
	NoWatch       bool     `json:"no_watch,omitempty"`
}

// ErrNotConfigured means no device has been set up in this directory.
var ErrNotConfigured = errors.New("this device is not set up yet: run `pcsync login`")

// Dir returns the configuration directory: $PCSYNC_HOME if set, otherwise <user config dir>/personal-cloud-sync.
func Dir() (string, error) {
	if d := os.Getenv("PCSYNC_HOME"); d != "" {
		return filepath.Abs(d)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine the configuration directory (set PCSYNC_HOME): %w", err)
	}
	return filepath.Join(base, "personal-cloud-sync"), nil
}

func ensure(dir string) error { return os.MkdirAll(dir, 0o700) }

// atomicWrite writes via a temporary file so a crash never leaves half a file.
func atomicWrite(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(perm); err != nil && !strings.Contains(strings.ToLower(err.Error()), "not supported") {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func Load(dir string) (Config, error) {
	var c Config
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c, ErrNotConfigured
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("config.json is damaged: %w", err)
	}
	if c.ServerURL == "" || c.Folder == "" || c.DeviceID == "" {
		return c, ErrNotConfigured
	}
	return c, nil
}

func Save(dir string, c Config) error {
	if err := ensure(dir); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return atomicWrite(filepath.Join(dir, "config.json"), append(b, '\n'), 0o600)
}

func SaveToken(dir, token string) error {
	if err := ensure(dir); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "token"), []byte(token+"\n"), 0o600)
}

func LoadToken(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "token"))
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNotConfigured
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Remove deletes the credentials and configuration (not the state database or the synchronized files).
func Remove(dir string) {
	_ = os.Remove(filepath.Join(dir, "token"))
	_ = os.Remove(filepath.Join(dir, "config.json"))
}

func DBPath(dir string) string { return filepath.Join(dir, "state.db") }
