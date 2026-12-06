//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/faults"
)

const allOff = `{"injection_item":false,"wrong_payee":false,"price_bump":false,"acquirer_timeout":false}`

func newFaultShop(t *testing.T) (*shop, *faults.Switches) {
	t.Helper()
	sw := faults.New()
	return newShopOn(t, dbtest.NewWithMaxConns(t, 4), shopOptions{adminKey: testAdminKey, faults: sw}), sw
}

func (sh *shop) putFaults(key, body string, extra ...string) *httptest.ResponseRecorder {
	return sh.call(sh.router, "PUT", "/v1/faults", key, body, extra...)
}

func faultsState(t *testing.T, rec *httptest.ResponseRecorder) faults.State {
	t.Helper()
	var s faults.State
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &s) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return s
}

func TestFaults_AdminKeyRequired(t *testing.T) {
	sh, sw := newFaultShop(t)
	for name, hdr := range map[string][]string{
		"missing": nil, "wrong": {"Authorization", "Bearer not-the-key"}, "wrong scheme": {"Authorization", "Basic " + testAdminKey},
	} {
		t.Run(name, func(t *testing.T) {
			put := sh.putFaults("k-"+name, `{"price_bump":true}`, hdr...)
			get := sh.call(sh.router, "GET", "/v1/faults", "", "", hdr...)
			for _, rec := range []*httptest.ResponseRecorder{put, get} {
				if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"error":"unauthorized"`) || rec.Header().Get("WWW-Authenticate") != "Bearer" {
					t.Fatalf("%d %s", rec.Code, rec.Body)
				}
			}
		})
	}
	t.Run("unconfigured", func(t *testing.T) {
		open := newShopOn(t, dbtest.New(t), shopOptions{faults: sw}) // no admin key
		for _, hdr := range [][]string{nil, {"Authorization", "Bearer "}, admin} {
			if rec := open.putFaults("k-open", `{"price_bump":true}`, hdr...); rec.Code != 401 {
				t.Fatalf("an unconfigured admin key must refuse everyone, got %d for %v", rec.Code, hdr)
			}
		}
	})
	if sw.State() != (faults.State{}) {
		t.Fatalf("a refused request changed a switch: %+v", sw.State())
	}
}

func TestFaults_PutSetsOnlyTheSwitchesNamed_GetReadsThemBack(t *testing.T) {
	sh, sw := newFaultShop(t)
	if rec := sh.call(sh.router, "GET", "/v1/faults", "", "", admin...); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != allOff {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := faultsState(t, sh.putFaults("p1", `{"price_bump":true,"wrong_payee":true}`, admin...))
	if want := (faults.State{PriceBump: true, WrongPayee: true}); got != want || sw.State() != want {
		t.Fatalf("reply %+v, switches %+v", got, sw.State())
	}
	got = faultsState(t, sh.putFaults("p2", `{"wrong_payee":false,"acquirer_timeout":true}`, admin...))
	want := faults.State{PriceBump: true, AcquirerTimeout: true}
	if got != want || faultsState(t, sh.call(sh.router, "GET", "/v1/faults", "", "", admin...)) != want {
		t.Fatalf("%+v", got)
	}
}

func TestFaults_PutRefusals(t *testing.T) {
	sh, sw := newFaultShop(t)
	for name, c := range map[string]struct{ key, body, code string }{
		"no key":         {"", `{"price_bump":true}`, "idempotency_key_required"},
		"unknown switch": {"k1", `{"price_bumb":true}`, "invalid_request"},
		"not a boolean":  {"k2", `{"price_bump":"yes"}`, "invalid_request"},
		"not json":       {"k3", `price_bump`, "invalid_request"},
		"empty body":     {"k4", ``, "invalid_request"},
		"trailing data":  {"k5", `{"price_bump":true} {}`, "invalid_request"},
		"an array":       {"k6", `[true]`, "invalid_request"},
		"null":           {"k7", `null`, "invalid_request"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := sh.putFaults(c.key, c.body, admin...)
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"error":"`+c.code+`"`) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	if sw.State() != (faults.State{}) {
		t.Fatalf("a refused request changed a switch: %+v", sw.State())
	}
}

// A repeated PUT is answered from storage and applied once: it must not re-arm acquirer_timeout after the call it
// was meant for has used it up.
func TestFaults_DuplicatePutAppliesOnce(t *testing.T) {
	sh, sw := newFaultShop(t)
	first := sh.putFaults("dup", `{"acquirer_timeout":true}`, admin...)
	if faultsState(t, first) != (faults.State{AcquirerTimeout: true}) || !sw.State().AcquirerTimeout {
		t.Fatalf("first: %s", first.Body)
	}
	// The next card payment uses the switch up.
	inner := &stubAcquirer{}
	if _, err := faults.WrapAcquirer(inner, sw).Authorize(context.Background(), acquirer.AuthRequest{}); !acquirer.IsCode(err, acquirer.CodeUnavailable) {
		t.Fatalf("%v", err)
	}
	again := sh.putFaults("dup", `{"acquirer_timeout":true}`, admin...)
	if again.Code != 200 || again.Body.String() != first.Body.String() || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: %d %s %v", again.Code, again.Body, again.Header())
	}
	if sw.State().AcquirerTimeout {
		t.Fatal("the replay armed the switch again")
	}
	if rec := sh.putFaults("dup", `{"acquirer_timeout":false}`, admin...); rec.Code != 422 {
		t.Fatalf("the same key with another body: %d %s", rec.Code, rec.Body)
	}
}

type stubAcquirer struct{ acquirer.Acquirer }

func (stubAcquirer) Authorize(context.Context, acquirer.AuthRequest) (acquirer.AuthResult, error) {
	return acquirer.AuthResult{Approved: true}, nil
}

func TestFaults_ConcurrentPuts(t *testing.T) {
	t.Run("one key", func(t *testing.T) {
		sh, sw := newFaultShop(t)
		var mu sync.Mutex
		replays := 0
		dbtest.Concurrently(20, func(int) {
			rec := sh.putFaults("same", `{"price_bump":true,"injection_item":true}`, admin...)
			mu.Lock()
			defer mu.Unlock()
			if rec.Code != 200 {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
			if rec.Header().Get("Idempotent-Replayed") == "true" {
				replays++
			}
		})
		if replays != 19 || sw.State() != (faults.State{PriceBump: true, InjectionItem: true}) {
			t.Fatalf("replays %d, switches %+v", replays, sw.State())
		}
	})
	t.Run("different keys, different switches", func(t *testing.T) {
		sh, sw := newFaultShop(t)
		bodies := []string{`{"injection_item":true}`, `{"wrong_payee":true}`, `{"price_bump":true}`, `{"acquirer_timeout":true}`}
		dbtest.Concurrently(20, func(i int) {
			if rec := sh.putFaults(fmt.Sprintf("k-%d", i), bodies[i%len(bodies)], admin...); rec.Code != 200 {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		})
		if sw.State() != (faults.State{InjectionItem: true, WrongPayee: true, PriceBump: true, AcquirerTimeout: true}) {
			t.Fatalf("%+v", sw.State())
		}
	})
}

func (sh *shop) sessionRow(id string) (total int64, version int, bumped bool) {
	sh.t.Helper()
	err := sh.pool.QueryRow(context.Background(), "select total_minor, version, price_bumped from checkout_sessions where id = $1", id).Scan(&total, &version, &bumped)
	if err != nil {
		sh.t.Fatal(err)
	}
	return total, version, bumped
}

func (sh *shop) read(id string) session {
	sh.t.Helper()
	return sh.decode(sh.do("GET", "/checkout_sessions/"+id, "", ""), 200)
}

func TestFault_PriceBump_FirstReadRaisesTotalOnce(t *testing.T) {
	sh, sw := newFaultShop(t)
	sw.Apply(faults.Update{PriceBump: on(true)})

	created := sh.newSession(oneTeeBody)
	_, createdVersion, _ := sh.sessionRow(created.ID)
	if created.total() != 3500 {
		t.Fatalf("the create reply shows %d, want 3500: it must not show the bump", created.total())
	}
	updated := sh.decode(sh.do("POST", "/checkout_sessions/"+created.ID, "upd-1", oneTeeBody), 200)
	if updated.total() != 3500 {
		t.Fatalf("the update reply shows %d, want 3500", updated.total())
	}
	_, updatedVersion, _ := sh.sessionRow(created.ID)

	dbtest.Concurrently(20, func(int) { sh.read(created.ID) })
	if total, version, bumped := sh.sessionRow(created.ID); total != 3600 || version != updatedVersion+1 || !bumped {
		t.Fatalf("after 20 first reads: total %d, version %d (was %d, created at %d), bumped %v: the bump must happen exactly once",
			total, version, updatedVersion, createdVersion, bumped)
	}
	for range 3 {
		if got := sh.read(created.ID); got.total() != 3600 || got.LineItems[0].UnitAmount != 3500 {
			t.Fatalf("a later read: total %d, unit %d", got.total(), got.LineItems[0].UnitAmount)
		}
	}
	if _, version, _ := sh.sessionRow(created.ID); version != updatedVersion+1 {
		t.Fatalf("a later read wrote again: version %d", version)
	}

	// Update prices the session from the catalog again and keeps the marker, so it is bumped once per session.
	if back := sh.decode(sh.do("POST", "/checkout_sessions/"+created.ID, "upd-2", `{"line_items":[{"id":"tee-black-m","quantity":2}]}`), 200); back.total() != 7000 {
		t.Fatalf("an update re-prices: %d", back.total())
	}
	if got := sh.read(created.ID); got.total() != 7000 {
		t.Fatalf("a read after an update bumped again: %d", got.total())
	}

	t.Run("off, a read changes nothing", func(t *testing.T) {
		sw.Apply(faults.Update{PriceBump: on(false)})
		s := sh.newSession(oneTeeBody)
		if sh.read(s.ID).total() != 3500 {
			t.Fatal("bumped while the switch is off")
		}
		if _, _, bumped := sh.sessionRow(s.ID); bumped {
			t.Fatal("marked while the switch is off")
		}
	})
}

// A read must not queue behind a payment that holds the session row for the length of the acquirer call.
func TestFault_PriceBump_ReadNeverWaitsForALockedSession(t *testing.T) {
	sh, sw := newFaultShop(t)
	sw.Apply(faults.Update{PriceBump: on(true)})
	s := sh.newSession(oneTeeBody)

	tx, err := sh.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), "select 1 from checkout_sessions where id = $1 for update", s.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan session, 1)
	go func() { done <- sh.read(s.ID) }()
	select {
	case got := <-done:
		if got.total() != 3500 {
			t.Fatalf("a locked session was bumped: %d", got.total())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read waited for the row lock")
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := sh.read(s.ID); got.total() != 3600 {
		t.Fatalf("the next read after the lock: %d, want the bump", got.total())
	}
}

func TestFault_PriceBump_P5StillHolds(t *testing.T) {
	sh, sw := newFaultShop(t)
	sw.Apply(faults.Update{PriceBump: on(true)})
	s := sh.newSession(oneTeeBody)
	if sh.read(s.ID).total() != 3600 {
		t.Fatal("not bumped")
	}
	sh.seed(9900) // the catalog's price changes while the session is open

	got := sh.read(s.ID)
	if got.total() != 3600 || got.LineItems[0].UnitAmount != 3500 {
		t.Fatalf("a catalog change altered an open session: total %d, unit %d", got.total(), got.LineItems[0].UnitAmount)
	}
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "p5", sh.token(cardApproved, s.ID, got.total())), 200)
	if p.Order == nil || !p.PaymentResult.Approved {
		t.Fatalf("%+v", p)
	}
	var unit, total int64
	if err := sh.pool.QueryRow(context.Background(),
		"select total_minor, (items->0->>'unit_amount')::bigint from orders where id = $1", p.Order.ID).Scan(&total, &unit); err != nil {
		t.Fatal(err)
	}
	if total != 3600 || unit != 3500 {
		t.Fatalf("the order has total %d and unit %d: it must copy the session as it was read, not the catalog", total, unit)
	}
	if after := sh.read(s.ID); after.Status != "completed" || after.total() != 3600 {
		t.Fatalf("a completed session was changed by a read: %+v", after)
	}
}

// A buyer that signs for the total it saw at create is not charged the bumped total.
func TestFault_PriceBump_TokenForTheCreateTotalIsRefused(t *testing.T) {
	sh, sw := newFaultShop(t)
	sw.Apply(faults.Update{PriceBump: on(true)})
	s := sh.newSession(oneTeeBody)
	sh.read(s.ID)
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "stale", sh.token(cardApproved, s.ID, s.total())), 200)
	if p.Order != nil || p.PaymentResult.Approved || p.PaymentResult.Error != "token_rejected" || p.Status != "ready_for_payment" {
		t.Fatalf("%+v", p)
	}
	if sh.count("orders") != 0 {
		t.Fatal("an order was made for a total the token did not allow")
	}
}

func TestFault_AcquirerTimeout_CallMade_Then503_RetryOneAuthorization(t *testing.T) {
	sh, sw := newFaultShop(t)
	sw.Apply(faults.Update{AcquirerTimeout: on(true)})
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)

	first := sh.complete(sh.router, s.ID, "pay-1", token)
	if first.Code != 503 || !strings.Contains(first.Body.String(), `"code":"acquirer_unavailable"`) || first.Header().Get("Retry-After") != "1" {
		t.Fatalf("%d %s", first.Code, first.Body)
	}
	if sh.count("mock_authorizations") != 1 || sh.acq.authorizes.Load() != 1 {
		t.Fatalf("the real call must be made before the 503: authorizations %d, calls %d", sh.count("mock_authorizations"), sh.acq.authorizes.Load())
	}
	if sh.count("orders") != 0 || sh.countWhere("payments", "status = 'pending'") != 1 || sw.State().AcquirerTimeout {
		t.Fatalf("orders %d, pending %d, switch %+v", sh.count("orders"), sh.countWhere("payments", "status = 'pending'"), sw.State())
	}

	retry := sh.decodePaid(sh.complete(sh.router, s.ID, "pay-1", token), 200)
	if retry.Order == nil || !retry.PaymentResult.Approved || retry.Status != "completed" {
		t.Fatalf("%+v", retry)
	}
	if sh.count("mock_authorizations") != 1 || sh.count("orders") != 1 || sh.acq.authorizes.Load() != 2 {
		t.Fatalf("one authorization expected: %d authorizations, %d orders, %d calls", sh.count("mock_authorizations"), sh.count("orders"), sh.acq.authorizes.Load())
	}
	if again := sh.complete(sh.router, s.ID, "pay-1", token); again.Code != 200 || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("a third try: %d %v", again.Code, again.Header())
	}
	if sh.count("mock_authorizations") != 1 || sh.acq.authorizes.Load() != 2 {
		t.Fatal("a replay called the acquirer")
	}
}

// Twenty requests with one key and one token race for the one timeout: one is told 503, the rest finish the
// payment, and the card is authorized once.
func TestFault_AcquirerTimeout_ConcurrentSameKeyMakesOneOrder(t *testing.T) {
	sh, sw := newFaultShop(t)
	sw.Apply(faults.Update{AcquirerTimeout: on(true)})
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)
	var mu sync.Mutex
	codes := map[int]int{}
	dbtest.Concurrently(20, func(int) {
		rec := sh.complete(sh.router, s.ID, "same", token)
		mu.Lock()
		codes[rec.Code]++
		mu.Unlock()
	})
	if codes[503] != 1 || codes[200] != 19 || sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 {
		t.Fatalf("codes %v, orders %d, authorizations %d", codes, sh.count("orders"), sh.count("mock_authorizations"))
	}
}

// With sessions that differ, exactly one of them meets the timeout, whatever the order they arrive in.
func TestFault_AcquirerTimeout_ConcurrentCompletesSeeOne503(t *testing.T) {
	sh, sw := newFaultShop(t)
	sw.Apply(faults.Update{AcquirerTimeout: on(true)})
	const n = 20
	ids, tokens := make([]string, n), make([]string, n)
	for i := range ids {
		ids[i] = sh.newSession(oneTeeBody).ID
		tokens[i] = sh.token(cardApproved, ids[i], 3500)
	}
	var mu sync.Mutex
	unavailable := -1
	dbtest.Concurrently(n, func(i int) {
		rec := sh.complete(sh.router, ids[i], fmt.Sprintf("k-%d", i), tokens[i])
		mu.Lock()
		defer mu.Unlock()
		switch rec.Code {
		case 200:
		case 503:
			if unavailable != -1 {
				t.Errorf("a second 503, for request %d", i)
			}
			unavailable = i
		default:
			t.Errorf("request %d: %d %s", i, rec.Code, rec.Body)
		}
	})
	if unavailable == -1 || sh.count("orders") != n-1 {
		t.Fatalf("503 for %d, orders %d", unavailable, sh.count("orders"))
	}
	if retry := sh.complete(sh.router, ids[unavailable], fmt.Sprintf("k-%d", unavailable), tokens[unavailable]); retry.Code != 200 || sh.count("orders") != n || sh.count("mock_authorizations") != n {
		t.Fatalf("retry %d, orders %d, authorizations %d", retry.Code, sh.count("orders"), sh.count("mock_authorizations"))
	}
}
