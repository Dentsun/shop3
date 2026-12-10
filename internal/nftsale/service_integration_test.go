//go:build integration

package nftsale_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/x402"
	"github.com/Dentsun/shop3/internal/x402/x402test"
)

var errRPCDown = errors.New("rpc down")

func TestPurchase_DeliversAndRepeatsAnswerFromTheRows(t *testing.T) {
	r := newRig(t, 5*time.Second)
	in := r.input("cat-01", nil)
	first, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != nftsale.Delivered || first.TokenID != "1" || first.SettleTx == "" || first.MintTx == "" || first.DeliverTo != in.Payment.Payer {
		t.Fatalf("got %+v", first)
	}
	if r.chain.OwnerOf("1") != payerAddress() {
		t.Fatalf("token went to %s", r.chain.OwnerOf("1"))
	}
	row := r.row(first.PaymentID)
	if row.Status != "delivered" || row.Order != "delivered" || row.HasSig || row.Token != 1 {
		t.Fatalf("row %+v: delivered, order delivered, signature cleared", row)
	}

	again, err := r.svc.Purchase(context.Background(), in)
	if err != nil || again != first {
		t.Fatalf("repeat: %+v, %v; want %+v", again, err, first)
	}
	if r.chain.SettleCalls() != 1 || r.chain.MintCalls() != 1 || r.count("payments") != 1 || r.count("orders") != 1 {
		t.Fatalf("a repeat did more work: %d settles, %d mints", r.chain.SettleCalls(), r.chain.MintCalls())
	}
}

func TestPurchase_SamePaymentOtherProductOrAddressIsRefused(t *testing.T) {
	r := newRig(t, 5*time.Second)
	in := r.input("cat-01", nil)
	if _, err := r.svc.Purchase(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	other := in
	other.ProductID = "cat-02"
	if _, err := r.svc.Purchase(context.Background(), other); !errors.Is(err, nftsale.ErrPaymentUsed) {
		t.Fatalf("other product: %v", err)
	}
	other = in
	other.DeliverTo = "0xabcdef0123456789abcdef0123456789abcdef01"
	if _, err := r.svc.Purchase(context.Background(), other); !errors.Is(err, nftsale.ErrPaymentUsed) {
		t.Fatalf("other address: %v", err)
	}
	if r.count("orders") != 1 || r.chain.Tokens() != 1 {
		t.Fatal("a refused repeat changed something")
	}
}

func TestPurchase_SettleRevertFailsPaymentAndCancelsOrder(t *testing.T) {
	r := newRig(t, 5*time.Second)
	r.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeInsufficientFunds}
	in := r.input("cat-01", nil)
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != nftsale.Failed || res.Reason != "insufficient_funds" || res.SettleTx != "" {
		t.Fatalf("got %+v", res)
	}
	if row := r.row(res.PaymentID); row.Status != "failed" || row.Reason != "insufficient_funds" || row.HasSig || row.Order != "canceled" {
		t.Fatalf("row %+v", row)
	}

	// TestPurchase_RepeatOfFailedPaymentIs402SameReason: the stored reason, and no second submission.
	again, err := r.svc.Purchase(context.Background(), in)
	if err != nil || again != res || r.chain.SettleCalls() != 1 {
		t.Fatalf("repeat: %+v, %v, %d settles", again, err, r.chain.SettleCalls())
	}
}

// A mint that errors after the payment settled leaves it settled; a new process finishes it, once.
func TestPurchase_P6_CrashAfterSettleBeforeMint(t *testing.T) {
	r := newRig(t, 400*time.Millisecond)
	r.chain.OnMint = func(context.Context, int) error { return errRPCDown }
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.State != nftsale.InProgress || res.Status != "settled" || res.SettleTx == "" || res.TokenID != "" {
		t.Fatalf("got %+v", res)
	}
	if row := r.row(res.PaymentID); row.Status != "settled" || row.Order != "paid" || row.HasSig {
		t.Fatalf("row %+v: settled, order paid, signature cleared", row)
	}

	r.chain.OnMint = nil
	restarted := r.newService(5 * time.Second)
	if err := restarted.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	row := r.row(res.PaymentID)
	if row.Status != "delivered" || row.Order != "delivered" || row.Token != 1 || row.MintTx == "" || r.chain.Transfers() != 1 {
		t.Fatalf("row %+v, %d transfers", row, r.chain.Transfers())
	}
	mints := r.chain.MintCalls()
	if err := restarted.Reconcile(context.Background()); err != nil || r.chain.MintCalls() != mints || r.row(res.PaymentID) != row {
		t.Fatalf("a second reconcile changed something: %v", err)
	}
}

func TestPurchase_P6_CrashBeforeSettle(t *testing.T) {
	r := newRig(t, 400*time.Millisecond)
	r.chain.ReadErr = errRPCDown
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); res.State != nftsale.InProgress || row.Status != "pending" || !row.HasSig || r.chain.SettleCalls() != 0 {
		t.Fatalf("got %+v, row %+v", res, row)
	}

	r.chain.ReadErr = nil
	if err := r.newService(5 * time.Second).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "delivered" || row.Order != "delivered" || r.chain.Transfers() != 1 || r.chain.Tokens() != 1 {
		t.Fatalf("row %+v", row)
	}
}

// The token exists and the database still says settled: the reconciler reads the token and the mint transaction.
func TestPurchase_P6_MintedButNotRecorded(t *testing.T) {
	r := newRig(t, 400*time.Millisecond)
	r.chain.OnMint = func(context.Context, int) error { return errRPCDown }
	in := r.input("cat-01", nil)
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	r.chain.MarkMinted(chainID(res.PaymentID), common.HexToAddress(in.DeliverTo), 1)
	mints := r.chain.MintCalls()

	r.chain.OnMint = nil
	if err := r.newService(5 * time.Second).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "delivered" || row.Token != 1 || row.MintTx == "" || r.chain.MintCalls() != mints || r.chain.Tokens() != 1 {
		t.Fatalf("row %+v, %d mints (was %d)", row, r.chain.MintCalls(), mints)
	}
}

// A second submission that reverts because the first one mined is a settled payment, not a failed one.
func TestAdvance_SecondSubmissionRevertingAfterFirstMinedIsSettled(t *testing.T) {
	r := newRig(t, 5*time.Second)
	in := r.input("cat-01", nil)
	from := common.HexToAddress(in.Payment.Payer)
	r.chain.OnSettle = func(_ context.Context, _ int, req nftsale.SettleRequest) error {
		r.chain.MarkUsed(req.From, req.Nonce, req.To, req.Value.Int64()) // the first submission mines while this one is in flight
		return &nftsale.Revert{Reason: x402.CodeInvalidTransactionState}
	}
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); res.State != nftsale.Delivered || row.Status != "delivered" || row.Order != "delivered" || r.chain.Transfers() != 1 {
		t.Fatalf("got %+v, row %+v", res, row)
	}
	if used, _ := r.chain.AuthorizationUsed(context.Background(), from, [32]byte{1}); !used {
		t.Fatal("authorization not used")
	}
}

func TestAdvance_SecondMintRevertingAfterFirstMinedIsDelivered(t *testing.T) {
	r := newRig(t, 5*time.Second)
	in := r.input("cat-01", nil)
	var paymentID [32]byte
	r.chain.OnMint = func(_ context.Context, _ int) error {
		r.chain.MarkMinted(paymentID, common.HexToAddress(in.DeliverTo), 1)
		return &nftsale.Revert{Reason: x402.CodeInvalidTransactionState}
	}
	r.chain.OnSettle = func(context.Context, int, nftsale.SettleRequest) error {
		// the payment ID is known once the row exists; read it back
		var id string
		_ = r.pool.QueryRow(context.Background(), `select id from payments`).Scan(&id)
		paymentID = chainID(id)
		return nil
	}
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); res.State != nftsale.Delivered || row.Order != "delivered" || row.Token != 1 || r.chain.Tokens() != 1 {
		t.Fatalf("got %+v, row %+v", res, row)
	}
}

func TestReconcile_ExpiredPendingPaymentFails(t *testing.T) {
	r := newRig(t, 400*time.Millisecond)
	r.chain.ReadErr = errRPCDown
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil {
		t.Fatal(err)
	}
	r.chain.ReadErr = nil
	r.clock.Advance(61 * time.Second) // validBefore is 60 s out: the chain's head is past it too
	if err := r.newService(time.Second).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "failed" || row.Reason != x402.CodeValidBefore || row.HasSig || row.Order != "canceled" || r.chain.SettleCalls() != 0 {
		t.Fatalf("row %+v, %d settles", row, r.chain.SettleCalls())
	}
}

// An unconfirmed submission may still mine, so the shop's clock alone never expires a payment: only the chain's
// head past validBefore, with the authorization still unused, does.
func TestReconcile_P6_SlowSettleIsNotExpiredWhileItCouldStillMine(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	in := r.input("cat-01", nil)
	r.chain.OnSettle = func(ctx context.Context, _ int, _ nftsale.SettleRequest) error { <-ctx.Done(); return ctx.Err() }
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil || res.State != nftsale.InProgress || res.Status != "pending" {
		t.Fatalf("got %+v, %v", res, err)
	}

	r.clock.Advance(50 * time.Second) // inside the 15 s margin of validBefore, which is 60 s out
	r.chain.HeadClock = func() time.Time { return start.Add(10 * time.Second) }
	r.chain.OnSettle = nil
	svc := r.newService(time.Second)
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "pending" || !row.HasSig || row.Order != "paid" || r.chain.SettleCalls() != 1 {
		t.Fatalf("row %+v, %d settles: the payment must wait, and must not be submitted again", row, r.chain.SettleCalls())
	}

	r.chain.MarkUsed(common.HexToAddress(in.Payment.Payer), [32]byte{1}, terms.PayTo, price) // the transaction mines in time
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "delivered" || row.Order != "delivered" || r.chain.Transfers() != 1 {
		t.Fatalf("row %+v, %d transfers", row, r.chain.Transfers())
	}
}

// A revert is a verdict only if no earlier submission of ours is still in flight.
func TestAdvance_RevertWithATransactionInFlightStaysPending(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeInsufficientFunds}
	r.chain.WalletBusy = true
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil || res.State != nftsale.InProgress {
		t.Fatalf("got %+v, %v", res, err)
	}
	if row := r.row(res.PaymentID); row.Status != "pending" || row.Order != "paid" {
		t.Fatalf("row %+v", row)
	}
	r.chain.WalletBusy = false
	if err := r.newService(time.Second).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "failed" || row.Reason != x402.CodeInsufficientFunds || row.Order != "canceled" {
		t.Fatalf("row %+v", row)
	}
}

// The chain's clock can lag the shop's: "not yet valid" from the chain is a wait, not a failure.
func TestAdvance_ChainClockBehindValidAfterWaits(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeValidAfter}
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil || res.State != nftsale.InProgress {
		t.Fatalf("got %+v, %v", res, err)
	}
	if row := r.row(res.PaymentID); row.Status != "pending" || row.Order != "paid" {
		t.Fatalf("row %+v", row)
	}
	r.chain.SettleRevert = nil
	if err := r.newService(time.Second).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "delivered" || r.chain.Transfers() != 1 {
		t.Fatalf("row %+v", row)
	}
}

// A gas price above the cap or a busy wallet holds the payment where it is, at settlement and at the mint, and the
// reconciler reports no error for it; once the chain clears, the sale finishes.
func TestSettle_ChainWaitsHoldThePaymentWithoutFailingIt(t *testing.T) {
	for _, wait := range []error{nftsale.ErrGasAboveCap, nftsale.ErrWalletBusy} {
		t.Run(wait.Error(), func(t *testing.T) {
			r := newRig(t, 300*time.Millisecond)
			var settleWait, mintWait atomic.Bool
			settleWait.Store(true)
			r.chain.OnSettle = func(context.Context, int, nftsale.SettleRequest) error {
				if settleWait.Load() {
					return wait
				}
				return nil
			}
			r.chain.OnMint = func(context.Context, int) error {
				if mintWait.Load() {
					return wait
				}
				return nil
			}
			res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
			if err != nil || res.State != nftsale.InProgress {
				t.Fatalf("got %+v, %v", res, err)
			}
			if row := r.row(res.PaymentID); row.Status != "pending" || row.Order != "paid" {
				t.Fatalf("at settlement: row %+v", row)
			}
			settleWait.Store(false)
			mintWait.Store(true)
			if err := r.newService(time.Second).Reconcile(context.Background()); err != nil {
				t.Fatalf("a wait is not a reconcile error: %v", err)
			}
			if row := r.row(res.PaymentID); row.Status != "settled" || row.Order != "paid" {
				t.Fatalf("at the mint: row %+v", row)
			}
			mintWait.Store(false)
			if err := r.newService(time.Second).Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			if row := r.row(res.PaymentID); row.Status != "delivered" || r.chain.Transfers() != 1 || r.chain.Tokens() != 1 {
				t.Fatalf("row %+v", row)
			}
		})
	}
}

// Another process settled the payment while this one was failing it: the failure writes nothing, the order stays paid.
func TestAdvance_FailingAPaymentAnotherProcessSettledCancelsNothing(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeInsufficientFunds}
	r.chain.OnSettle = func(ctx context.Context, _ int, _ nftsale.SettleRequest) error {
		_, err := r.pool.Exec(ctx, `update payments set status = 'settled', settle_tx = '0xab', signature = null`)
		return err
	}
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status == "failed" || row.Order == "canceled" {
		t.Fatalf("row %+v: a settled payment must not fail its order", row)
	}
}

// Two processes on one database and one chain: one transfer, one token, both rows delivered.
func TestReconcile_TwoProcessesDeliverOnce(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.ReadErr = errRPCDown
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil {
		t.Fatal(err)
	}
	r.chain.ReadErr = nil
	a, b := r.newService(5*time.Second), r.newService(5*time.Second)
	errs := make([]error, 2)
	dbtest.Concurrently(2, func(i int) {
		errs[i] = []*nftsale.Service{a, b}[i].Reconcile(context.Background())
	})
	if row := r.row(res.PaymentID); row.Status != "delivered" || row.Order != "delivered" || row.Token != 1 || r.chain.Transfers() != 1 || r.chain.Tokens() != 1 {
		t.Fatalf("row %+v, %d transfers, %d tokens, errors %v", row, r.chain.Transfers(), r.chain.Tokens(), errs)
	}
}

// Migration 00006 failed the S2.2 rows that never had an order; repeating one is the stored refusal, not an error.
func TestPurchase_RepeatOfAnInterimFailedPaymentIsTheStoredRefusal(t *testing.T) {
	r := newRig(t, time.Second)
	in := r.input("cat-01", nil)
	ctx := context.Background()
	// The migration left these rows behind with its rail check not validated; recreate that shape.
	if _, err := r.pool.Exec(ctx, `alter table payments drop constraint payments_rail_columns`); err != nil {
		t.Fatal(err)
	}
	v := in.Payment
	if _, err := r.pool.Exec(ctx, `insert into payments (id, rail, idempotency_key, status, response_code, payer, nonce, product_id, deliver_to, amount_base, created_at, updated_at)
		values ('pay_`+strings.Repeat("a", 32)+`', 'x402', 'x402:'||$1::text||':'||$2::text, 'failed', 'interim_unsettled', $1, $2, 'cat-01', $3, $4, now(), now())`,
		v.Payer, v.Nonce, in.DeliverTo, v.Value); err != nil {
		t.Fatal(err)
	}
	res, err := r.svc.Purchase(ctx, in)
	if err != nil || res.State != nftsale.Failed || res.Reason != "interim_unsettled" || res.OrderID != "" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestReconcile_SkipsPaymentAnotherGoroutineOwns(t *testing.T) {
	r := newRig(t, 400*time.Millisecond)
	r.chain.ReadErr = errRPCDown
	in := r.input("cat-01", nil)
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	r.chain.ReadErr = nil

	entered, release := make(chan struct{}), make(chan struct{})
	r.chain.OnSettle = func(ctx context.Context, _ int, _ nftsale.SettleRequest) error {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	svc := r.newService(5 * time.Second)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = svc.Repeat(context.Background(), in)
	}()
	<-entered
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.chain.SettleCalls() != 1 {
		t.Fatalf("the reconciler submitted too: %d settles", r.chain.SettleCalls())
	}
	close(release)
	wg.Wait()
	if row := r.row(res.PaymentID); row.Status != "delivered" {
		t.Fatalf("row %+v", row)
	}
}

func TestPurchase_SettleNotConfirmedIsInProgressWithNoSettlement(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.OnSettle = func(ctx context.Context, _ int, _ nftsale.SettleRequest) error { <-ctx.Done(); return ctx.Err() }
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil || res.State != nftsale.InProgress || res.Status != "pending" || res.SettleTx != "" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestPurchase_MintTimeoutIsInProgressWithSettlement(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.OnMint = func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() }
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil || res.State != nftsale.InProgress || res.Status != "settled" || res.SettleTx == "" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

// A payment whose unit fails is not tried again inside its backoff: 5 seconds, doubling to at most 5 minutes. The
// chain turns unreadable after each mint, so no failure counts toward the mint cap and the payment stays open.
func TestReconcile_BacksOffAfterAFailedUnit(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.OnMint = func(context.Context, int) error { r.chain.ReadErr = errRPCDown; return errRPCDown }
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil || res.Status != "settled" {
		t.Fatalf("got %+v, %v", res, err)
	}
	svc := r.newService(time.Second)
	reconcile := func() error {
		r.chain.ReadErr = nil
		return svc.Reconcile(context.Background())
	}
	if err := reconcile(); !errors.Is(err, errRPCDown) {
		t.Fatalf("first unit: %v", err)
	}
	for _, wait := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second,
		80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute} {
		mints := r.chain.MintCalls()
		r.clock.Advance(wait - time.Microsecond)
		if err := reconcile(); err != nil || r.chain.MintCalls() != mints {
			t.Fatalf("inside a %s backoff: %v, %d mint calls, want %d", wait, err, r.chain.MintCalls(), mints)
		}
		r.clock.Advance(time.Microsecond)
		if err := reconcile(); !errors.Is(err, errRPCDown) || r.chain.MintCalls() != mints+1 {
			t.Fatalf("after a %s backoff: %v, %d mint calls, want %d", wait, err, r.chain.MintCalls(), mints+1)
		}
	}
	if row := r.row(res.PaymentID); row.Status != "settled" || row.MintAttempts != 0 {
		t.Fatalf("row %+v: an unreadable chain was counted", row)
	}
}

// Run returns once its context ends, even while a unit waits on a chain call, and starts no further unit.
func TestRun_StopsOnCancel(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.OnMint = func(context.Context, int) error { r.chain.ReadErr = errRPCDown; return errRPCDown }
	for _, product := range []string{"cat-01", "cat-02"} {
		r.chain.ReadErr = nil
		if res, err := r.svc.Purchase(context.Background(), r.input(product, nil)); err != nil || res.Status != "settled" {
			t.Fatalf("%s: got %+v, %v", product, res, err)
		}
	}
	r.chain.ReadErr = nil
	entered := make(chan struct{}, 1)
	r.chain.OnMint = func(ctx context.Context, _ int) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	mints := r.chain.MintCalls()
	svc := r.newService(time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		svc.Run(ctx, time.Hour)
		close(stopped)
	}()
	<-entered
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
	if got := r.chain.MintCalls(); got != mints+1 {
		t.Fatalf("%d mint calls after the cancel, want %d: a second unit started", got, mints+1)
	}
	// A unit started after the cancel would fail and back its payment off; the untouched one is still due.
	r.chain.OnMint = nil
	if err := svc.Reconcile(context.Background()); err != nil || r.chain.MintCalls() != mints+2 {
		t.Fatalf("after the cancel: %v, %d mint calls, want %d: the second payment was backed off", err, r.chain.MintCalls(), mints+2)
	}
}

// TestReconcile_FinishesAfter202: the same, then the reconciler delivers.
func TestReconcile_FinishesAfter202(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.OnMint = func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() }
	res, err := r.svc.Purchase(context.Background(), r.input("cat-01", nil))
	if err != nil || res.State != nftsale.InProgress {
		t.Fatalf("got %+v, %v", res, err)
	}
	r.chain.OnMint = nil
	if err := r.svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "delivered" || row.Order != "delivered" {
		t.Fatalf("row %+v", row)
	}
}

// A client that hangs up does not abandon the payment: the work runs on a context the request cannot cancel.
func TestPurchase_ACancelledRequestStillFinishesTheSale(t *testing.T) {
	r := newRig(t, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	r.chain.OnSettle = func(context.Context, int, nftsale.SettleRequest) error { cancel(); return nil }
	res, err := r.svc.Purchase(ctx, r.input("cat-01", nil))
	if err != nil || res.State != nftsale.Delivered {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestPurchase_ARepeatAfterTheWindowClosedStillFindsTheSale(t *testing.T) {
	r := newRig(t, 5*time.Second)
	in := r.input("cat-01", nil)
	first, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Hour)
	got, err := r.svc.Repeat(context.Background(), in)
	if err != nil || got != first {
		t.Fatalf("got %+v, %v", got, err)
	}
	unknown := r.input("cat-01", func(p *x402test.Payment) { p.Nonce = [32]byte{99} })
	if _, err := r.svc.Repeat(context.Background(), unknown); !errors.Is(err, nftsale.ErrNotFound) {
		t.Fatalf("an unrecorded payment: %v", err)
	}
}

func TestRecord_CopiesTheProductIntoTheOrder(t *testing.T) {
	r := newRig(t, 5*time.Second)
	in := r.input("cat-01", nil)
	in.Name, in.Image = "Cat, as sold", "/static/products/cat-01.png"
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	var items string
	var base int64
	var session, minor *string
	err = r.pool.QueryRow(context.Background(), `select items::text, total_base, checkout_session_id, total_minor::text from orders where id = $1`, res.OrderID).Scan(&items, &base, &session, &minor)
	if err != nil || base != price || session != nil || minor != nil ||
		items != `[{"name": "Cat, as sold", "image": "/static/products/cat-01.png", "quantity": 1, "product_id": "cat-01", "unit_amount_base": 1000000}]` {
		t.Fatalf("items %s, base %d, session %v, minor %v, err %v", items, base, session, minor, err)
	}
}

func TestSchema_RefusesInconsistentNFTRows(t *testing.T) {
	r := newRig(t, time.Second)
	ctx := context.Background()
	const wallet = "0x90f79bf6eb2c4f870365e785982e1f101e93b906"
	orderID := "ord_" + strings.Repeat("a", 32)
	good := `insert into orders (id, kind, items, total_base, status, deliver_to, created_at, updated_at) values ('` + orderID + `', 'nft', '[]', 1, 'paid', '` + wallet + `', now(), now())`
	if _, err := r.pool.Exec(ctx, good); err != nil {
		t.Fatalf("a consistent NFT order was refused: %v", err)
	}
	payment := func(status string, signature string) string {
		return `insert into payments (id, rail, idempotency_key, status, order_id, payer, nonce, product_id, deliver_to, amount_base, valid_after, valid_before, signature, created_at, updated_at)
			values ('pay_` + strings.Repeat("b", 32) + `', 'x402', 'k', '` + status + `', '` + orderID + `', '` + wallet + `', '0x` + strings.Repeat("1", 64) + `', 'cat-01', '` + wallet + `', 1, '0', '1', ` + signature + `, now(), now())`
	}
	for name, stmt := range map[string]string{
		"NFT order with a minor total":         `insert into orders (id, kind, items, total_base, total_minor, status, deliver_to, created_at, updated_at) values ('ord_` + strings.Repeat("c", 32) + `', 'nft', '[]', 1, 0, 'paid', '` + wallet + `', now(), now())`,
		"NFT order with a session":             `insert into orders (id, kind, checkout_session_id, items, total_base, status, deliver_to, created_at, updated_at) values ('ord_` + strings.Repeat("d", 32) + `', 'nft', 'cs_x', '[]', 1, 'paid', '` + wallet + `', now(), now())`,
		"goods order with a base total":        `insert into orders (id, kind, checkout_session_id, items, total_minor, total_base, status, created_at, updated_at) values ('ord_` + strings.Repeat("e", 32) + `', 'goods', 'cs_y', '[]', 1, 1, 'paid', now(), now())`,
		"a token on an order that is not done": `update orders set token_id = 1 where id = '` + orderID + `'`,
		"a pending payment without signature":  payment("pending", "null"),
		"a settled payment keeping signature":  payment("settled", "'0xab'"),
		"an unknown status":                    payment("minted", "null"),
		"an NFT order with no base total":      `insert into orders (id, kind, items, status, deliver_to, created_at, updated_at) values ('ord_` + strings.Repeat("f", 32) + `', 'nft', '[]', 'paid', '` + wallet + `', now(), now())`,
		"an NFT order with no address":         `insert into orders (id, kind, items, total_base, status, created_at, updated_at) values ('ord_` + strings.Repeat("9", 32) + `', 'nft', '[]', 1, 'paid', now(), now())`,
		"a signed payment with no bounds":      strings.Replace(payment("pending", "'0xab'"), "'0', '1'", "null, null", 1),
	} {
		if _, err := r.pool.Exec(ctx, stmt); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := r.pool.Exec(ctx, payment("pending", "'0xab'")); err != nil {
		t.Fatalf("a consistent pending payment was refused: %v", err)
	}
}

// A used nonce is not a payment: the payer may sign two authorizations with one nonce and spend the one that pays
// themselves. The shop settles only when the transaction that used the nonce paid the shop the full price.
func TestPurchase_AuthorizationUsedByAnotherTransferIsNotPayment(t *testing.T) {
	attacker := common.HexToAddress("0x000000000000000000000000000000000000dEaD")
	for name, c := range map[string]struct {
		to    common.Address
		value int64
	}{
		"another recipient": {attacker, price},
		"a smaller value":   {terms.PayTo, price - 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 300*time.Millisecond)
			in := r.input("cat-01", nil)
			r.chain.MarkUsed(common.HexToAddress(in.Payment.Payer), [32]byte{1}, c.to, c.value)
			res, err := r.svc.Purchase(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			row := r.row(res.PaymentID)
			if res.State != nftsale.Failed || row.Status != "failed" || row.Reason != x402.CodeInvalidTransactionState || row.HasSig || row.Order != "canceled" || row.SettleTx != "" {
				t.Fatalf("got %+v, row %+v", res, row)
			}
			if r.chain.Tokens() != 0 || r.chain.MintCalls() != 0 {
				t.Fatalf("%d tokens, %d mints for a payment that did not pay the shop", r.chain.Tokens(), r.chain.MintCalls())
			}
		})
	}
}

// The reconciler meets the same payment later, from a row left pending.
func TestReconcile_AuthorizationUsedByAnotherTransferFails(t *testing.T) {
	r := newRig(t, 300*time.Millisecond)
	r.chain.ReadErr = errRPCDown
	in := r.input("cat-01", nil)
	res, err := r.svc.Purchase(context.Background(), in)
	if err != nil || res.State != nftsale.InProgress {
		t.Fatalf("got %+v, %v", res, err)
	}
	r.chain.ReadErr = nil
	r.chain.MarkUsed(common.HexToAddress(in.Payment.Payer), [32]byte{1}, common.HexToAddress("0x000000000000000000000000000000000000dEaD"), price)
	if err := r.newService(time.Second).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := r.row(res.PaymentID); row.Status != "failed" || row.Order != "canceled" || r.chain.Tokens() != 0 || r.chain.MintCalls() != 0 {
		t.Fatalf("row %+v, %d mints", row, r.chain.MintCalls())
	}
}
