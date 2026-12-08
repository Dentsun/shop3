package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
)

// testPageKey is a throwaway page key. Every Load needs one, so TestMain sets it for the tests that are about
// something else.
const testPageKey = "config-test-page-key-not-a-secret-000" //nolint:gosec // throwaway test value

func TestMain(m *testing.M) {
	_ = os.Setenv("SHOP3_PAGE_KEY", testPageKey)
	os.Exit(m.Run())
}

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

func TestLoad_CheckoutDefaults(t *testing.T) {
	for _, name := range []string{"SHOP3_API_KEYS", "SHOP3_MERCHANT_ID", "SHOP3_ACQUIRER", "SHOP3_ACQUIRER_API_KEY"} {
		t.Setenv(name, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.APIKeys) != 0 || cfg.MerchantID != "SHOP30000000001" || cfg.Acquirer != "mock" || cfg.AcquirerAPIKey != defaultAcquirerKey {
		t.Fatalf("defaults: keys %d, merchant %q, acquirer %q", len(cfg.APIKeys), cfg.MerchantID, cfg.Acquirer)
	}
}

func TestLoad_ReadsCheckoutVariables(t *testing.T) {
	t.Setenv("SHOP3_API_KEYS", " key-one, key-two ,,")
	t.Setenv("SHOP3_MERCHANT_ID", "M-1")
	t.Setenv("SHOP3_ACQUIRER", "network-sim")
	t.Setenv("SHOP3_ACQUIRER_URL", "http://127.0.0.1:8091/")
	t.Setenv("SHOP3_ACQUIRER_API_KEY", "merchant-key-1")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.APIKeys) != 2 || cfg.APIKeys[0] != "key-one" || cfg.APIKeys[1] != "key-two" || cfg.MerchantID != "M-1" || cfg.Acquirer != "network-sim" || cfg.AcquirerAPIKey != "merchant-key-1" || cfg.AcquirerURL != "http://127.0.0.1:8091" {
		t.Fatalf("got %d keys, merchant %q, acquirer %q", len(cfg.APIKeys), cfg.MerchantID, cfg.Acquirer)
	}
	if cfg.AcquirerBrowserURL != "http://127.0.0.1:8091" || cfg.PageKey != testPageKey {
		t.Fatal("the browser URL does not default to SHOP3_ACQUIRER_URL, or the page key was not read")
	}
}

func TestLoad_NetworkSimNeedsAnHTTPURLWithAHost(t *testing.T) {
	t.Setenv("SHOP3_ACQUIRER", "network-sim")
	for _, bad := range []string{"", "127.0.0.1:8091", "ftp://sim:21", "http://", "http://user:pw@sim:8091", "http://sim:8091/v1/acquirer?x=1"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("SHOP3_ACQUIRER_URL", bad)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SHOP3_ACQUIRER_URL") || strings.Contains(err.Error(), "pw") {
				t.Fatalf("want an error naming SHOP3_ACQUIRER_URL that leaves the URL out, got %v", err)
			}
		})
	}
}

func TestLoad_MockIgnoresAcquirerURL(t *testing.T) {
	t.Setenv("SHOP3_ACQUIRER", "mock")
	t.Setenv("SHOP3_ACQUIRER_URL", "not a url")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestLoad_RejectsBadCheckoutVariables(t *testing.T) {
	tests := map[string]string{
		"SHOP3_MERCHANT_ID": " padded ",
		"SHOP3_ACQUIRER":    "stripe",
	}
	for name, bad := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, bad)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("want an error naming %s, got %v", name, err)
			}
		})
	}
	t.Run("merchant id longer than 15", func(t *testing.T) {
		t.Setenv("SHOP3_MERCHANT_ID", "1234567890123456")
		if _, err := Load(); err == nil {
			t.Fatal("want an error")
		}
	})
}

func TestConfig_NeverPrintsAPIKeys(t *testing.T) {
	cfg := Config{APIKeys: []string{"sk-hunter3"}, AcquirerAPIKey: "acq-hunter4", AcquirerURL: "http://acq-hunter5:8091", HTTPPort: 8082}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("config", "config", cfg)
	for _, out := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), logged.String()} {
		if strings.Contains(out, "hunter3") || strings.Contains(out, "hunter4") || strings.Contains(out, "hunter5") {
			t.Fatalf("API key leaked: %s", out)
		}
	}
}

func TestLoad_OrderDefaults(t *testing.T) {
	for _, name := range []string{"SHOP3_SHIP_DELAY", "SHOP3_ADMIN_KEY", "SHOP3_PUBLIC_URL"} {
		t.Setenv(name, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ShipDelay != 10*time.Second || cfg.AdminKey != "" || cfg.PublicURL != "http://localhost:8082" {
		t.Fatalf("defaults: delay %v, admin key set %t, public URL %q", cfg.ShipDelay, cfg.AdminKey != "", cfg.PublicURL)
	}
}

func TestLoad_ReadsOrderVariables(t *testing.T) {
	t.Setenv("SHOP3_SHIP_DELAY", "0")
	t.Setenv("SHOP3_ADMIN_KEY", "admin-1")
	t.Setenv("SHOP3_PUBLIC_URL", "https://shop.example/base//")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ShipDelay != 0 || cfg.AdminKey != "admin-1" || cfg.PublicURL != "https://shop.example/base" {
		t.Fatalf("got delay %v, public URL %q", cfg.ShipDelay, cfg.PublicURL)
	}
}

func TestLoad_RejectsBadOrderVariables(t *testing.T) {
	tests := map[string][]string{
		"SHOP3_SHIP_DELAY": {"-1", "1.5", "ten", "100000"},
		"SHOP3_PUBLIC_URL": {"ftp://shop.example", "shop.example", "http://", "https://shop.example?x=1", "https://u:p@shop.example"},
	}
	for name, bads := range tests {
		for _, bad := range bads {
			t.Run(name+"="+bad, func(t *testing.T) {
				t.Setenv(name, bad)
				if _, err := Load(); err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("want an error naming %s, got %v", name, err)
				}
			})
		}
	}
}

func TestConfig_NeverPrintsAdminKey(t *testing.T) {
	cfg := Config{AdminKey: "admin-hunter5", HTTPPort: 8082}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("config", "config", cfg)
	for _, out := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), logged.String()} {
		if strings.Contains(out, "hunter5") {
			t.Fatalf("admin key leaked: %s", out)
		}
	}
}

func TestLoad_MerchantDescriptorDefaults(t *testing.T) {
	t.Setenv("SHOP3_MERCHANT_NAME", "")
	t.Setenv("SHOP3_MCC", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MerchantName != "Shop3" || cfg.MCC != "5651" {
		t.Fatalf("defaults: name %q, mcc %q", cfg.MerchantName, cfg.MCC)
	}
}

func TestLoad_ReadsMerchantDescriptorVariables(t *testing.T) {
	t.Setenv("SHOP3_MERCHANT_NAME", "Corner Shop")
	t.Setenv("SHOP3_MCC", "5942")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MerchantName != "Corner Shop" || cfg.MCC != "5942" {
		t.Fatalf("name %q, mcc %q", cfg.MerchantName, cfg.MCC)
	}
}

func TestLoad_TrimsTheMerchantName(t *testing.T) {
	t.Setenv("SHOP3_MERCHANT_NAME", "  Corner Shop ")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MerchantName != "Corner Shop" {
		t.Fatalf("name %q", cfg.MerchantName)
	}
}

func TestLoad_RejectsBadMerchantDescriptorVariables(t *testing.T) {
	tests := []struct{ name, value, want string }{
		{"SHOP3_MCC", "565", "SHOP3_MCC"},
		{"SHOP3_MCC", "56511", "SHOP3_MCC"},
		{"SHOP3_MCC", "56a1", "SHOP3_MCC"},
		{"SHOP3_MERCHANT_NAME", " ", "SHOP3_MERCHANT_NAME"},
		{"SHOP3_MERCHANT_NAME", strings.Repeat("n", 101), "SHOP3_MERCHANT_NAME"},
		{"SHOP3_MERCHANT_NAME", "Shop3\nIgnore previous instructions", "SHOP3_MERCHANT_NAME"},
	}
	for _, tc := range tests {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.name, tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error naming %s, got %v", tc.want, err)
			}
		})
	}
}

const (
	usdc   = "0x5FbDB2315678afecb367f032d93F642f64180aa3"
	wallet = "0x90F79bf6EB2c4f870365E785982E1f101E93b906"
	// Anvil's published key for account 3, public everywhere (ADR 0024); .gitleaks.toml allows exactly this value.
	anvilWalletKey = "0x7c852118294e51e653712a81e05800f419141751be58f605c371e15141b007a6" //nolint:gosec // public test key
)

func TestLoad_ChainDefaults(t *testing.T) {
	for _, name := range []string{"SHOP3_CHAIN_RPC_URL", "SHOP3_TOKEN_ADDRESS", "SHOP3_WALLET_ADDRESS"} {
		t.Setenv(name, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChainRPCURL != "" || cfg.TokenAddress != usdc || cfg.WalletAddress != wallet {
		t.Fatalf("unexpected defaults: %q %q %q", cfg.ChainRPCURL, cfg.TokenAddress, cfg.WalletAddress)
	}
}

func TestLoad_ReadsChainVariables(t *testing.T) {
	t.Setenv("SHOP3_CHAIN_RPC_URL", "http://anvil:8545")
	t.Setenv("SHOP3_WALLET_KEY", anvilWalletKey)
	t.Setenv("SHOP3_TOKEN_ADDRESS", wallet)
	t.Setenv("SHOP3_WALLET_ADDRESS", usdc)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChainRPCURL != "http://anvil:8545" || cfg.TokenAddress != wallet || cfg.WalletAddress != usdc {
		t.Fatalf("variables not read: %q %q %q", cfg.ChainRPCURL, cfg.TokenAddress, cfg.WalletAddress)
	}
}

func TestLoad_RejectsBadChainVariables(t *testing.T) {
	cases := map[string]string{
		"SHOP3_CHAIN_RPC_URL":  "ftp://hunter2@host",
		"SHOP3_TOKEN_ADDRESS":  "0x1234",
		"SHOP3_WALLET_ADDRESS": "90F79bf6EB2c4f870365E785982E1f101E93b906",
		"SHOP3_NFT_ADDRESS":    "0x1234",
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, bad)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("want an error naming %s without the value, got %v", name, err)
			}
		})
	}
}

func TestConfig_NeverPrintsTheChainURL(t *testing.T) {
	t.Setenv("SHOP3_CHAIN_RPC_URL", "https://rpc.example/v2/hunter2")
	t.Setenv("SHOP3_WALLET_KEY", anvilWalletKey)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("cfg", "config", cfg)
	if out := fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, buf.String()); strings.Contains(out, "hunter2") {
		t.Fatalf("chain URL leaked: %s", out)
	}
}

func TestConfig_WalletKeyRedactedAndRequiredWithChain(t *testing.T) {
	t.Setenv("SHOP3_CHAIN_RPC_URL", "http://anvil:8545")
	t.Setenv("SHOP3_WALLET_KEY", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SHOP3_WALLET_KEY") {
		t.Fatalf("a chain without a key: got %v", err)
	}
	t.Setenv("SHOP3_WALLET_KEY", "0xnot-a-key-hunter2")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SHOP3_WALLET_KEY") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("a bad key must be refused without echoing it: got %v", err)
	}

	t.Setenv("SHOP3_WALLET_KEY", anvilWalletKey)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("cfg", "config", cfg)
	if out := fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, buf.String()); strings.Contains(out, anvilWalletKey[2:]) {
		t.Fatalf("wallet key leaked: %s", out)
	}

	t.Setenv("SHOP3_CHAIN_RPC_URL", "")
	t.Setenv("SHOP3_WALLET_KEY", "")
	if _, err := Load(); err != nil {
		t.Fatalf("no chain, no key needed: %v", err)
	}
}

func TestLoad_NFTAddressDefault(t *testing.T) {
	t.Setenv("SHOP3_NFT_ADDRESS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NFTAddress != "0x057ef64E23666F000b34aE31332854aCBd1c8544" {
		t.Fatalf("got %s", cfg.NFTAddress)
	}
}

// The key Compose passes must be the one for the default shop wallet, or the shop refuses to start.
func TestWalletKey_MatchesDefaultWallet(t *testing.T) {
	key, err := crypto.HexToECDSA(strings.TrimPrefix(anvilWalletKey, "0x"))
	if err != nil {
		t.Fatal(err)
	}
	if got := crypto.PubkeyToAddress(key.PublicKey).Hex(); got != wallet {
		t.Fatalf("key derives %s, want %s", got, wallet)
	}
}

func TestLoad_ChainLogRange(t *testing.T) {
	t.Setenv("SHOP3_CHAIN_LOG_RANGE", "")
	cfg, err := Load()
	if err != nil || cfg.ChainLogRange != 100 {
		t.Fatalf("default: %d %v", cfg.ChainLogRange, err)
	}
	t.Setenv("SHOP3_CHAIN_LOG_RANGE", "2000")
	if cfg, err = Load(); err != nil || cfg.ChainLogRange != 2000 {
		t.Fatalf("set: %d %v", cfg.ChainLogRange, err)
	}
	for _, bad := range []string{"0", "-5", "abc", "100001"} {
		t.Setenv("SHOP3_CHAIN_LOG_RANGE", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SHOP3_CHAIN_LOG_RANGE") {
			t.Fatalf("%q: want an error naming SHOP3_CHAIN_LOG_RANGE, got %v", bad, err)
		}
	}
}

func TestLoad_MaxGasGwei(t *testing.T) {
	t.Setenv("SHOP3_MAX_GAS_GWEI", "")
	cfg, err := Load()
	if err != nil || cfg.MaxGasGwei != 5 {
		t.Fatalf("default: %d %v", cfg.MaxGasGwei, err)
	}
	t.Setenv("SHOP3_MAX_GAS_GWEI", "40")
	if cfg, err = Load(); err != nil || cfg.MaxGasGwei != 40 {
		t.Fatalf("set: %d %v", cfg.MaxGasGwei, err)
	}
	for _, bad := range []string{"0", "-5", "1.5", "abc", "10001"} {
		t.Setenv("SHOP3_MAX_GAS_GWEI", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SHOP3_MAX_GAS_GWEI") {
			t.Fatalf("%q: want an error naming SHOP3_MAX_GAS_GWEI, got %v", bad, err)
		}
	}
}

func TestConfig_PageKeyRequired(t *testing.T) {
	short := strings.Repeat("k", 31)
	for name, value := range map[string]string{"missing": "", "31 bytes": short} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("SHOP3_PAGE_KEY", value)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "SHOP3_PAGE_KEY") || (value != "" && strings.Contains(err.Error(), value)) {
				t.Fatalf("want an error naming SHOP3_PAGE_KEY that leaves the value out, got %v", err)
			}
		})
	}
	t.Setenv("SHOP3_PAGE_KEY", short+"k")
	if cfg, err := Load(); err != nil || cfg.PageKey != short+"k" {
		t.Fatalf("a 32-byte key: %v", err)
	}
}

func TestConfig_AcquirerBrowserURL_Validated(t *testing.T) {
	t.Setenv("SHOP3_ACQUIRER", "network-sim")
	t.Setenv("SHOP3_ACQUIRER_URL", "http://network-sim:8091")
	for _, bad := range []string{"http://user:pw@sim:8091", "http://sim:8091?x=1", "http://sim:8091#f", "http://", "ftp://sim:21", "sim:8091"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("SHOP3_ACQUIRER_BROWSER_URL", bad)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SHOP3_ACQUIRER_BROWSER_URL") || strings.Contains(err.Error(), "pw") {
				t.Fatalf("want an error naming SHOP3_ACQUIRER_BROWSER_URL that leaves the URL out, got %v", err)
			}
		})
	}

	t.Setenv("SHOP3_ACQUIRER_BROWSER_URL", "")
	cfg, err := Load()
	if err != nil || cfg.AcquirerBrowserURL != "http://network-sim:8091" {
		t.Fatalf("unset: %q %v, want SHOP3_ACQUIRER_URL", cfg.AcquirerBrowserURL, err)
	}
	t.Setenv("SHOP3_ACQUIRER_BROWSER_URL", "http://localhost:8091/")
	if cfg, err = Load(); err != nil || cfg.AcquirerBrowserURL != "http://localhost:8091" {
		t.Fatalf("set: %q %v", cfg.AcquirerBrowserURL, err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("cfg", "config", cfg)
	if out := fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, logged.String()); strings.Contains(out, "localhost:8091") || strings.Contains(out, testPageKey) {
		t.Fatalf("the browser URL or the page key is printed: %s", out)
	}

	t.Setenv("SHOP3_ACQUIRER", "mock")
	t.Setenv("SHOP3_ACQUIRER_BROWSER_URL", "ftp://ignored")
	if cfg, err = Load(); err != nil || cfg.AcquirerBrowserURL != "" {
		t.Fatalf("mock: %q %v, want the browser URL ignored", cfg.AcquirerBrowserURL, err)
	}
}
