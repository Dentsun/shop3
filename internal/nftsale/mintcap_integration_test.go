//go:build integration

package nftsale_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/x402"
)

// reconcileUntil runs the reconciler until the payment is no longer settled, at most n times.
func (r *rig) reconcileUntil(paymentID string, n int) paymentRow {
	r.t.Helper()
	row := r.row(paymentID)
	for i := 0; i < n && row.Status == "settled"; i++ {
		_ = r.svc.Reconcile(context.Background())
		row = r.row(paymentID)
	}
	return row
}

func TestDeliver_CapsMintAttemptsAtTen(t *testing.T) {
	r := newRig(t, 20*time.Second)
	r.chain.OnMint = func(context.Context, int) error { return errRPCDown }
	in := r.input("stamp-01", nil)
	began := time.Now()
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(began) > 10*time.Second {
		t.Fatalf("the request waited %s: mint_failed must end it", time.Since(began))
	}
	if res.State != nftsale.MintFailed || res.Status != "mint_failed" || res.SettleTx == "" || res.TokenID != "" || res.MintTx != "" {
		t.Fatalf("got %+v", res)
	}
	row := r.row(res.PaymentID)
	if row.Status != "mint_failed" || row.MintAttempts != 10 || row.Order != "paid" || r.chain.MintCalls() != 10 || r.chain.Transfers() != 1 {
		t.Fatalf("row %+v, %d mints, %d transfers", row, r.chain.MintCalls(), r.chain.Transfers())
	}

	again, err := r.svc.Purchase(context.Background(), in)
	if err != nil || again != res {
		t.Fatalf("repeat: %+v, %v; want %+v", again, err, res)
	}
	if err := r.svc.Reconcile(context.Background()); err != nil || r.chain.MintCalls() != 10 {
		t.Fatalf("after the cap: %v, %d mints", err, r.chain.MintCalls())
	}
}

// Only a mint that is known not to have happened, with nothing of ours in flight, counts toward the cap.
func TestDeliver_WaitsDoNotCount(t *testing.T) {
	cases := map[string]func(r *rig){
		"wallet busy": func(r *rig) {
			r.chain.WalletBusy = true
			r.chain.OnMint = func(context.Context, int) error { return errRPCDown }
		},
		"a waiting error": func(r *rig) {
			r.chain.OnMint = func(context.Context, int) error { return fmt.Errorf("gas price above the cap: %w", nftsale.ErrWaiting) }
		},
		"the chain unreadable after the mint": func(r *rig) {
			r.chain.OnMint = func(context.Context, int) error { r.chain.ReadErr = errRPCDown; return errRPCDown }
		},
		"the mint outlasts its time": func(r *rig) {
			r.chain.OnMint = func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() }
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 300*time.Millisecond)
			setup(r)
			res, err := r.svc.Purchase(context.Background(), r.input("stamp-01", nil))
			if err != nil {
				t.Fatal(err)
			}
			for range 12 {
				r.chain.ReadErr = nil
				ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
				_ = r.svc.Reconcile(ctx)
				cancel()
			}
			if row := r.row(res.PaymentID); row.Status != "settled" || row.MintAttempts != 0 || row.Order != "paid" {
				t.Fatalf("row %+v after %d mints: a wait was counted", row, r.chain.MintCalls())
			}
		})
	}
}

// A mint that reverts with a payment-style reason never fails, refuses or cancels a payment whose money moved.
func TestDeliver_NeverFailsASettledPayment(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.OnMint = func(context.Context, int) error { return &nftsale.Revert{Reason: x402.CodeInsufficientFunds} }
	in := r.input("stamp-01", nil)
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.State == nftsale.Failed || res.Status != "settled" {
		t.Fatalf("got %+v", res)
	}
	row := r.reconcileUntil(res.PaymentID, 20)
	if row.Status != "mint_failed" || row.Reason != "" || row.SettleTx == "" || row.Order != "paid" {
		t.Fatalf("row %+v", row)
	}
	got, err := r.svc.Repeat(context.Background(), in)
	if err != nil || got.State != nftsale.MintFailed || got.Reason != "" {
		t.Fatalf("repeat: %+v, %v", got, err)
	}
}

func TestReconcile_SkipsMintFailed(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.OnMint = func(context.Context, int) error { return errRPCDown }
	res, err := r.svc.Purchase(context.Background(), r.input("stamp-01", nil))
	if err != nil {
		t.Fatal(err)
	}
	if row := r.reconcileUntil(res.PaymentID, 20); row.Status != "mint_failed" {
		t.Fatalf("row %+v", row)
	}
	r.chain.OnMint = nil // the mint would now work: only a person may retry it
	mints := r.chain.MintCalls()
	if err := r.newService(time.Second).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "mint_failed" || row.MintAttempts != 10 || r.chain.MintCalls() != mints || r.chain.Tokens() != 0 {
		t.Fatalf("row %+v, %d mints (was %d)", row, r.chain.MintCalls(), mints)
	}
}
