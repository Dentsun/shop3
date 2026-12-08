//go:build integration

package contracts_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/orders"
	"github.com/Dentsun/shop3/internal/web"
)

const livePageKey = "live-test-page-key-not-a-secret-0000" //nolint:gosec // throwaway test value

// TestLive_BagPay_NetworkSim is one card checkout through the Bag page's routes against a running network-sim: the
// CORS preflight the browser sends first, a bag, its quote, the browser's token call with the shop's Origin and no
// key, and the pay that makes the order.
func TestLive_BagPay_NetworkSim(t *testing.T) {
	g, card := newLiveRig(t)
	base := os.Getenv(liveURLEnv)

	pre, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, strings.TrimRight(base, "/")+tokensPath, nil) //nolint:gosec // the developer's own network-sim URL in a test
	if err != nil {
		t.Fatal(err)
	}
	pre.Header.Set("Origin", shopOrigin)
	pre.Header.Set("Access-Control-Request-Method", http.MethodPost)
	pre.Header.Set("Access-Control-Request-Headers", "content-type,idempotency-key,traceparent")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(pre) //nolint:gosec // the developer's own network-sim URL in a test
	if err != nil {
		t.Fatalf("Drizzle finding (cross-repo): the CORS preflight failed: %v", err)
	}
	_ = resp.Body.Close()
	// Each check is its own, so one live run reports every mismatch.
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != shopOrigin {
		t.Errorf("Drizzle finding (cross-repo): preflight Access-Control-Allow-Origin is %q, want %s", got, shopOrigin)
	}
	allowed := strings.ToLower(resp.Header.Get("Access-Control-Allow-Headers"))
	for _, h := range []string{"content-type", "idempotency-key", "traceparent"} {
		if !strings.Contains(allowed, h) {
			t.Errorf("Drizzle finding (cross-repo): preflight Access-Control-Allow-Headers %q lacks %s", allowed, h)
		}
	}
	if !strings.Contains(strings.Join(resp.Header.Values("Vary"), ","), "Origin") {
		t.Errorf("Drizzle finding (cross-repo): preflight Vary %q does not name Origin", resp.Header.Values("Vary"))
	}
	if resp.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Error("Drizzle finding (cross-repo): preflight allows credentials")
	}

	pool := dbtest.New(t)
	price := int64(liveAmount)
	store := catalog.NewStore(pool)
	if err := store.Seed(t.Context(), []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "tee", Category: "tees", PriceMinor: &price},
	}); err != nil {
		t.Fatal(err)
	}
	adapter := acquirer.NewHTTP("network-sim", base, g.apiKey, &http.Client{Timeout: 10 * time.Second})
	sessions := checkout.NewService(clock.System{}, testMerchant, adapter.Name())
	payments := orders.NewService(pool, clock.System{}, sessions, adapter, orders.Config{PublicURL: shopOrigin, ShipDelay: time.Minute, FingerprintSecret: g.apiKey})
	pages := web.New(web.Deps{
		API: http.NotFoundHandler(), Catalog: store, DB: pool, Sessions: sessions, Payments: payments, Keys: idempotency.New(pool),
		Clock: clock.System{}, PageKey: []byte(livePageKey), AcquirerBase: base,
	})
	send := func(method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		pages.ServeHTTP(rec, r)
		return rec
	}

	added := send(http.MethodPost, "/bag", url.Values{"product_id": {"tee-black-m"}, "key": {g.key("add")}}, nil)
	cookies := added.Result().Cookies()
	if added.Code != http.StatusSeeOther || len(cookies) != 1 {
		t.Fatalf("add to bag: %d, %d cookies", added.Code, len(cookies))
	}
	quoted := send(http.MethodGet, "/bag/quote", nil, cookies[0])
	var q struct {
		MerchantID        string `json:"merchant_id"`
		CheckoutSessionID string `json:"checkout_session_id"`
		AmountMinor       int64  `json:"amount_minor"`
		ExpiresAt         string `json:"expires_at"`
	}
	if raw, _ := io.ReadAll(quoted.Body); quoted.Code != http.StatusOK || json.Unmarshal(raw, &q) != nil {
		t.Fatalf("quote: %d %s", quoted.Code, raw)
	}
	expires, err := time.Parse(time.RFC3339, q.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}

	tokenized := g.send(t, req{path: tokensPath, key: g.key("tok"), bearer: "-", origin: shopOrigin,
		body: g.tokenBody(card, q.CheckoutSessionID, q.AmountMinor, expires)})
	var tok tokenReply
	tokenized.into(t, &tok)
	if tokenized.Status != http.StatusCreated || tok.Token == "" {
		t.Fatalf("the browser's token call at network-sim: %d %s", tokenized.Status, tokenized.Body)
	}

	paid := send(http.MethodPost, "/bag/pay", url.Values{"token": {tok.Token}, "key": {g.key("pay")}}, cookies[0])
	orderID, ok := strings.CutPrefix(paid.Header().Get("Location"), "/orders/")
	if paid.Code != http.StatusSeeOther || !ok {
		t.Fatalf("pay: %d to %q", paid.Code, paid.Header().Get("Location"))
	}
	if n := count(t, pool, "select count(*) from orders where id = $1 and checkout_session_id = $2", orderID, q.CheckoutSessionID); n != 1 {
		t.Fatalf("order %s for session %s: %d rows, want 1", orderID, q.CheckoutSessionID, n)
	}
}
