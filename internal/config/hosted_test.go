package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// hostedEnv sets a complete hosted environment. Every value is a throwaway, none is a dev default.
func hostedEnv(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{ //nolint:gosec // throwaway test values
		"SHOP3_ENV":                  "hosted",
		"SHOP3_PUBLIC_URL":           "https://shop.example",
		"SHOP3_DATABASE_URL":         "postgres://app:hosted-db-secret@db.internal:5432/shop3",
		"SHOP3_PAGE_KEY":             "hosted-test-page-key-not-a-secret-0000",
		"SHOP3_ACQUIRER":             "network-sim",
		"SHOP3_ACQUIRER_URL":         "https://sim.example",
		"SHOP3_ACQUIRER_BROWSER_URL": "https://sim.example",
		"SHOP3_ACQUIRER_API_KEY":     "hosted-test-acquirer-key-not-a-secret",
		"SHOP3_API_KEYS":             "hosted-test-api-key-one,hosted-test-api-key-two",
		"SHOP3_ADMIN_KEY":            "hosted-test-admin-key-not-a-secret",
		"SHOP3_TRUST_PROXY":          "",
		"SHOP3_PURGE_EVERY_MINUTES":  "",
	} {
		t.Setenv(name, value)
	}
}

func TestConfig_HostedStartsWithAFullEnvironment(t *testing.T) {
	hostedEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != "hosted" || cfg.PurgeEvery != 10*time.Minute || cfg.TrustProxy {
		t.Fatalf("env %q, purge every %v, trust proxy %v", cfg.Env, cfg.PurgeEvery, cfg.TrustProxy)
	}
}

func TestConfig_HostedRefusesDevDefaults(t *testing.T) {
	tests := map[string]string{ //nolint:gosec // the development login, a test value
		"SHOP3_PAGE_KEY":         devPageKey,
		"SHOP3_ACQUIRER_API_KEY": defaultAcquirerKey,
		"SHOP3_ADMIN_KEY":        devAdminKey,
		"SHOP3_DATABASE_URL":     "postgres://shop3:shop3@postgres:5432/shop3?sslmode=disable",
	}
	for name, dev := range tests {
		t.Run(name, func(t *testing.T) {
			hostedEnv(t)
			t.Setenv(name, dev)
			assertNamesNotValue(t, name, dev)
		})
	}
	t.Run("an unset acquirer key is the dev default", func(t *testing.T) {
		hostedEnv(t)
		t.Setenv("SHOP3_ACQUIRER_API_KEY", "")
		assertNamesNotValue(t, "SHOP3_ACQUIRER_API_KEY", defaultAcquirerKey)
	})
	t.Run("an unset database URL is the dev default", func(t *testing.T) {
		hostedEnv(t)
		t.Setenv("SHOP3_DATABASE_URL", "")
		assertNamesNotValue(t, "SHOP3_DATABASE_URL", defaultDatabaseURL)
	})
}

func TestConfig_HostedRefusesHttpPublicURL(t *testing.T) {
	for _, bad := range []string{"http://shop.example", ""} { // unset is the http://localhost default
		t.Run(bad, func(t *testing.T) {
			hostedEnv(t)
			t.Setenv("SHOP3_PUBLIC_URL", bad)
			assertNamesNotValue(t, "SHOP3_PUBLIC_URL", "shop.example")
		})
	}
	for _, name := range []string{"SHOP3_ACQUIRER_URL", "SHOP3_ACQUIRER_BROWSER_URL"} {
		t.Run(name, func(t *testing.T) {
			hostedEnv(t)
			t.Setenv(name, "http://sim.example")
			assertNamesNotValue(t, name, "sim.example")
		})
	}
	t.Run("an unset browser URL follows the https acquirer URL", func(t *testing.T) {
		hostedEnv(t)
		t.Setenv("SHOP3_ACQUIRER_BROWSER_URL", "")
		if cfg, err := Load(); err != nil || cfg.AcquirerBrowserURL != "https://sim.example" {
			t.Fatalf("%q %v", cfg.AcquirerBrowserURL, err)
		}
	})
	t.Run("an unset browser URL follows an http acquirer URL and is refused", func(t *testing.T) {
		hostedEnv(t)
		t.Setenv("SHOP3_ACQUIRER_BROWSER_URL", "")
		t.Setenv("SHOP3_ACQUIRER_URL", "http://sim.example")
		assertNamesNotValue(t, "SHOP3_ACQUIRER_URL", "sim.example")
	})
}

func TestConfig_HostedRefusesMockAcquirer(t *testing.T) {
	hostedEnv(t)
	t.Setenv("SHOP3_ACQUIRER", "mock")
	assertNamesNotValue(t, "SHOP3_ACQUIRER", "")
}

func TestConfig_HostedRequiresSecrets(t *testing.T) {
	for _, name := range []string{"SHOP3_PAGE_KEY", "SHOP3_API_KEYS", "SHOP3_ADMIN_KEY"} {
		t.Run(name, func(t *testing.T) {
			hostedEnv(t)
			t.Setenv(name, "")
			assertNamesNotValue(t, name, "")
		})
	}
}

func TestConfig_LocalKeepsDevDefaults(t *testing.T) {
	for name, value := range map[string]string{ //nolint:gosec // throwaway test values
		"SHOP3_ENV": "", "SHOP3_PAGE_KEY": devPageKey, "SHOP3_ACQUIRER_API_KEY": "", "SHOP3_ADMIN_KEY": devAdminKey,
		"SHOP3_API_KEYS": "", "SHOP3_DATABASE_URL": "", "SHOP3_PUBLIC_URL": "", "SHOP3_ACQUIRER": "",
		"SHOP3_RATE_LIMIT_PER_MINUTE": "", "SHOP3_TRUST_PROXY": "", "SHOP3_PURGE_EVERY_MINUTES": "",
	} {
		t.Setenv(name, value)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != "local" || cfg.PurgeEvery != 0 || cfg.RateLimitPerMinute != 60 || cfg.TrustProxy {
		t.Fatalf("env %q, purge %v, limit %d, trust proxy %v", cfg.Env, cfg.PurgeEvery, cfg.RateLimitPerMinute, cfg.TrustProxy)
	}
}

func TestConfig_EnvIsLocalOrHosted(t *testing.T) {
	t.Setenv("SHOP3_ENV", "staging")
	assertNamesNotValue(t, "SHOP3_ENV", "staging")
	t.Setenv("SHOP3_ENV", "local")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestConfig_RateLimitTrustProxyAndPurgeVariables(t *testing.T) {
	t.Setenv("SHOP3_RATE_LIMIT_PER_MINUTE", "120")
	t.Setenv("SHOP3_TRUST_PROXY", "1")
	t.Setenv("SHOP3_PURGE_EVERY_MINUTES", "5")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RateLimitPerMinute != 120 || !cfg.TrustProxy || cfg.PurgeEvery != 5*time.Minute {
		t.Fatalf("limit %d, trust proxy %v, purge %v", cfg.RateLimitPerMinute, cfg.TrustProxy, cfg.PurgeEvery)
	}
	for name, bads := range map[string][]string{
		"SHOP3_RATE_LIMIT_PER_MINUTE": {"-1", "x", "1.5", "100001"},
		"SHOP3_TRUST_PROXY":           {"yes", "2", "true"},
		"SHOP3_PURGE_EVERY_MINUTES":   {"-1", "x", "1441"},
	} {
		for _, bad := range bads {
			t.Run(name+"="+bad, func(t *testing.T) {
				t.Setenv(name, bad)
				assertNamesNotValue(t, name, "")
			})
		}
	}
	t.Setenv("SHOP3_RATE_LIMIT_PER_MINUTE", "0")
	t.Setenv("SHOP3_TRUST_PROXY", "0")
	if cfg, err = Load(); err != nil || cfg.RateLimitPerMinute != 0 || cfg.TrustProxy {
		t.Fatalf("0 turns each off: %+v %v", cfg.RateLimitPerMinute, err)
	}
}

func TestConfig_NeverPrintsHostedFields(t *testing.T) {
	hostedEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("cfg", "config", cfg)
	for _, out := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), logged.String()} {
		for _, secret := range []string{"hosted-db-secret", "hosted-test-"} {
			if strings.Contains(out, secret) {
				t.Fatalf("%q leaked: %s", secret, out)
			}
		}
	}
}

// assertNamesNotValue fails unless Load refuses and its error names the variable and leaves value (when set) out.
func assertNamesNotValue(t *testing.T, name, value string) {
	t.Helper()
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), name) || (value != "" && strings.Contains(err.Error(), value)) {
		t.Fatalf("want an error naming %s without its value, got %v", name, err)
	}
}
