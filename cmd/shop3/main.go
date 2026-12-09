// Command shop3 runs the storefront's HTTP server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/db/migrations"
	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/api"
	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/config"
	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/mcp"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/orders"
	"github.com/Dentsun/shop3/internal/purge"
	"github.com/Dentsun/shop3/internal/ratelimit"
	"github.com/Dentsun/shop3/internal/telemetry"
	"github.com/Dentsun/shop3/internal/web"
	"github.com/Dentsun/shop3/internal/x402"
)

const (
	shutdownTimeout          = 25 * time.Second // longer than nftsale.DefaultSettleBudget, so a purchase in flight finishes before the chain and pool close
	telemetryShutdownTimeout = 5 * time.Second
	reconcilerShutdownWait   = 10 * time.Second // after the request drain; the grace period must cover all three timeouts
	reconcileEvery           = 5 * time.Second  // short, so the default ship delay of 10 seconds is not stretched to 40
	startupTimeout           = 30 * time.Second
	addressLimitFactor       = 5 // an address may spend five page sessions' worth a minute
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "shop3:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := telemetry.Setup(ctx, "shop3")
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	// Bounded: with an unreachable collector the final flush can outlast Docker's stop grace.
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), telemetryShutdownTimeout)
		defer cancel()
		_ = shutdownTelemetry(c)
	}()

	// pgxpool.New does not dial; the migration below is the first connection, so a down database fails the start.
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("database pool: invalid SHOP3_DATABASE_URL")
	}
	// The reconcilers use the pool and the chain, so those close only after every reconciler has returned. One that
	// outlasts the wait leaves both open and the process exits anyway: the chain is the record and the next start
	// recovers (ADR 0047).
	reconcileCtx, stopReconcilers := context.WithCancel(ctx)
	loops := reconcilers{}
	var chain *nftsale.EthChain
	defer func() {
		stopReconcilers()
		if running := waitBounded(loops, reconcilerShutdownWait); len(running) > 0 {
			slog.Error("reconcilers still running at shutdown: the chain client and the database pool are left open", "reconcilers", running)
			return
		}
		if chain != nil {
			chain.Close()
		}
		pool.Close()
	}()

	store := catalog.NewStore(pool)
	seeded, err := prepareDatabase(ctx, pool, store)
	if err != nil {
		return err
	}
	slog.Info("catalog seeded", "products", seeded)
	if len(cfg.APIKeys) == 0 {
		slog.Warn("SHOP3_API_KEYS is empty: the checkout routes are open to anyone")
	} else {
		slog.Warn("SHOP3_API_KEYS does not apply to /mcp: create_checkout_session and update_checkout_session there need no key, only the per-address limit")
	}

	if cfg.AdminKey == "" {
		slog.Warn("SHOP3_ADMIN_KEY is empty: the ship and faults routes refuse every request")
	}
	// The browser tokenizes the card (ADR 0038): at the mock on the shop's own origin, or at network-sim.
	acquirerBase := "/mock-acquirer"
	if cfg.Acquirer == "network-sim" {
		acquirerBase = cfg.AcquirerBrowserURL
		if os.Getenv("SHOP3_ACQUIRER_BROWSER_URL") == "" {
			slog.Warn("SHOP3_ACQUIRER_BROWSER_URL is unset: the Bag page sends cards to SHOP3_ACQUIRER_URL")
		}
	}
	acq, mockHandler := newAcquirer(cfg, pool)
	hazards := faults.New() // every test hazard starts off (ADR 0028)
	acq = faults.WrapAcquirer(acq, hazards)
	sessions := checkout.NewService(clock.System{}, cfg.MerchantID, cfg.Acquirer).WithFaults(hazards)
	payments := orders.NewService(pool, clock.System{}, sessions, acq, orders.Config{
		PublicURL: cfg.PublicURL, ShipDelay: cfg.ShipDelay, FingerprintSecret: cfg.AcquirerAPIKey,
	})

	loops.Go("payments", func() { payments.Run(reconcileCtx, reconcileEvery) })
	if cfg.PurgeEvery > 0 {
		loops.Go("purge", func() { purge.New(pool, clock.System{}).Run(reconcileCtx, cfg.PurgeEvery) })
	}
	// One address bucket serves the page routes and /mcp, so a client cannot spend one cap on each (ADR 0040). The
	// state is this process's: one replica only.
	var sessionLimit, addressLimit *ratelimit.Limiter
	if cfg.RateLimitPerMinute > 0 {
		sessionLimit = ratelimit.New(clock.System{}, cfg.RateLimitPerMinute)
		addressLimit = ratelimit.New(clock.System{}, cfg.RateLimitPerMinute*addressLimitFactor)
	}

	merchant := api.MerchantInfo{
		Name: cfg.MerchantName, MerchantID: cfg.MerchantID, MCC: cfg.MCC, PaymentProvider: cfg.Acquirer, PublicURL: cfg.PublicURL,
	}
	var nfts *api.NFTs
	if cfg.ChainRPCURL == "" {
		slog.Warn("SHOP3_CHAIN_RPC_URL is empty: the NFT purchase route is off")
	} else {
		tctx, cancel := context.WithTimeout(ctx, startupTimeout)
		terms, err := x402.LoadTerms(tctx, cfg.ChainRPCURL, common.HexToAddress(cfg.TokenAddress), common.HexToAddress(cfg.WalletAddress))
		cancel()
		if err != nil {
			return err
		}
		if err := checkHostedChainID(cfg.Env == "hosted", terms.ChainID); err != nil {
			return err
		}
		if chain, err = dialChain(ctx, cfg, terms); err != nil {
			return err
		}
		sales := nftsale.NewService(pool, clock.System{}, chain, store, nftsale.Config{
			PublicURL: cfg.PublicURL, PayTo: terms.PayTo, LimitPerPayer: cfg.NFTLimitPerAddress, LimitPerDay: cfg.NFTLimitPerDay,
		})
		loops.Go("nft", func() { sales.Run(reconcileCtx, reconcileEvery) })
		nfts = api.NewNFTs(store, x402.Verifier{Terms: terms, Clock: clock.System{}}, sales, cfg.PublicURL).WithFaults(hazards)
		merchant.X402 = &api.X402Info{Network: terms.Network(), Asset: terms.Asset.Hex(), PayTo: terms.PayTo.Hex(), DeliverTo: true}
		slog.Info("x402 terms loaded", "network", terms.Network(), "token", terms.Name, "version", terms.Version)
	}

	products := faults.WrapCatalog(store, hazards)
	router := api.NewRouter(pool, products, api.NewCheckout(sessions, payments, pool, cfg.APIKeys), api.NewOrders(payments, pool, cfg.AdminKey).WithFaults(hazards),
		mockHandler, api.NewMerchant(merchant), mcp.NewHandler(mcp.Shop{
			Catalog: products, Sessions: sessions, Orders: payments, Pool: pool, PublicURL: cfg.PublicURL, AddressLimit: addressLimit, TrustProxy: cfg.TrustProxy,
		}),
		nfts, telemetry.Middleware)
	srv := &http.Server{
		Addr: net.JoinHostPort("", strconv.Itoa(cfg.HTTPPort)),
		// The page sits in front of the router, so NewRouter keeps its signature (ADR 0033).
		Handler: web.New(web.Deps{
			API: router, Catalog: products, DB: pool, Sessions: sessions, Payments: payments, Keys: idempotency.New(pool),
			Clock: clock.System{}, PageKey: []byte(cfg.PageKey), SecureCookie: strings.HasPrefix(cfg.PublicURL, "https://"),
			AcquirerBase: acquirerBase, SessionLimit: sessionLimit, AddressLimit: addressLimit, TrustProxy: cfg.TrustProxy,
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("shop3 listening", "port", cfg.HTTPPort)

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}
	stop()            // a second Ctrl-C during shutdown then kills the process
	stopReconcilers() // they wind down while requests drain; the deferred wait is bounded
	slog.Info("shop3 shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// anvilChainID is the local Anvil chain's ID; a hosted shop must never sell on it (ADR 0045).
const anvilChainID = 31337

// checkHostedChainID refuses a hosted start whose RPC URL reaches the local chain. The message never prints the URL.
func checkHostedChainID(hosted bool, chainID int64) error {
	if hosted && chainID == anvilChainID {
		return errors.New("SHOP3_CHAIN_RPC_URL reaches the local Anvil chain (ID 31337), which SHOP3_ENV=hosted refuses")
	}
	return nil
}

// reconcilers are the background loops by name, each with a channel closed when it returns.
type reconcilers map[string]chan struct{}

// Go starts run as the loop called name.
func (r reconcilers) Go(name string, run func()) {
	done := make(chan struct{})
	r[name] = done
	go func() {
		defer close(done)
		run()
	}()
}

// waitBounded waits at most limit for every loop to return and names those still running, nil if none.
func waitBounded(r reconcilers, limit time.Duration) []string {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	expired := false
	var running []string
	for name, done := range r {
		if !expired {
			select {
			case <-done:
				continue
			case <-deadline.C:
				expired = true
			}
		}
		select {
		case <-done:
		default:
			running = append(running, name)
		}
	}
	return running
}

// dialChain connects the shop wallet to the chain. It refuses a key that is not the wallet's own, so a mismatch stops
// the start instead of making every settlement fail on chain; the message never includes the key or the RPC URL.
func dialChain(ctx context.Context, cfg config.Config, terms x402.Terms) (*nftsale.EthChain, error) {
	key, err := crypto.HexToECDSA(strings.TrimPrefix(cfg.WalletKey, "0x"))
	if err != nil {
		return nil, errors.New("SHOP3_WALLET_KEY is not a valid private key")
	}
	if crypto.PubkeyToAddress(key.PublicKey) != terms.PayTo {
		return nil, errors.New("SHOP3_WALLET_KEY does not belong to SHOP3_WALLET_ADDRESS")
	}
	dctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	return nftsale.DialChain(dctx, cfg.ChainRPCURL, key, terms.ChainID, terms.Asset, common.HexToAddress(cfg.NFTAddress), nftsale.ChainLimits{LogRange: cfg.ChainLogRange, MaxGasGwei: cfg.MaxGasGwei})
}

// prepareDatabase migrates the schema and seeds the catalog, returning the number of products in the seed file.
func prepareDatabase(ctx context.Context, pool *pgxpool.Pool, store *catalog.Store) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	if err := migrations.Up(ctx, pool); err != nil {
		return 0, err
	}
	products, err := catalog.Embedded()
	if err != nil {
		return 0, err
	}
	if err := store.Seed(ctx, products); err != nil {
		return 0, err
	}
	return len(products), nil
}

// newAcquirer returns the shop's acquirer client and, for the built-in mock, the handler to mount at /mock-acquirer.
// With network-sim it returns no handler, so the shop serves no acquirer of its own.
func newAcquirer(cfg config.Config, pool *pgxpool.Pool) (acquirer.Acquirer, http.Handler) {
	if cfg.Acquirer == "network-sim" {
		return acquirer.NewHTTP(cfg.Acquirer, cfg.AcquirerURL, cfg.AcquirerAPIKey, &http.Client{}), nil
	}
	// The shop reaches its built-in mock through the handler itself, not a socket, so the reconciler works before
	// the listener is up and a payment cannot run out of connections to itself.
	mockHandler := mock.New(pool, clock.System{}, mock.Config{MerchantID: cfg.MerchantID, APIKey: cfg.AcquirerAPIKey})
	return acquirer.NewHTTP(cfg.Acquirer, "http://mock-acquirer.invalid", cfg.AcquirerAPIKey, &http.Client{Transport: acquirer.InProcess(mockHandler)}), mockHandler
}
