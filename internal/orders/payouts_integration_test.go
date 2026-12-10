//go:build integration

package orders_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/orders"
)

const (
	payoutMerchant = "SHOP30000000001"
	txOne          = "0x" + "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	txTwo          = "0x" + "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

// payoutAcq is an acquirer that only lists payouts: what it lists is the test's to set, and every call is recorded.
type payoutAcq struct {
	acquirer.Acquirer
	mu      sync.Mutex
	payouts []acquirer.Payout
	err     error
	ranges  [][2]string
}

func (f *payoutAcq) Payouts(_ context.Context, from, to time.Time) ([]acquirer.Payout, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ranges = append(f.ranges, [2]string{from.Format(time.DateOnly), to.Format(time.DateOnly)})
	return f.payouts, f.err
}

func (f *payoutAcq) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ranges)
}

type payoutRig struct {
	t    *testing.T
	pool *pgxpool.Pool
	svc  *orders.Service
	acq  *payoutAcq
	n    int
}

func newPayoutRig(t *testing.T) *payoutRig {
	t.Helper()
	pool := dbtest.New(t)
	clk := clock.NewFake(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	acq := &payoutAcq{}
	svc := orders.NewService(pool, clk, checkout.NewService(clk, payoutMerchant, "mock"), acq, orders.Config{PublicURL: "https://shop.test", FingerprintSecret: "payout-test-secret-not-real-0000"})
	return &payoutRig{t: t, pool: pool, svc: svc, acq: acq}
}

// order inserts a goods order in the given status with a lifecycle ID and, when date is set, the business date of its capture.
func (r *payoutRig) order(status, lifecycle, date string) string {
	r.t.Helper()
	r.n++
	id := fmt.Sprintf("ord_%032x", r.n)
	_, err := r.pool.Exec(context.Background(), `insert into orders (id, kind, checkout_session_id, items, total_minor, status, lifecycle_id, capture_business_date, shipped_at, created_at, updated_at)
		values ($1, 'goods', $2, '[]', 3500, $3, $4, nullif($5, '')::date, now(), now(), now())`, id, "cs_"+id, status, lifecycle, date)
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

type orderRow struct {
	Status string
	Date   *string
	Minor  *int64
	Tx     *string
}

func (r *payoutRig) row(id string) orderRow {
	r.t.Helper()
	var o orderRow
	if err := r.pool.QueryRow(context.Background(), `select status, payout_date::text, payout_minor, payout_tx from orders where id = $1`, id).Scan(&o.Status, &o.Date, &o.Minor, &o.Tx); err != nil {
		r.t.Fatal(err)
	}
	return o
}

func (r *payoutRig) wantSettled(id, date string, minor int64, tx string) {
	r.t.Helper()
	o := r.row(id)
	if o.Status != "settled" || o.Date == nil || *o.Date != date || o.Minor == nil || *o.Minor != minor || o.Tx == nil || *o.Tx != tx {
		r.t.Fatalf("order %s: %+v, want settled on %s for %d by %s", id, o, date, minor, tx)
	}
}

func (r *payoutRig) wantUnchanged(id, status string) {
	r.t.Helper()
	if o := r.row(id); o.Status != status || o.Date != nil || o.Minor != nil || o.Tx != nil {
		r.t.Fatalf("order %s: %+v, want %s with no payout", id, o, status)
	}
}

func (r *payoutRig) reconcile() {
	r.t.Helper()
	if err := r.svc.Reconcile(context.Background()); err != nil {
		r.t.Fatalf("reconcile: %v", err)
	}
}

func confirmed(date string, minor int64, tx string, lifecycles ...string) acquirer.Payout {
	return acquirer.Payout{BusinessDate: date, Status: acquirer.PayoutConfirmed, Currency: "USD", PayoutMinor: minor, TxHash: tx, CaptureLifecycleIDs: lifecycles}
}

func TestReconcile_TwoPayoutsSettleTheirOwnOrders(t *testing.T) {
	r := newPayoutRig(t)
	a1 := r.order("shipped", "202612050000001", "2026-12-05")
	a2 := r.order("shipped", "202612050000002", "2026-12-05")
	b := r.order("shipped", "202612060000003", "2026-12-06")
	waiting := r.order("shipped", "202612060000004", "2026-12-06")
	r.acq.payouts = []acquirer.Payout{
		confirmed("2026-12-05", 6700, txOne, "202612050000001", "202612050000002"),
		confirmed("2026-12-06", 3300, txTwo, "202612060000003"),
	}
	r.reconcile()
	r.wantSettled(a1, "2026-12-05", 6700, txOne)
	r.wantSettled(a2, "2026-12-05", 6700, txOne)
	r.wantSettled(b, "2026-12-06", 3300, txTwo)
	r.wantUnchanged(waiting, "shipped")
}

func TestReconcile_ARepeatedPollSettlesNothingTwice(t *testing.T) {
	r := newPayoutRig(t)
	id := r.order("shipped", "202612050000001", "2026-12-05")
	other := r.order("shipped", "202612050000009", "2026-12-05")
	r.acq.payouts = []acquirer.Payout{confirmed("2026-12-05", 3300, txOne, "202612050000001")}
	r.reconcile()
	var stamped time.Time
	if err := r.pool.QueryRow(context.Background(), `select updated_at from orders where id = $1`, id).Scan(&stamped); err != nil {
		t.Fatal(err)
	}

	// The same payout again, and a later one that names the settled order too: the first payout stays.
	r.acq.payouts = []acquirer.Payout{
		confirmed("2026-12-05", 3300, txOne, "202612050000001"),
		confirmed("2026-12-06", 9999, txTwo, "202612050000001"),
	}
	r.reconcile()
	r.wantSettled(id, "2026-12-05", 3300, txOne)
	r.wantUnchanged(other, "shipped")
	var after time.Time
	if err := r.pool.QueryRow(context.Background(), `select updated_at from orders where id = $1`, id).Scan(&after); err != nil || !after.Equal(stamped) {
		t.Fatalf("a repeat rewrote the order: %v then %v (%v)", stamped, after, err)
	}
}

func TestReconcile_AnUnknownLifecycleSettlesNothing(t *testing.T) {
	r := newPayoutRig(t)
	shipped := r.order("shipped", "202612050000001", "2026-12-05")
	r.acq.payouts = []acquirer.Payout{confirmed("2026-12-05", 1, txOne, "202612059999999", "")}
	r.reconcile()
	r.wantUnchanged(shipped, "shipped")
}

// A payout lists only the merchant's own captures, so another merchant's lifecycle ID reaches this shop only as an ID it
// has no order for, or as the ID of an order that is not shipped here: neither settles.
func TestReconcile_AnotherMerchantsLifecycleDoesNotSettleAnOrderThatIsNotShipped(t *testing.T) {
	r := newPayoutRig(t)
	shipped := r.order("shipped", "202612050000001", "2026-12-05")
	paid := r.order("paid", "202612050000002", "")
	refunded := r.order("refunded", "202612050000004", "2026-12-05")
	r.acq.payouts = []acquirer.Payout{confirmed("2026-12-05", 1, txOne, "202612059999999", "202612050000002", "202612050000004")}
	r.reconcile()
	for id, status := range map[string]string{shipped: "shipped", paid: "paid", refunded: "refunded"} {
		r.wantUnchanged(id, status)
	}
}

func TestReconcile_AMalformedPayoutIsSkippedWithoutAnError(t *testing.T) {
	r := newPayoutRig(t)
	id := r.order("shipped", "202612050000001", "2026-12-05")
	badDate := confirmed("yesterday", 3300, txOne, "202612050000001")
	badHash := confirmed("2026-12-05", 3300, "0xnothex", "202612050000001")
	r.acq.payouts = []acquirer.Payout{badDate, badHash}
	r.reconcile() // fails the test on an error
	r.wantUnchanged(id, "shipped")
}

func TestReconcile_OnlyAConfirmedUsdPayoutSettles(t *testing.T) {
	r := newPayoutRig(t)
	for _, status := range []string{"pending", "sent", "reverted", "no_address", "nothing_due", "paid"} {
		id := r.order("shipped", fmt.Sprintf("2026120500000%02d", len(status)), "2026-12-05")
		p := confirmed("2026-12-05", 3300, txOne, fmt.Sprintf("2026120500000%02d", len(status)))
		p.Status = status
		r.acq.payouts = []acquirer.Payout{p}
		r.reconcile()
		r.wantUnchanged(id, "shipped")
	}
	euro := confirmed("2026-12-05", 3300, txOne, "202612050000001")
	euro.Currency = "EUR"
	noHash := confirmed("2026-12-05", 3300, "", "202612050000001")
	zero := confirmed("2026-12-05", 0, txOne, "202612050000001")
	id := r.order("shipped", "202612050000001", "2026-12-05")
	for _, p := range []acquirer.Payout{euro, noHash, zero} {
		r.acq.payouts = []acquirer.Payout{p}
		r.reconcile()
		r.wantUnchanged(id, "shipped")
	}
}

func TestReconcile_ConcurrentPollsSettleOnce(t *testing.T) {
	r := newPayoutRig(t)
	id := r.order("shipped", "202612050000001", "2026-12-05")
	r.acq.payouts = []acquirer.Payout{confirmed("2026-12-05", 3300, txOne, "202612050000001")}
	errs := make([]error, 8)
	dbtest.Concurrently(8, func(i int) { errs[i] = r.svc.Reconcile(context.Background()) })
	for _, err := range errs {
		if err != nil {
			t.Fatalf("a concurrent reconcile failed: %v", err)
		}
	}
	r.wantSettled(id, "2026-12-05", 3300, txOne)
}

func TestReconcile_AsksForTheDatesOfTheShippedOrders(t *testing.T) {
	r := newPayoutRig(t)
	r.reconcile()
	if r.acq.calls() != 0 {
		t.Fatalf("asked the acquirer with no order waiting: %v", r.acq.ranges)
	}
	r.order("shipped", "202612050000001", "2026-12-05")
	r.order("shipped", "202612090000002", "2026-12-09")
	r.reconcile()
	if want := [][2]string{{"2026-12-05", "2026-12-09"}}; fmt.Sprint(r.acq.ranges) != fmt.Sprint(want) {
		t.Fatalf("ranges %v, want %v", r.acq.ranges, want)
	}
}

func TestReconcile_ALongRangeIsAskedForInWindowsOfAtMost31Days(t *testing.T) {
	r := newPayoutRig(t)
	r.order("shipped", "202610010000001", "2026-10-01")
	r.order("shipped", "202612050000002", "2026-12-05")
	r.reconcile()
	for _, w := range r.acq.ranges {
		from, _ := time.Parse(time.DateOnly, w[0])
		to, _ := time.Parse(time.DateOnly, w[1])
		if to.Before(from) || to.Sub(from) > 30*24*time.Hour {
			t.Fatalf("window %v is not 1 to 31 days", w)
		}
	}
	if len(r.acq.ranges) < 2 || r.acq.ranges[0][0] != "2026-10-01" || r.acq.ranges[len(r.acq.ranges)-1][1] != "2026-12-05" {
		t.Fatalf("the windows %v do not cover 2026-10-01 to 2026-12-05", r.acq.ranges)
	}
}

func TestReconcile_AnAcquirerWithoutPayoutsIsQuietAndKeepsTheShopHealthy(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	r := newPayoutRig(t)
	id := r.order("shipped", "202612050000001", "2026-12-05")
	r.acq.err = acquirer.ErrNoPayouts
	r.reconcile()
	r.reconcile()
	r.wantUnchanged(id, "shipped")
	if n := strings.Count(logs.String(), "level=INFO"); n != 1 || !strings.Contains(logs.String(), "payout") || strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("want one info line about payouts across two polls, got:\n%s", logs.String())
	}
}

func TestReconcile_AnUnavailableAcquirerLeavesThePollForTheNextTick(t *testing.T) {
	r := newPayoutRig(t)
	id := r.order("shipped", "202612050000001", "2026-12-05")
	r.acq.err = &acquirer.Error{Code: acquirer.CodeUnavailable, Message: "down"}
	r.reconcile()
	r.wantUnchanged(id, "shipped")
	r.acq.err = nil
	r.acq.payouts = []acquirer.Payout{confirmed("2026-12-05", 3300, txOne, "202612050000001")}
	r.reconcile()
	r.wantSettled(id, "2026-12-05", 3300, txOne)
}

func TestReconcile_AnOtherFailureIsReturnedAndStopsNothingElse(t *testing.T) {
	r := newPayoutRig(t)
	r.order("shipped", "202612050000001", "2026-12-05")
	r.acq.err = &acquirer.Error{Code: acquirer.CodeUnauthorized, Message: "key"}
	if err := r.svc.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "payouts") {
		t.Fatalf("want the payout failure returned, got %v", err)
	}
}
