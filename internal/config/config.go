// Package config reads the shop's settings from SHOP3_ environment variables.
package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
)

const (
	defaultDatabaseURL = "postgres://shop3:shop3@localhost:5434/shop3?sslmode=disable" //nolint:gosec // local development default, matches Compose
	defaultHTTPPort    = 8082
)

// Config holds the validated settings. Its print forms leave out DatabaseURL, which carries a password.
type Config struct {
	DatabaseURL string
	HTTPPort    int
}

// Load reads and validates the environment. Errors name the variable and never echo the database URL.
func Load() (Config, error) {
	cfg := Config{DatabaseURL: envOr("SHOP3_DATABASE_URL", defaultDatabaseURL), HTTPPort: defaultHTTPPort}

	if raw := os.Getenv("SHOP3_HTTP_PORT"); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return Config{}, fmt.Errorf("SHOP3_HTTP_PORT must be a port from 1 to 65535, got %q", raw)
		}
		cfg.HTTPPort = port
	}

	if u, err := url.Parse(cfg.DatabaseURL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return Config{}, fmt.Errorf("SHOP3_DATABASE_URL must be a postgres:// or postgresql:// URL")
	}
	return cfg, nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func (c Config) String() string { return fmt.Sprintf("config{http_port: %d}", c.HTTPPort) }

// GoString makes %#v safe too.
func (c Config) GoString() string { return c.String() }

// LogValue keeps the URL out of slog output.
func (c Config) LogValue() slog.Value { return slog.GroupValue(slog.Int("http_port", c.HTTPPort)) }
