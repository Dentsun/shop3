// Package purge deletes what the shop would otherwise keep forever: expired checkout sessions, idempotency rows and
// the mock acquirer's old authorizations (ADR 0040). It runs only when configured, which hosted mode does.
package purge

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/db"
)

// retention is how long an expired session, a stored reply and an unused authorization are kept: long enough for the
// Bag page to say a bag lapsed and for a client to repeat a request with its key.
const retention = 24 * time.Hour

// Service purges one database.
type Service struct {
	pool *pgxpool.Pool
	clk  clock.Clock
}

// New returns a Service whose cutoff follows clk.
func New(pool *pgxpool.Pool, clk clock.Clock) *Service { return &Service{pool: pool, clk: clk} }

// Result counts the rows one pass deleted.
type Result struct{ Sessions, PageSessions, Keys, Authorizations int64 }

// Once deletes, in one transaction, everything older than the retention: checkout sessions that expired without
// completing and that no order or payment attempt names, the page sessions left without a bag, idempotency rows and
// mock authorizations no order uses. A completed session is never touched, so an order keeps its history.
func (s *Service) Once(ctx context.Context) (Result, error) {
	cutoff := s.clk.Now().Add(-retention)
	var res Result
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		var err error
		// page_sessions.checkout_session_id is a foreign key, so the bags are detached first.
		if _, err = q.DetachPurgeablePageSessions(ctx, cutoff); err != nil {
			return err
		}
		if res.Sessions, err = q.PurgeCheckoutSessions(ctx, cutoff); err != nil {
			return err
		}
		if res.PageSessions, err = q.PurgeEmptyPageSessions(ctx, cutoff); err != nil {
			return err
		}
		if res.Keys, err = q.PurgeIdempotencyRows(ctx, cutoff); err != nil {
			return err
		}
		res.Authorizations, err = q.PurgeMockAuthorizations(ctx, cutoff)
		return err
	})
	if err != nil {
		return Result{}, fmt.Errorf("purge: %w", err)
	}
	return res, nil
}

// Run purges now and then every interval until ctx ends.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		switch res, err := s.Once(ctx); {
		case err != nil && ctx.Err() == nil:
			slog.ErrorContext(ctx, "purge failed", "error", err)
		case err == nil && res != (Result{}):
			slog.InfoContext(ctx, "purged", "sessions", res.Sessions, "page_sessions", res.PageSessions, "idempotency_rows", res.Keys, "mock_authorizations", res.Authorizations)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
