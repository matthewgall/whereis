package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	cfg := Defaults()
	if cfg.Addr != "127.0.0.1:8080" {
		t.Fatalf("expected addr 127.0.0.1:8080, got %q", cfg.Addr)
	}
	if cfg.DBPath != "whereis.db" {
		t.Fatalf("expected db whereis.db, got %q", cfg.DBPath)
	}
	if cfg.RateLimit.Login.Rate == 0 {
		t.Fatal("expected login rate limit default")
	}
	if cfg.RequestBinEnabled {
		t.Fatal("request bin should be disabled by default")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
addr: :9090
db: /data/whereis.db
secure_cookies: true
site_title: Family Map
stale_timeout: 15m
rate_limit:
  login:
    rate: 1
    burst: 3
`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Addr != ":9090" {
		t.Fatalf("expected addr :9090, got %q", cfg.Addr)
	}
	if cfg.DBPath != "/data/whereis.db" {
		t.Fatalf("expected db /data/whereis.db, got %q", cfg.DBPath)
	}
	if !cfg.SecureCookies {
		t.Fatal("expected secure cookies true")
	}
	if cfg.SiteTitle != "Family Map" {
		t.Fatalf("expected site title Family Map, got %q", cfg.SiteTitle)
	}
	if cfg.StaleTimeout != 15*time.Minute {
		t.Fatalf("expected stale timeout 15m, got %s", cfg.StaleTimeout)
	}
	if cfg.RateLimit.Login.Rate != 1 || cfg.RateLimit.Login.Burst != 3 {
		t.Fatalf("unexpected login rate limit: %+v", cfg.RateLimit.Login)
	}
}

func TestApplyEnv(t *testing.T) {
	cfg := Defaults()
	t.Setenv("WHEREIS_ADDR", ":7070")
	t.Setenv("WHEREIS_SECURE_COOKIES", "true")
	t.Setenv("WHEREIS_SITE_TITLE", "From Env")
	t.Setenv("WHEREIS_TRUSTED_PROXY", "10.0.0.0/8, 192.168.0.0/16")
	ApplyEnv(&cfg)
	if cfg.Addr != ":7070" {
		t.Fatalf("expected addr :7070, got %q", cfg.Addr)
	}
	if !cfg.SecureCookies {
		t.Fatal("expected secure cookies true")
	}
	if cfg.SiteTitle != "From Env" {
		t.Fatalf("expected site title From Env, got %q", cfg.SiteTitle)
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0] != "10.0.0.0/8" {
		t.Fatalf("unexpected trusted proxies: %v", cfg.TrustedProxies)
	}
}

func TestRequestBinEnv(t *testing.T) {
	cfg := Defaults()
	t.Setenv("WHEREIS_REQUEST_BIN_ENABLED", "true")
	ApplyEnv(&cfg)
	if !cfg.RequestBinEnabled {
		t.Fatal("expected request bin enabled")
	}
}

func TestUpdateEnabledEnv(t *testing.T) {
	cfg := Defaults()
	if cfg.UpdateEnabled {
		t.Fatal("self-update should default to disabled")
	}
	t.Setenv("WHEREIS_UPDATE_ENABLED", "true")
	ApplyEnv(&cfg)
	if !cfg.UpdateEnabled {
		t.Fatal("expected update enabled")
	}
}
