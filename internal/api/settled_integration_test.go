//go:build integration

package api

import (
	"context"
	"strings"
	"testing"
)

// settle gives a shipped order the payout a settled order has, as the reconciler's poll would.
func (sh *shop) settle(orderID string) {
	sh.t.Helper()
	if _, err := sh.pool.Exec(context.Background(), `update orders set status = 'settled', payout_date = '2026-12-05', payout_minor = 3300, payout_tx = '0x'||repeat('a', 64) where id = $1 and status = 'shipped'`, orderID); err != nil {
		sh.t.Fatal(err)
	}
}

func TestShip_KeepsTheBusinessDateOfTheCapture(t *testing.T) {
	sh := newPayShop(t)
	_, id := sh.pay()
	if code, body := sh.ship(id, "ship-date", admin...); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var date *string
	if err := sh.pool.QueryRow(context.Background(), `select capture_business_date::text from orders where id = $1`, id).Scan(&date); err != nil {
		t.Fatal(err)
	}
	if date == nil || *date != "2026-12-05" { // the mock queues on the fake clock's day
		t.Fatalf("capture business date %v, want 2026-12-05", date)
	}
}

func TestShip_ASettledOrderComesBackUnchangedAndCapturesNothingMore(t *testing.T) {
	sh := newPayShop(t)
	_, id := sh.pay()
	if code, _ := sh.ship(id, "s1", admin...); code != 200 {
		t.Fatal(code)
	}
	sh.settle(id)
	before := sh.calls()
	code, body := sh.ship(id, "s2", admin...)
	if code != 200 || !strings.Contains(body, `"status":"settled"`) {
		t.Fatalf("%d %s", code, body)
	}
	if got := sh.calls().since(before); got != (calls{}) {
		t.Fatalf("a ship of a settled order called the acquirer: %+v", got)
	}
}

func TestRefund_ASettledOrderIsRefundedItsFullTotal(t *testing.T) {
	sh := newPayShop(t)
	_, id := sh.pay()
	if code, _ := sh.ship(id, "s1", admin...); code != 200 {
		t.Fatal(code)
	}
	sh.settle(id)
	before := sh.calls()
	code, body := sh.refund(id, "r-settled", admin...)
	wantRefunded(t, code, body)
	if got := sh.calls().since(before); got != (calls{refunds: 1}) {
		t.Fatalf("calls %+v", got)
	}
	if code2, body2 := sh.refund(id, "r-settled", admin...); code2 != 200 || body2 != body {
		t.Fatalf("duplicate: %d %s", code2, body2)
	}
}
