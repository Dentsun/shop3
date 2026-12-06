//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/dbtest"
)

// calls counts the money calls the spy has seen.
type calls struct{ captures, reverses, refunds int64 }

func (sh *shop) calls() calls {
	return calls{sh.acq.captures.Load(), sh.acq.reverses.Load(), sh.acq.refunds.Load()}
}

func (c calls) since(before calls) calls {
	return calls{c.captures - before.captures, c.reverses - before.reverses, c.refunds - before.refunds}
}

// reconcile runs one pass with a deadline, so a unit that waits on its own lock fails the test instead of hanging it.
func (sh *shop) reconcile() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return sh.orders.Reconcile(ctx)
}

func (sh *shop) failures(orderID string) (n int) {
	sh.t.Helper()
	if err := sh.pool.QueryRow(context.Background(), "select acquirer_failures from orders where id = $1", orderID).Scan(&n); err != nil {
		sh.t.Fatal(err)
	}
	return n
}

func (sh *shop) keyedBy(route, orderID string) bool {
	return sh.countWhere("idempotency", "caller = 'mock:"+testMerchant+"' and route = $1 and key = $2", "POST /v1/acquirer/"+route, orderID) == 1
}

// gate blocks a hook until opened, and says when the hook was entered.
type gate struct {
	entered, open chan struct{}
	once          sync.Once
}

func newGate() *gate { return &gate{entered: make(chan struct{}), open: make(chan struct{})} }

func (g *gate) hook(context.Context, acquirer.Acquirer, string) error {
	g.once.Do(func() { close(g.entered) })
	<-g.open
	return nil
}

func wantRefunded(t *testing.T, code int, body string) {
	t.Helper()
	if code != 200 || !strings.Contains(body, `"status":"refunded"`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestRefund_BeforeShip_ReversesOnce(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	before := sh.calls()
	code, body := sh.refund(orderID, "r1", admin...)
	wantRefunded(t, code, body)
	if got := sh.calls().since(before); got != (calls{reverses: 1}) {
		t.Fatalf("calls %+v", got)
	}
	if a := sh.authorization(orderID); a.Status != "reversed" || a.Captured != 0 || a.Refunded != 0 {
		t.Fatalf("mock authorization %+v", a)
	}
	if !sh.keyedBy("reversals", orderID) {
		t.Fatal("the reversal was not keyed by the order ID")
	}
	if status, capture := sh.orderStatus(orderID); status != "refunded" || capture != nil {
		t.Fatalf("%s %v", status, capture)
	}
}

func TestRefund_AfterShip_RefundsOnce(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	if code, body := sh.ship(orderID, "s1", admin...); code != 200 {
		t.Fatalf("ship: %d %s", code, body)
	}
	before := sh.calls()
	code, body := sh.refund(orderID, "r1", admin...)
	wantRefunded(t, code, body)
	if got := sh.calls().since(before); got != (calls{refunds: 1}) {
		t.Fatalf("calls %+v", got)
	}
	if a := sh.authorization(orderID); a.Captured != 3500 || a.Refunded != 3500 {
		t.Fatalf("mock authorization %+v", a)
	}
	if !sh.keyedBy("refunds", orderID) {
		t.Fatal("the refund was not keyed by the order ID")
	}
	if status, capture := sh.orderStatus(orderID); status != "refunded" || capture == nil {
		t.Fatalf("a refund must keep the capture ID: %s %v", status, capture)
	}
}

func TestRefund_Duplicate(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	before := sh.calls()
	code, body := sh.refund(orderID, "r1", admin...)
	wantRefunded(t, code, body)
	if code2, body2 := sh.refund(orderID, "r1", admin...); code2 != 200 || body2 != body {
		t.Fatalf("same key: %d %s", code2, body2)
	}
	code3, body3 := sh.refund(orderID, "r2", admin...)
	wantRefunded(t, code3, body3)
	if got := sh.calls().since(before); got != (calls{reverses: 1}) {
		t.Fatalf("calls %+v", got)
	}
	rec := sh.callAllowing5xx(sh.router, "POST", "/v1/orders/"+orderID+"/refund", "r1", `{"reason":"other"}`, admin...)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"error":"idempotency_conflict"`) {
		t.Fatalf("same key, other body: %d %s", rec.Code, rec.Body)
	}
}

func TestRefund_Concurrent(t *testing.T) {
	sh := newPayShop(t)
	for name, keyFor := range map[string]func(int) string{
		"same key": func(int) string { return "conc-same" }, "different keys": func(i int) string { return fmt.Sprintf("conc-%d", i) },
	} {
		for _, shipped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, shipped %v", name, shipped), func(t *testing.T) {
				_, id := sh.pay()
				want := calls{reverses: 1}
				if shipped {
					if code, _ := sh.ship(id, "s-"+id, admin...); code != 200 {
						t.Fatal(code)
					}
					want = calls{refunds: 1}
				}
				before := sh.calls()
				dbtest.Concurrently(20, func(i int) {
					if code, body := sh.refund(id, keyFor(i), admin...); code != 200 || !strings.Contains(body, `"status":"refunded"`) {
						t.Errorf("refund %d: %d %s", i, code, body)
					}
				})
				if got := sh.calls().since(before); got != want {
					t.Fatalf("calls %+v, want %+v", got, want)
				}
			})
		}
	}
}

func TestRefund_NoPoolDeadlock(t *testing.T) {
	sh := newShopOn(t, dbtest.NewWithMaxConns(t, 4), shopOptions{adminKey: testAdminKey})
	_, id := sh.pay()
	dbtest.Concurrently(20, func(i int) {
		if code, body := sh.refund(id, fmt.Sprintf("small-%d", i), admin...); code != 200 {
			t.Errorf("refund %d: %d %s", i, code, body)
		}
	})
	if got := sh.calls(); got.reverses != 1 {
		t.Fatalf("calls %+v", got)
	}
}

func TestRefund_RacesShipDelay_OneAcquirerCall(t *testing.T) {
	t.Run("ship first", func(t *testing.T) {
		sh := newPayShop(t)
		_, id := sh.pay()
		sh.clock.Advance(testShipDelay + time.Second)
		g := newGate()
		sh.acq.captureHook = g.hook
		done := make(chan error, 1)
		go func() { done <- sh.reconcile() }()
		<-g.entered // the reconciler holds the order row across its capture
		var code int
		var body string
		refunded := make(chan struct{})
		go func() { code, body = sh.refund(id, "r1", admin...); close(refunded) }()
		lockWaiters(t, sh.pool)(1)
		close(g.open)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		<-refunded
		wantRefunded(t, code, body)
		if got := sh.calls(); got != (calls{captures: 1, refunds: 1}) {
			t.Fatalf("calls %+v", got)
		}
		if sh.failures(id) != 0 {
			t.Fatal("a lost race was counted")
		}
	})

	t.Run("ship listed, then loses the lock", func(t *testing.T) {
		sh := newPayShop(t)
		_, id := sh.pay()
		sh.clock.Advance(testShipDelay + time.Second)
		release, waiters := holdRow(t, sh, "orders", id)
		var code int
		var body string
		refunded := make(chan struct{})
		go func() { code, body = sh.refund(id, "r1", admin...); close(refunded) }()
		waiters(1) // the refund's intent update
		done := make(chan error, 1)
		go func() { done <- sh.reconcile() }()
		waiters(2) // the reconciler listed the order as paid and waits to lock it
		if err := release(); err != nil {
			t.Fatal(err)
		}
		<-refunded
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		wantRefunded(t, code, body)
		// Postgres usually grants the intent update first, so the ship finds the order refunding and the
		// authorization is reversed. If the ship won instead, it captured and the refund followed. Never both a
		// reversal and a capture.
		if got := sh.calls(); got != (calls{reverses: 1}) && got != (calls{captures: 1, refunds: 1}) {
			t.Fatalf("calls %+v", got)
		}
		if sh.failures(id) != 0 {
			t.Fatal("a lost race was counted")
		}
	})
}

func TestReconciler_RefundingBranchWaitsForInFlightRoute(t *testing.T) {
	sh := newPayShop(t)
	_, id := sh.pay()
	g := newGate()
	sh.acq.reverseHook = g.hook
	var code int
	var body string
	refunded := make(chan struct{})
	go func() { code, body = sh.refund(id, "r1", admin...); close(refunded) }()
	<-g.entered // the route committed refunding and holds the row across its reversal
	done := make(chan error, 1)
	go func() { done <- sh.reconcile() }()
	lockWaiters(t, sh.pool)(1)
	close(g.open)
	<-refunded
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantRefunded(t, code, body)
	if got := sh.calls(); got != (calls{reverses: 1}) {
		t.Fatalf("calls %+v", got)
	}
}

func TestRefund_CapturedButNotMarkedShipped_RecoversThenRefunds(t *testing.T) {
	sh := newPayShop(t)
	_, id := sh.pay()
	sh.acq.captureHook = func(ctx context.Context, inner acquirer.Acquirer, lifecycleID string) error {
		if _, err := inner.Capture(ctx, lifecycleID, 3500, true, id); err != nil {
			return err
		}
		return errors.New("crash after capture")
	}
	if code, body := sh.ship(id, "s1", admin...); code != 500 {
		t.Fatalf("ship: %d %s", code, body)
	}
	if status, _ := sh.orderStatus(id); status != "paid" {
		t.Fatalf("status %s", status)
	}
	sh.acq.captureHook = nil
	before := sh.calls()
	code, body := sh.refund(id, "r1", admin...)
	wantRefunded(t, code, body)
	if status, capture := sh.orderStatus(id); status != "refunded" || capture == nil || !strings.HasPrefix(*capture, "cap_") {
		t.Fatalf("the recovered capture ID must be saved: %s %v", status, capture)
	}
	if a := sh.authorization(id); a.Captured != 3500 || a.Refunded != 3500 {
		t.Fatalf("the replayed capture moved money: %+v", a)
	}
	if got := sh.calls().since(before); got != (calls{reverses: 1, captures: 1, refunds: 1}) {
		t.Fatalf("calls %+v", got)
	}
}

func TestRefund_AcquirerUnavailable_503LeavesRefunding(t *testing.T) {
	sh := newPayShop(t)
	_, id := sh.pay()
	if code, _ := sh.ship(id, "s1", admin...); code != 200 {
		t.Fatal(code)
	}
	sh.acq.refundHook = func(context.Context, acquirer.Acquirer, string) error {
		return &acquirer.Error{Code: acquirer.CodeUnavailable}
	}
	code, body := sh.refund(id, "down", admin...)
	if code != 503 || !strings.Contains(body, `"error":"acquirer_unavailable"`) {
		t.Fatalf("%d %s", code, body)
	}
	if status, _ := sh.orderStatus(id); status != "refunding" || sh.countWhere("idempotency", "key = 'down'") != 0 || sh.failures(id) != 0 {
		t.Fatalf("status %s: the 503 must leave the order refunding, unstored and uncounted", status)
	}
}

func TestRefund_AdminKeyAndBadRequests(t *testing.T) {
	sh := newPayShop(t)
	_, id := sh.pay()
	for name, c := range map[string]struct {
		id, key string
		hdr     []string
		status  int
	}{
		"missing key":     {id, "k1", nil, 401},
		"wrong key":       {id, "k2", []string{"Authorization", "Bearer not-the-key"}, 401},
		"unknown order":   {"ord_00000000000000000000000000000000", "k3", admin, 404},
		"malformed order": {"nope", "k4", admin, 404},
		"no key":          {id, "", admin, 400},
	} {
		t.Run(name, func(t *testing.T) {
			if code, body := sh.refund(c.id, c.key, c.hdr...); code != c.status {
				t.Fatalf("%d %s", code, body)
			}
			if status, _ := sh.orderStatus(id); status != "paid" {
				t.Fatalf("a refused request moved the order to %s", status)
			}
		})
	}
	if got := sh.calls(); got != (calls{}) {
		t.Fatalf("calls %+v", got)
	}
}

func TestReconciler_Refunding_Resends(t *testing.T) {
	for _, shipped := range []bool{false, true} {
		t.Run(fmt.Sprintf("shipped %v", shipped), func(t *testing.T) {
			sh := newPayShop(t)
			_, id := sh.pay()
			down := func(context.Context, acquirer.Acquirer, string) error {
				return &acquirer.Error{Code: acquirer.CodeUnavailable}
			}
			sh.acq.reverseHook = down
			if shipped {
				if code, _ := sh.ship(id, "s1", admin...); code != 200 {
					t.Fatal(code)
				}
				sh.acq.reverseHook, sh.acq.refundHook = nil, down
			}
			if code, body := sh.refund(id, "r1", admin...); code != 503 {
				t.Fatalf("%d %s", code, body)
			}
			sh.acq.reverseHook, sh.acq.refundHook = nil, nil
			if err := sh.reconcile(); err != nil {
				t.Fatal(err)
			}
			if status, _ := sh.orderStatus(id); status != "refunded" {
				t.Fatalf("status %s", status)
			}
			a := sh.authorization(id)
			if shipped && (a.Captured != 3500 || a.Refunded != 3500) || !shipped && (a.Status != "reversed" || a.Captured != 0) {
				t.Fatalf("mock authorization %+v", a)
			}
			before := sh.calls()
			code, body := sh.refund(id, "r1", admin...)
			wantRefunded(t, code, body)
			if got := sh.calls().since(before); got != (calls{}) {
				t.Fatalf("the retry made calls %+v", got)
			}
		})
	}
}

func TestReconciler_CapsRetries_TerminalState(t *testing.T) {
	notFound := func(context.Context, acquirer.Acquirer, string) error {
		return &acquirer.Error{Code: acquirer.CodeNotFound}
	}

	t.Run("capture", func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })
		terminalLines := func() (lines []map[string]any) {
			for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
				var rec map[string]any
				if json.Unmarshal(line, &rec) == nil && rec["msg"] == "order step failed for good" {
					lines = append(lines, rec)
				}
			}
			return lines
		}

		sh := newPayShop(t)
		_, id := sh.pay()
		sh.clock.Advance(testShipDelay + time.Second)
		sh.acq.captureHook = notFound
		for range 9 {
			_ = sh.reconcile() // a counted refusal still comes back as the unit's error
		}
		if status, _ := sh.orderStatus(id); status != "paid" || sh.failures(id) != 9 {
			t.Fatalf("after 9 passes: %s with %d failures", status, sh.failures(id))
		}
		if n := len(terminalLines()); n != 0 {
			t.Fatalf("after 9 passes the terminal step was logged %d times", n)
		}
		_ = sh.reconcile()
		if status, _ := sh.orderStatus(id); status != "capture_failed" || sh.failures(id) != 10 {
			t.Fatalf("after 10 passes: %s with %d failures", status, sh.failures(id))
		}
		before := sh.calls()
		_ = sh.reconcile()
		if got := sh.calls().since(before); got != (calls{}) {
			t.Fatalf("a terminal order was retried: %+v", got)
		}
		lines := terminalLines()
		if len(lines) != 1 {
			t.Fatalf("the terminal step was logged %d times, want once: %s", len(lines), logs.String())
		}
		// P4: the line carries the order, the status and the acquirer's code, nothing more.
		rec := lines[0]
		delete(rec, "time")
		delete(rec, "level")
		delete(rec, "msg")
		want := map[string]any{"order": id, "status": "capture_failed", "code": acquirer.CodeNotFound}
		if fmt.Sprint(rec) != fmt.Sprint(want) {
			t.Fatalf("terminal line %v, want %v", rec, want)
		}
	})

	t.Run("refund", func(t *testing.T) {
		sh := newPayShop(t)
		_, id := sh.pay()
		sh.acq.reverseHook = notFound
		if code, body := sh.refund(id, "r1", admin...); code != 500 {
			t.Fatalf("%d %s", code, body)
		}
		if status, _ := sh.orderStatus(id); status != "refunding" || sh.failures(id) != 0 {
			t.Fatalf("the route's failure: %s with %d failures", status, sh.failures(id))
		}
		for range 10 {
			_ = sh.reconcile()
		}
		if status, _ := sh.orderStatus(id); status != "refund_failed" || sh.failures(id) != 10 {
			t.Fatalf("after 10 passes: %s with %d failures", status, sh.failures(id))
		}
	})

	t.Run("unavailable", func(t *testing.T) {
		sh := newPayShop(t)
		_, id := sh.pay()
		sh.clock.Advance(testShipDelay + time.Second)
		sh.acq.captureHook = func(context.Context, acquirer.Acquirer, string) error {
			return &acquirer.Error{Code: acquirer.CodeUnavailable}
		}
		for pass := 1; pass <= 3; pass++ {
			if err := sh.reconcile(); err != nil {
				t.Fatal(err)
			}
			if n := sh.failures(id); n != pass {
				t.Fatalf("pass %d counted %d failures", pass, n)
			}
		}
	})
}

func TestReconciler_TerminalOrderLeftAlone(t *testing.T) {
	sh := newPayShop(t)
	ctx := context.Background()
	ids := map[string]string{}
	for _, status := range []string{"capture_failed", "refund_failed"} {
		_, id := sh.pay()
		if _, err := sh.pool.Exec(ctx, "update orders set status = $2 where id = $1", id, status); err != nil {
			t.Fatal(err)
		}
		ids[status] = id
	}
	sh.clock.Advance(testShipDelay + time.Second)
	if err := sh.reconcile(); err != nil {
		t.Fatal(err)
	}
	for status, id := range ids {
		for _, post := range []func(string, string, ...string) (int, string){sh.ship, sh.refund} {
			if code, body := post(id, "k-"+status, admin...); code != 409 || !strings.Contains(body, `"error":"wrong_state"`) {
				t.Fatalf("%s: %d %s", status, code, body)
			}
		}
		if got, _ := sh.orderStatus(id); got != status {
			t.Fatalf("%s became %s", status, got)
		}
	}
	if got := sh.calls(); got != (calls{}) {
		t.Fatalf("calls %+v", got)
	}
}
