package orders

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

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
// own key and token, and every paid goods order past its ship delay is shipped. Each is one unit in its own
// transaction; a failed unit never stops the others, and the errors are returned together.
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
		if err := s.shipDue(ctx, id); err != nil {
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

func (s *Service) shipDue(ctx context.Context, orderID string) error {
	release, err := s.gate.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ship order %s: %w", orderID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = s.Ship(ctx, tx, orderID)
	switch {
	case errors.Is(err, ErrAcquirerUnavailable):
		slog.WarnContext(ctx, "acquirer unavailable, order stays paid", "order", orderID)
		return nil
	case err != nil:
		return fmt.Errorf("ship order %s: %w", orderID, err)
	}
	return tx.Commit(ctx)
}
