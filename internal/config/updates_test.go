package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAutomaticUpdateSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".sql-not-so-lite"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		if err := os.WriteFile(ConfigPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("[server]\nhttp_port = 9147\n")
	if cfg, err := Load(); err != nil || !cfg.Updates.Enabled || cfg.Updates.CheckInterval != DefaultUpdateCheckInterval {
		t.Fatalf("config from an older release = %+v, %v", cfg, err)
	}
	write("[updates]\nenabled = false\n")
	if cfg, err := Load(); err != nil || cfg.Updates.Enabled {
		t.Fatalf("opt-out ignored: %+v, %v", cfg, err)
	}
	t.Setenv("SQNSL_AUTO_UPDATE", "true")
	if cfg, err := Load(); err != nil || !cfg.Updates.Enabled {
		t.Fatalf("environment override ignored: %+v, %v", cfg, err)
	}
	t.Setenv("SQNSL_AUTO_UPDATE", "sometimes")
	if _, err := Load(); err == nil {
		t.Fatal("invalid SQNSL_AUTO_UPDATE accepted")
	}
}
