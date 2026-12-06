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
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/db/migrations"
	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/api"
	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/config"
	"github.com/Dentsun/shop3/internal/telemetry"
)

const (
	shutdownTimeout          = 10 * time.Second
	telemetryShutdownTimeout = 5 * time.Second
	startupTimeout           = 30 * time.Second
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
	defer pool.Close()

	store := catalog.NewStore(pool)
	seeded, err := prepareDatabase(ctx, pool, store)
	if err != nil {
		return err
	}
	slog.Info("catalog seeded", "products", seeded)
	if len(cfg.APIKeys) == 0 {
		slog.Warn("SHOP3_API_KEYS is empty: the checkout routes are open to anyone")
	}

	srv := &http.Server{
		Addr:              net.JoinHostPort("", strconv.Itoa(cfg.HTTPPort)),
		Handler:           api.NewRouter(pool, store, api.NewCheckout(checkout.NewService(clock.System{}, cfg.MerchantID, cfg.Acquirer), pool, cfg.APIKeys), mockAcquirer(cfg, pool), telemetry.Middleware),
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
	stop() // a second Ctrl-C during shutdown then kills the process
	slog.Info("shop3 shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// mockAcquirer is the built-in acquirer's handler, or nil when the shop uses another acquirer.
func mockAcquirer(cfg config.Config, pool *pgxpool.Pool) http.Handler {
	if cfg.Acquirer != "mock" {
		return nil
	}
	return mock.New(pool, clock.System{}, mock.Config{MerchantID: cfg.MerchantID, APIKey: cfg.AcquirerAPIKey})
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
