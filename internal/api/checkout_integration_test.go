//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
)

type shop struct {
	t      *testing.T
	pool   *pgxpool.Pool
	clock  *clock.Fake
	router http.Handler
	stack
}

type session struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	ExpiresAt string `json:"expires_at"`
	LineItems []struct {
		Quantity   int   `json:"quantity"`
		UnitAmount int64 `json:"unit_amount"`
	} `json:"line_items"`
	Totals []struct {
		Type   string `json:"type"`
		Amount int64  `json:"amount"`
	} `json:"totals"`
	Messages []struct {
		Code    string `json:"code"`
		Param   string `json:"param"`
		Content string `json:"content"`
	} `json:"messages"`
}

func (s session) total() int64 { return s.Totals[len(s.Totals)-1].Amount }

func newShop(t *testing.T, apiKeys ...string) *shop {
	t.Helper()
	return newShopOn(t, dbtest.New(t), shopOptions{apiKeys: apiKeys})
}

func (sh *shop) routerOn(pool *pgxpool.Pool, apiKeys ...string) http.Handler {
	return sh.build(pool, shopOptions{apiKeys: apiKeys}).router
}

func (sh *shop) seed(teePrice int64) {
	sh.t.Helper()
	p := func(v int64) *int64 { return &v }
	err := catalog.NewStore(sh.pool).Seed(context.Background(), []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "tee", Category: "tees", PriceMinor: p(teePrice)},
		{ID: "cap-red", Kind: catalog.KindGoods, Name: "Red Cap", Description: "cap", Category: "caps", PriceMinor: p(1500)},
		{ID: "cat-02", Kind: catalog.KindNFT, Name: "Neon Visor Cat", Description: "A cat.", Category: "cats", PriceBase: p(1_000_000)},
	})
	if err != nil {
		sh.t.Fatal(err)
	}
}

func (sh *shop) call(h http.Handler, method, path, key, body string, extra ...string) *httptest.ResponseRecorder {
	rec := sh.callAllowing5xx(h, method, path, key, body, extra...)
	if rec.Code >= 500 {
		sh.t.Errorf("%s %s: status %d", method, path, rec.Code)
	}
	return rec
}

// callAllowing5xx is call for a test that expects a 503 or 500; a deadlock still fails it.
func (sh *shop) callAllowing5xx(h http.Handler, method, path, key, body string, extra ...string) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("API-Version", "2026-04-17")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		req.Header.Set(extra[i], extra[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if ctx.Err() != nil {
		sh.t.Errorf("%s %s: context %v (a timeout here means the request deadlocked on the pool)", method, path, ctx.Err())
	}
	return rec
}

func (sh *shop) do(method, path, key, body string, extra ...string) *httptest.ResponseRecorder {
	return sh.call(sh.router, method, path, key, body, extra...)
}

func (sh *shop) decode(rec *httptest.ResponseRecorder, wantStatus int) session {
	sh.t.Helper()
	if rec.Code != wantStatus {
		sh.t.Fatalf("status %d, want %d: %s", rec.Code, wantStatus, rec.Body)
	}
	var s session
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		sh.t.Fatal(err)
	}
	return s
}

func (sh *shop) count(table string) (n int) {
	sh.t.Helper()
	if err := sh.pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&n); err != nil { //nolint:gosec // table names are test literals
		sh.t.Fatal(err)
	}
	return n
}

const oneTee = `{"line_items":[{"id":"tee-black-m","quantity":2}],"currency":"usd","capabilities":{}}`

func TestCheckoutSessions(t *testing.T) {
	sh := newShop(t)

	t.Run("create, read, update, cancel", func(t *testing.T) {
		rec := sh.do("POST", "/checkout_sessions", "flow-1", oneTee)
		s := sh.decode(rec, 201)
		if s.Status != "not_ready_for_payment" || s.total() != 7000 || s.LineItems[0].Quantity != 2 || !strings.HasPrefix(s.ID, "cs_") {
			t.Fatalf("%+v", s)
		}
		if rec.Header().Get("Idempotent-Replayed") != "" || rec.Header().Get("Idempotency-Key") != "flow-1" {
			t.Fatalf("headers %v", rec.Header())
		}
		if got := sh.decode(sh.do("GET", "/checkout_sessions/"+s.ID, "", ""), 200); got.ID != s.ID || got.total() != 7000 {
			t.Fatalf("%+v", got)
		}
		up := sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID, "flow-2", `{"line_items":[{"id":"cap-red"}]}`), 200)
		if up.total() != 1500 || up.LineItems[0].Quantity != 1 {
			t.Fatalf("quantity defaults to 1: %+v", up)
		}
		if c := sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID+"/cancel", "flow-3", ""), 200); c.Status != "canceled" {
			t.Fatalf("%+v", c)
		}
	})

	t.Run("unknown product, NFT and empty list make a not-ready session with a message", func(t *testing.T) {
		for i, body := range []string{
			`{"line_items":[{"id":"nope"}]}`, `{"line_items":[{"id":"cat-02"}]}`, `{"line_items":[]}`, `{}`,
		} {
			s := sh.decode(sh.do("POST", "/checkout_sessions", fmt.Sprintf("nr-%d", i), body), 201)
			if s.Status != "not_ready_for_payment" || len(s.Messages) != 1 || s.total() != 0 {
				t.Errorf("%s: %+v", body, s)
			}
		}
	})

	t.Run("a request cannot set a price or a name", func(t *testing.T) {
		s := sh.decode(sh.do("POST", "/checkout_sessions", "price-1",
			`{"line_items":[{"id":"tee-black-m","unit_amount":1,"name":"Free tee"}]}`), 201)
		if s.total() != 3500 || s.LineItems[0].UnitAmount != 3500 {
			t.Fatalf("%+v", s)
		}
	})

	t.Run("bad quantities are 400 and store nothing", func(t *testing.T) {
		before := sh.count("idempotency")
		for _, body := range []string{
			`{"line_items":[{"id":"cap-red","quantity":0}]}`, `{"line_items":[{"id":"cap-red","quantity":101}]}`, `{"line_items":[{"id":""}]}`,
		} {
			if rec := sh.do("POST", "/checkout_sessions", "bad-q", body); rec.Code != 400 {
				t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
			}
		}
		if n := sh.count("idempotency"); n != before {
			t.Errorf("refused requests left %d idempotency rows", n-before)
		}
	})

	t.Run("P5: a later catalog change does not alter an open session", func(t *testing.T) {
		s := sh.decode(sh.do("POST", "/checkout_sessions", "p5", oneTee), 201)
		sh.seed(9900)
		defer sh.seed(3500)
		got := sh.decode(sh.do("GET", "/checkout_sessions/"+s.ID, "", ""), 200)
		if got.total() != 7000 || got.LineItems[0].UnitAmount != 3500 {
			t.Fatalf("session followed the catalog: %+v", got)
		}
	})

	t.Run("an expired session reads canceled and cannot be updated, and cancel still answers 200", func(t *testing.T) {
		s := sh.decode(sh.do("POST", "/checkout_sessions", "exp-1", oneTee), 201)
		sh.clock.Advance(checkout.SessionTTL)
		if got := sh.decode(sh.do("GET", "/checkout_sessions/"+s.ID, "", ""), 200); got.Status != "canceled" {
			t.Fatalf("%+v", got)
		}
		rec := sh.do("POST", "/checkout_sessions/"+s.ID, "exp-2", `{"line_items":[]}`)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), "session_not_open") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if c := sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID+"/cancel", "exp-3", ""), 200); c.Status != "canceled" {
			t.Fatalf("%+v", c)
		}
	})

	t.Run("cancel twice is 200 both times; a completed session is 405", func(t *testing.T) {
		s := sh.decode(sh.do("POST", "/checkout_sessions", "cc-1", oneTee), 201)
		sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID+"/cancel", "cc-2", ""), 200)
		sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID+"/cancel", "cc-3", ""), 200)

		done := sh.decode(sh.do("POST", "/checkout_sessions", "cc-4", oneTee), 201)
		if _, err := sh.pool.Exec(context.Background(), `update checkout_sessions set status = 'completed' where id = $1`, done.ID); err != nil {
			t.Fatal(err)
		}
		rec := sh.do("POST", "/checkout_sessions/"+done.ID+"/cancel", "cc-5", "")
		if rec.Code != 405 || rec.Header().Get("Allow") != "GET" || !strings.Contains(rec.Body.String(), "not_cancelable") {
			t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
		}
	})

	t.Run("an unknown session is 404, and a refused request stores nothing", func(t *testing.T) {
		before := sh.count("idempotency")
		const missing = "/checkout_sessions/cs_00000000000000000000000000000000"
		for range 2 {
			if rec := sh.do("POST", missing, "gone", `{"line_items":[]}`); rec.Code != 404 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		}
		if rec := sh.do("GET", missing, "", ""); rec.Code != 404 {
			t.Fatalf("%d", rec.Code)
		}
		if sh.count("idempotency") != before {
			t.Fatal("a 404 was stored")
		}
	})
}

func TestCheckoutMalformedInput(t *testing.T) {
	sh := newShop(t)

	t.Run("a malformed session ID is 404 without a database write", func(t *testing.T) {
		before := sh.count("idempotency")
		for _, id := range []string{"%00", "%ff", "nope", "cs_XYZ"} {
			for _, path := range []string{"/checkout_sessions/" + id, "/checkout_sessions/" + id + "/cancel"} {
				if rec := sh.do("POST", path, "bad-id", `{"line_items":[]}`); rec.Code != 404 {
					t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
				}
			}
		}
		if n := sh.count("idempotency"); n != before {
			t.Errorf("malformed IDs left %d idempotency rows", n-before)
		}
	})

	t.Run("an Idempotency-Key that is not valid text is 400", func(t *testing.T) {
		for _, key := range []string{"\xff", "a\x00b"} {
			if rec := sh.do("POST", "/checkout_sessions", key, oneTee); rec.Code != 400 || !strings.Contains(rec.Body.String(), "invalid_idempotency_key") {
				t.Errorf("%q: %d %s", key, rec.Code, rec.Body)
			}
		}
	})
}

func TestCheckoutIdempotency(t *testing.T) {
	sh := newShop(t)

	t.Run("a duplicate create replays the same reply and makes one session", func(t *testing.T) {
		before := sh.count("checkout_sessions")
		first := sh.do("POST", "/checkout_sessions", "dup-1", oneTee)
		second := sh.do("POST", "/checkout_sessions", "dup-1", oneTee)
		if first.Code != 201 || second.Code != 201 || first.Body.String() != second.Body.String() {
			t.Fatalf("first %d %s second %d %s", first.Code, first.Body, second.Code, second.Body)
		}
		if second.Header().Get("Idempotent-Replayed") != "true" || first.Header().Get("Idempotent-Replayed") != "" {
			t.Fatalf("replay headers: %v / %v", first.Header(), second.Header())
		}
		if got := sh.count("checkout_sessions") - before; got != 1 {
			t.Fatalf("%d sessions made", got)
		}
	})

	t.Run("a replay after the session changed still returns the stored reply", func(t *testing.T) {
		s := sh.decode(sh.do("POST", "/checkout_sessions", "stale-1", oneTee), 201)
		sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID+"/cancel", "stale-2", ""), 200)
		if again := sh.decode(sh.do("POST", "/checkout_sessions", "stale-1", oneTee), 201); again.Status != "not_ready_for_payment" {
			t.Fatalf("%+v", again)
		}
	})

	t.Run("the key length is counted in characters, not bytes", func(t *testing.T) {
		sh.decode(sh.do("POST", "/checkout_sessions", strings.Repeat("é", 255), oneTee), 201)
		if rec := sh.do("POST", "/checkout_sessions", strings.Repeat("é", 256), oneTee); rec.Code != 400 {
			t.Fatalf("256 characters: %d", rec.Code)
		}
	})

	t.Run("the same key with another body is 422", func(t *testing.T) {
		sh.decode(sh.do("POST", "/checkout_sessions", "conf-1", oneTee), 201)
		rec := sh.do("POST", "/checkout_sessions", "conf-1", `{"line_items":[{"id":"cap-red"}]}`)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"idempotency_conflict"`) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})

	t.Run("the same key and body on two sessions is not mistaken for a replay", func(t *testing.T) {
		a := sh.decode(sh.do("POST", "/checkout_sessions", "path-a", oneTee), 201)
		b := sh.decode(sh.do("POST", "/checkout_sessions", "path-b", oneTee), 201)
		body := `{"line_items":[{"id":"cap-red","quantity":3}]}`
		ua := sh.decode(sh.do("POST", "/checkout_sessions/"+a.ID, "shared", body), 200)
		ub := sh.decode(sh.do("POST", "/checkout_sessions/"+b.ID, "shared", body), 200)
		if ua.ID != a.ID || ub.ID != b.ID || ub.total() != 4500 {
			t.Fatalf("a: %+v b: %+v", ua, ub)
		}
	})

	t.Run("twenty concurrent creates with one key make one session", func(t *testing.T) {
		assertOneSession(t, sh, sh.router, "conc-1")
	})

	t.Run("the same on a two-connection pool does not deadlock", func(t *testing.T) {
		cfg := sh.pool.Config().Copy()
		cfg.MaxConns = 2
		small, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(small.Close)
		assertOneSession(t, sh, sh.routerOn(small), "conc-small")
	})

	t.Run("twenty concurrent updates with one key apply once", func(t *testing.T) {
		s := sh.decode(sh.do("POST", "/checkout_sessions", "upd-c0", oneTee), 201)
		codes := make([]int, 20)
		dbtest.Concurrently(20, func(i int) {
			codes[i] = sh.do("POST", "/checkout_sessions/"+s.ID, "upd-c1", `{"line_items":[{"id":"cap-red","quantity":4}]}`).Code
		})
		for _, c := range codes {
			if c != 200 {
				t.Fatalf("codes %v", codes)
			}
		}
		var version int
		if err := sh.pool.QueryRow(context.Background(), `select version from checkout_sessions where id = $1`, s.ID).Scan(&version); err != nil || version != 2 {
			t.Fatalf("version %d err %v", version, err)
		}
	})

	t.Run("twenty concurrent cancels with one key cancel once", func(t *testing.T) {
		s := sh.decode(sh.do("POST", "/checkout_sessions", "can-c0", oneTee), 201)
		const n = 20
		recs := make([]*httptest.ResponseRecorder, n)
		dbtest.Concurrently(n, func(i int) {
			recs[i] = sh.do("POST", "/checkout_sessions/"+s.ID+"/cancel", "can-c1", "")
		})
		replays := 0
		for i, rec := range recs {
			if rec.Code != 200 || rec.Body.String() != recs[0].Body.String() {
				t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body)
			}
			if rec.Header().Get("Idempotent-Replayed") == "true" {
				replays++
			}
		}
		var version int
		if err := sh.pool.QueryRow(context.Background(), `select version from checkout_sessions where id = $1`, s.ID).Scan(&version); err != nil || version != 2 || replays != n-1 {
			t.Fatalf("version %d, %d replays, want 2 and %d, err %v", version, replays, n-1, err)
		}
	})
}

func assertOneSession(t *testing.T, sh *shop, h http.Handler, key string) {
	t.Helper()
	before := sh.count("checkout_sessions")
	const n = 20
	recs := make([]*httptest.ResponseRecorder, n)
	dbtest.Concurrently(n, func(i int) {
		recs[i] = sh.call(h, "POST", "/checkout_sessions", key, oneTee)
	})
	replays := 0
	for i, rec := range recs {
		if rec.Code != 201 || rec.Body.String() != recs[0].Body.String() {
			t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body)
		}
		if rec.Header().Get("Idempotent-Replayed") == "true" {
			replays++
		}
	}
	if got := sh.count("checkout_sessions") - before; got != 1 || replays != n-1 {
		t.Fatalf("%d sessions made, %d replays, want 1 and %d", got, replays, n-1)
	}
}

func TestCheckoutAuth(t *testing.T) {
	sh := newShop(t, "key-a", "key-b")

	t.Run("a missing or wrong key is 401 and creates nothing", func(t *testing.T) {
		for _, auth := range []string{"", "Bearer wrong"} {
			if rec := sh.do("POST", "/checkout_sessions", "auth-1", oneTee, "Authorization", auth); rec.Code != 401 {
				t.Fatalf("%q: %d", auth, rec.Code)
			}
		}
		if sh.count("checkout_sessions") != 0 {
			t.Fatal("a session was made without a key")
		}
	})

	t.Run("either key works, and the same Idempotency-Key from two callers is two requests", func(t *testing.T) {
		a := sh.decode(sh.do("POST", "/checkout_sessions", "shared-key", oneTee, "Authorization", "Bearer key-a"), 201)
		b := sh.decode(sh.do("POST", "/checkout_sessions", "shared-key", oneTee, "Authorization", "Bearer key-b"), 201)
		if a.ID == b.ID {
			t.Fatal("two callers shared one reply")
		}
		var raw int
		if err := sh.pool.QueryRow(context.Background(), `select count(*) from idempotency where caller like '%key-%'`).Scan(&raw); err != nil || raw != 0 {
			t.Fatalf("an API key is stored in the idempotency table: %d %v", raw, err)
		}
	})
}

func TestCheckoutShipTo(t *testing.T) {
	sh := newShop(t)
	create := func(key, body string) session { return sh.decode(sh.do("POST", "/checkout_sessions", key, body), 201) }

	t.Run("a goods session is ready once it has an address, and the session does not echo it", func(t *testing.T) {
		s := create("st-1", oneTee)
		if s.Status != "not_ready_for_payment" || len(s.Messages) != 1 || s.Messages[0].Code != "missing" || s.Messages[0].Param != "$.fulfillment_details.address" {
			t.Fatalf("before: %+v", s)
		}
		buyerOnly := sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID, "st-2", `{"buyer":{"email":"ada@example.com"}}`), 200)
		if buyerOnly.Status != "not_ready_for_payment" {
			t.Fatalf("a buyer alone made it ready: %+v", buyerOnly)
		}
		rec := sh.do("POST", "/checkout_sessions/"+s.ID, "st-3", testShipTo)
		got := sh.decode(rec, 200)
		if got.Status != "ready_for_payment" || len(got.Messages) != 0 || got.total() != 7000 {
			t.Fatalf("after: %+v", got)
		}
		for _, private := range []string{"Springfield", "ada@example.com", "fulfillment_details", "buyer"} {
			if strings.Contains(rec.Body.String(), private) {
				t.Errorf("the session echoes %q: %s", private, rec.Body)
			}
		}
		if again := sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID, "st-4", `{"line_items":[{"id":"cap-red"}]}`), 200); again.Status != "ready_for_payment" {
			t.Fatalf("an item change lost the address: %+v", again)
		}
	})

	t.Run("an NFT-only session needs no address and stays not ready", func(t *testing.T) {
		s := create("st-nft", `{"line_items":[{"id":"cat-02"}]}`)
		got := sh.decode(sh.do("POST", "/checkout_sessions/"+s.ID, "st-nft-2", testShipTo), 200)
		if got.Status != "not_ready_for_payment" || len(got.Messages) != 1 || got.Messages[0].Code != "unsupported" {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("a bad or empty update is 400 at its field and stores nothing", func(t *testing.T) {
		s := create("st-bad", oneTee)
		addr := func(edit string) string {
			return `{"fulfillment_details":{"address":{"name":"Ada","line_one":"1 Main St","city":"Springfield","state":"IL","postal_code":"62701",` + edit + `}}}`
		}
		before := sh.count("idempotency")
		for i, tc := range []struct{ body, param string }{
			{addr(`"country":"USA"`), "$.fulfillment_details.address.country"},
			{addr(`"country":"US","line_one":""`), "$.fulfillment_details.address.line_one"},
			{addr(`"country":"US","city":"` + strings.Repeat("x", 101) + `"`), "$.fulfillment_details.address.city"},
			{`{"buyer":{"email":"not an email"}}`, "$.buyer.email"},
			{`{}`, "$"},
			{`{"fulfillment_details":{}}`, "$"},
		} {
			rec := sh.do("POST", "/checkout_sessions/"+s.ID, fmt.Sprintf("st-bad-%d", i), tc.body)
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"param":"`+tc.param+`"`) {
				t.Errorf("%s: %d %s", tc.body, rec.Code, rec.Body)
			}
		}
		if sh.count("idempotency") != before {
			t.Fatal("a refused update was stored")
		}
	})

	t.Run("the same key twice applies the address once and replays the first reply", func(t *testing.T) {
		s := create("st-dup", oneTee)
		first := sh.do("POST", "/checkout_sessions/"+s.ID, "st-dup-1", testShipTo)
		second := sh.do("POST", "/checkout_sessions/"+s.ID, "st-dup-1", testShipTo)
		if first.Code != 200 || second.Body.String() != first.Body.String() || second.Header().Get("Idempotent-Replayed") != "true" {
			t.Fatalf("first %d %s second %d %s", first.Code, first.Body, second.Code, second.Body)
		}
		if v := sh.version(s.ID); v != 2 {
			t.Fatalf("version %d, want 2", v)
		}
		if rec := sh.do("POST", "/checkout_sessions/"+s.ID, "st-dup-1", `{"buyer":{"email":"bob@example.com"}}`); rec.Code != 422 {
			t.Fatalf("the key with another body: %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("twenty concurrent address updates with one key apply once", func(t *testing.T) {
		s := create("st-conc", oneTee)
		recs := make([]*httptest.ResponseRecorder, 20)
		dbtest.Concurrently(20, func(i int) { recs[i] = sh.do("POST", "/checkout_sessions/"+s.ID, "st-conc-1", testShipTo) })
		for i, rec := range recs {
			if rec.Code != 200 || rec.Body.String() != recs[0].Body.String() {
				t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body)
			}
		}
		if v := sh.version(s.ID); v != 2 {
			t.Fatalf("version %d, want 2", v)
		}
	})

	t.Run("twenty concurrent address updates with their own keys all apply, one after another", func(t *testing.T) {
		s := create("st-many", oneTee)
		codes := make([]int, 20)
		dbtest.Concurrently(20, func(i int) {
			codes[i] = sh.do("POST", "/checkout_sessions/"+s.ID, fmt.Sprintf("st-many-%d", i), testShipTo).Code
		})
		for _, c := range codes {
			if c != 200 {
				t.Fatalf("codes %v", codes)
			}
		}
		if v := sh.version(s.ID); v != 21 {
			t.Fatalf("version %d, want 21", v)
		}
	})
}

func (sh *shop) version(id string) (v int) {
	sh.t.Helper()
	if err := sh.pool.QueryRow(context.Background(), `select version from checkout_sessions where id = $1`, id).Scan(&v); err != nil {
		sh.t.Fatal(err)
	}
	return v
}
