//go:build integration

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/dbtest"
)

func (sh *shop) ship(orderID, key string, extra ...string) (int, string) {
	return sh.orderPost("ship", orderID, key, extra...)
}

func (sh *shop) refund(orderID, key string, extra ...string) (int, string) {
	return sh.orderPost("refund", orderID, key, extra...)
}

func (sh *shop) orderPost(action, orderID, key string, extra ...string) (int, string) {
	rec := sh.callAllowing5xx(sh.router, "POST", "/v1/orders/"+orderID+"/"+action, key, "", extra...)
	return rec.Code, rec.Body.String()
}

var admin = []string{"Authorization", "Bearer " + testAdminKey}

// mockAuth is the mock acquirer's record of an order's authorization.
type mockAuth struct {
	Captured, Refunded int64
	Status             string
}

func (sh *shop) authorization(orderID string) (a mockAuth) {
	sh.t.Helper()
	err := sh.pool.QueryRow(context.Background(),
		`select a.captured_minor, a.refunded_minor, a.status from mock_authorizations a join orders o on o.lifecycle_id = a.lifecycle_id where o.id = $1`,
		orderID).Scan(&a.Captured, &a.Refunded, &a.Status)
	if err != nil {
		sh.t.Fatal(err)
	}
	return a
}

func (sh *shop) captured(orderID string) int64 { return sh.authorization(orderID).Captured }

func TestShip_AdminKeyRequired(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	for name, hdr := range map[string][]string{
		"missing": nil, "wrong": {"Authorization", "Bearer not-the-key"}, "wrong scheme": {"Authorization", "Basic " + testAdminKey},
	} {
		t.Run(name, func(t *testing.T) {
			if code, body := sh.ship(orderID, "k-"+name, hdr...); code != 401 || !strings.Contains(body, `"error":"unauthorized"`) {
				t.Fatalf("%d %s", code, body)
			}
		})
	}
	t.Run("unconfigured", func(t *testing.T) {
		open := newShopOn(t, dbtest.New(t), shopOptions{}) // no admin key
		_, id := open.pay()
		for _, hdr := range [][]string{nil, {"Authorization", "Bearer "}, admin} {
			if code, _ := open.ship(id, "k-open", hdr...); code != 401 {
				t.Fatalf("an unconfigured admin key must refuse everyone, got %d for %v", code, hdr)
			}
		}
	})
	if status, _ := sh.orderStatus(orderID); status != "paid" || sh.captured(orderID) != 0 {
		t.Fatalf("a refused ship changed the order: %s", status)
	}
}

func TestShip_DuplicateAndConcurrentShipsMakeOneCapture(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	code, body := sh.ship(orderID, "ship-1", admin...)
	if code != 200 || !strings.Contains(body, `"status":"shipped"`) || !strings.Contains(body, `"shipped_at"`) {
		t.Fatalf("%d %s", code, body)
	}
	if status, capture := sh.orderStatus(orderID); status != "shipped" || capture == nil || !strings.HasPrefix(*capture, "cap_") {
		t.Fatalf("%s %v", status, capture)
	}
	if code2, body2 := sh.ship(orderID, "ship-1", admin...); code2 != 200 || body2 != body {
		t.Fatalf("duplicate: %d %s", code2, body2)
	}
	if code3, body3 := sh.ship(orderID, "ship-2", admin...); code3 != 200 || !strings.Contains(body3, `"status":"shipped"`) {
		t.Fatalf("a second key: %d %s", code3, body3)
	}
	if sh.acq.captures.Load() != 1 || sh.captured(orderID) != 3500 {
		t.Fatalf("captures %d, captured %d", sh.acq.captures.Load(), sh.captured(orderID))
	}
	if _, ok := sh.acq.captureKeys.Load(orderID); !ok {
		t.Fatal("the capture was not keyed by the order ID")
	}

	for name, keyFor := range map[string]func(int) string{
		"same key": func(int) string { return "conc-same" }, "different keys": func(i int) string { return fmt.Sprintf("conc-%d", i) },
	} {
		t.Run(name, func(t *testing.T) {
			_, id := sh.pay()
			before := sh.acq.captures.Load()
			dbtest.Concurrently(20, func(i int) {
				if code, body := sh.ship(id, keyFor(i), admin...); code != 200 || !strings.Contains(body, `"status":"shipped"`) {
					t.Errorf("ship %d: %d %s", i, code, body)
				}
			})
			if sh.captured(id) != 3500 || sh.acq.captures.Load()-before != 1 {
				t.Fatalf("captured %d with %d capture calls", sh.captured(id), sh.acq.captures.Load()-before)
			}
		})
	}
}

func TestShip_NotPaid_409(t *testing.T) {
	sh := newPayShop(t)
	ctx := context.Background()
	_, refunding := sh.pay()
	sh.acq.reverseHook = func(context.Context, acquirer.Acquirer, string) error {
		return &acquirer.Error{Code: acquirer.CodeUnavailable}
	}
	if code, body := sh.refund(refunding, "r-down", admin...); code != 503 {
		t.Fatalf("refund to reach refunding: %d %s", code, body)
	}
	sh.acq.reverseHook = nil
	_, refunded := sh.pay()
	if code, body := sh.refund(refunded, "r-ok", admin...); code != 200 {
		t.Fatalf("refund to reach refunded: %d %s", code, body)
	}
	orders := map[string]string{"refunding": refunding, "refunded": refunded}
	for _, status := range []string{"capture_failed", "refund_failed"} {
		_, id := sh.pay()
		if _, err := sh.pool.Exec(ctx, "update orders set status = $2 where id = $1", id, status); err != nil {
			t.Fatal(err)
		}
		orders[status] = id
	}
	before := sh.acq.captures.Load()
	for status, id := range orders {
		t.Run(status, func(t *testing.T) {
			if code, body := sh.ship(id, "ship-"+status, admin...); code != 409 || !strings.Contains(body, `"error":"wrong_state"`) {
				t.Fatalf("%d %s", code, body)
			}
			if got, _ := sh.orderStatus(id); got != status {
				t.Fatalf("the refused ship moved the order to %s", got)
			}
		})
	}
	if n := sh.acq.captures.Load() - before; n != 0 {
		t.Fatalf("%d capture calls for orders that cannot ship", n)
	}
	t.Run("shipped stays 200", func(t *testing.T) {
		_, id := sh.pay()
		if code, _ := sh.ship(id, "s1", admin...); code != 200 {
			t.Fatal(code)
		}
		if code, body := sh.ship(id, "s2", admin...); code != 200 || !strings.Contains(body, `"status":"shipped"`) {
			t.Fatalf("%d %s", code, body)
		}
	})
}

func TestShip_RoutesRefuseBadRequests(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	for name, c := range map[string]struct {
		id, key string
		status  int
	}{
		"unknown order":   {"ord_00000000000000000000000000000000", "k1", 404},
		"malformed order": {"nope", "k2", 404},
		"no key":          {orderID, "", 400},
	} {
		t.Run(name, func(t *testing.T) {
			if code, body := sh.ship(c.id, c.key, admin...); code != c.status {
				t.Fatalf("%d %s", code, body)
			}
		})
	}
	if status, _ := sh.orderStatus(orderID); status != "paid" {
		t.Fatal("a refused request shipped the order")
	}
}

func TestShip_AcquirerUnavailableAnswers503AndLeavesOrderPaid(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	sh.acq.captureHook = func(context.Context, acquirer.Acquirer, string) error {
		return &acquirer.Error{Code: acquirer.CodeUnavailable}
	}
	code, body := sh.ship(orderID, "down", admin...)
	if code != 503 || !strings.Contains(body, `"error":"acquirer_unavailable"`) {
		t.Fatalf("%d %s", code, body)
	}
	if status, _ := sh.orderStatus(orderID); status != "paid" || sh.countWhere("idempotency", "key = 'down'") != 0 {
		t.Fatalf("status %s: the 503 must leave the order paid and unstored", status)
	}
	sh.acq.captureHook = nil
	if code, _ := sh.ship(orderID, "down", admin...); code != 200 {
		t.Fatalf("retry with the same key: %d", code)
	}
}

func TestReconcile_ShipsPaidOrderPastDelay(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	ctx := context.Background()
	if err := sh.orders.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if status, _ := sh.orderStatus(orderID); status != "paid" {
		t.Fatalf("shipped before the delay: %s", status)
	}
	sh.clock.Advance(testShipDelay + time.Second)
	if err := sh.orders.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	status, capture := sh.orderStatus(orderID)
	if status != "shipped" || capture == nil || sh.captured(orderID) != 3500 {
		t.Fatalf("%s %v", status, capture)
	}
	if err := sh.orders.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if sh.acq.captures.Load() != 1 {
		t.Fatalf("%d captures after a second pass", sh.acq.captures.Load())
	}
}

func TestReconcile_AFailedUnitDoesNotStopTheRest(t *testing.T) {
	sh := newPayShop(t)
	_, first := sh.pay()
	_, second := sh.pay()
	sh.clock.Advance(testShipDelay + time.Second)
	sh.acq.captureHook = func(_ context.Context, _ acquirer.Acquirer, lifecycleID string) error {
		if sh.acq.captures.Load() == 1 {
			return errors.New("boom")
		}
		return nil
	}
	err := sh.orders.Reconcile(context.Background())
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("the failed unit's error must come back from Reconcile, got %v", err)
	}
	shipped := 0
	for _, id := range []string{first, second} {
		if status, _ := sh.orderStatus(id); status == "shipped" {
			shipped++
		}
	}
	if shipped != 1 {
		t.Fatalf("%d shipped, want the unit after the failed one to run", shipped)
	}
}

func TestGetOrder_CopiedItemsAndNotFound(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	var order struct {
		ID, Kind, Status, Currency string
		CheckoutSessionID          string `json:"checkout_session_id"`
		TotalMinor                 int64  `json:"total_minor"`
		Items                      []struct {
			Name            string
			Quantity        int
			UnitAmountMinor int64 `json:"unit_amount_minor"`
		}
	}
	getJSON(t, sh, "/v1/orders/"+orderID, 200, &order)
	if order.ID != orderID || order.Kind != "goods" || order.Status != "paid" || order.Currency != "usd" || order.TotalMinor != 3500 ||
		len(order.Items) != 1 || order.Items[0].Name != "Black Tee (M)" || order.Items[0].UnitAmountMinor != 3500 {
		t.Fatalf("%+v", order)
	}
	for _, id := range []string{"ord_00000000000000000000000000000000", "nope", "ord_ZZ", "cs_00000000000000000000000000000000"} {
		getJSON(t, sh, "/v1/orders/"+id, 404, nil)
	}
}
