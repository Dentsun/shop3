//go:build integration

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/idempotency"
	"github.com/Dentsun/shop3/internal/ids"
	"github.com/Dentsun/shop3/internal/orders"
	"github.com/Dentsun/shop3/internal/ratelimit"
)

const (
	bagMerchant = "SHOP30000000001"
	bagAcqKey   = "web-test-acquirer-key-not-a-secret-00" //nolint:gosec // throwaway test value
)

// bagRig is the pages wired as in main, on a database of their own: the mock acquirer behind an in-process
// transport, one checkout service and one orders service on a fake clock.
type bagRig struct {
	t    *testing.T
	pool *pgxpool.Pool
	clk  *clock.Fake
	d    Deps
	h    http.Handler
	mock http.Handler
	keys atomic.Int64
}

func newBagRig(t *testing.T, acquirerBase string) *bagRig {
	t.Helper()
	return newBagRigOn(t, dbtest.New(t), acquirerBase)
}

func newBagRigOn(t *testing.T, pool *pgxpool.Pool, acquirerBase string) *bagRig {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	tee, capPrice, cat := int64(3500), int64(1800), int64(1_000_000)
	store := catalog.NewStore(pool)
	if err := store.Seed(context.Background(), []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "tee", Category: "tees", Image: "/static/products/tee-black.png", PriceMinor: &tee, Sizes: []string{"M"}},
		{ID: "cap-black", Kind: catalog.KindGoods, Name: "Black Cap", Description: "cap", Category: "caps", PriceMinor: &capPrice},
		{ID: "cat-02", Kind: catalog.KindNFT, Name: "Neon Visor Cat", Description: "cat", Category: "cats", PriceBase: &cat},
	}); err != nil {
		t.Fatal(err)
	}
	handler := mock.New(pool, clk, mock.Config{MerchantID: bagMerchant, APIKey: bagAcqKey})
	acq := acquirer.NewHTTP("mock", "http://mock.invalid", bagAcqKey, &http.Client{Transport: acquirer.InProcess(handler)})
	sessions := checkout.NewService(clk, bagMerchant, "mock")
	payments := orders.NewService(pool, clk, sessions, acq, orders.Config{PublicURL: "http://shop.test", ShipDelay: time.Minute, FingerprintSecret: bagAcqKey})
	d := Deps{
		API:     http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") }),
		Catalog: store, DB: pool, Sessions: sessions, Payments: payments, Keys: idempotency.New(pool), Clock: clk,
		PageKey: []byte(testPageKey), AcquirerBase: acquirerBase,
		// Far above what any test here sends from the one address httptest uses, so the sprint-4 duplicate and concurrent tests run with the limiter on.
		SessionLimit: ratelimit.New(clk, 10_000), AddressLimit: ratelimit.New(clk, 50_000),
	}
	return &bagRig{t: t, pool: pool, clk: clk, d: d, h: New(d), mock: handler}
}

func (g *bagRig) key() string { return fmt.Sprintf("bag-key-%d", g.keys.Add(1)) }

// newCookie is a signed cookie for a page session that has no row yet, as a visitor's first POST would make.
func (g *bagRig) newCookie() *http.Cookie {
	g.t.Helper()
	id, err := ids.New("ps_")
	if err != nil {
		g.t.Fatal(err)
	}
	return g.d.pageCookie(id)
}

func (g *bagRig) post(path string, form url.Values, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, r)
	return rec
}

func (g *bagRig) get(path string, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if c != nil {
		r.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, r)
	return rec
}

func (g *bagRig) add(c *http.Cookie, productID, key string) *httptest.ResponseRecorder {
	return g.post("/bag", url.Values{"product_id": {productID}, "key": {key}}, c)
}

func (g *bagRig) remove(c *http.Cookie, productID, key string) *httptest.ResponseRecorder {
	return g.post("/bag/remove", url.Values{"product_id": {productID}, "key": {key}}, c)
}

// shipTo posts the test address, with edit applied, to the bag's address form.
func (g *bagRig) shipTo(c *http.Cookie, key string, edit func(url.Values)) *httptest.ResponseRecorder {
	form := url.Values{"name": {"Ada Lovelace"}, "line_one": {"1 Main St"}, "line_two": {""}, "city": {"Springfield"}, "state": {"IL"},
		"postal_code": {"62701"}, "country": {"us"}, "key": {key}}
	if edit != nil {
		edit(form)
	}
	return g.post("/bag/address", form, c)
}

func (g *bagRig) version(s checkout.Session) int {
	g.t.Helper()
	return g.count(`select version from checkout_sessions where id = $1`, s.ID)
}

func (g *bagRig) pay(c *http.Cookie, token, key string) *httptest.ResponseRecorder {
	return g.post("/bag/pay", url.Values{"token": {token}, "key": {key}}, c)
}

func expectSeeOther(t *testing.T, rec *httptest.ResponseRecorder, prefix string) string {
	t.Helper()
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, prefix) {
		t.Fatalf("got %d to %q, want 303 to %s…: %s", rec.Code, loc, prefix, rec.Body)
	}
	return rec.Header().Get("Location")
}

func setCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == pageCookieName {
			return c
		}
	}
	t.Fatalf("no %s cookie set", pageCookieName)
	return nil
}

// bag is the open checkout session of the cookie's page session, or the zero Session.
func (g *bagRig) bag(c *http.Cookie) checkout.Session {
	g.t.Helper()
	id, _, _ := strings.Cut(c.Value, ".")
	s, _, err := g.d.currentBag(context.Background(), g.pool, id)
	if err != nil {
		g.t.Fatal(err)
	}
	return s
}

func (g *bagRig) count(query string, args ...any) int {
	g.t.Helper()
	var n int
	if err := g.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func (g *bagRig) quote(c *http.Cookie) quote {
	g.t.Helper()
	rec := g.get("/bag/quote", c)
	var q quote
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &q) != nil {
		g.t.Fatalf("quote: %d %s", rec.Code, rec.Body)
	}
	return q
}

var bagTokenSeq atomic.Int64

// token swaps a test card for a one-time token at the mock with the quote's bounds, as bag.js does.
func (g *bagRig) token(card string, q quote) string {
	g.t.Helper()
	body, _ := json.Marshal(map[string]any{
		"card": map[string]string{"number": card, "expiry": "3012"},
		"allowance": map[string]any{"merchant_id": q.MerchantID, "checkout_session_id": q.CheckoutSessionID,
			"max_amount_minor": q.AmountMinor, "currency": q.Currency, "expires_at": q.ExpiresAt},
	})
	r := httptest.NewRequest(http.MethodPost, "/v1/acquirer/payment_tokens", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", fmt.Sprintf("web-tok-%d", bagTokenSeq.Add(1)))
	rec := httptest.NewRecorder()
	g.mock.ServeHTTP(rec, r)
	var out struct{ Token string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		g.t.Fatalf("token: %d %s", rec.Code, rec.Body)
	}
	return out.Token
}

func lineQuantities(s checkout.Session) map[string]int {
	out := map[string]int{}
	for _, it := range s.Items {
		out[it.ProductID] = it.Quantity
	}
	return out
}

func TestPageSession_TamperedCookie_IssuesNew(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	first := setCookie(t, expectSeeOtherRec(t, g.add(nil, "cap-black", g.key())))
	id, _, _ := strings.Cut(first.Value, ".")
	tampered := &http.Cookie{Name: pageCookieName, //nolint:gosec // a request cookie a test sends, not one the shop sets
		Value: id + "." + strings.Repeat("0", 64)}

	rec := g.add(tampered, "tee-black-m", g.key())
	expectSeeOther(t, rec, "/bag")
	fresh := setCookie(t, rec)
	if freshID, _, _ := strings.Cut(fresh.Value, "."); freshID == id {
		t.Fatal("a tampered cookie kept its page session")
	}
	if got := lineQuantities(g.bag(fresh)); len(got) != 1 || got["tee-black-m"] != 1 {
		t.Fatalf("the new bag holds %v, want only the new line", got)
	}
	if got := lineQuantities(g.bag(first)); len(got) != 1 || got["cap-black"] != 1 {
		t.Fatalf("the old bag changed: %v", got)
	}
}

func expectSeeOtherRec(t *testing.T, rec *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	expectSeeOther(t, rec, "/bag")
	return rec
}

func TestBagPost_SameOriginAllowed(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	r := httptest.NewRequest(http.MethodPost, "/bag", strings.NewReader(url.Values{"product_id": {"tee-black-m"}, "key": {g.key()}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Origin", "http://"+r.Host)
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, r)
	expectSeeOther(t, rec, "/bag")
}

func TestBagAdd_Duplicate_OneLine(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	key := g.key()
	first := g.add(nil, "tee-black-m", key)
	second := g.add(nil, "tee-black-m", key)
	expectSeeOther(t, first, "/bag")
	expectSeeOther(t, second, "/bag")
	c1, c2 := setCookie(t, first), setCookie(t, second)
	if c1.Value != c2.Value || first.Header().Get("Location") != second.Header().Get("Location") {
		t.Fatal("a repeated first add did not replay the same reply and cookie")
	}
	again := g.add(c1, "tee-black-m", g.key())
	expectSeeOther(t, again, "/bag")
	replay := g.add(c1, "tee-black-m", "fixed-"+key)
	if replay2 := g.add(c1, "tee-black-m", "fixed-"+key); replay2.Code != replay.Code || replay2.Header().Get("Location") != replay.Header().Get("Location") {
		t.Fatalf("replay: %d then %d", replay.Code, replay2.Code)
	}
	if got := lineQuantities(g.bag(c1)); len(got) != 1 || got["tee-black-m"] != 3 {
		t.Fatalf("bag %v, want one line of 3: three keys made three adds, the repeats none", got)
	}
	if n := g.count(`select count(*) from page_sessions`); n != 1 {
		t.Fatalf("%d page sessions, want 1", n)
	}
	// Another page session reusing a key is a conflict, not a replay of someone else's outcome.
	if other := g.add(g.newCookie(), "tee-black-m", "fixed-"+key); other.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a key reused by another page session: %d, want 422", other.Code)
	}
}

// The line keeps the picture the catalog had when it was added (P5); the Bag page shows it with the product's name.
func TestBagAdd_LineCarriesThePicture(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	if s := g.bag(c); len(s.Items) != 1 || s.Items[0].Image != "/static/products/tee-black.png" {
		t.Fatalf("line %+v, want the tee's picture", s.Items)
	}
	assertContains(t, g.get("/bag", c).Body.String(), `<div class="art-goods"><img src="/static/products/tee-black.png" alt="Black Tee (M)"></div>`)
}

func TestBagAdd_Concurrent_OneLine(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c, key := g.newCookie(), g.key()
	codes := make([]int, 20)
	dbtest.Concurrently(20, func(i int) { codes[i] = g.add(c, "tee-black-m", key).Code })
	for i, code := range codes {
		if code != http.StatusSeeOther {
			t.Errorf("request %d: %d", i, code)
		}
	}
	if got := lineQuantities(g.bag(c)); len(got) != 1 || got["tee-black-m"] != 1 {
		t.Fatalf("bag %v, want one line of 1", got)
	}
}

func TestBagAdd_ConcurrentDifferentKeys_NoLostUpdate(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	codes := make([]int, 20)
	keys := make([]string, 20)
	for i := range keys {
		keys[i] = g.key()
	}
	dbtest.Concurrently(20, func(i int) { codes[i] = g.add(c, "tee-black-m", keys[i]).Code })
	for i, code := range codes {
		if code != http.StatusSeeOther {
			t.Errorf("request %d: %d", i, code)
		}
	}
	if got := lineQuantities(g.bag(c)); got["tee-black-m"] != 20 {
		t.Fatalf("bag %v, want 20 of the tee", got)
	}
	if n := g.count(`select count(*) from checkout_sessions`); n != 1 {
		t.Fatalf("%d checkout sessions, want 1", n)
	}
}

func TestBagRemove_Duplicate_NoSecondEffect(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	removeKey := g.key()
	expectSeeOther(t, g.remove(c, "tee-black-m", removeKey), "/bag")
	if got := lineQuantities(g.bag(c)); len(got) != 0 {
		t.Fatalf("bag after remove: %v", got)
	}
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	expectSeeOther(t, g.remove(c, "tee-black-m", removeKey), "/bag")
	if got := lineQuantities(g.bag(c)); got["tee-black-m"] != 1 {
		t.Fatalf("a replayed remove removed the line again: %v", got)
	}
	// Removing what is not in the bag, or with no page session, changes nothing and still goes back to the bag.
	expectSeeOther(t, g.remove(c, "cap-black", g.key()), "/bag")
	expectSeeOther(t, g.remove(nil, "tee-black-m", g.key()), "/bag")
	if n := g.count(`select count(*) from page_sessions`); n != 1 {
		t.Fatalf("a remove with no cookie made a page session: %d", n)
	}
}

func TestBagRemove_Concurrent(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	expectSeeOther(t, g.add(c, "cap-black", g.key()), "/bag")
	before := g.bag(c).Version
	key := g.key()
	codes := make([]int, 20)
	dbtest.Concurrently(20, func(i int) { codes[i] = g.remove(c, "tee-black-m", key).Code })
	for i, code := range codes {
		if code != http.StatusSeeOther {
			t.Errorf("request %d: %d", i, code)
		}
	}
	after := g.bag(c)
	if got := lineQuantities(after); len(got) != 1 || got["cap-black"] != 1 || after.Version != before+1 {
		t.Fatalf("bag %v at version %d (was %d), want the cap alone after one change", got, after.Version, before)
	}
}

// paidBag is a bag of one tee and the quote to pay it with.
func (g *bagRig) paidBag() (*http.Cookie, quote) {
	g.t.Helper()
	c := g.newCookie()
	expectSeeOther(g.t, g.add(c, "tee-black-m", g.key()), "/bag")
	expectSeeOther(g.t, g.shipTo(c, g.key(), nil), "/bag")
	return c, g.quote(c)
}

func TestBagPay_Duplicate_OneOrder(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c, q := g.paidBag()
	token, key := g.token(mock.CardApproved, q), g.key()
	first := expectSeeOther(t, g.pay(c, token, key), "/orders/ord_")
	second := expectSeeOther(t, g.pay(c, token, key), "/orders/ord_")
	if first != second {
		t.Fatalf("a repeated pay went to %s, the first to %s", second, first)
	}
	if n := g.count(`select count(*) from orders where checkout_session_id = $1`, q.CheckoutSessionID); n != 1 {
		t.Fatalf("%d orders, want 1", n)
	}
	// The same key with another token is a conflict, never a second payment.
	if other := g.pay(c, "tok_other", key); other.Code != http.StatusUnprocessableEntity || !strings.Contains(other.Body.String(), notices["paid_twice"]) {
		t.Fatalf("same key, another token: %d", other.Code)
	}
	if len(g.bag(c).Items) != 0 {
		t.Fatal("the bag still holds the paid lines")
	}
}

// P1 through the page: twenty concurrent pays of one token make one order.
func TestBagPay_Concurrent_OneOrder(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c, q := g.paidBag()
	token := g.token(mock.CardApproved, q)
	keys := make([]string, 20)
	for i := range keys {
		keys[i] = g.key()
	}
	recs := make([]*httptest.ResponseRecorder, 20)
	dbtest.Concurrently(20, func(i int) { recs[i] = g.pay(c, token, keys[i]) })
	if n := g.count(`select count(*) from orders where checkout_session_id = $1`, q.CheckoutSessionID); n != 1 {
		t.Fatalf("%d orders, want 1", n)
	}
	if n := g.count(`select count(*) from payments where session_id = $1 and status = 'approved'`, q.CheckoutSessionID); n != 1 {
		t.Fatalf("%d approved payments, want 1", n)
	}
	var order string
	if err := g.pool.QueryRow(context.Background(), `select id from orders where checkout_session_id = $1`, q.CheckoutSessionID).Scan(&order); err != nil {
		t.Fatal(err)
	}
	for i, rec := range recs {
		switch rec.Code {
		case http.StatusSeeOther:
			if loc := rec.Header().Get("Location"); loc != "/orders/"+order {
				t.Errorf("request %d went to %s", i, loc)
			}
		case http.StatusOK, http.StatusConflict:
		default:
			t.Errorf("request %d: %d", i, rec.Code)
		}
	}
}

func TestBagPay_GateWaitAnswers503(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c, q := g.paidBag()
	token, key := g.token(mock.CardApproved, q), g.key()
	var held []func()
	for { // take every slot at the gate
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		release, err := g.d.Payments.Admit(ctx)
		cancel()
		if err != nil {
			break
		}
		held = append(held, release)
		t.Cleanup(release)
	}

	rec := g.pay(c, token, key)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" || !strings.Contains(rec.Body.String(), html.EscapeString(notices["busy"])) {
		t.Fatalf("%d Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if n := g.count(`select count(*) from payments where session_id = $1`, q.CheckoutSessionID); n != 0 {
		t.Fatalf("a busy answer left %d payments", n)
	}
	for _, release := range held {
		release()
	}
	expectSeeOther(t, g.pay(c, token, key), "/orders/ord_")
}

func TestBagPay_BusyIntentWriteAnswers503(t *testing.T) {
	// Two connections: the claim's transaction takes one, and the test holds the other, so the intent write finds none.
	g := newBagRigOn(t, dbtest.NewWithMaxConns(t, 2), "/mock-acquirer")
	c, q := g.paidBag()
	token, key := g.token(mock.CardApproved, q), g.key()
	held, err := g.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rec := g.pay(c, token, key)
	held.Release()

	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" || !strings.Contains(rec.Body.String(), html.EscapeString(notices["busy"])) {
		t.Fatalf("%d Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if n := g.count(`select count(*) from payments where session_id = $1`, q.CheckoutSessionID); n != 0 {
		t.Fatalf("a busy answer left %d payments", n)
	}
	expectSeeOther(t, g.pay(c, token, key), "/orders/ord_")
}

func TestBagPay_NewTokenAfterDecline_Approves(t *testing.T) {
	g := newBagRig(t, "http://localhost:8091")
	c, q := g.paidBag()
	declined := g.pay(c, g.token(mock.CardInsufficientFunds, q), g.key())
	if declined.Code != http.StatusOK || !strings.Contains(declined.Body.String(), notices["declined"]) {
		t.Fatalf("decline: %d %s", declined.Code, declined.Body)
	}
	if csp := declined.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'self' http://localhost:8091;") {
		t.Fatalf("the decline's re-render cannot reach the acquirer: %q", csp)
	}
	if s := g.bag(c); s.Status != checkout.ReadyForPayment || s.ID != q.CheckoutSessionID {
		t.Fatalf("after a decline the bag is %q %s, want the same session ready_for_payment", s.Status, s.ID)
	}
	expectSeeOther(t, g.pay(c, g.token(mock.CardApproved, g.quote(c)), g.key()), "/orders/ord_")
}

func TestBagQuote_ExpiryAtMostFiveMinutes(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c, q := g.paidBag()
	now := g.clk.Now()
	expires, err := time.Parse(time.RFC3339, q.ExpiresAt)
	if err != nil || !expires.Equal(now.Add(4*time.Minute).Truncate(time.Second)) || !expires.After(now) || expires.After(now.Add(5*time.Minute)) {
		t.Fatalf("expires_at %q at now %s", q.ExpiresAt, now)
	}
	s := g.bag(c)
	if q.Currency != "USD" || q.MerchantID != bagMerchant || q.AmountMinor != s.TotalMinor || q.AmountMinor != 3500 || q.CheckoutSessionID != s.ID {
		t.Fatalf("quote %+v for session %s total %d", q, s.ID, s.TotalMinor)
	}
	if cc := g.get("/bag/quote", c).Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q", cc)
	}
}

func TestBagQuote_EmptyBag_Conflict(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	expectSeeOther(t, g.remove(c, "tee-black-m", g.key()), "/bag")
	for name, cookie := range map[string]*http.Cookie{"no cookie": nil, "emptied bag": c} {
		if rec := g.get("/bag/quote", cookie); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != `{"error":"not_ready"}` {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := g.pay(nil, "tok_x", g.key()); rec.Code != http.StatusConflict {
		t.Errorf("pay with no page session: %d, want 409", rec.Code)
	}
}

func TestBag_ExpiredSession_StartsNew(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	old := g.bag(c).ID
	g.clk.Advance(16 * time.Minute)
	page := g.get("/bag", c)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Your bag is empty.") || !strings.Contains(page.Body.String(), notices["expired"]) {
		t.Fatalf("an expired bag: %d %s", page.Code, page.Body)
	}
	expectSeeOther(t, g.add(c, "cap-black", g.key()), "/bag")
	s := g.bag(c)
	if got := lineQuantities(s); s.ID == old || len(got) != 1 || got["cap-black"] != 1 {
		t.Fatalf("after expiry the add went to %s (old %s) with %v", s.ID, old, got)
	}
}

// An NFT, an unknown product and too many of one item are 400 bag pages that change nothing.
func TestBagAdd_RefusedItems(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	for _, id := range []string{"cat-02", "nope", "Bad ID"} {
		if rec := g.add(c, id, g.key()); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), html.EscapeString(notices["cant_add"])) {
			t.Errorf("%q: %d", id, rec.Code)
		}
	}
	for range checkout.MaxQuantity {
		expectSeeOther(t, g.add(c, "cap-black", g.key()), "/bag")
	}
	if rec := g.add(c, "cap-black", g.key()); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Quantity must be from 1 to 100.") {
		t.Errorf("one over the most: %d", rec.Code)
	}
	if got := lineQuantities(g.bag(c)); got["cap-black"] != checkout.MaxQuantity {
		t.Errorf("bag %v", got)
	}
	// With a bag and an address, the page and the top bar show it.
	expectSeeOther(t, g.shipTo(c, g.key(), nil), "/bag")
	body := g.get("/bag", c).Body.String()
	assertContains(t, body, `<a href="/bag">Bag (100)</a>`, "Black Cap", "Quantity 100", "Pay $1800.00", `data-acquirer-base="/mock-acquirer"`)
	if shop := g.get("/products/cap-black", c).Body.String(); !strings.Contains(shop, `<a href="/bag">Bag (100)</a>`) {
		t.Error("the product page's top bar does not count the bag")
	}
}

// limit swaps the rig's limiters for ones with the given caps, on the rig's clock.
func (g *bagRig) limit(sessionCap, addressCap int) {
	g.d.SessionLimit, g.d.AddressLimit = ratelimit.New(g.clk, sessionCap), ratelimit.New(g.clk, addressCap)
	g.h = New(g.d)
}

func TestRateLimit_RefusedRequestIsNotStored(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	g.limit(2, 1000)
	c := g.newCookie()
	first, second := g.key(), g.key()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag") // the first add makes the page session
	expectSeeOther(t, g.add(c, "tee-black-m", first), "/bag")

	if rec := g.add(c, "cap-black", second); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "30" {
		t.Fatalf("over the cap: %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if n := g.count(`select count(*) from idempotency where key = $1`, second); n != 0 {
		t.Fatalf("the refused key was stored: %d rows", n)
	}
	if lineQuantities(g.bag(c))["cap-black"] != 0 {
		t.Fatal("the refused add reached the bag")
	}

	g.clk.Advance(time.Minute)
	expectSeeOther(t, g.add(c, "cap-black", second), "/bag")
	expectSeeOther(t, g.add(c, "cap-black", second), "/bag") // the same key again replays, never adds twice
	if n := g.count(`select count(*) from idempotency where key = $1`, second); n != 1 {
		t.Fatalf("the key after the window: %d rows, want 1", n)
	}
	if got := lineQuantities(g.bag(c)); got["cap-black"] != 1 || got["tee-black-m"] != 2 {
		t.Fatalf("bag %v, want 2 tees and 1 cap", got)
	}
}

func TestRateLimit_RefusedRequestCreatesNoSession(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	g.limit(1000, 1)
	expectSeeOther(t, g.add(nil, "tee-black-m", g.key()), "/bag")
	rows := g.count(`select count(*) from page_sessions`)
	rec := g.add(nil, "tee-black-m", g.key())
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("%d, Set-Cookie %q", rec.Code, rec.Header().Get("Set-Cookie"))
	}
	if g.count(`select count(*) from page_sessions`) != rows || g.count(`select count(*) from idempotency`) != 1 {
		t.Fatal("a refused request left a session or a key behind")
	}
}

func TestBagAddress_HappyPath_MakesTheBagPayable(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	before := g.get("/bag", c).Body.String()
	assertContains(t, before, `<form class="stack-12" method="post" action="/bag/address">`)
	if strings.Contains(before, `id="card"`) {
		t.Fatal("the card form shows before the bag has an address")
	}
	if rec := g.get("/bag/quote", c); rec.Code != http.StatusConflict {
		t.Fatalf("a bag without an address gets a quote: %d", rec.Code)
	}

	expectSeeOther(t, g.shipTo(c, g.key(), nil), "/bag")
	s := g.bag(c)
	if s.Status != checkout.ReadyForPayment || s.ShipTo == nil || s.ShipTo.Country != "US" || s.ShipTo.City != "Springfield" {
		t.Fatalf("after the address: %q %+v", s.Status, s.ShipTo)
	}
	after := g.get("/bag", c).Body.String()
	assertContains(t, after, `id="card"`, `name="line_one" value="1 Main St"`, `name="country" value="US"`)

	order := expectSeeOther(t, g.pay(c, g.token(mock.CardApproved, g.quote(c)), g.key()), "/orders/ord_")
	assertContains(t, g.get(order, nil).Body.String(), "SHIP TO", "Ada Lovelace<br>1 Main St<br>Springfield, IL 62701<br>US")
}

func TestBagAddress_Errors_KeepTheTypedValuesAndStoreNothing(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	s := g.bag(c)
	stored := g.count(`select count(*) from idempotency`)
	for name, tc := range map[string]struct {
		edit func(url.Values)
		say  string
	}{
		"no city":      {func(f url.Values) { f.Set("city", " ") }, "City is required."},
		"long country": {func(f url.Values) { f.Set("country", "USA") }, "Country must be at most 2 characters."},
		"digit code":   {func(f url.Values) { f.Set("country", "U1") }, "Country must be a two-letter code, for example US."},
		"long line":    {func(f url.Values) { f.Set("line_two", strings.Repeat("x", 101)) }, "Line two must be at most 100 characters."},
	} {
		rec := g.shipTo(c, g.key(), tc.edit)
		body := rec.Body.String()
		if rec.Code != http.StatusBadRequest || !strings.Contains(body, html.EscapeString(tc.say)) {
			t.Errorf("%s: %d, want 400 saying %q", name, rec.Code, tc.say)
		}
		if !strings.Contains(body, `name="line_one" value="1 Main St"`) || !strings.Contains(body, `name="name" value="Ada Lovelace"`) {
			t.Errorf("%s: the form lost the typed values", name)
		}
	}
	if got := g.bag(c); got.ShipTo != nil || g.version(got) != g.version(s) || g.count(`select count(*) from idempotency`) != stored {
		t.Fatalf("a refused address changed something: %+v", got.ShipTo)
	}
	if rec := g.shipTo(c, g.key(), func(f url.Values) { f.Set("email", "ada@example.com") }); rec.Code != http.StatusBadRequest {
		t.Fatalf("a field outside the form: %d, want 400", rec.Code)
	}
}

func TestBagAddress_Duplicate_OneEffect(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	v := g.version(g.bag(c))
	key := g.key()
	expectSeeOther(t, g.shipTo(c, key, nil), "/bag")
	expectSeeOther(t, g.shipTo(c, key, nil), "/bag")
	if got := g.version(g.bag(c)); got != v+1 {
		t.Fatalf("version %d after a repeated address, want %d", got, v+1)
	}
	other := g.shipTo(c, key, func(f url.Values) { f.Set("city", "Shelbyville") })
	if other.Code != http.StatusUnprocessableEntity || !strings.Contains(other.Body.String(), notices["sent_twice"]) {
		t.Fatalf("same key, another address: %d", other.Code)
	}
	if got := g.bag(c); got.ShipTo.City != "Springfield" {
		t.Fatalf("the conflicting address was saved: %+v", got.ShipTo)
	}
}

func TestBagAddress_Concurrent_OneEffect(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	c := g.newCookie()
	expectSeeOther(t, g.add(c, "tee-black-m", g.key()), "/bag")
	v := g.version(g.bag(c))
	key := g.key()
	codes := make([]int, 20)
	dbtest.Concurrently(20, func(i int) { codes[i] = g.shipTo(c, key, nil).Code })
	for i, code := range codes {
		if code != http.StatusSeeOther {
			t.Errorf("request %d: %d", i, code)
		}
	}
	if got := g.version(g.bag(c)); got != v+1 {
		t.Fatalf("version %d after twenty concurrent posts of one key, want %d", got, v+1)
	}
}

func TestBagAddress_NoBag_GoesBackToTheBag(t *testing.T) {
	g := newBagRig(t, "/mock-acquirer")
	expectSeeOther(t, g.shipTo(nil, g.key(), nil), "/bag")
	expectSeeOther(t, g.shipTo(g.newCookie(), g.key(), nil), "/bag")
	if n := g.count(`select count(*) from checkout_sessions`); n != 0 {
		t.Fatalf("an address with no bag made %d sessions", n)
	}
}
