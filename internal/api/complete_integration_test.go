//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/dbtest"
)

func TestComplete_B2_ApprovedCardMakesOneOrder(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(`{"line_items":[{"id":"tee-black-m","quantity":2}]}`)
	rec := sh.complete(sh.router, s.ID, "pay-1", sh.token(cardApproved, s.ID, 7000))
	p := sh.decodePaid(rec, 200)

	if p.Status != "completed" || p.Order == nil || !strings.HasPrefix(p.Order.ID, "ord_") || p.Order.CheckoutSessionID != s.ID ||
		p.Order.PermalinkURL != testPublicURL+"/v1/orders/"+p.Order.ID {
		t.Fatalf("%+v", p)
	}
	pr := p.PaymentResult
	if !pr.Approved || pr.ResponseCode != "00" || pr.ApprovalCode == "" || len(pr.LifecycleID) != 15 || pr.Error != "" {
		t.Fatalf("%+v", pr)
	}
	if sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 {
		t.Fatalf("orders %d, authorizations %d", sh.count("orders"), sh.count("mock_authorizations"))
	}
	if sh.countWhere("payments", "status = 'approved' and order_id = $1 and payment_token is null and amount_minor = 7000", p.Order.ID) != 1 {
		t.Fatal("the payment row is not approved, linked to the order and cleared of its token")
	}
	if got := sh.decode(sh.do("GET", "/checkout_sessions/"+s.ID, "", ""), 200); got.Status != "completed" {
		t.Fatalf("session reads %s", got.Status)
	}
}

func TestComplete_B2_DeclinedCardsKeepSessionOpen(t *testing.T) {
	sh := newPayShop(t)
	for card, code := range map[string]string{cardInsuff: "51", cardOverLimit: "61", cardNotPermit: "57", cardRestricted: "62"} {
		t.Run(code, func(t *testing.T) {
			s := sh.newSession(oneTeeBody)
			p := sh.decodePaid(sh.complete(sh.router, s.ID, "pay-"+code, sh.token(card, s.ID, 3500)), 200)
			if p.Status != "ready_for_payment" || p.Order != nil || p.PaymentResult.Approved || p.PaymentResult.ResponseCode != code {
				t.Fatalf("%+v", p)
			}
			declined := false
			for _, m := range p.Messages {
				declined = declined || m.Code == "payment_declined"
			}
			if !declined {
				t.Fatalf("no payment_declined message: %+v", p.Messages)
			}
			if sh.attempt(s.ID) != 2 {
				t.Fatalf("attempt %d, want 2", sh.attempt(s.ID))
			}
			if again := sh.decode(sh.do("GET", "/checkout_sessions/"+s.ID, "", ""), 200); len(again.Messages) != 0 {
				t.Fatalf("the message belongs to the reply only: %+v", again.Messages)
			}
			if sh.countWhere("payments", "session_id = $1 and status = 'declined' and response_code = $2 and payment_token is null", s.ID, code) != 1 {
				t.Fatal("declined payment row missing")
			}
		})
	}
	if sh.count("orders") != 0 {
		t.Fatal("a declined card made an order")
	}
}

func TestComplete_P1_DeclineThenNewTokenIsApproved(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(oneTeeBody)
	sh.decodePaid(sh.complete(sh.router, s.ID, "try-1", sh.token(cardInsuff, s.ID, 3500)), 200)
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "try-2", sh.token(cardApproved, s.ID, 3500)), 200)
	if p.Status != "completed" || p.Order == nil {
		t.Fatalf("%+v", p)
	}
	if sh.count("orders") != 1 || sh.count("mock_authorizations") != 2 {
		t.Fatalf("orders %d, authorizations %d: a decline and an approval make two", sh.count("orders"), sh.count("mock_authorizations"))
	}
	for _, key := range []string{s.ID + ":1", s.ID + ":2"} {
		if sh.countWhere("payments", "idempotency_key = $1", key) != 1 {
			t.Fatalf("no payment keyed %s", key)
		}
	}
}

func TestComplete_P1_TwentyConcurrentSameKeyMakeOneOrder(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)
	bodies := make([]string, 20)
	replays := 0
	var mu sync.Mutex
	dbtest.Concurrently(20, func(i int) {
		rec := sh.complete(sh.router, s.ID, "same-key", token)
		mu.Lock()
		defer mu.Unlock()
		if rec.Code != 200 {
			t.Errorf("request %d: %d %s", i, rec.Code, rec.Body)
		}
		bodies[i] = rec.Body.String()
		if rec.Header().Get("Idempotent-Replayed") == "true" {
			replays++
		}
	})
	for i, b := range bodies {
		if b != bodies[0] {
			t.Fatalf("reply %d differs from reply 0:\n%s\n%s", i, b, bodies[0])
		}
	}
	if sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 || replays != 19 {
		t.Fatalf("orders %d, authorizations %d, replays %d", sh.count("orders"), sh.count("mock_authorizations"), replays)
	}
}

func TestComplete_P1_TwentyConcurrentDifferentKeysMakeOneOrder(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(oneTeeBody)
	tokens := make([]string, 20)
	for i := range tokens {
		tokens[i] = sh.token(cardApproved, s.ID, 3500)
	}
	var ok, conflict int
	var mu sync.Mutex
	dbtest.Concurrently(20, func(i int) {
		rec := sh.complete(sh.router, s.ID, fmt.Sprintf("key-%d", i), tokens[i])
		mu.Lock()
		defer mu.Unlock()
		switch rec.Code {
		case 200:
			ok++
		case 409:
			conflict++
		default:
			t.Errorf("request %d: %d %s", i, rec.Code, rec.Body)
		}
	})
	if ok != 1 || conflict != 19 || sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 {
		t.Fatalf("200s %d, 409s %d, orders %d, authorizations %d", ok, conflict, sh.count("orders"), sh.count("mock_authorizations"))
	}
}

func TestComplete_DuplicateRequestReplaysStoredReply(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)
	first := sh.complete(sh.router, s.ID, "dup", token)
	second := sh.complete(sh.router, s.ID, "dup", token)
	if first.Code != 200 || second.Code != 200 || first.Body.String() != second.Body.String() ||
		first.Header().Get("Idempotent-Replayed") != "" || second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("first %d %v, second %d %v", first.Code, first.Header(), second.Code, second.Header())
	}
	if other := sh.complete(sh.router, s.ID, "dup", "another-token"); other.Code != 422 {
		t.Fatalf("the same key with another token is %d, want 422", other.Code)
	}
	if sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 {
		t.Fatal("a duplicate charged again")
	}
}

func TestComplete_TimeoutThenSameKeyMakesOneAuthorization(t *testing.T) {
	variants := map[string]func(context.Context, acquirer.Acquirer, acquirer.AuthRequest) (acquirer.AuthResult, error){
		"A request never forwarded": func(context.Context, acquirer.Acquirer, acquirer.AuthRequest) (acquirer.AuthResult, error) {
			return acquirer.AuthResult{}, errors.New("i/o timeout")
		},
		"B request forwarded, reply dropped": func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
			_, _ = inner.Authorize(ctx, r)
			return acquirer.AuthResult{}, errors.New("i/o timeout")
		},
	}
	for name, hook := range variants {
		t.Run(name, func(t *testing.T) {
			sh := newPayShop(t)
			sh.acq.authorizeHook = func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
				if sh.acq.authorizes.Load() == 1 { // only the first call times out
					return hook(ctx, inner, r)
				}
				return inner.Authorize(ctx, r)
			}
			s := sh.newSession(oneTeeBody)
			token := sh.token(cardApproved, s.ID, 3500)

			rec := sh.complete(sh.router, s.ID, "retry-me", token)
			if rec.Code != 503 || rec.Header().Get("Retry-After") != "1" || !strings.Contains(rec.Body.String(), `"acquirer_unavailable"`) {
				t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
			}
			if sh.countWhere("idempotency", "key = 'retry-me'") != 0 {
				t.Fatal("the 503 was stored")
			}
			if sh.countWhere("payments", "idempotency_key = $1 and status = 'pending' and payment_token is not null", s.ID+":1") != 1 {
				t.Fatal("the intent row did not survive the 503")
			}

			p := sh.decodePaid(sh.complete(sh.router, s.ID, "retry-me", token), 200)
			if p.Order == nil || sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 || sh.attempt(s.ID) != 1 {
				t.Fatalf("order %v, orders %d, authorizations %d, attempt %d", p.Order, sh.count("orders"), sh.count("mock_authorizations"), sh.attempt(s.ID))
			}
		})
	}
}

func TestComplete_Code91ThenNewTokenIsApproved(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardTimeout, s.ID, 3500)
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "k91", token), 200)
	if p.PaymentResult.ResponseCode != "91" || p.PaymentResult.Approved || p.Status != "ready_for_payment" || sh.attempt(s.ID) != 2 {
		t.Fatalf("%+v, attempt %d", p, sh.attempt(s.ID))
	}
	// The same request again is the stored reply, not a new authorization.
	if rep := sh.complete(sh.router, s.ID, "k91", token); rep.Code != 200 || rep.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("%d %v", rep.Code, rep.Header())
	}
	p = sh.decodePaid(sh.complete(sh.router, s.ID, "k91-new", sh.token(cardApproved, s.ID, 3500)), 200)
	if p.Order == nil || sh.count("orders") != 1 || sh.count("mock_authorizations") != 2 {
		t.Fatalf("%+v", p)
	}
}

func TestComplete_TokenRejectedKeepsSessionOpen(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(oneTeeBody)
	other := sh.newSession(oneTeeBody)
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "rej-1", sh.token(cardApproved, other.ID, 3500)), 200)
	if p.Status != "ready_for_payment" || p.PaymentResult.Approved || p.PaymentResult.Error != "token_rejected" || p.Order != nil {
		t.Fatalf("%+v", p)
	}
	if sh.attempt(s.ID) != 2 || sh.countWhere("payments", "session_id = $1 and status = 'rejected' and payment_token is null", s.ID) != 1 {
		t.Fatal("a refused token must close its payment and move the attempt on")
	}
	p = sh.decodePaid(sh.complete(sh.router, s.ID, "rej-2", sh.token(cardApproved, s.ID, 3500)), 200)
	if p.Order == nil {
		t.Fatalf("%+v", p)
	}
}

func TestComplete_P6_CrashAfterAuthorizeBeforeOrderIsStored(t *testing.T) {
	sh := newPayShop(t)
	sh.acq.authorizeHook = func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
		_, _ = inner.Authorize(ctx, r) // the card was charged, and then the shop died
		return acquirer.AuthResult{}, errors.New("process killed")
	}
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)
	if rec := sh.complete(sh.router, s.ID, "crash-1", token); rec.Code != 503 {
		t.Fatalf("%d", rec.Code)
	}
	if sh.count("orders") != 0 || sh.count("mock_authorizations") != 1 {
		t.Fatal("setup: the card should be charged with no order yet")
	}

	restarted := sh.build(sh.pool, shopOptions{})
	if err := restarted.orders.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFinished := func() {
		t.Helper()
		if sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 || sh.countWhere("payments", "status = 'approved' and payment_token is null") != 1 {
			t.Fatalf("orders %d, authorizations %d", sh.count("orders"), sh.count("mock_authorizations"))
		}
		if got := sh.decode(sh.do("GET", "/checkout_sessions/"+s.ID, "", ""), 200); got.Status != "completed" {
			t.Fatalf("session %s", got.Status)
		}
	}
	assertFinished()
	if err := restarted.orders.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFinished()

	// The payer's retry with the old key finds the session completed; the 503 was never stored.
	if rec := sh.complete(restarted.router, s.ID, "crash-1", token); rec.Code != 409 {
		t.Fatalf("%d, want 409", rec.Code)
	}
}

func TestComplete_P6_CrashBeforeAuthorizeReachesAcquirer(t *testing.T) {
	sh := newPayShop(t)
	sh.acq.authorizeHook = func(context.Context, acquirer.Acquirer, acquirer.AuthRequest) (acquirer.AuthResult, error) {
		return acquirer.AuthResult{}, errors.New("process killed")
	}
	s := sh.newSession(oneTeeBody)
	if rec := sh.complete(sh.router, s.ID, "crash-2", sh.token(cardApproved, s.ID, 3500)); rec.Code != 503 {
		t.Fatalf("%d", rec.Code)
	}
	if sh.count("mock_authorizations") != 0 {
		t.Fatal("setup: the acquirer should not have been reached")
	}
	restarted := sh.build(sh.pool, shopOptions{})
	if err := restarted.orders.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 {
		t.Fatalf("orders %d, authorizations %d", sh.count("orders"), sh.count("mock_authorizations"))
	}
}

func TestComplete_ApprovalThatNoLongerFitsIsReversed(t *testing.T) {
	// The card is charged and the reply is lost: the payment stays pending until the next try or the reconciler.
	dropFirstReply := func(sh *shop) {
		sh.acq.authorizeHook = func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
			res, err := inner.Authorize(ctx, r)
			if sh.acq.authorizes.Load() == 1 {
				return acquirer.AuthResult{}, errors.New("reply dropped")
			}
			return res, err
		}
	}
	reversedPayments := func(sh *shop) int { return sh.countWhere("payments", "status = 'reversed' and payment_token is null") }

	t.Run("items changed after a 503", func(t *testing.T) {
		sh := newPayShop(t)
		dropFirstReply(sh)
		s := sh.newSession(oneTeeBody)
		token := sh.token(cardApproved, s.ID, 7000)
		if rec := sh.complete(sh.router, s.ID, "fit-1", token); rec.Code != 503 {
			t.Fatalf("%d", rec.Code)
		}
		sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID, "fit-update", `{"line_items":[{"id":"tee-black-m","quantity":2}]}`), 200)
		p := sh.decodePaid(sh.complete(sh.router, s.ID, "fit-1", token), 200)
		if p.PaymentResult.Error != "token_rejected" || p.Order != nil || p.Status != "ready_for_payment" {
			t.Fatalf("%+v", p)
		}
		if len(p.Messages) != 1 || !strings.Contains(p.Messages[0].Content, "the session changed") {
			t.Fatalf("the payer is not told why the token was refused: %+v", p.Messages)
		}
		if sh.count("orders") != 0 || reversedPayments(sh) != 1 || sh.attempt(s.ID) != 2 ||
			sh.countWhere("mock_authorizations", "status = 'reversed'") != 1 {
			t.Fatalf("orders %d, reversed payments %d, attempt %d", sh.count("orders"), reversedPayments(sh), sh.attempt(s.ID))
		}
	})

	t.Run("session canceled since the crash", func(t *testing.T) {
		sh := newPayShop(t)
		dropFirstReply(sh)
		s := sh.newSession(oneTeeBody)
		if rec := sh.complete(sh.router, s.ID, "fit-2", sh.token(cardApproved, s.ID, 3500)); rec.Code != 503 {
			t.Fatalf("%d", rec.Code)
		}
		sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID+"/cancel", "fit-cancel", ""), 200)
		restarted := sh.build(sh.pool, shopOptions{})
		if err := restarted.orders.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		if sh.count("orders") != 0 || reversedPayments(sh) != 1 || sh.countWhere("mock_authorizations", "status = 'reversed'") != 1 {
			t.Fatalf("orders %d, reversed payments %d", sh.count("orders"), reversedPayments(sh))
		}
	})
}

func TestComplete_ExpiredSessionRefusedUnderLock(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)
	sh.clock.Advance(16 * time.Minute)
	got := sh.decode(sh.complete(sh.router, s.ID, "late", token), 409)
	if got.Status != "canceled" || got.ID != s.ID {
		t.Fatalf("%+v", got)
	}
	if sh.count("payments") != 0 || sh.acq.authorizes.Load() != 0 {
		t.Fatalf("payments %d, acquirer calls %d: an expired session must not reach the acquirer", sh.count("payments"), sh.acq.authorizes.Load())
	}
}

func TestComplete_NotReadySessionIs409WithSession(t *testing.T) {
	sh := newPayShop(t)
	notReady := sh.newSession(`{"line_items":[{"id":"cat-02"}]}`)
	noAddress := sh.decode(sh.do("POST", "/checkout_sessions", "no-address", oneTeeBody), 201)
	canceled := sh.newSession(oneTeeBody)
	sh.decode(sh.do("POST", "/checkout_sessions/"+canceled.ID+"/cancel", "c1", ""), 200)
	doneID, _ := sh.pay()
	for name, c := range map[string]struct{ id, want string }{
		"not ready": {notReady.ID, "not_ready_for_payment"}, "no address": {noAddress.ID, "not_ready_for_payment"},
		"canceled": {canceled.ID, "canceled"}, "completed": {doneID, "completed"},
	} {
		t.Run(name, func(t *testing.T) {
			got := sh.decode(sh.complete(sh.router, c.id, "nr-"+name, sh.token(cardApproved, c.id, 3500)), 409)
			if got.Status != c.want || got.ID != c.id {
				t.Fatalf("%+v", got)
			}
		})
	}
	if sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 {
		t.Fatal("a session that is not ready must not be charged")
	}
}

// A buyer whose first answer was lost retries with a new key and learns the order from the 409.
func TestComplete_AlreadyCompleted_409HasOrder(t *testing.T) {
	sh := newPayShop(t)
	doneID, orderID := sh.pay()
	got := sh.decodePaid(sh.complete(sh.router, doneID, "again", sh.token(cardApproved, doneID, 3500)), 409)
	if got.Status != "completed" || got.Order == nil || got.Order.ID != orderID || got.Order.CheckoutSessionID != doneID ||
		got.Order.PermalinkURL != testPublicURL+"/v1/orders/"+orderID {
		t.Fatalf("%+v %+v", got, got.Order)
	}

	t.Run("a session with no order has none in its 409", func(t *testing.T) {
		canceled := sh.newSession(oneTeeBody)
		sh.decode(sh.do("POST", "/checkout_sessions/"+canceled.ID+"/cancel", "c1", ""), 200)
		rec := sh.complete(sh.router, canceled.ID, "late", sh.token(cardApproved, canceled.ID, 3500))
		if rec.Code != 409 || strings.Contains(rec.Body.String(), `"order"`) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

func TestComplete_NoPoolDeadlock(t *testing.T) {
	sh := newShopOn(t, dbtest.NewWithMaxConns(t, 4), shopOptions{adminKey: testAdminKey})
	const distinct = 20
	ids, tokens := make([]string, distinct), make([]string, distinct)
	for i := range ids {
		ids[i] = sh.newSession(oneTeeBody).ID
		tokens[i] = sh.token(cardApproved, ids[i], 3500)
	}
	dupID := sh.newSession(oneTeeBody).ID
	dupToken := sh.token(cardApproved, dupID, 3500)

	done := make(chan struct{})
	go func() {
		defer close(done)
		dbtest.Concurrently(distinct+20, func(i int) {
			if i < distinct {
				if r := sh.complete(sh.router, ids[i], "k-"+ids[i], tokens[i]); r.Code != 200 {
					t.Errorf("session %d: %d %s", i, r.Code, r.Body)
				}
				return
			}
			if r := sh.complete(sh.router, dupID, "dup-key", dupToken); r.Code != 200 {
				t.Errorf("duplicate %d: %d %s", i, r.Code, r.Body)
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("completes did not finish in 30 seconds: the pool is exhausted")
	}
	if sh.count("orders") != distinct+1 || sh.count("mock_authorizations") != distinct+1 {
		t.Fatalf("orders %d, authorizations %d", sh.count("orders"), sh.count("mock_authorizations"))
	}
}

func TestComplete_P5_OrderCopiesItems(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(`{"line_items":[{"id":"tee-black-m","quantity":2}]}`)
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "p5", sh.token(cardApproved, s.ID, 7000)), 200)
	sh.seed(9900) // a catalog change after the sale

	var order struct {
		Items []struct {
			ProductID       string `json:"product_id"`
			Name            string `json:"name"`
			Quantity        int    `json:"quantity"`
			UnitAmountMinor int64  `json:"unit_amount_minor"`
		} `json:"items"`
		TotalMinor int64 `json:"total_minor"`
	}
	getJSON(t, sh, "/v1/orders/"+p.Order.ID, 200, &order)
	if len(order.Items) != 1 || order.Items[0].ProductID != "tee-black-m" || order.Items[0].Name != "Black Tee (M)" ||
		order.Items[0].Quantity != 2 || order.Items[0].UnitAmountMinor != 3500 || order.TotalMinor != 7000 {
		t.Fatalf("%+v", order)
	}
}

func TestComplete_SendsUppercaseUSDCurrencyTotalAndKey(t *testing.T) {
	sh := newPayShop(t)
	s := sh.newSession(`{"line_items":[{"id":"tee-black-m","quantity":2}]}`)
	token := sh.token(cardApproved, s.ID, 7000)
	sh.decodePaid(sh.complete(sh.router, s.ID, "wire", token), 200)
	got := sh.acq.lastAuth.Load()
	if got == nil || got.Currency != "USD" || got.AmountMinor != 7000 || got.Key != s.ID+":1" ||
		got.MerchantID != testMerchant || got.SessionID != s.ID || got.Token != token {
		t.Fatalf("%+v", got)
	}
}

func TestComplete_P4_TokenAndKeysNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	sh := newShopOn(t, dbtest.New(t), shopOptions{adminKey: testAdminKey, apiKeys: []string{"shop-api-key-not-a-secret-0000"}})
	auth := []string{"Authorization", "Bearer shop-api-key-not-a-secret-0000"}
	var tokens []string
	pay := func(card, key string, status int) {
		s := sh.decode(sh.callAllowing5xx(sh.router, "POST", "/checkout_sessions", "mk-"+key, oneTeeBody, auth...), 201)
		sh.decode(sh.callAllowing5xx(sh.router, "POST", "/checkout_sessions/"+s.ID, "ship-"+key, testShipTo, auth...), 200)
		tok := sh.token(card, s.ID, 3500)
		tokens = append(tokens, tok)
		if rec := sh.complete(sh.router, s.ID, key, tok, auth...); rec.Code != status {
			t.Fatalf("%s: %d %s", key, rec.Code, rec.Body)
		}
	}
	pay(cardInsuff, "decline", 200)
	pay(cardApproved, "approve", 200)

	sh.acq.authorizeHook = func(context.Context, acquirer.Acquirer, acquirer.AuthRequest) (acquirer.AuthResult, error) {
		return acquirer.AuthResult{}, errors.New("dial tcp: connection refused")
	}
	pay(cardApproved, "unavailable", 503)
	sh.acq.authorizeHook = func(context.Context, acquirer.Acquirer, acquirer.AuthRequest) (acquirer.AuthResult, error) {
		return acquirer.AuthResult{}, &acquirer.Error{Code: acquirer.CodeUnauthorized}
	}
	pay(cardApproved, "fault", 500)

	for _, secret := range append(tokens, testAcqKey, testAdminKey, "shop-api-key-not-a-secret-0000", "Bearer") {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("a secret reached the log: %q", secret)
		}
	}
	if !strings.Contains(logs.String(), "unauthorized") {
		t.Fatalf("the fault should be logged by code: %s", logs.String())
	}
	if n := sh.countWhere("payments", "status <> 'pending' and payment_token is not null"); n != 0 {
		t.Fatalf("%d resolved payments still hold a token", n)
	}
}

func TestComplete_BadRequests(t *testing.T) {
	sh := newShopOn(t, dbtest.New(t), shopOptions{apiKeys: []string{"shop-key"}})
	s := sh.decode(sh.callAllowing5xx(sh.router, "POST", "/checkout_sessions", "mk", oneTeeBody, "Authorization", "Bearer shop-key"), 201)
	auth := []string{"Authorization", "Bearer shop-key"}
	post := func(path, key, body string, extra ...string) *httpResult {
		rec := sh.callAllowing5xx(sh.router, "POST", path, key, body, extra...)
		return &httpResult{rec.Code, rec.Body.String()}
	}
	path := "/checkout_sessions/" + s.ID + "/complete"
	tests := []struct {
		name   string
		got    *httpResult
		status int
		code   string
	}{
		{"wrong handler", post(path, "k1", `{"payment_data":{"handler_id":"other","instrument":{"type":"card","credential":{"type":"spt","token":"tok"}}}}`, auth...), 400, "invalid_payment_handler"},
		{"empty token", post(path, "k2", completeRequest(""), auth...), 400, "invalid_payment_token"},
		{"token over 512", post(path, "k3", completeRequest(strings.Repeat("t", 513)), auth...), 400, "invalid_payment_token"},
		{"no payment data", post(path, "k4", `{}`, auth...), 400, "invalid_payment_handler"},
		{"not JSON", post(path, "k5", `nope`, auth...), 400, "invalid_json"},
		{"no key", post(path, "", completeRequest("tok"), auth...), 400, "idempotency_key_required"},
		{"malformed id", post("/checkout_sessions/not-an-id/complete", "k6", completeRequest("tok"), auth...), 404, "not_found"},
		{"unknown id", post("/checkout_sessions/cs_00000000000000000000000000000000/complete", "k7", completeRequest("tok"), auth...), 404, "not_found"},
		{"no api key", post(path, "k8", completeRequest("tok")), 401, "unauthorized"},
		{"wrong api key", post(path, "k9", completeRequest("tok"), "Authorization", "Bearer nope"), 401, "unauthorized"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got.status != tc.status || !strings.Contains(tc.got.body, `"code":"`+tc.code+`"`) {
				t.Fatalf("%d %s", tc.got.status, tc.got.body)
			}
		})
	}
	if sh.count("payments") != 0 || sh.acq.authorizes.Load() != 0 || sh.countWhere("idempotency", "key like 'k%' and route like '%complete'") != 0 {
		t.Fatal("a bad request left a payment, an acquirer call or an idempotency row")
	}
}

type httpResult struct {
	status int
	body   string
}

func getJSON(t *testing.T, sh *shop, path string, want int, into any) {
	t.Helper()
	rec := sh.do("GET", path, "", "")
	if rec.Code != want {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	if into != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
}

func TestComplete_PoolStarvedByQueuedUpdatesEndsInsteadOfHanging(t *testing.T) {
	// Updates are not behind the gate: each holds a connection while it waits for the session row. If they take every
	// connection while complete holds the row, complete's intent write must give up rather than wait for one forever.
	sh := newShopOn(t, dbtest.NewWithMaxConns(t, 4), shopOptions{adminKey: testAdminKey})
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)

	hold, waiters := holdRow(t, sh, "checkout_sessions", s.ID)

	start := time.Now()
	var wg sync.WaitGroup
	completeCode, completeBody := 0, ""
	wg.Go(func() {
		rec := sh.complete(sh.router, s.ID, "starve-pay", token)
		completeCode, completeBody = rec.Code, rec.Body.String()
	})
	waiters(1) // complete queues first, so it wins the row when it is released
	for i := range 3 {
		wg.Go(func() { sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID, fmt.Sprintf("starve-%d", i), oneTee), 200) })
	}
	waiters(4)
	if err := hold(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("took %s: complete waited on the pool instead of giving up", took)
	}
	if completeCode != 503 || !strings.Contains(completeBody, `"code":"busy"`) || sh.count("orders") != 0 {
		t.Fatalf("complete answered %d with %d orders; it should answer busy and roll back", completeCode, sh.count("orders"))
	}
}

// expectBusy checks a complete answered 503 busy with Retry-After and stored nothing under its key.
func expectBusy(t *testing.T, sh *shop, rec *httptest.ResponseRecorder, key, sessionID string) {
	t.Helper()
	if rec.Code != 503 || rec.Header().Get("Retry-After") != "1" || !strings.Contains(rec.Body.String(), `"code":"busy"`) {
		t.Fatalf("%d Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if n := sh.countWhere("idempotency", "key = $1", key); n != 0 {
		t.Fatalf("a busy answer was stored: %d rows", n)
	}
	if n := sh.countWhere("payments", "session_id = $1", sessionID); n != 0 {
		t.Fatalf("a busy answer left %d payments", n)
	}
}

func TestComplete_BusyIntentWriteAnswers503(t *testing.T) {
	// Two connections: the claim's transaction takes one, and the test holds the other, so the intent write finds none.
	sh := newShopOn(t, dbtest.NewWithMaxConns(t, 2), shopOptions{adminKey: testAdminKey})
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)
	held, err := sh.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rec := sh.complete(sh.router, s.ID, "busy-intent", token)
	held.Release()
	expectBusy(t, sh, rec, "busy-intent", s.ID)

	p := sh.decodePaid(sh.complete(sh.router, s.ID, "busy-intent", token), 200)
	if !p.PaymentResult.Approved || p.Order == nil {
		t.Fatalf("the same key after the pool freed up: %+v", p)
	}
}

func TestComplete_GateWaitAnswers503(t *testing.T) {
	sh := newShopOn(t, dbtest.NewWithMaxConns(t, 2), shopOptions{adminKey: testAdminKey}) // a gate of one slot
	s := sh.newSession(oneTeeBody)
	token := sh.token(cardApproved, s.ID, 3500)
	release, err := sh.orders.Admit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release) // a failed run still frees the slot; release is safe to call twice

	start := time.Now()
	recs := make(chan *httptest.ResponseRecorder, 1)
	go func() { recs <- sh.complete(sh.router, s.ID, "busy-gate", token) }()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-recs:
	case <-time.After(15 * time.Second):
		t.Fatal("complete waited at a full gate with no bound")
	}
	release()
	if took := time.Since(start); took < 4*time.Second || took > 9*time.Second {
		t.Fatalf("gave up after %s, want about 5 seconds", took)
	}
	expectBusy(t, sh, rec, "busy-gate", s.ID)

	p := sh.decodePaid(sh.complete(sh.router, s.ID, "busy-gate", token), 200)
	if !p.PaymentResult.Approved || p.Order == nil {
		t.Fatalf("the same key after the gate freed up: %+v", p)
	}
}

func TestComplete_RetryWithNewTokenResolvesTheOldPendingPaymentFirst(t *testing.T) {
	sh := newPayShop(t)
	sh.acq.authorizeHook = func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
		res, err := inner.Authorize(ctx, r)
		if sh.acq.authorizes.Load() == 1 {
			return acquirer.AuthResult{}, errors.New("reply dropped")
		}
		return res, err
	}
	s := sh.newSession(oneTeeBody)
	tokenA, tokenB := sh.token(cardApproved, s.ID, 3500), sh.token(cardApproved, s.ID, 3500)
	if rec := sh.complete(sh.router, s.ID, "k1", tokenA); rec.Code != 503 {
		t.Fatalf("%d", rec.Code)
	}
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "k2", tokenB), 200)
	if !p.PaymentResult.Approved || p.Order == nil || p.Status != "completed" {
		t.Fatalf("%+v", p)
	}
	if got := sh.acq.lastAuth.Load(); got.Token != tokenA || sh.acq.authorizes.Load() != 2 {
		t.Fatalf("token B must never reach the acquirer: last token %q, %d calls", got.Token, sh.acq.authorizes.Load())
	}
	if sh.count("mock_authorizations") != 1 || sh.count("orders") != 1 {
		t.Fatalf("authorizations %d, orders %d", sh.count("mock_authorizations"), sh.count("orders"))
	}
}

func TestComplete_ResolvingAPaymentSomeoneElseClosedRollsBack(t *testing.T) {
	sh := newPayShop(t)
	sh.acq.authorizeHook = func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
		res, err := inner.Authorize(ctx, r)
		_, closeErr := sh.pool.Exec(ctx, "update payments set status = 'declined', payment_token = null where session_id = $1", r.SessionID)
		if closeErr != nil {
			t.Error(closeErr)
		}
		return res, err
	}
	s := sh.newSession(oneTeeBody)
	if rec := sh.complete(sh.router, s.ID, "closed", sh.token(cardApproved, s.ID, 3500)); rec.Code != 500 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if sh.count("orders") != 0 || sh.attempt(s.ID) != 1 {
		t.Fatal("a payment that was not pending must not make an order or move the session")
	}
}

func TestComplete_ReconcilerAndRequestShareOnePendingPayment(t *testing.T) {
	// A dropped reply leaves one pending payment; the reconciler and a payer's retry then both want to finish it.
	setup := func(t *testing.T) (*shop, string, string) {
		t.Helper()
		sh := newPayShop(t)
		sh.acq.authorizeHook = func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
			res, err := inner.Authorize(ctx, r)
			if sh.acq.authorizes.Load() == 1 {
				return acquirer.AuthResult{}, errors.New("reply dropped")
			}
			return res, err
		}
		s := sh.newSession(oneTeeBody)
		token := sh.token(cardApproved, s.ID, 3500)
		if rec := sh.complete(sh.router, s.ID, "k1", token); rec.Code != 503 {
			t.Fatalf("setup: %d", rec.Code)
		}
		return sh, s.ID, token
	}
	assertOneApproved := func(t *testing.T, sh *shop) {
		t.Helper()
		if sh.count("orders") != 1 || sh.count("mock_authorizations") != 1 || sh.countWhere("payments", "status = 'approved' and payment_token is null") != 1 {
			t.Fatalf("orders %d, authorizations %d", sh.count("orders"), sh.count("mock_authorizations"))
		}
	}
	reconcile := func(t *testing.T, sh *shop) {
		t.Helper()
		if err := sh.reconcile(); err != nil {
			t.Errorf("reconcile: %v", err)
		}
	}

	t.Run("queued on the session row, the request first: the reconciler skips a payment that is no longer pending", func(t *testing.T) {
		sh, sessionID, token := setup(t)
		hold, waiters := holdRow(t, sh, "checkout_sessions", sessionID)
		var wg sync.WaitGroup
		code := 0
		wg.Go(func() { code = sh.complete(sh.router, sessionID, "k2", token).Code })
		waiters(1)
		wg.Go(func() { reconcile(t, sh) })
		waiters(2)
		if err := hold(); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if code != 200 {
			t.Fatalf("complete answered %d", code)
		}
		assertOneApproved(t, sh)
	})

	t.Run("queued on the session row, the reconciler first: the request finds the session completed", func(t *testing.T) {
		sh, sessionID, token := setup(t)
		hold, waiters := holdRow(t, sh, "checkout_sessions", sessionID)
		var wg sync.WaitGroup
		code := 0
		wg.Go(func() { reconcile(t, sh) })
		waiters(1)
		wg.Go(func() { code = sh.complete(sh.router, sessionID, "k2", token).Code })
		waiters(2)
		if err := hold(); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if code != 409 {
			t.Fatalf("complete answered %d, want 409", code)
		}
		assertOneApproved(t, sh)
	})

	t.Run("two reconcile passes at once", func(t *testing.T) {
		sh, _, _ := setup(t)
		dbtest.Concurrently(2, func(int) { reconcile(t, sh) })
		assertOneApproved(t, sh)
	})

	t.Run("a request and a reconcile pass at once", func(t *testing.T) {
		sh, sessionID, token := setup(t)
		var code int
		dbtest.Concurrently(2, func(i int) {
			if i == 0 {
				code = sh.complete(sh.router, sessionID, "k2", token).Code
				return
			}
			reconcile(t, sh)
		})
		if code != 200 && code != 409 {
			t.Fatalf("complete answered %d", code)
		}
		assertOneApproved(t, sh)
	})
}

// holdRow locks one row of table from a side connection; release ends that transaction. waiters is lockWaiters on
// the side connection's pool.
func holdRow(t *testing.T, sh *shop, table, id string) (release func() error, waiters func(want int)) {
	t.Helper()
	ctx := context.Background()
	side, err := pgxpool.New(ctx, sh.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(side.Close)
	hold, err := side.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, "select 1 from "+table+" where id = $1 for update", id); err != nil { //nolint:gosec // test literals
		t.Fatal(err)
	}
	return func() error { return hold.Rollback(ctx) }, lockWaiters(t, side)
}

// lockWaiters returns a function that blocks until want statements are waiting on a lock.
func lockWaiters(t *testing.T, pool *pgxpool.Pool) func(want int) {
	return func(want int) {
		t.Helper()
		ctx := context.Background()
		deadline := time.Now().Add(10 * time.Second)
		for n := 0; time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if err := pool.QueryRow(ctx, "select count(*) from pg_stat_activity where wait_event_type = 'Lock'").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == want {
				return
			}
		}
		t.Fatalf("never saw %d statements waiting on a lock", want)
	}
}

func TestComplete_OrderKeepsBuyerAndShipTo(t *testing.T) {
	sh := newPayShop(t)
	_, orderID := sh.pay()
	var email, city string
	if err := sh.pool.QueryRow(context.Background(), `select buyer->>'email', ship_to->>'city' from orders where id = $1`, orderID).Scan(&email, &city); err != nil {
		t.Fatal(err)
	}
	if email != "ada@example.com" || city != "Springfield" {
		t.Fatalf("order buyer %q, ship-to city %q", email, city)
	}
}
