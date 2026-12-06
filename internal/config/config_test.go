package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestLoad_Defaults(t *testing.T) {
	t.Setenv("SHOP3_DATABASE_URL", "")
	t.Setenv("SHOP3_HTTP_PORT", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://shop3:shop3@localhost:5434/shop3?sslmode=disable" || cfg.HTTPPort != 8082 { //nolint:gosec // test value, not a credential
		t.Fatalf("unexpected defaults: port %d", cfg.HTTPPort)
	}
}

func TestLoad_ReadsSHOP3Variables(t *testing.T) {
	t.Setenv("SHOP3_DATABASE_URL", "postgresql://u:p@db:5432/x")
	t.Setenv("SHOP3_HTTP_PORT", "9090")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgresql://u:p@db:5432/x" || cfg.HTTPPort != 9090 { //nolint:gosec // test value, not a credential
		t.Fatalf("variables not read: port %d", cfg.HTTPPort)
	}
}

func TestLoad_RejectsBadHTTPPort(t *testing.T) {
	for _, port := range []string{"abc", "0", "70000"} {
		t.Run(port, func(t *testing.T) {
			t.Setenv("SHOP3_HTTP_PORT", port)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "SHOP3_HTTP_PORT") {
				t.Fatalf("want an error naming SHOP3_HTTP_PORT, got %v", err)
			}
		})
	}
}

func TestLoad_RejectsBadDatabaseURL(t *testing.T) {
	for _, bad := range []string{"mysql://u:hunter2@h/db", "://hunter2", "hunter2"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("SHOP3_DATABASE_URL", bad)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "SHOP3_DATABASE_URL") {
				t.Fatalf("want an error naming SHOP3_DATABASE_URL, got %v", err)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("error echoes the value: %v", err)
			}
		})
	}
}

func TestConfig_NeverPrintsDatabasePassword(t *testing.T) {
	cfg := Config{DatabaseURL: "postgres://shop3:hunter2@db:5432/shop3", HTTPPort: 8082} //nolint:gosec // test value, not a credential
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("config", "config", cfg)
	outputs := []string{
		fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg),
		fmt.Sprintf("%v", &cfg), logged.String(),
	}
	for _, out := range outputs {
		if strings.Contains(out, "hunter2") {
			t.Fatalf("password leaked: %s", out)
		}
	}
}
