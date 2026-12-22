package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultsAreUsable(t *testing.T) {
	cfg := Default()
	if cfg.Listen == "" || cfg.Graph.DefaultWindow == 0 || len(cfg.Services) == 0 {
		t.Fatalf("defaults are incomplete: %+v", cfg)
	}
	if cfg.Services[445] != "SMB" {
		t.Errorf("unexpected service table: %q", cfg.Services[445])
	}
}

// TestLoadMergesServices: custom entries extend the built-in table instead
// of replacing it.
func TestLoadMergesServices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `
listen: "127.0.0.1:9999"
graph:
  default_window: 15m
  role_min_peers: 5
services:
  9000: "Portainer"
  443: "Webzeug"
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:9999" {
		t.Errorf("listen = %q", cfg.Listen)
	}
	if cfg.Graph.DefaultWindow != 15*time.Minute || cfg.Graph.RoleMinPeers != 5 {
		t.Errorf("graph = %+v", cfg.Graph)
	}
	if cfg.Services[9000] != "Portainer" {
		t.Errorf("custom service missing: %q", cfg.Services[9000])
	}
	if cfg.Services[443] != "Webzeug" {
		t.Errorf("overriding does not work: %q", cfg.Services[443])
	}
	if cfg.Services[445] != "SMB" {
		t.Errorf("built-in services were lost: %q", cfg.Services[445])
	}
	// Values that are not set keep their default.
	if cfg.Graph.MaxEdges != Default().Graph.MaxEdges {
		t.Errorf("max_edges was overwritten: %d", cfg.Graph.MaxEdges)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load("/no/such/file.yaml"); err == nil {
		t.Fatal("a missing file must be an error")
	}
}

func TestLoadRollup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "akvarelo.yaml")
	if err := os.WriteFile(path, []byte("clickhouse:\n  rollup: flows_1h\n  rollup_after: 3h\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClickHouse.Rollup != "flows_1h" || cfg.ClickHouse.RollupAfter != 3*time.Hour {
		t.Errorf("rollup settings ignored: %+v", cfg.ClickHouse)
	}
}
