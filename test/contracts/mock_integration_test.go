//go:build integration

package contracts_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/api"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
)

const (
	mockPrefix  = "/mock-acquirer"
	tokensPath  = "/v1/acquirer/payment_tokens" //nolint:gosec // a URL path, not a credential
	authPath    = "/v1/acquirer/authorizations"
	reversePath = "/v1/acquirer/reversals"
	capturePath = "/v1/acquirer/captures"
	refundPath  = "/v1/acquirer/refunds"

	testMerchant = "SHOP30000000001"
	testAPIKey   = "test-acquirer-key-not-a-secret-0000" //nolint:gosec // throwaway test value
)

var t0 = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

// rig serves the mock behind the shop's router, as in production, and checks every reply against the contract.
type rig struct {
	doc *openapi3.T
	// prefix is where the acquirer is mounted on h, and apiKey the merchant key it accepts.
	prefix, apiKey string
	h              http.Handler
	clk            clock.Clock
	expiry         string // the test card's expiry, YYMM
	nonce          string // keeps keys unique across runs against a network-sim that remembers them
	keys           atomic.Int64
}

type reply struct {
	Status int
	Body   []byte
}

func (r reply) into(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("reply %d is not the expected JSON: %v: %s", r.Status, err, r.Body)
	}
}

func (r reply) errCode(t *testing.T) string {
	t.Helper()
	var e struct{ Error string }
	r.into(t, &e)
	return e.Error
}

type tokenReply struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type authReply struct {
	Approved     bool   `json:"approved"`
	ResponseCode string `json:"response_code"`
	ApprovalCode string `json:"approval_code"`
	LifecycleID  string `json:"lifecycle_id"`
}

func newRig(t *testing.T, pool *pgxpool.Pool, clk *clock.Fake) *rig {
	t.Helper()
	h := mock.New(pool, clk, mock.Config{MerchantID: testMerchant, APIKey: testAPIKey})
	return &rig{doc: loadAcquirerContract(t), h: api.NewRouter(pool, nil, nil, nil, h, nil, nil, nil), clk: clk, prefix: mockPrefix, apiKey: testAPIKey, expiry: "2812"}
}

// req is one call. A zero bearer sends the right key and "-" sends none; origin, when set, is the Origin header a
// browser sends; skipCheck is for requests the contract forbids on purpose.
type req struct {
	path, key, body, bearer, origin string
	skipCheck                       bool
}

func (g *rig) key(prefix string) string {
	return fmt.Sprintf("%s-%s%d", prefix, g.nonce, g.keys.Add(1))
}

func (g *rig) newRequest(t *testing.T, r req) *http.Request {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	hr := httptest.NewRequest(http.MethodPost, g.prefix+r.path, strings.NewReader(r.body)).WithContext(ctx)
	hr.Header.Set("Content-Type", "application/json")
	if r.key != "" {
		hr.Header.Set("Idempotency-Key", r.key)
	}
	if r.origin != "" {
		hr.Header.Set("Origin", r.origin)
	}
	switch r.bearer {
	case "":
		hr.Header.Set("Authorization", "Bearer "+g.apiKey)
	case "-":
	default:
		hr.Header.Set("Authorization", "Bearer "+r.bearer)
	}
	return hr
}

// serveChecked sends the request newRequest builds through h and returns what h answered. It returns an error if the
// request (unless skipRequest) or the reply is outside the contract for route. It is called twice per exchange
// because validating a request reads its body. It never fails a test, so goroutines may use it.
func serveChecked(h http.Handler, route *routers.Route, params map[string]string, newRequest func() *http.Request, skipRequest bool) (*httptest.ResponseRecorder, error) {
	in := &openapi3filter.RequestValidationInput{
		Request: newRequest(), PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	}
	if !skipRequest {
		if err := openapi3filter.ValidateRequest(context.Background(), in); err != nil {
			return nil, fmt.Errorf("request to %s is outside the contract: %w", route.Path, err)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newRequest())
	out := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in, Status: rec.Code, Header: rec.Header(),
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}
	out.SetBodyBytes(rec.Body.Bytes())
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		return nil, fmt.Errorf("reply %d to %s is outside the contract: %w: %s", rec.Code, route.Path, err, rec.Body)
	}
	return rec, nil
}

// exchange makes the call and returns an error if the request or the reply is outside the contract. A request
// that is not marked skipCheck must also match the contract.
func (g *rig) exchange(t *testing.T, r req) (reply, error) {
	t.Helper()
	item := g.doc.Paths.Value(r.path)
	route := &routers.Route{Spec: g.doc, Path: r.path, PathItem: item, Method: http.MethodPost, Operation: item.Post}
	rec, err := serveChecked(g.h, route, nil, func() *http.Request { return g.newRequest(t, r) }, r.skipCheck)
	if err != nil {
		return reply{}, err
	}
	return reply{Status: rec.Code, Body: bytes.Clone(rec.Body.Bytes())}, nil
}

// send is exchange for the test goroutine: a contract violation fails the test.
func (g *rig) send(t *testing.T, r req) reply {
	t.Helper()
	got, err := g.exchange(t, r)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// sendFromGoroutine is exchange for goroutines the test starts: Fatal is only allowed on the test goroutine, so a
// violation is recorded with Error and the reply is left empty for the test goroutine's assertions.
func (g *rig) sendFromGoroutine(t *testing.T, r req) reply {
	t.Helper()
	got, err := g.exchange(t, r)
	if err != nil {
		t.Error(err)
	}
	return got
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (g *rig) tokenBody(card, session string, max int64, expires time.Time) string {
	return mustJSON(map[string]any{
		"card": map[string]any{"number": card, "expiry": g.expiry},
		"allowance": map[string]any{
			"merchant_id": testMerchant, "checkout_session_id": session, "max_amount_minor": max,
			"currency": "USD", "expires_at": expires.Format(time.RFC3339),
		},
	})
}

func (g *rig) newToken(t *testing.T, card, session string, max int64) string {
	t.Helper()
	r := g.send(t, req{path: tokensPath, key: g.key("tok"), body: g.tokenBody(card, session, max, g.clk.Now().Add(4*time.Minute))})
	if r.Status != http.StatusCreated {
		t.Fatalf("token: %d %s", r.Status, r.Body)
	}
	var tok tokenReply
	r.into(t, &tok)
	return tok.Token
}

func authBody(token, session string, amount int64) string {
	return mustJSON(map[string]any{
		"token": token, "merchant_id": testMerchant, "checkout_session_id": session, "amount_minor": amount, "currency": "USD",
	})
}

func (g *rig) authorize(t *testing.T, key, token, session string, amount int64) reply {
	t.Helper()
	return g.send(t, req{path: authPath, key: key, body: authBody(token, session, amount)})
}

// approved makes an approved authorization for amount and returns its lifecycle ID.
func (g *rig) approved(t *testing.T, amount int64) string {
	t.Helper()
	session := g.key("cs")
	r := g.authorize(t, g.key("auth"), g.newToken(t, mock.CardApproved, session, amount), session, amount)
	var a authReply
	r.into(t, &a)
	if r.Status != http.StatusOK || !a.Approved {
		t.Fatalf("authorize: %d %s", r.Status, r.Body)
	}
	return a.LifecycleID
}

func lifecycleBody(id string) string { return mustJSON(map[string]string{"lifecycle_id": id}) }

func captureBody(id string, amount int64, final bool) string {
	return mustJSON(map[string]any{"lifecycle_id": id, "amount_minor": amount, "final": final})
}

func refundBody(id string, amount int64) string {
	return mustJSON(map[string]any{"lifecycle_id": id, "amount_minor": amount})
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMockAcquirer_EachCardReturnsItsCode(t *testing.T) {
	pool := dbtest.New(t)
	g := newRig(t, pool, clock.NewFake(t0))
	for _, tc := range []struct {
		name, card, code string
		approved         bool
		status           string
	}{
		{"approved", mock.CardApproved, "00", true, "approved"},
		{"insufficient funds", mock.CardInsufficientFunds, "51", false, "declined"},
		{"over limit", mock.CardOverLimit, "61", false, "declined"},
		{"not permitted", mock.CardNotPermitted, "57", false, "declined"},
		{"restricted", mock.CardRestricted, "62", false, "declined"},
		{"timeout", mock.CardTimeout, "91", false, "timed_out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, key := g.key("cs"), g.key("auth")
			token := g.newToken(t, tc.card, session, 5000)
			r := g.authorize(t, key, token, session, 1999)
			var a authReply
			r.into(t, &a)
			if r.Status != http.StatusOK || a.Approved != tc.approved || a.ResponseCode != tc.code {
				t.Fatalf("got %d %+v, want 200 approved=%v code %s", r.Status, a, tc.approved, tc.code)
			}
			if (len(a.ApprovalCode) == 6) != tc.approved || len(a.LifecycleID) != 15 {
				t.Fatalf("approval code %q lifecycle %q", a.ApprovalCode, a.LifecycleID)
			}
			if got := count(t, pool, `select count(*) from mock_authorizations where lifecycle_id = $1 and status = $2`, a.LifecycleID, tc.status); got != 1 {
				t.Fatalf("no %s authorization row for %s", tc.status, a.LifecycleID)
			}
			// A decline and the issuer timeout are stored: the repeat is the same reply and holds nothing new.
			again := g.authorize(t, key, token, session, 1999)
			if again.Status != r.Status || !bytes.Equal(again.Body, r.Body) {
				t.Fatalf("repeat gave %d %s, want %d %s", again.Status, again.Body, r.Status, r.Body)
			}
		})
	}

	t.Run("an unknown card or merchant makes no token", func(t *testing.T) {
		unknown := g.send(t, req{path: tokensPath, key: g.key("tok"), body: g.tokenBody("4000000000000069", "cs_x", 100, t0.Add(time.Minute))})
		if unknown.Status != http.StatusUnprocessableEntity || unknown.errCode(t) != "invalid_card" {
			t.Fatalf("unknown card: %d %s", unknown.Status, unknown.Body)
		}
		body := strings.Replace(g.tokenBody(mock.CardApproved, "cs_x", 100, t0.Add(time.Minute)), testMerchant, "OTHERSHOP", 1)
		other := g.send(t, req{path: tokensPath, key: g.key("tok"), body: body})
		if other.Status != http.StatusUnprocessableEntity || other.errCode(t) != "unknown_merchant" {
			t.Fatalf("unknown merchant: %d %s", other.Status, other.Body)
		}
	})
}

func TestMockAcquirer_TokenRules(t *testing.T) {
	pool := dbtest.New(t)
	clk := clock.NewFake(t0)
	g := newRig(t, pool, clk)

	t.Run("a token is refused when it does not fit and refusing it spends nothing", func(t *testing.T) {
		session := g.key("cs")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		wrongSession := authBody(token, "cs_other", 1000)
		overAmount := authBody(token, session, 5001)
		wrongCurrency := strings.Replace(authBody(token, session, 1000), `"USD"`, `"EUR"`, 1)
		unknown := authBody("pt_"+strings.Repeat("z", 40), session, 1000)
		for name, body := range map[string]string{"another session": wrongSession, "over the maximum": overAmount, "another currency": wrongCurrency, "unknown": unknown} {
			r := g.send(t, req{path: authPath, key: g.key("auth"), body: body})
			if r.Status != http.StatusUnprocessableEntity || r.errCode(t) != "token_rejected" {
				t.Fatalf("%s: %d %s", name, r.Status, r.Body)
			}
		}
		if r := g.authorize(t, g.key("auth"), token, session, 5000); r.Status != http.StatusOK {
			t.Fatalf("the token must still work after refusals: %d %s", r.Status, r.Body)
		}
	})

	t.Run("a spent token is refused under another key and replayed under the same one", func(t *testing.T) {
		session, key := g.key("cs"), g.key("auth")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		first := g.authorize(t, key, token, session, 1000)
		if first.Status != http.StatusOK {
			t.Fatalf("first: %d %s", first.Status, first.Body)
		}
		if again := g.authorize(t, key, token, session, 1000); !bytes.Equal(again.Body, first.Body) {
			t.Fatalf("same key must replay: %s", again.Body)
		}
		if r := g.authorize(t, g.key("auth"), token, session, 1000); r.Status != http.StatusUnprocessableEntity || r.errCode(t) != "token_rejected" {
			t.Fatalf("second key: %d %s", r.Status, r.Body)
		}
	})

	t.Run("a declined card still spends the token", func(t *testing.T) {
		session := g.key("cs")
		token := g.newToken(t, mock.CardInsufficientFunds, session, 5000)
		g.authorize(t, g.key("auth"), token, session, 1000)
		if r := g.authorize(t, g.key("auth"), token, session, 1000); r.Status != http.StatusUnprocessableEntity {
			t.Fatalf("got %d %s", r.Status, r.Body)
		}
	})

	t.Run("a token expires at its expires_at", func(t *testing.T) {
		session := g.key("cs")
		token := g.newToken(t, mock.CardApproved, session, 5000) // expires 4 minutes ahead
		clk.Advance(4*time.Minute - time.Second)
		stillGood := g.newToken(t, mock.CardApproved, session, 5000)
		if r := g.authorize(t, g.key("auth"), token, session, 1000); r.Status != http.StatusOK {
			t.Fatalf("one second before expiry: %d %s", r.Status, r.Body)
		}
		clk.Advance(4 * time.Minute) // every earlier token is now past its expiry
		if r := g.authorize(t, g.key("auth"), stillGood, session, 1000); r.Status != http.StatusUnprocessableEntity || r.errCode(t) != "token_rejected" {
			t.Fatalf("expired: %d %s", r.Status, r.Body)
		}
	})

	t.Run("expires_at must be in the future and at most five minutes ahead", func(t *testing.T) {
		now := clk.Now()
		for name, tc := range map[string]struct {
			at   time.Time
			want int
		}{
			"now": {now, 400}, "past": {now.Add(-time.Minute), 400}, "five minutes": {now.Add(5 * time.Minute), 201},
			"over five minutes": {now.Add(5*time.Minute + time.Second), 400}, "one second": {now.Add(time.Second), 201},
		} {
			r := g.send(t, req{path: tokensPath, key: g.key("tok"), body: g.tokenBody(mock.CardApproved, "cs_x", 100, tc.at), skipCheck: true})
			if r.Status != tc.want {
				t.Errorf("%s: %d %s, want %d", name, r.Status, r.Body, tc.want)
			}
			if tc.want == 201 {
				var tok tokenReply
				r.into(t, &tok)
				if !tok.ExpiresAt.Equal(tc.at) {
					t.Errorf("%s: reply expires_at %s, want %s", name, tok.ExpiresAt, tc.at)
				}
			}
		}
	})

	t.Run("the table keeps a hash of the token, never the token", func(t *testing.T) {
		session := g.key("cs")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		if count(t, pool, `select count(*) from mock_tokens where encode(token_hash, 'escape') = $1`, token) != 0 {
			t.Fatal("the token itself is in mock_tokens")
		}
		if count(t, pool, `select count(*) from mock_tokens where token_hash = sha256($1::bytea)`, []byte(token)) != 1 {
			t.Fatal("no row under the SHA-256 of the token")
		}
	})

	t.Run("an expired token's stored reply is removed when the next token is made", func(t *testing.T) {
		key := g.key("tok")
		body := g.tokenBody(mock.CardApproved, "cs_sweep", 100, clk.Now().Add(time.Minute))
		g.send(t, req{path: tokensPath, key: key, body: body})
		if count(t, pool, `select count(*) from idempotency where key = $1`, key) != 1 {
			t.Fatal("reply not stored")
		}
		clk.Advance(2 * time.Minute)
		g.newToken(t, mock.CardApproved, "cs_sweep", 100)
		if count(t, pool, `select count(*) from idempotency where key = $1`, key) != 0 {
			t.Fatal("expired token's reply still stored")
		}
	})
}

func TestMockAcquirer_AuthAndValidation(t *testing.T) {
	pool := dbtest.New(t)
	g := newRig(t, pool, clock.NewFake(t0))
	session := "cs_v"
	token := g.newToken(t, mock.CardApproved, session, 5000)

	t.Run("a missing or wrong API key is 401 and leaves the idempotency key free", func(t *testing.T) {
		key := g.key("auth")
		for _, bearer := range []string{"-", "wrong-key"} {
			r := g.send(t, req{path: authPath, key: key, body: authBody(token, session, 100), bearer: bearer, skipCheck: true})
			if r.Status != http.StatusUnauthorized || r.errCode(t) != "unauthorized" {
				t.Fatalf("bearer %q: %d %s", bearer, r.Status, r.Body)
			}
		}
		// A refusal stores nothing, so the same key is still free for a different body.
		if r := g.authorize(t, key, token, session, 200); r.Status != http.StatusOK {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	})

	t.Run("another merchant's ID in the body is 403 and spends nothing", func(t *testing.T) {
		tok := g.newToken(t, mock.CardApproved, session, 5000)
		body := strings.Replace(authBody(tok, session, 100), testMerchant, "OTHERSHOP", 1)
		r := g.send(t, req{path: authPath, key: g.key("auth"), body: body})
		if r.Status != http.StatusForbidden || r.errCode(t) != "merchant_mismatch" {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		if r := g.authorize(t, g.key("auth"), tok, session, 100); r.Status != http.StatusOK {
			t.Fatalf("token must be unspent: %d %s", r.Status, r.Body)
		}
	})

	tokenTemplate := g.tokenBody(mock.CardApproved, session, 100, t0.Add(time.Minute))
	for _, tc := range []struct{ name, path, key, body string }{
		{"no Idempotency-Key", authPath, "", authBody(token, session, 100)},
		{"256-character key", authPath, strings.Repeat("k", 256), authBody(token, session, 100)},
		{"NUL in the key", authPath, "a\x00b", authBody(token, session, 100)},
		{"not JSON", authPath, "k1", `{"token":`},
		{"trailing data", authPath, "k2", authBody(token, session, 100) + `{}`},
		{"unknown field", authPath, "k3", strings.Replace(authBody(token, session, 100), `{`, `{"extra":1,`, 1)},
		{"amount 0", authPath, "k4", authBody(token, session, 0)},
		{"amount over twelve digits", authPath, "k5", authBody(token, session, 1_000_000_000_000)},
		{"amount as text", authPath, "k6", strings.Replace(authBody(token, session, 100), `100`, `"100"`, 1)},
		{"short token", authPath, "k7", authBody("pt_short", session, 100)},
		{"lower-case currency", authPath, "k8", strings.Replace(authBody(token, session, 100), `USD`, `usd`, 1)},
		{"merchant ID with a leading space", authPath, "k9", strings.Replace(authBody(token, session, 100), testMerchant, " "+testMerchant, 1)},
		{"merchant ID over 15 characters", authPath, "k10", strings.Replace(authBody(token, session, 100), testMerchant, testMerchant+"X", 1)},
		{"NUL in the session ID", authPath, "k11", authBody(token, "cs\u0000x", 100)},
		{"token request without a card", tokensPath, "k12", strings.Replace(tokenTemplate, `,"card":{"expiry":"2812","number":"`+mock.CardApproved+`"}`, "", 1)},
		{"card number with letters", tokensPath, "k13", strings.Replace(tokenTemplate, mock.CardApproved, "40000000000000ab", 1)},
		{"expiry month 13", tokensPath, "k14", strings.Replace(tokenTemplate, `"2812"`, `"2813"`, 1)},
		{"reversal with a short lifecycle ID", reversePath, "k15", lifecycleBody("123")},
		{"capture with a missing final", capturePath, "k16", `{"lifecycle_id":"202612050000001","amount_minor":5}`},
		{"refund of zero", refundPath, "k17", refundBody("202612050000001", 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := g.send(t, req{path: tc.path, key: tc.key, body: tc.body, skipCheck: true})
			if r.Status != http.StatusBadRequest || r.errCode(t) != "invalid_request" {
				t.Fatalf("%d %s", r.Status, r.Body)
			}
		})
	}
}

func TestMockAcquirer_Idempotency(t *testing.T) {
	pool := dbtest.New(t)
	g := newRig(t, pool, clock.NewFake(t0))

	t.Run("a repeated payment token request returns the same token and makes one row", func(t *testing.T) {
		key := g.key("tok")
		body := g.tokenBody(mock.CardApproved, "cs_i1", 100, t0.Add(time.Minute))
		first := g.send(t, req{path: tokensPath, key: key, body: body})
		second := g.send(t, req{path: tokensPath, key: key, body: body})
		if first.Status != http.StatusCreated || second.Status != first.Status || !bytes.Equal(first.Body, second.Body) {
			t.Fatalf("first %d %s, second %d %s", first.Status, first.Body, second.Status, second.Body)
		}
		if n := count(t, pool, `select count(*) from mock_tokens where idempotency_key = $1`, key); n != 1 {
			t.Fatalf("%d token rows", n)
		}
		different := g.tokenBody(mock.CardApproved, "cs_i1", 101, t0.Add(time.Minute))
		if r := g.send(t, req{path: tokensPath, key: key, body: different}); r.Status != http.StatusConflict || r.errCode(t) != "idempotency_conflict" {
			t.Fatalf("different body: %d %s", r.Status, r.Body)
		}
	})

	t.Run("bodies are the same when their fields are: whitespace and key order do not count", func(t *testing.T) {
		session, key := g.key("cs"), g.key("auth")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		first := g.authorize(t, key, token, session, 700)
		reordered := fmt.Sprintf(`{ "currency" : "USD", "amount_minor": 700,
			"checkout_session_id": %q, "merchant_id": %q, "token": %q }`, session, testMerchant, token)
		second := g.send(t, req{path: authPath, key: key, body: reordered})
		if second.Status != http.StatusOK || !bytes.Equal(second.Body, first.Body) {
			t.Fatalf("reordered body: %d %s, want the stored %s", second.Status, second.Body, first.Body)
		}
		if r := g.authorize(t, key, token, session, 701); r.Status != http.StatusConflict || r.errCode(t) != "idempotency_conflict" {
			t.Fatalf("different amount: %d %s", r.Status, r.Body)
		}
	})

	t.Run("a token request with the same card and another time zone is the same request", func(t *testing.T) {
		key := g.key("tok")
		utc := g.tokenBody(mock.CardApproved, "cs_i2", 100, t0.Add(time.Minute))
		zoned := strings.Replace(utc, t0.Add(time.Minute).Format(time.RFC3339), t0.Add(time.Minute).In(time.FixedZone("x", 3600)).Format(time.RFC3339), 1)
		first := g.send(t, req{path: tokensPath, key: key, body: utc})
		second := g.send(t, req{path: tokensPath, key: key, body: zoned})
		if second.Status != http.StatusCreated || !bytes.Equal(first.Body, second.Body) {
			t.Fatalf("%d %s", second.Status, second.Body)
		}
	})

	t.Run("a refusal is not stored, so the same key is evaluated again", func(t *testing.T) {
		session, key := g.key("cs"), g.key("auth")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		if r := g.send(t, req{path: authPath, key: key, body: authBody(token, "cs_wrong", 100)}); r.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		if r := g.authorize(t, key, token, session, 100); r.Status != http.StatusOK {
			t.Fatalf("the same key with a good body: %d %s", r.Status, r.Body)
		}
	})

	t.Run("the same key on another operation is an unrelated key", func(t *testing.T) {
		key := g.key("shared")
		session := g.key("cs")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		auth := g.authorize(t, key, token, session, 100)
		var a authReply
		auth.into(t, &a)
		if r := g.send(t, req{path: reversePath, key: key, body: lifecycleBody(a.LifecycleID)}); r.Status != http.StatusOK {
			t.Fatalf("reversal under the authorization's key: %d %s", r.Status, r.Body)
		}
	})
}

func TestMockAcquirer_Reversals(t *testing.T) {
	pool := dbtest.New(t)
	g := newRig(t, pool, clock.NewFake(t0))

	t.Run("reverses once and again under another key", func(t *testing.T) {
		id := g.approved(t, 1000)
		for range 2 {
			r := g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(id)})
			var out struct {
				ResponseCode string `json:"response_code"`
			}
			r.into(t, &out)
			if r.Status != http.StatusOK || out.ResponseCode != "00" {
				t.Fatalf("%d %s", r.Status, r.Body)
			}
		}
		if n := count(t, pool, `select count(*) from mock_authorizations where lifecycle_id = $1 and status = 'reversed'`, id); n != 1 {
			t.Fatal("authorization not reversed")
		}
	})

	t.Run("a declined or timed-out authorization reverses with 00 and holds nothing", func(t *testing.T) {
		for _, card := range []string{mock.CardInsufficientFunds, mock.CardTimeout} {
			session := g.key("cs")
			var a authReply
			g.authorize(t, g.key("auth"), g.newToken(t, card, session, 5000), session, 100).into(t, &a)
			if r := g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(a.LifecycleID)}); r.Status != http.StatusOK {
				t.Fatalf("%d %s", r.Status, r.Body)
			}
			if n := count(t, pool, `select count(*) from mock_authorizations where lifecycle_id = $1 and status = 'reversed'`, a.LifecycleID); n != 0 {
				t.Fatal("a declined authorization became reversed")
			}
		}
	})

	t.Run("a captured authorization cannot be reversed", func(t *testing.T) {
		id := g.approved(t, 1000)
		g.send(t, req{path: capturePath, key: g.key("cap"), body: captureBody(id, 400, false)})
		if r := g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(id)}); r.Status != http.StatusConflict || r.errCode(t) != "invalid_state" {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	})

	t.Run("an unknown lifecycle ID is 404", func(t *testing.T) {
		if r := g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody("202612059999999")}); r.Status != http.StatusNotFound || r.errCode(t) != "not_found" {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	})
}

func TestMockAcquirer_CapturesAndRefunds(t *testing.T) {
	pool := dbtest.New(t)
	g := newRig(t, pool, clock.NewFake(t0))
	capture := func(id string, amount int64, final bool) reply {
		return g.send(t, req{path: capturePath, key: g.key("cap"), body: captureBody(id, amount, final)})
	}
	refund := func(id string, amount int64) reply {
		return g.send(t, req{path: refundPath, key: g.key("ref"), body: refundBody(id, amount)})
	}
	wantError := func(t *testing.T, r reply, status int, code string) {
		t.Helper()
		if r.Status != status || r.errCode(t) != code {
			t.Fatalf("got %d %s, want %d %s", r.Status, r.Body, status, code)
		}
	}

	t.Run("partial captures add up to the authorized amount at most", func(t *testing.T) {
		id := g.approved(t, 1000)
		first := capture(id, 600, false)
		var c struct {
			CaptureID    string `json:"capture_id"`
			BusinessDate string `json:"business_date"`
		}
		first.into(t, &c)
		if first.Status != http.StatusCreated || !strings.HasPrefix(c.CaptureID, "cap_") || c.BusinessDate != "2026-12-05" {
			t.Fatalf("%d %s", first.Status, first.Body)
		}
		wantError(t, capture(id, 401, false), http.StatusUnprocessableEntity, "amount_exceeds_limit")
		if r := capture(id, 400, true); r.Status != http.StatusCreated {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		wantError(t, capture(id, 1, true), http.StatusConflict, "invalid_state")
	})

	t.Run("a final capture closes the authorization even below its amount", func(t *testing.T) {
		id := g.approved(t, 1000)
		capture(id, 300, true)
		wantError(t, capture(id, 100, false), http.StatusConflict, "invalid_state")
	})

	t.Run("a reversed, declined or timed-out authorization cannot be captured or refunded", func(t *testing.T) {
		reversed := g.approved(t, 1000)
		g.send(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(reversed)})
		wantError(t, capture(reversed, 100, true), http.StatusConflict, "invalid_state")
		wantError(t, refund(reversed, 100), http.StatusConflict, "invalid_state")
		for _, card := range []string{mock.CardOverLimit, mock.CardTimeout} {
			session := g.key("cs")
			var a authReply
			g.authorize(t, g.key("auth"), g.newToken(t, card, session, 5000), session, 100).into(t, &a)
			wantError(t, capture(a.LifecycleID, 100, true), http.StatusConflict, "invalid_state")
			wantError(t, refund(a.LifecycleID, 100), http.StatusConflict, "invalid_state")
		}
	})

	t.Run("refunds need a capture and add up to what was captured at most", func(t *testing.T) {
		id := g.approved(t, 1000)
		wantError(t, refund(id, 100), http.StatusConflict, "invalid_state")
		capture(id, 800, true)
		first := refund(id, 500)
		var out struct {
			RefundID     string `json:"refund_id"`
			BusinessDate string `json:"business_date"`
		}
		first.into(t, &out)
		if first.Status != http.StatusCreated || !strings.HasPrefix(out.RefundID, "ref_") || out.BusinessDate != "2026-12-05" {
			t.Fatalf("%d %s", first.Status, first.Body)
		}
		wantError(t, refund(id, 301), http.StatusUnprocessableEntity, "amount_exceeds_limit")
		if r := refund(id, 300); r.Status != http.StatusCreated {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	})

	t.Run("an unknown lifecycle ID is 404", func(t *testing.T) {
		wantError(t, capture("202612059999999", 100, true), http.StatusNotFound, "not_found")
		wantError(t, refund("202612059999999", 100), http.StatusNotFound, "not_found")
	})

	t.Run("a repeat under the same key replays and the body must match", func(t *testing.T) {
		id := g.approved(t, 1000)
		key := g.key("cap")
		first := g.send(t, req{path: capturePath, key: key, body: captureBody(id, 300, false)})
		second := g.send(t, req{path: capturePath, key: key, body: captureBody(id, 300, false)})
		if !bytes.Equal(first.Body, second.Body) || second.Status != http.StatusCreated {
			t.Fatalf("%d %s", second.Status, second.Body)
		}
		if n := count(t, pool, `select captured_minor from mock_authorizations where lifecycle_id = $1`, id); n != 300 {
			t.Fatalf("captured %d, want 300", n)
		}
		wantError(t, g.send(t, req{path: capturePath, key: key, body: captureBody(id, 301, false)}), http.StatusConflict, "idempotency_conflict")
	})
}

// A pool of two connections is the smallest that can still deadlock if a handler takes a second connection
// while it holds the first.
func smallPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config().Copy()
	cfg.MaxConns = 2
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(small.Close)
	return small
}

func TestMockAcquirer_TwentyConcurrentDuplicatesOnATwoConnectionPoolMakeOne(t *testing.T) {
	pool := dbtest.New(t)
	g := newRig(t, smallPool(t, pool), clock.NewFake(t0))
	const n = 20
	// duplicates sends the same call n times at once and requires the same status and body from every copy.
	duplicates := func(t *testing.T, r req, want int) reply {
		t.Helper()
		replies := make([]reply, n)
		dbtest.Concurrently(n, func(i int) { replies[i] = g.sendFromGoroutine(t, r) })
		for i, got := range replies {
			if got.Status != want || !bytes.Equal(got.Body, replies[0].Body) {
				t.Fatalf("copy %d: %d %s, want %d %s", i, got.Status, got.Body, want, replies[0].Body)
			}
		}
		return replies[0]
	}

	t.Run("payment_tokens", func(t *testing.T) {
		key := g.key("tok")
		duplicates(t, req{path: tokensPath, key: key, body: g.tokenBody(mock.CardApproved, "cs_c1", 100, t0.Add(time.Minute))}, http.StatusCreated)
		if got := count(t, pool, `select count(*) from mock_tokens where idempotency_key = $1`, key); got != 1 {
			t.Fatalf("%d tokens", got)
		}
	})

	t.Run("authorizations", func(t *testing.T) {
		session := g.key("cs")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		before := count(t, pool, `select count(*) from mock_authorizations`)
		duplicates(t, req{path: authPath, key: g.key("auth"), body: authBody(token, session, 100)}, http.StatusOK)
		if got := count(t, pool, `select count(*) from mock_authorizations`) - before; got != 1 {
			t.Fatalf("%d authorizations", got)
		}
	})

	t.Run("twenty keys for one token approve once", func(t *testing.T) {
		session := g.key("cs")
		token := g.newToken(t, mock.CardApproved, session, 5000)
		statuses := make([]int, n)
		dbtest.Concurrently(n, func(i int) {
			statuses[i] = g.sendFromGoroutine(t, req{path: authPath, key: fmt.Sprintf("race-%d", i), body: authBody(token, session, 100)}).Status
		})
		ok := 0
		for _, s := range statuses {
			if s == http.StatusOK {
				ok++
			} else if s != http.StatusUnprocessableEntity {
				t.Fatalf("status %d", s)
			}
		}
		if ok != 1 {
			t.Fatalf("%d authorizations from one token", ok)
		}
	})

	id := g.approved(t, 1000)
	t.Run("captures", func(t *testing.T) {
		duplicates(t, req{path: capturePath, key: g.key("cap"), body: captureBody(id, 600, false)}, http.StatusCreated)
		if got := count(t, pool, `select captured_minor from mock_authorizations where lifecycle_id = $1`, id); got != 600 {
			t.Fatalf("captured %d", got)
		}
	})
	t.Run("refunds", func(t *testing.T) {
		duplicates(t, req{path: refundPath, key: g.key("ref"), body: refundBody(id, 200)}, http.StatusCreated)
		if got := count(t, pool, `select refunded_minor from mock_authorizations where lifecycle_id = $1`, id); got != 200 {
			t.Fatalf("refunded %d", got)
		}
	})
	t.Run("reversals", func(t *testing.T) {
		other := g.approved(t, 1000)
		duplicates(t, req{path: reversePath, key: g.key("rev"), body: lifecycleBody(other)}, http.StatusOK)
		if got := count(t, pool, `select count(*) from mock_authorizations where lifecycle_id = $1 and status = 'reversed'`, other); got != 1 {
			t.Fatal("not reversed")
		}
	})
}

func TestP3_NoCardNumberIsStored(t *testing.T) {
	pool := dbtest.New(t)
	clk := clock.NewFake(t0)
	g := newRig(t, pool, clk)
	cards := []string{mock.CardApproved, mock.CardInsufficientFunds, mock.CardOverLimit, mock.CardNotPermitted, mock.CardRestricted, mock.CardTimeout}
	for _, card := range cards {
		session := g.key("cs")
		g.authorize(t, g.key("auth"), g.newToken(t, card, session, 5000), session, 100)
	}
	// Also a card sent to the shop's own checkout API, which has no field for it.
	shopRouter, _ := newShopStack(t, pool, clk, nil)
	rec := httptest.NewRecorder()
	body := `{"line_items":[{"id":"nope"}],"card":{"number":"` + mock.CardApproved + `"},"payment_data":{"number":"` + mock.CardApproved + `"}}`
	hr := httptest.NewRequest(http.MethodPost, "/checkout_sessions", strings.NewReader(body))
	hr.Header.Set("API-Version", "2026-04-17")
	hr.Header.Set("Idempotency-Key", "p3")
	shopRouter.ServeHTTP(rec, hr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("checkout: %d %s", rec.Code, rec.Body)
	}

	ctx := context.Background()
	tables, err := pool.Query(ctx, `select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	tables.Close()
	var leaks []string
	for _, name := range names {
		rows, err := pool.Query(ctx, fmt.Sprintf(`select t::text from %q t`, name))
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			for _, card := range cards {
				// ::text prints a bytea column as hex, so look for the hex form too.
				if strings.Contains(row, card) || strings.Contains(row, hex.EncodeToString([]byte(card))) {
					leaks = append(leaks, name)
				}
			}
		}
		rows.Close() // before any Fatal: an open rows keeps its connection and the pool cleanup would hang
	}
	if len(leaks) > 0 {
		t.Fatalf("tables holding a card number: %v", leaks)
	}
	if len(names) < 5 {
		t.Fatalf("scanned only %v", names)
	}
}
