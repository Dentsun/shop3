// Package config reads the shop's settings from SHOP3_ environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	defaultDatabaseURL  = "postgres://shop3:shop3@localhost:5434/shop3?sslmode=disable" //nolint:gosec // local development default, matches Compose
	defaultHTTPPort     = 8082
	defaultMerchantID   = "SHOP30000000001"
	defaultAcquirerKey  = "dev-acquirer-key-not-a-secret-0000" //nolint:gosec // local development default; env.example and the e2e test use it
	maxMerchantIDLen    = 15                                   // ISO 8583 field 42
	defaultShipDelay    = 10 * time.Second
	maxShipDelay        = 24 * time.Hour
	defaultPublicURL    = "http://localhost:8082"
	defaultMerchantName = "Shop3"
	defaultMCC          = "5651" // clothing stores
	defaultRateLimit    = 60     // per page session a minute; an address gets addressLimitFactor times as many (ADR 0040)
	maxRateLimit        = 100_000
	hostedPurgeEvery    = 10 * time.Minute
	maxPurgeMinutes     = 24 * 60
	defaultLogRange     = 100
	maxLogRange         = 100_000
	defaultMaxGasGwei   = 5
	gasCapCeilingGwei   = 10_000
	maxMerchantNameLen  = 100
	minPageKeyLen       = 32
	// The development values env.example and Compose carry; a hosted start refuses each (ADR 0040).
	devPageKey  = "dev-page-key-not-a-secret-0000-0000" //nolint:gosec // local development value, not a secret
	devAdminKey = "dev-admin-key-not-a-secret-0000"     //nolint:gosec // local development value, not a secret
	devDBLogin  = "shop3:shop3"                         //nolint:gosec // the development database's user and password
	// The local chain's deterministic addresses (ADR 0016): MockUSDC is the first transaction of Anvil account 0, and
	// the shop wallet is Anvil account 3.
	defaultMockUSDC   = "0x5FbDB2315678afecb367f032d93F642f64180aa3"
	defaultShopWallet = "0x90F79bf6EB2c4f870365E785982E1f101E93b906" //nolint:gosec // a public Anvil address, not a credential
	// ShopNFT is the shop wallet's first deployment on a fresh Anvil (ADR 0016).
	defaultShopNFT = "0x057ef64E23666F000b34aE31332854aCBd1c8544" //nolint:gosec // a public Anvil address, not a credential
	// publishedAnvilKey is Anvil's published account 3 key, which Compose passes; a hosted start refuses it (ADR 0045).
	publishedAnvilKey  = "0x7c852118294e51e653712a81e05800f419141751be58f605c371e15141b007a6" //nolint:gosec // published in Foundry's docs, not a secret
	placeholder        = "REPLACE_ME"
	defaultNFTPerPayer = 3
	defaultNFTPerDay   = 50
	maxNFTLimit        = 10_000
)

// merchantIDPattern is the acquirer contract's MerchantId: no leading or trailing space.
var merchantIDPattern = regexp.MustCompile(`^\S(.*\S)?$`)

var mccPattern = regexp.MustCompile(`^[0-9]{4}$`)

var addressPattern = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

var walletKeyPattern = regexp.MustCompile(`^(0x)?[0-9a-fA-F]{64}$`)

// Config holds the validated settings. Its print forms leave out DatabaseURL, which carries a password,
// APIKeys, AcquirerAPIKey, AcquirerURL, AcquirerBrowserURL, AdminKey, WalletKey and PageKey.
type Config struct {
	DatabaseURL string
	HTTPPort    int
	// APIKeys are the bearer keys the checkout routes accept. Empty means the routes are open.
	APIKeys []string
	// MerchantID is the shop's identity as a card merchant.
	MerchantID string
	// Acquirer is "mock" or "network-sim"; checkout sessions publish it as the payment provider.
	Acquirer string
	// AcquirerAPIKey is the shop's merchant API key at the acquirer: the built-in mock accepts it, and the network-sim
	// adapter sends it.
	AcquirerAPIKey string
	// AcquirerURL is network-sim's base URL, without a trailing slash and stopping before /v1/acquirer. Only network-sim
	// uses it, so it is required then and ignored for the mock. It is never printed.
	AcquirerURL string
	// AcquirerBrowserURL is where the Bag page's script sends the card in network-sim mode, because the browser may
	// reach network-sim by another name than the shop does (ADR 0038). It defaults to AcquirerURL and is empty for the
	// mock, which the browser reaches on the shop's own origin. It is never printed.
	AcquirerBrowserURL string
	// ShipDelay is how long a paid goods order waits before the reconciler ships it.
	ShipDelay time.Duration
	// AdminKey is the bearer key the ship route needs. Empty means the route answers 401 to everyone.
	AdminKey string
	// PublicURL is the shop's address as a payer sees it, without a trailing slash; order permalinks start with it.
	PublicURL string
	// MerchantName and MCC (the four-digit merchant category code) are published by GET /v1/merchant.
	MerchantName string
	MCC          string
	// ChainRPCURL is the chain's JSON-RPC endpoint. Empty leaves the NFT purchase route out. It may carry an API key.
	ChainRPCURL string
	// ChainLogRange is the most blocks one eth_getLogs call spans: public nodes refuse wide ranges (Base's allows 200).
	ChainLogRange uint64
	// MaxGasGwei is the highest gas price, in whole gwei, the shop wallet pays; above it a payment waits (ADR 0047).
	MaxGasGwei uint64
	// TokenAddress is the USDC contract the shop is paid in, and WalletAddress the shop's own wallet that receives it.
	TokenAddress  string
	WalletAddress string
	// NFTAddress is the ShopNFT contract the shop mints from.
	NFTAddress string
	// WalletKey is the private key of WalletAddress: 64 hex digits, with or without 0x. It signs the settlement and
	// mint transactions, so it is required when ChainRPCURL is set and is never printed or echoed in an error.
	WalletKey string
	// PageKey signs the page-session cookie (ADR 0037): at least 32 bytes, required, and never printed.
	PageKey string
	// Env is "local" (the default, which keeps every development default) or "hosted", which refuses them (ADR 0040).
	Env string
	// RateLimitPerMinute is the page-session cap on the Bag routes and the unit of the address cap; 0 turns both off.
	RateLimitPerMinute int
	// TrustProxy makes the rightmost X-Forwarded-For entry the client address. Set it only behind a proxy that appends it.
	TrustProxy bool
	// PurgeEvery is how often expired sessions and old idempotency rows are deleted; 0 is off. It defaults to ten
	// minutes when hosted and off locally.
	PurgeEvery time.Duration
	// NFTLimitPerAddress and NFTLimitPerDay cap NFT sales per payer and in total each UTC day (ADR 0045).
	NFTLimitPerAddress int
	NFTLimitPerDay     int
}

// Load reads and validates the environment. Errors name the variable and never echo the database URL or a key.
func Load() (Config, error) {
	cfg := Config{
		Env: envOr("SHOP3_ENV", "local"), RateLimitPerMinute: defaultRateLimit,
		DatabaseURL: envOr("SHOP3_DATABASE_URL", defaultDatabaseURL), HTTPPort: defaultHTTPPort,
		MerchantID: envOr("SHOP3_MERCHANT_ID", defaultMerchantID), Acquirer: envOr("SHOP3_ACQUIRER", "mock"),
		AcquirerAPIKey: envOr("SHOP3_ACQUIRER_API_KEY", defaultAcquirerKey),
		ShipDelay:      defaultShipDelay, AdminKey: os.Getenv("SHOP3_ADMIN_KEY"),
		MerchantName: envOr("SHOP3_MERCHANT_NAME", defaultMerchantName), MCC: envOr("SHOP3_MCC", defaultMCC),
		ChainRPCURL: os.Getenv("SHOP3_CHAIN_RPC_URL"), TokenAddress: envOr("SHOP3_TOKEN_ADDRESS", defaultMockUSDC),
		WalletAddress: envOr("SHOP3_WALLET_ADDRESS", defaultShopWallet), NFTAddress: envOr("SHOP3_NFT_ADDRESS", defaultShopNFT),
		WalletKey: os.Getenv("SHOP3_WALLET_KEY"), PageKey: os.Getenv("SHOP3_PAGE_KEY"),
	}
	if cfg.Env != "local" && cfg.Env != "hosted" {
		return Config{}, errors.New("SHOP3_ENV must be local or hosted")
	}
	if cfg.Env == "hosted" {
		if err := refusePlaceholders(); err != nil {
			return Config{}, err
		}
	}
	if len(cfg.PageKey) < minPageKeyLen {
		return Config{}, fmt.Errorf("SHOP3_PAGE_KEY is required: at least %d characters (see env.example)", minPageKeyLen)
	}
	for _, key := range strings.Split(os.Getenv("SHOP3_API_KEYS"), ",") {
		if key = strings.TrimSpace(key); key != "" {
			cfg.APIKeys = append(cfg.APIKeys, key)
		}
	}
	if len(cfg.MerchantID) > maxMerchantIDLen || !merchantIDPattern.MatchString(cfg.MerchantID) {
		return Config{}, fmt.Errorf("SHOP3_MERCHANT_ID must be 1 to %d characters with no leading or trailing space", maxMerchantIDLen)
	}
	cfg.MerchantName = strings.TrimSpace(cfg.MerchantName)
	if name := cfg.MerchantName; name == "" || utf8.RuneCountInString(name) > maxMerchantNameLen || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return Config{}, fmt.Errorf("SHOP3_MERCHANT_NAME must be 1 to %d characters with no control characters", maxMerchantNameLen)
	}
	if !mccPattern.MatchString(cfg.MCC) {
		return Config{}, errors.New("SHOP3_MCC must be four digits")
	}
	for name, addr := range map[string]string{"SHOP3_TOKEN_ADDRESS": cfg.TokenAddress, "SHOP3_WALLET_ADDRESS": cfg.WalletAddress, "SHOP3_NFT_ADDRESS": cfg.NFTAddress} {
		if !addressPattern.MatchString(addr) {
			return Config{}, fmt.Errorf("%s must be a 0x address of 40 hex digits", name)
		}
	}
	if u, err := url.Parse(cfg.ChainRPCURL); cfg.ChainRPCURL != "" && (err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "") {
		return Config{}, errors.New("SHOP3_CHAIN_RPC_URL must be an http:// or https:// URL with a host")
	}
	if cfg.ChainRPCURL != "" && !walletKeyPattern.MatchString(cfg.WalletKey) {
		return Config{}, errors.New("SHOP3_WALLET_KEY is required with SHOP3_CHAIN_RPC_URL and must be 64 hex digits")
	}
	if cfg.Acquirer != "mock" && cfg.Acquirer != "network-sim" {
		return Config{}, fmt.Errorf("SHOP3_ACQUIRER must be mock or network-sim, got %q", cfg.Acquirer)
	}

	if raw := os.Getenv("SHOP3_HTTP_PORT"); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return Config{}, fmt.Errorf("SHOP3_HTTP_PORT must be a port from 1 to 65535, got %q", raw)
		}
		cfg.HTTPPort = port
	}

	cfg.ChainLogRange = defaultLogRange
	if raw := os.Getenv("SHOP3_CHAIN_LOG_RANGE"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n < 1 || n > maxLogRange {
			return Config{}, fmt.Errorf("SHOP3_CHAIN_LOG_RANGE must be a block count from 1 to %d, got %q", maxLogRange, raw)
		}
		cfg.ChainLogRange = n
	}
	cfg.MaxGasGwei = defaultMaxGasGwei
	if raw := os.Getenv("SHOP3_MAX_GAS_GWEI"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n < 1 || n > gasCapCeilingGwei {
			return Config{}, fmt.Errorf("SHOP3_MAX_GAS_GWEI must be whole gwei from 1 to %d, got %q", gasCapCeilingGwei, raw)
		}
		cfg.MaxGasGwei = n
	}

	if raw := os.Getenv("SHOP3_SHIP_DELAY"); raw != "" {
		secs, err := strconv.Atoi(raw)
		if err != nil || secs < 0 || time.Duration(secs)*time.Second > maxShipDelay {
			return Config{}, fmt.Errorf("SHOP3_SHIP_DELAY must be whole seconds from 0 to %d, got %q", int(maxShipDelay/time.Second), raw)
		}
		cfg.ShipDelay = time.Duration(secs) * time.Second
	}

	publicURL, err := parseBaseURL("SHOP3_PUBLIC_URL", envOr("SHOP3_PUBLIC_URL", defaultPublicURL))
	if err != nil {
		return Config{}, err
	}
	cfg.PublicURL = publicURL

	if cfg.Acquirer == "network-sim" {
		if cfg.AcquirerURL, err = parseBaseURL("SHOP3_ACQUIRER_URL", os.Getenv("SHOP3_ACQUIRER_URL")); err != nil {
			return Config{}, err
		}
		cfg.AcquirerBrowserURL = cfg.AcquirerURL
		if raw := os.Getenv("SHOP3_ACQUIRER_BROWSER_URL"); raw != "" {
			if cfg.AcquirerBrowserURL, err = parseBaseURL("SHOP3_ACQUIRER_BROWSER_URL", raw); err != nil {
				return Config{}, err
			}
		}
	}

	if u, err := url.Parse(cfg.DatabaseURL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return Config{}, fmt.Errorf("SHOP3_DATABASE_URL must be a postgres:// or postgresql:// URL")
	}

	if raw := os.Getenv("SHOP3_RATE_LIMIT_PER_MINUTE"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > maxRateLimit {
			return Config{}, fmt.Errorf("SHOP3_RATE_LIMIT_PER_MINUTE must be a whole number from 0 (off) to %d, got %q", maxRateLimit, raw)
		}
		cfg.RateLimitPerMinute = n
	}
	switch raw := os.Getenv("SHOP3_TRUST_PROXY"); raw {
	case "", "0":
	case "1":
		cfg.TrustProxy = true
	default:
		return Config{}, fmt.Errorf("SHOP3_TRUST_PROXY must be 1 or 0, got %q", raw)
	}
	if cfg.Env == "hosted" {
		cfg.PurgeEvery = hostedPurgeEvery
	}
	if raw := os.Getenv("SHOP3_PURGE_EVERY_MINUTES"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > maxPurgeMinutes {
			return Config{}, fmt.Errorf("SHOP3_PURGE_EVERY_MINUTES must be whole minutes from 0 (off) to %d, got %q", maxPurgeMinutes, raw)
		}
		cfg.PurgeEvery = time.Duration(n) * time.Minute
	}
	cfg.NFTLimitPerAddress, cfg.NFTLimitPerDay = defaultNFTPerPayer, defaultNFTPerDay
	for name, limit := range map[string]*int{"SHOP3_NFT_LIMIT_PER_ADDRESS": &cfg.NFTLimitPerAddress, "SHOP3_NFT_LIMIT_PER_DAY": &cfg.NFTLimitPerDay} {
		if raw := os.Getenv(name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > maxNFTLimit {
				return Config{}, fmt.Errorf("%s must be a whole number from 1 to %d, got %q", name, maxNFTLimit, raw)
			}
			*limit = n
		}
	}

	if cfg.Env == "hosted" {
		if err := cfg.checkHosted(); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

// checkHosted refuses what only a development run may use. Each error names the variable and never its value.
func (c Config) checkHosted() error {
	secure := func(name, raw string) error {
		if !strings.HasPrefix(raw, "https://") {
			return fmt.Errorf("%s must be an https:// URL when SHOP3_ENV=hosted", name)
		}
		return nil
	}
	u, _ := url.Parse(c.DatabaseURL) // Load has checked it parses
	if pw, _ := u.User.Password(); u.User.Username()+":"+pw == devDBLogin {
		return errors.New("SHOP3_DATABASE_URL must not use the development database login when SHOP3_ENV=hosted")
	}
	for _, check := range []error{
		secure("SHOP3_PUBLIC_URL", c.PublicURL),
		devValue("SHOP3_PAGE_KEY", c.PageKey, devPageKey),
		devValue("SHOP3_ACQUIRER_API_KEY", c.AcquirerAPIKey, defaultAcquirerKey),
		required("SHOP3_API_KEYS", len(c.APIKeys) > 0),
		required("SHOP3_ADMIN_KEY", c.AdminKey != ""),
		devValue("SHOP3_ADMIN_KEY", c.AdminKey, devAdminKey),
	} {
		if check != nil {
			return check
		}
	}
	if c.Acquirer != "network-sim" {
		return errors.New("SHOP3_ACQUIRER must be network-sim when SHOP3_ENV=hosted: the built-in mock is for local runs")
	}
	if err := secure("SHOP3_ACQUIRER_URL", c.AcquirerURL); err != nil {
		return err
	}
	if err := secure("SHOP3_ACQUIRER_BROWSER_URL", c.AcquirerBrowserURL); err != nil {
		return err
	}
	if c.ChainRPCURL == "" { // the NFT route is off, so no chain setting is used
		return nil
	}
	if err := secure("SHOP3_CHAIN_RPC_URL", c.ChainRPCURL); err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimPrefix(c.WalletKey, "0x"), publishedAnvilKey[2:]) {
		return errors.New("SHOP3_WALLET_KEY must not be Anvil's published key when SHOP3_ENV=hosted")
	}
	for _, addr := range []struct{ name, got, local string }{
		{"SHOP3_TOKEN_ADDRESS", c.TokenAddress, defaultMockUSDC},
		{"SHOP3_WALLET_ADDRESS", c.WalletAddress, defaultShopWallet},
		{"SHOP3_NFT_ADDRESS", c.NFTAddress, defaultShopNFT},
	} {
		if strings.EqualFold(addr.got, addr.local) {
			return fmt.Errorf("%s must be set, and not to the local chain's address, when SHOP3_ENV=hosted with SHOP3_CHAIN_RPC_URL", addr.name)
		}
	}
	return nil
}

// refusePlaceholders refuses any SHOP3_ variable that still holds a deploy placeholder, naming the first in order.
func refusePlaceholders() error {
	var names []string
	for _, kv := range os.Environ() {
		if name, value, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "SHOP3_") && strings.Contains(value, placeholder) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return fmt.Errorf("%s is still a deploy placeholder; set it when SHOP3_ENV=hosted", names[0])
}

func required(name string, set bool) error {
	if !set {
		return fmt.Errorf("%s is required when SHOP3_ENV=hosted", name)
	}
	return nil
}

func devValue(name, got, dev string) error {
	if got == dev {
		return fmt.Errorf("%s must not be the development value when SHOP3_ENV=hosted", name)
	}
	return nil
}

func parseBaseURL(name, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%s must be an http:// or https:// URL with a host and no credentials, query or fragment", name)
	}
	return strings.TrimRight(raw, "/"), nil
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
