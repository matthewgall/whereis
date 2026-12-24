// Package config loads application configuration from file, environment, and flags.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds all service configuration.
type Config struct {
	Addr                     string        `yaml:"addr"`
	DBPath                   string        `yaml:"db"`
	SessionSecret            string        `yaml:"session_secret"`
	SecureCookies            bool          `yaml:"secure_cookies"`
	SiteTitle                string        `yaml:"site_title"`
	StaleTimeout             time.Duration `yaml:"stale_timeout"`
	ObfuscatePublicLocations bool          `yaml:"obfuscate_public_locations"`
	PublicLocationPrecision  int           `yaml:"public_location_precision"`
	PublicMapRequiresAuth    bool          `yaml:"public_map_requires_auth"`
	LocationHistoryRetention time.Duration `yaml:"location_history_retention"`
	TrustedProxies           []string      `yaml:"trusted_proxies"`
	RequestBinEnabled        bool          `yaml:"request_bin_enabled"`
	HAReadToken              string        `yaml:"ha_read_token"`
	UpdateEnabled            bool          `yaml:"update_enabled"`

	RateLimit RateLimit `yaml:"rate_limit"`
}

// RateLimit holds rate-limiter settings.
type RateLimit struct {
	Login  Rate `yaml:"login"`
	Ingest Rate `yaml:"ingest"`
}

// Rate holds a single rate-limiter configuration.
type Rate struct {
	Rate  float64 `yaml:"rate"`
	Burst int     `yaml:"burst"`
}

// Defaults returns a Config populated with defaults.
func Defaults() Config {
	return Config{
		Addr:                     "127.0.0.1:8080",
		DBPath:                   "whereis.db",
		SecureCookies:            false,
		SiteTitle:                "Where Is",
		StaleTimeout:             30 * time.Minute,
		ObfuscatePublicLocations: true,
		PublicLocationPrecision:  3,
		PublicMapRequiresAuth:    false,
		LocationHistoryRetention: 90 * 24 * time.Hour, // 90 days
		RequestBinEnabled:        false,
		RateLimit: RateLimit{
			Login:  Rate{Rate: 0.2, Burst: 5}, // 1 per 5s, burst 5
			Ingest: Rate{Rate: 10, Burst: 20}, // 10 per second, burst 20
		},
	}
}

// Load reads a YAML config file if provided and merges it over Defaults().
func parseBool(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "true" || s == "1" || s == "yes" || s == "on"
}

func Load(path string) (Config, error) {
	cfg := Defaults()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config: %w", err)
	}
	return cfg, nil
}

// ApplyEnv overrides cfg from environment variables.
func ApplyEnv(cfg *Config) {
	if v := os.Getenv("WHEREIS_ADDR"); v != "" {
		cfg.Addr = v
	}
	if v := os.Getenv("WHEREIS_DB"); v != "" {
		cfg.DBPath = v
	}
	if v := os.Getenv("WHEREIS_SESSION_SECRET"); v != "" {
		cfg.SessionSecret = v
	}
	if v := os.Getenv("WHEREIS_SECURE_COOKIES"); v == "true" || v == "1" {
		cfg.SecureCookies = true
	}
	if v := os.Getenv("WHEREIS_SITE_TITLE"); v != "" {
		cfg.SiteTitle = v
	}
	if v := os.Getenv("WHEREIS_STALE_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.StaleTimeout = d
		}
	}
	if v := os.Getenv("WHEREIS_OBFUSCATE_PUBLIC_LOCATIONS"); v != "" {
		cfg.ObfuscatePublicLocations = parseBool(v)
	}
	if v := os.Getenv("WHEREIS_PUBLIC_LOCATION_PRECISION"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.PublicLocationPrecision = n
		}
	}
	if v := os.Getenv("WHEREIS_PUBLIC_MAP_REQUIRES_AUTH"); v != "" {
		cfg.PublicMapRequiresAuth = parseBool(v)
	}
	if v := os.Getenv("WHEREIS_LOCATION_HISTORY_RETENTION"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.LocationHistoryRetention = d
		}
	}
	if v := os.Getenv("WHEREIS_TRUSTED_PROXY"); v != "" {
		cfg.TrustedProxies = nil
		for _, p := range strings.Split(v, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				cfg.TrustedProxies = append(cfg.TrustedProxies, p)
			}
		}
	}
	if v := os.Getenv("WHEREIS_REQUEST_BIN_ENABLED"); v == "true" || v == "1" {
		cfg.RequestBinEnabled = true
	}
	if v := os.Getenv("WHEREIS_HA_READ_TOKEN"); v != "" {
		cfg.HAReadToken = v
	}
	if v := os.Getenv("WHEREIS_UPDATE_ENABLED"); v != "" {
		cfg.UpdateEnabled = parseBool(v)
	}
}
