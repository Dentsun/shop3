//go:build integration

package contracts_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/api"
	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/orders"
)

const (
	shopContractPath = "../../internal/api/openapi.yaml"
	shopAPIKey       = "shop-test-api-key-not-a-secret-0000"   //nolint:gosec // throwaway test value
	shopAdminKey     = "shop-test-admin-key-not-a-secret-0000" //nolint:gosec // throwaway test value
	shopPublicURL    = "https://shop.test"
)

// newShopStack is the shop's checkout and order routes wired as in main: the mock behind an in-process transport, one
// orders service, the hazard switches. The order routes take shopAdminKey. Its catalog sells one tee.
func newShopStack(t *testing.T, pool *pgxpool.Pool, clk *clock.Fake, keys []string) (http.Handler, *faults.Switches) {
	t.Helper()
	handler := mock.New(pool, clk, mock.Config{MerchantID: testMerchant, APIKey: testAPIKey})
	return newShopStackOn(t, pool, clk, keys, acquirer.NewHTTP("mock", "http://mock.invalid", testAPIKey, &http.Client{Transport: acquirer.InProcess(handler)}))
}

// newShopStackOn is newShopStack with any acquirer; its name is the payment provider the sessions publish.
func newShopStackOn(t *testing.T, pool *pgxpool.Pool, clk *clock.Fake, keys []string, inner acquirer.Acquirer) (http.Handler, *faults.Switches) {
	t.Helper()
	price := int64(3500)
	err := catalog.NewStore(pool).Seed(t.Context(), []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "tee", Category: "tees", PriceMinor: &price},
	})
	if err != nil {
		t.Fatal(err)
	}
	sw := faults.New()
	acq := faults.WrapAcquirer(inner, sw)
	sessions := checkout.NewService(clk, testMerchant, inner.Name()).WithFaults(sw)
	svc := orders.NewService(pool, clk, sessions, acq, orders.Config{PublicURL: shopPublicURL, ShipDelay: time.Minute, FingerprintSecret: testAPIKey})
	return api.NewRouter(pool, nil, api.NewCheckout(sessions, svc, pool, keys), api.NewOrders(svc, pool, shopAdminKey), nil, nil, nil, nil), sw
}

// shopClient sends requests to the checkout routes and holds every request and reply to openapi.yaml.
type shopClient struct {
	t      *testing.T
	h      http.Handler
	router routers.Router
	seen   map[string]bool // "METHOD path status" of every reply checked
	rig    *rig
}

func newShopClient(t *testing.T, h http.Handler, g *rig) *shopClient {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile(shopContractPath)
	if err != nil {
		t.Fatal(err)
	}
	router, err := legacy.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	return &shopClient{t: t, h: h, router: router, seen: map[string]bool{}, rig: g}
}

// call sends one request. headers are name and value pairs added to the standard ones; a request the contract
// forbids on purpose (outside) is not held to it, though its reply still is.
func (c *shopClient) call(outside bool, method, path, key, body string, headers ...string) *httptest.ResponseRecorder {
	c.t.Helper()
	newRequest := func() *http.Request {
		r := httptest.NewRequestWithContext(c.t.Context(), method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+shopAPIKey)
		if !outside {
			r.Header.Set("API-Version", "2026-04-17")
		}
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			if headers[i+1] == "" {
				r.Header.Del(headers[i])
			} else {
				r.Header.Set(headers[i], headers[i+1])
			}
		}
		return r
	}
	route, params, err := c.router.FindRoute(newRequest())
	if err != nil {
		c.t.Fatalf("%s %s is not in openapi.yaml: %v", method, path, err)
	}
	rec, err := serveChecked(c.h, route, params, newRequest, outside)
	if err != nil {
		c.t.Fatal(err)
	}
	c.seen[fmt.Sprintf("%s %s %d", method, route.Path, rec.Code)] = true
	return rec
}

func (c *shopClient) expect(want int, rec *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	c.t.Helper()
	if rec.Code != want {
		c.t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body)
	}
	return rec
}

// create makes a session from body and gives it shipTo, so a goods session is ready for payment.
func (c *shopClient) create(body string) (id string) {
	c.t.Helper()
	rec := c.expect(http.StatusCreated, c.call(false, "POST", "/checkout_sessions", c.rig.key("contract"), body))
	id = jsonField(c.t, rec.Body.Bytes(), "id")
	c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+id, c.rig.key("contract"), shipTo))
	return id
}

const shipTo = `{"buyer":{"full_name":"Ada Lovelace","email":"ada@example.com","phone_number":"+15551234567"},` +
	`"fulfillment_details":{"address":{"name":"Ada Lovelace","line_one":"1 Main St","city":"Springfield","state":"IL","postal_code":"62701","country":"US"}}}`

func completeBody(token string) string {
	return fmt.Sprintf(`{"payment_data":{"handler_id":"card_tokenized","instrument":{"type":"card","credential":{"type":"spt","token":%q}}}}`, token)
}

const oneTee = `{"line_items":[{"id":"tee-black-m"}]}`

func TestContract_CheckoutResponsesMatchOpenAPI(t *testing.T) {
	pool := dbtest.New(t)
	clk := clock.NewFake(t0)
	h, sw := newShopStack(t, pool, clk, []string{shopAPIKey})
	g := newRig(t, pool, clk)
	c := newShopClient(t, h, g)
	const missing = "/checkout_sessions/cs_00000000000000000000000000000000"

	// 201, then 422 for the same key with another body.
	createKey := g.key("contract")
	rec := c.expect(http.StatusCreated, c.call(false, "POST", "/checkout_sessions", createKey, oneTee))
	open := jsonField(t, rec.Body.Bytes(), "id")
	c.expect(http.StatusUnprocessableEntity, c.call(false, "POST", "/checkout_sessions", createKey, `{"line_items":[{"id":"tee-black-m","quantity":2}]}`))
	c.expect(http.StatusBadRequest, c.call(false, "POST", "/checkout_sessions", g.key("contract"), `{"line_items":[{"id":"tee-black-m"}],"currency":"eur"}`))
	c.expect(http.StatusBadRequest, c.call(true, "POST", "/checkout_sessions", g.key("contract"), oneTee, "API-Version", ""))
	c.expect(http.StatusUnauthorized, c.call(false, "POST", "/checkout_sessions", g.key("contract"), oneTee, "Authorization", "Bearer wrong"))

	// get, update, cancel
	c.expect(http.StatusOK, c.call(false, "GET", "/checkout_sessions/"+open, "", ""))
	c.expect(http.StatusNotFound, c.call(false, "GET", missing, "", ""))
	c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+open, g.key("contract"), `{"line_items":[{"id":"tee-black-m","quantity":2}]}`))
	rec = c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+open, g.key("contract"), shipTo))
	if got := jsonField(t, rec.Body.Bytes(), "status"); got != "ready_for_payment" {
		t.Fatalf("a goods session with an address is %q", got)
	}
	c.expect(http.StatusBadRequest, c.call(true, "POST", "/checkout_sessions/"+open, g.key("contract"),
		`{"fulfillment_details":{"address":{"name":"A","line_one":"1","city":"C","state":"S","postal_code":"1","country":"USA"}}}`))
	c.expect(http.StatusNotFound, c.call(false, "POST", missing, g.key("contract"), oneTee))
	canceled := c.create(oneTee)
	c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+canceled+"/cancel", g.key("contract"), ""))
	c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+canceled+"/cancel", g.key("contract"), ""))
	c.expect(http.StatusNotFound, c.call(false, "POST", missing+"/cancel", g.key("contract"), ""))
	c.expect(http.StatusConflict, c.call(false, "POST", "/checkout_sessions/"+canceled, g.key("contract"), oneTee))

	// complete: approved, then the same session again (409 with its order), then update and cancel of a completed one
	done := c.create(oneTee)
	rec = c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+done+"/complete", g.key("contract"), completeBody(g.newToken(t, mock.CardApproved, done, 3500))))
	order := jsonField(t, rec.Body.Bytes(), "order.id")
	rec = c.expect(http.StatusConflict, c.call(false, "POST", "/checkout_sessions/"+done+"/complete", g.key("contract"), completeBody("pt_unused")))
	if got := jsonField(t, rec.Body.Bytes(), "order.id"); got != order {
		t.Fatalf("the 409 names order %q, want %q", got, order)
	}
	c.expect(http.StatusConflict, c.call(false, "POST", "/checkout_sessions/"+canceled+"/complete", g.key("contract"), completeBody("pt_unused")))
	c.expect(http.StatusConflict, c.call(false, "POST", "/checkout_sessions/"+done, g.key("contract"), oneTee))
	c.expect(http.StatusMethodNotAllowed, c.call(false, "POST", "/checkout_sessions/"+done+"/cancel", g.key("contract"), ""))
	c.expect(http.StatusNotFound, c.call(false, "POST", missing+"/complete", g.key("contract"), completeBody("pt_unused")))

	// complete: declined (200, still ready_for_payment)
	declined := c.create(oneTee)
	rec = c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+declined+"/complete", g.key("contract"), completeBody(g.newToken(t, mock.CardInsufficientFunds, declined, 3500))))
	if got := jsonField(t, rec.Body.Bytes(), "status"); got != "ready_for_payment" {
		t.Fatalf("declined session is %q", got)
	}

	// complete: the acquirer times out once (503, with Retry-After), and the same key then completes
	timedOut := c.create(oneTee)
	token, retryKey := g.newToken(t, mock.CardApproved, timedOut, 3500), g.key("contract")
	on := true
	sw.Apply(faults.Update{AcquirerTimeout: &on})
	rec = c.expect(http.StatusServiceUnavailable, c.call(false, "POST", "/checkout_sessions/"+timedOut+"/complete", retryKey, completeBody(token)))
	if rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	c.expect(http.StatusOK, c.call(false, "POST", "/checkout_sessions/"+timedOut+"/complete", retryKey, completeBody(token)))

	for _, want := range []string{
		"POST /checkout_sessions 201", "POST /checkout_sessions 400", "POST /checkout_sessions 401", "POST /checkout_sessions 422",
		"GET /checkout_sessions/{checkout_session_id} 200", "GET /checkout_sessions/{checkout_session_id} 404",
		"POST /checkout_sessions/{checkout_session_id} 200", "POST /checkout_sessions/{checkout_session_id} 400",
		"POST /checkout_sessions/{checkout_session_id} 404", "POST /checkout_sessions/{checkout_session_id} 409",
		"POST /checkout_sessions/{checkout_session_id}/cancel 200", "POST /checkout_sessions/{checkout_session_id}/cancel 404", "POST /checkout_sessions/{checkout_session_id}/cancel 405",
		"POST /checkout_sessions/{checkout_session_id}/complete 200", "POST /checkout_sessions/{checkout_session_id}/complete 404",
		"POST /checkout_sessions/{checkout_session_id}/complete 409", "POST /checkout_sessions/{checkout_session_id}/complete 503",
	} {
		if !c.seen[want] {
			t.Errorf("no reply %q was checked", want)
		}
	}
}

// jsonField reads a string at a dotted path of a JSON object, such as "order.id". A missing field is "".
func jsonField(t *testing.T, body []byte, path string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("not JSON: %v: %s", err, body)
	}
	for _, name := range strings.Split(path, ".") {
		m, _ := v.(map[string]any)
		v = m[name]
	}
	s, _ := v.(string)
	return s
}

// The test stack serves the admin order routes, and orderRig drives them: a paid order is shipped and refunded, and a
// repeat of either under a new key answers the same order.
func TestShopStack_AdminRoutesShipAndRefund(t *testing.T) {
	pool := dbtest.New(t)
	clk := clock.NewFake(t0)
	h, _ := newShopStack(t, pool, clk, []string{shopAPIKey})
	rig := newOrderRig(t, newRig(t, pool, clk), h, pool)

	orderID, lifecycle := rig.pay(mock.CardApproved)
	if lifecycle == "" {
		t.Fatal("the paid order has no lifecycle")
	}
	rig.step("ship", orderID, "shipped")
	rig.step("ship", orderID, "shipped")
	rig.step("refund", orderID, "refunded")
	rig.step("refund", orderID, "refunded")
	if n := count(t, pool, "select count(*) from orders where id = $1 and status = 'refunded' and capture_id is not null", orderID); n != 1 {
		t.Fatalf("order %s is not refunded with its capture kept", orderID)
	}
}
