//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/orders"
)

const (
	testMerchant   = "SHOP30000000001"
	testAcqKey     = "pay-test-acquirer-key-not-a-secret-0000" //nolint:gosec // throwaway test value
	testAdminKey   = "pay-test-admin-key-not-a-secret-0000"    //nolint:gosec // throwaway test value
	testPublicURL  = "https://shop.test"
	testShipDelay  = 10 * time.Second
	cardApproved   = mock.CardApproved
	cardInsuff     = mock.CardInsufficientFunds
	cardOverLimit  = mock.CardOverLimit
	cardNotPermit  = mock.CardNotPermitted
	cardRestricted = mock.CardRestricted
	cardTimeout    = mock.CardTimeout
)

// stack is the shop wired as in main: the mock behind an in-process transport, one orders service.
type stack struct {
	router http.Handler
	orders *orders.Service
	mock   http.Handler
	acq    *spy
}

type shopOptions struct {
	apiKeys  []string
	adminKey string
	wrap     func(acquirer.Acquirer) acquirer.Acquirer
	// faults, when set, is wired into the sessions, the orders routes (which serve /v1/faults) and the acquirer.
	faults *faults.Switches
}

// spy decorates the acquirer. A hook replaces the call it names; the inner acquirer is the real mock.
type spy struct {
	acquirer.Acquirer
	authorizeHook func(ctx context.Context, inner acquirer.Acquirer, r acquirer.AuthRequest) (acquirer.AuthResult, error)
	captureHook   func(ctx context.Context, inner acquirer.Acquirer, lifecycleID string) error
	reverseHook   func(ctx context.Context, inner acquirer.Acquirer, lifecycleID string) error
	refundHook    func(ctx context.Context, inner acquirer.Acquirer, lifecycleID string) error
	authorizes    atomic.Int64
	captures      atomic.Int64
	reverses      atomic.Int64
	refunds       atomic.Int64
	lastAuth      atomic.Pointer[acquirer.AuthRequest]
	captureKeys   sync.Map // every key a capture was sent with
}

func (s *spy) Authorize(ctx context.Context, r acquirer.AuthRequest) (acquirer.AuthResult, error) {
	s.authorizes.Add(1)
	s.lastAuth.Store(&r)
	if s.authorizeHook != nil {
		return s.authorizeHook(ctx, s.Acquirer, r)
	}
	return s.Acquirer.Authorize(ctx, r)
}

func (s *spy) Capture(ctx context.Context, lifecycleID string, amountMinor int64, final bool, key string) (acquirer.CaptureResult, error) {
	s.captures.Add(1)
	s.captureKeys.Store(key, true)
	if s.captureHook != nil {
		if err := s.captureHook(ctx, s.Acquirer, lifecycleID); err != nil {
			return acquirer.CaptureResult{}, err
		}
	}
	return s.Acquirer.Capture(ctx, lifecycleID, amountMinor, final, key)
}

func (s *spy) Reverse(ctx context.Context, lifecycleID, key string) error {
	s.reverses.Add(1)
	if s.reverseHook != nil {
		if err := s.reverseHook(ctx, s.Acquirer, lifecycleID); err != nil {
			return err
		}
	}
	return s.Acquirer.Reverse(ctx, lifecycleID, key)
}

func (s *spy) Refund(ctx context.Context, lifecycleID string, amountMinor int64, key string) (acquirer.RefundResult, error) {
	s.refunds.Add(1)
	if s.refundHook != nil {
		if err := s.refundHook(ctx, s.Acquirer, lifecycleID); err != nil {
			return acquirer.RefundResult{}, err
		}
	}
	return s.Acquirer.Refund(ctx, lifecycleID, amountMinor, key)
}

func (sh *shop) build(pool *pgxpool.Pool, o shopOptions) stack {
	sh.t.Helper()
	handler := mock.New(pool, sh.clock, mock.Config{MerchantID: testMerchant, APIKey: testAcqKey})
	inner := acquirer.NewHTTP("mock", "http://mock.invalid", testAcqKey, &http.Client{Transport: acquirer.InProcess(handler)})
	sp := &spy{Acquirer: inner}
	var acq acquirer.Acquirer = sp
	if o.wrap != nil {
		acq = o.wrap(sp)
	}
	if o.faults != nil {
		acq = faults.WrapAcquirer(acq, o.faults)
	}
	sessions := checkout.NewService(sh.clock, testMerchant, "mock").WithFaults(o.faults)
	svc := orders.NewService(pool, sh.clock, sessions, acq, orders.Config{PublicURL: testPublicURL, ShipDelay: testShipDelay, FingerprintSecret: testAcqKey})
	return stack{
		router: NewRouter(pool, nil, NewCheckout(sessions, svc, pool, o.apiKeys), NewOrders(svc, pool, o.adminKey).WithFaults(o.faults), nil, nil, nil, nil),
		orders: svc, mock: handler, acq: sp,
	}
}

func newShopOn(t *testing.T, pool *pgxpool.Pool, o shopOptions) *shop {
	t.Helper()
	sh := &shop{t: t, pool: pool, clock: clock.NewFake(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))}
	sh.stack = sh.build(pool, o)
	sh.router = sh.stack.router
	sh.seed(3500)
	return sh
}

// newPayShop is a shop with an admin key set.
func newPayShop(t *testing.T) *shop {
	t.Helper()
	return newShopOn(t, dbtest.New(t), shopOptions{adminKey: testAdminKey})
}

var tokenSeq atomic.Int64

// token swaps a test card for a one-time token at the mock, as a payer would.
func (sh *shop) token(card, sessionID string, maxMinor int64) string {
	sh.t.Helper()
	body := fmt.Sprintf(`{"card":{"number":%q,"expiry":"3012"},"allowance":{"merchant_id":%q,"checkout_session_id":%q,"max_amount_minor":%d,"currency":"USD","expires_at":%q}}`,
		card, testMerchant, sessionID, maxMinor, sh.clock.Now().Add(4*time.Minute).Format(time.RFC3339))
	req := httptest.NewRequest(http.MethodPost, "/v1/acquirer/payment_tokens", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", fmt.Sprintf("tok-%d", tokenSeq.Add(1)))
	rec := httptest.NewRecorder()
	sh.mock.ServeHTTP(rec, req)
	var out struct{ Token string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		sh.t.Fatalf("token request: %d %s", rec.Code, rec.Body)
	}
	return out.Token
}

// newSession creates a session from body and gives it testShipTo, so a goods session is ready for payment.
func (sh *shop) newSession(body string) session {
	sh.t.Helper()
	s := sh.decode(sh.do("POST", "/checkout_sessions", fmt.Sprintf("new-%d", tokenSeq.Add(1)), body), 201)
	return sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID, fmt.Sprintf("ship-%d", tokenSeq.Add(1)), testShipTo), 200)
}

const testShipTo = `{"buyer":{"full_name":"Ada Lovelace","email":"ada@example.com"},` +
	`"fulfillment_details":{"address":{"name":"Ada Lovelace","line_one":"1 Main St","city":"Springfield","state":"IL","postal_code":"62701","country":"US"}}}`

const oneTeeBody = `{"line_items":[{"id":"tee-black-m"}]}`

type paid struct {
	session
	Order *struct {
		ID                string `json:"id"`
		CheckoutSessionID string `json:"checkout_session_id"`
		PermalinkURL      string `json:"permalink_url"`
	} `json:"order"`
	PaymentResult struct {
		Approved     bool   `json:"approved"`
		ResponseCode string `json:"response_code"`
		ApprovalCode string `json:"approval_code"`
		LifecycleID  string `json:"lifecycle_id"`
		Error        string `json:"error"`
	} `json:"payment_result"`
}

func completeRequest(token string) string {
	return fmt.Sprintf(`{"payment_data":{"handler_id":"card_tokenized","instrument":{"type":"card","credential":{"type":"spt","token":%q}}}}`, token)
}

func (sh *shop) complete(h http.Handler, sessionID, key, token string, extra ...string) *httptest.ResponseRecorder {
	return sh.callAllowing5xx(h, "POST", "/checkout_sessions/"+sessionID+"/complete", key, completeRequest(token), extra...)
}

func (sh *shop) decodePaid(rec *httptest.ResponseRecorder, wantStatus int) paid {
	sh.t.Helper()
	if rec.Code != wantStatus {
		sh.t.Fatalf("status %d, want %d: %s", rec.Code, wantStatus, rec.Body)
	}
	var p paid
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		sh.t.Fatal(err)
	}
	return p
}

// pay creates a one-tee session and pays it with an approved card, returning the order ID.
func (sh *shop) pay() (sessionID, orderID string) {
	sh.t.Helper()
	s := sh.newSession(oneTeeBody)
	p := sh.decodePaid(sh.complete(sh.router, s.ID, "pay-"+s.ID, sh.token(cardApproved, s.ID, 3500)), 200)
	if p.Order == nil {
		sh.t.Fatalf("no order: %+v", p)
	}
	return s.ID, p.Order.ID
}

func (sh *shop) attempt(sessionID string) (n int) {
	sh.t.Helper()
	if err := sh.pool.QueryRow(context.Background(), "select payment_attempt from checkout_sessions where id = $1", sessionID).Scan(&n); err != nil {
		sh.t.Fatal(err)
	}
	return n
}

func (sh *shop) countWhere(table, where string, args ...any) (n int) {
	sh.t.Helper()
	if err := sh.pool.QueryRow(context.Background(), "select count(*) from "+table+" where "+where, args...).Scan(&n); err != nil { //nolint:gosec // test literals
		sh.t.Fatal(err)
	}
	return n
}

func (sh *shop) orderStatus(orderID string) (status string, capture *string) {
	sh.t.Helper()
	if err := sh.pool.QueryRow(context.Background(), "select status, capture_id from orders where id = $1", orderID).Scan(&status, &capture); err != nil {
		sh.t.Fatal(err)
	}
	return status, capture
}
