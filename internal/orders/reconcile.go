package orders

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Dentsun/shop3/internal/db"
)

// Run reconciles at once and then every interval, until ctx ends. The caller waits for it to return before it
// closes the pool.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "reconcile failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Reconcile finishes what a crash or a 503 left open: every pending card payment is asked about again with its
// own key and token, every paid goods order past its ship delay is shipped, and every refunding order has its
// refund sent again under the same key. Each is one unit in its own transaction; a failed unit never stops the
// others, and the errors are returned together. A capture or refund step that keeps failing ends in a terminal
// status after maxAcquirerFailures attempts (ADR 0030).
func (s *Service) Reconcile(ctx context.Context) error {
	q := db.New(s.pool)
	var errs []error
	pending, err := q.ListPendingCardPayments(ctx)
	if err != nil {
		return fmt.Errorf("list pending payments: %w", err)
	}
	for _, p := range pending {
		if err := s.reconcilePayment(ctx, p.SessionID, p.ID); err != nil {
			errs = append(errs, err)
		}
	}
	due, err := q.ListDueGoodsOrders(ctx, s.clock.Now().Add(-s.cfg.ShipDelay))
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list orders due to ship: %w", err))...)
	}
	for _, id := range due {
		if err := s.stepDue(ctx, id, s.Ship, statusPaid, statusCaptureFailed); err != nil {
			errs = append(errs, err)
		}
	}
	refunding, err := q.ListRefundingOrders(ctx)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list refunding orders: %w", err))...)
	}
	for _, id := range refunding {
		if err := s.stepDue(ctx, id, s.refundLocked, statusRefunding, statusRefundFailed); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) reconcilePayment(ctx context.Context, sessionID, paymentID string) error {
	release, err := s.gate.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("reconcile payment %s: %w", paymentID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	sess, err := s.sessions.Lock(ctx, tx, sessionID)
	if err != nil {
		return fmt.Errorf("reconcile payment %s: %w", paymentID, err)
	}
	pay, err := db.New(tx).GetPayment(ctx, paymentID)
	if err != nil {
		return fmt.Errorf("reconcile payment %s: %w", paymentID, err)
	}
	if pay.Status != paymentPending { // a request finished it while this unit waited for the session lock
		return nil
	}
	res, err := s.resolve(ctx, tx, sess, pay)
	if err != nil {
		return fmt.Errorf("reconcile payment %s: %w", paymentID, err)
	}
	if res.Outcome == Unavailable {
		slog.WarnContext(ctx, "acquirer unavailable, payment stays pending", "payment", paymentID)
		return nil
	}
	return tx.Commit(ctx)
}

// stepDue runs one order step as a reconciler unit. expected is the status the step works on and terminal the one
// it ends in once the step has failed maxAcquirerFailures times.
func (s *Service) stepDue(ctx context.Context, orderID string, step func(context.Context, pgx.Tx, string) (Order, error), expected, terminal string) error {
	release, err := s.gate.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("order %s: %w", orderID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = step(ctx, tx, orderID)
	switch {
	case err == nil:
		return tx.Commit(ctx)
	case errors.Is(err, ErrWrongState), errors.Is(err, ErrNotFound):
		return nil // a request moved the order while this unit waited for its row
	}
	// Roll back before counting: the count updates the row this transaction holds locked.
	_ = tx.Rollback(ctx)
	countErr := s.countFailure(ctx, orderID, expected, terminal, err)
	if errors.Is(err, ErrAcquirerUnavailable) {
		slog.WarnContext(ctx, "acquirer unavailable, order stays "+expected, "order", orderID)
		return countErr
	}
	return errors.Join(fmt.Errorf("order %s: %w", orderID, err), countErr)
}

// countFailure counts a failed attempt at the step an order still waits on, on its own connection because the
// unit's transaction has rolled back. The failure that reaches the cap moves the order to terminal, and only that
// one is logged, with the order ID and the acquirer's code alone. A shutdown, a non-acquirer error or an order that
// has moved on counts nothing.
func (s *Service) countFailure(ctx context.Context, orderID, expected, terminal string, err error) error {
	code, ok := acquirerCode(err)
	if !ok || ctx.Err() != nil {
		return nil
	}
	status, err := db.New(s.pool).CountAcquirerFailure(ctx, db.CountAcquirerFailureParams{
		ID: orderID, ExpectedStatus: expected, TerminalStatus: terminal, MaxFailures: maxAcquirerFailures, Now: s.clock.Now(),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("count a failed attempt on order %s: %w", orderID, err)
	case status == terminal:
		slog.ErrorContext(ctx, "order step failed for good", "order", orderID, "status", terminal, "code", code)
	}
	return nil
}
