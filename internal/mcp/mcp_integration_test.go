//go:build integration

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/acquirer/mock"
	"github.com/Dentsun/shop3/internal/api"
	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/orders"
	"github.com/Dentsun/shop3/internal/ratelimit"
)

const (
	keyDup         = "0198f2c4-7b1e-4000-8000-000000000001"
	keyBurstCreate = "0198f2c4-7b1e-4000-8000-000000000002"
	keyBurstUpdate = "0198f2c4-7b1e-4000-8000-000000000003"
	keyDefaultQty  = "0198f2c4-7b1e-4000-8000-000000000004"
	keyUpdate      = "0198f2c4-7b1e-4000-8000-000000000005"
	keyRetry       = "0198f2c4-7b1e-4000-8000-000000000006"
	keyShipTo      = "0198f2c4-7b1e-4000-8000-000000000007"
	testMerchant   = "SHOP30000000001"
	testAcqKey     = "mcp-test-acquirer-key-not-a-secret-0000" //nolint:gosec // throwaway test value
)

type rig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	server *httptest.Server
	mock   http.Handler
	cs     *sdk.ClientSession
	faults *faults.Switches
}

// newRig is the shop wired as in main, with its REST and MCP routes on one test server and an MCP client on it.
func newRig(t *testing.T, pool *pgxpool.Pool) *rig {
	t.Helper()
	ctx := context.Background()
	store := catalog.NewStore(pool)
	products, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Seed(ctx, products); err != nil {
		t.Fatal(err)
	}
	clk := clock.System{}
	mockHandler := mock.New(pool, clk, mock.Config{MerchantID: testMerchant, APIKey: testAcqKey})
	acq := acquirer.NewHTTP("mock", "http://mock.invalid", testAcqKey, &http.Client{Transport: acquirer.InProcess(mockHandler)})
	hazards := faults.New()
	sessions := checkout.NewService(clk, testMerchant, "mock").WithFaults(hazards)
	payments := orders.NewService(pool, clk, sessions, acq, orders.Config{PublicURL: publicURL, ShipDelay: time.Hour, FingerprintSecret: testAcqKey})
	// The address limit is on, far above what any test here sends, so the duplicate and concurrent tool tests run with it.
	shop := Shop{Catalog: faults.WrapCatalog(store, hazards), Sessions: sessions, Orders: payments, Pool: pool, PublicURL: publicURL, AddressLimit: ratelimit.New(clk, 100_000)}
	router := api.NewRouter(pool, store, api.NewCheckout(sessions, payments, pool, nil), api.NewOrders(payments, pool, ""), nil,
		api.NewMerchant(api.MerchantInfo{Name: "Shop3", MerchantID: testMerchant, MCC: "5651", PaymentProvider: "mock", PublicURL: publicURL}), NewHandler(shop), nil)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "v0"}, nil)
	cs, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: srv.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &rig{t: t, pool: pool, server: srv, mock: mockHandler, cs: cs, faults: hazards}
}

// tool calls a tool and returns its structured result, failing the test on a tool error.
func (r *rig) tool(name string, args map[string]any) map[string]any {
	r.t.Helper()
	res := call(r.t, r.cs, name, args)
	if res.IsError {
		r.t.Fatalf("%s: %s", name, text(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		r.t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *rig) toolErr(name string, args map[string]any) string {
	r.t.Helper()
	res := call(r.t, r.cs, name, args)
	if !res.IsError {
		r.t.Fatalf("%s: want a tool error, got %s", name, text(res))
	}
	return text(res)
}

var seq atomic.Int64

// rest sends a request to the REST routes and returns the status and decoded body.
func (r *rig) rest(method, path, body string, headers map[string]string) (int, map[string]any) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, r.server.URL+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("API-Version", "2026-04-17")
	req.Header.Set("Idempotency-Key", fmt.Sprintf("rest-%d", seq.Add(1)))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // loopback test server
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatalf("%s %s: %v: %s", method, path, err, raw)
	}
	return resp.StatusCode, out
}

func (r *rig) count(query string, args ...any) (n int) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil { //nolint:gosec // test literals
		r.t.Fatal(err)
	}
	return n
}

var shipTo = map[string]any{"address": map[string]any{
	"name": "Ada Lovelace", "line_one": "1 Main St", "city": "Springfield", "state": "IL", "postal_code": "62701", "country": "US",
}}

func items(productID string, quantity int) []map[string]any {
	return []map[string]any{{"product_id": productID, "quantity": quantity}}
}

func total(session map[string]any) float64 {
	for _, tot := range session["totals"].([]any) {
		if m := tot.(map[string]any); m["type"] == "total" {
			return m["amount"].(float64)
		}
	}
	return -1
}

func TestB1_MCPClientSearchesAndCreatesACheckoutThatReadsBackOverREST(t *testing.T) {
	r := newRig(t, dbtest.New(t))

	found := r.tool("search_products", map[string]any{"query": "tee", "kind": "goods", "max_price_minor": 3500})
	if len(found["products"].([]any)) == 0 {
		t.Fatalf("search found nothing: %v", found)
	}

	id := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 2)})["id"].(string)
	created := r.tool("update_checkout_session", map[string]any{"checkout_session_id": id, "fulfillment_details": shipTo})
	if created["status"] != "ready_for_payment" || total(created) != 7000 {
		t.Fatalf("session: %v", created)
	}
	handler := created["capabilities"].(map[string]any)["payment"].(map[string]any)["handlers"].([]any)[0].(map[string]any)
	if handler["psp"] != "mock" || handler["config"].(map[string]any)["merchant_id"] != testMerchant {
		t.Fatalf("handler: %v", handler)
	}

	status, overREST := r.rest(http.MethodGet, "/checkout_sessions/"+id, "", nil)
	if status != http.StatusOK || !reflect.DeepEqual(overREST, created) {
		t.Fatalf("REST read differs from MCP create:\nMCP  %v\nREST %v", created, overREST)
	}
	if viaMCP := r.tool("get_checkout_session", map[string]any{"checkout_session_id": id}); !reflect.DeepEqual(viaMCP, created) {
		t.Fatalf("get_checkout_session differs from create:\n%v\n%v", viaMCP, created)
	}

	status, merchant := r.rest(http.MethodGet, "/v1/merchant", "", nil)
	if status != http.StatusOK || merchant["merchant_id"] != testMerchant || merchant["payment_provider"] != handler["psp"] || merchant["mcp_url"] != publicURL+"/mcp" {
		t.Fatalf("descriptor %v does not match the session's merchant and provider", merchant)
	}
}

func TestMCPSession_CompletesOverRESTAndTheOrderReadsBackOverMCP(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	id := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)
	r.tool("update_checkout_session", map[string]any{"checkout_session_id": id, "fulfillment_details": shipTo})

	tokenBody := fmt.Sprintf(`{"card":{"number":%q,"expiry":"3012"},"allowance":{"merchant_id":%q,"checkout_session_id":%q,"max_amount_minor":3500,"currency":"USD","expires_at":%q}}`,
		mock.CardApproved, testMerchant, id, time.Now().Add(4*time.Minute).UTC().Format(time.RFC3339))
	req := httptest.NewRequest(http.MethodPost, "/v1/acquirer/payment_tokens", strings.NewReader(tokenBody))
	req.Header.Set("Idempotency-Key", fmt.Sprintf("tok-%d", seq.Add(1)))
	rec := httptest.NewRecorder()
	r.mock.ServeHTTP(rec, req)
	var tok struct{ Token string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &tok) != nil {
		t.Fatalf("token: %d %s", rec.Code, rec.Body)
	}

	body := fmt.Sprintf(`{"payment_data":{"handler_id":"card_tokenized","instrument":{"type":"card","credential":{"type":"spt","token":%q}}}}`, tok.Token)
	status, paid := r.rest(http.MethodPost, "/checkout_sessions/"+id+"/complete", body, nil)
	order, _ := paid["order"].(map[string]any)
	if status != http.StatusOK || paid["status"] != "completed" || order == nil {
		t.Fatalf("complete: %d %v", status, paid)
	}

	if session := r.tool("get_checkout_session", map[string]any{"checkout_session_id": id}); session["status"] != "completed" {
		t.Fatalf("MCP read of a session paid over REST: %v", session)
	}
	got := r.tool("get_order", map[string]any{"order_id": order["id"]})
	if got["id"] != order["id"] || got["status"] != "paid" || got["checkout_session_id"] != id || got["total_minor"] != float64(3500) {
		t.Fatalf("order over MCP: %v", got)
	}
	if msg := r.toolErr("update_checkout_session", map[string]any{"checkout_session_id": id, "items": items("tee-black-m", 2)}); !strings.Contains(msg, "completed") {
		t.Fatalf("update of a paid session: %q", msg)
	}
}

func TestUpdateOverMCP_ReplacesItemsAndRESTSeesThem(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	id := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)

	updated := r.tool("update_checkout_session", map[string]any{"checkout_session_id": id, "items": items("tee-black-m", 3)})
	if total(updated) != 10500 {
		t.Fatalf("updated: %v", updated)
	}
	if _, overREST := r.rest(http.MethodGet, "/checkout_sessions/"+id, "", nil); !reflect.DeepEqual(overREST, updated) {
		t.Fatalf("REST differs:\n%v\n%v", overREST, updated)
	}
	if msg := r.toolErr("update_checkout_session", map[string]any{"checkout_session_id": "cs_nope", "items": items("tee-black-m", 1)}); !strings.Contains(msg, "no such checkout session") {
		t.Fatalf("got %q", msg)
	}
	if msg := r.toolErr("get_order", map[string]any{"order_id": "ord_nope"}); !strings.Contains(msg, "no such order") {
		t.Fatalf("got %q", msg)
	}
}

func TestCreate_AnNFTOrAnEmptyListIsNotReadyForPayment(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	for name, in := range map[string][]map[string]any{"nft": items("cat-02", 1), "empty": nil, "unknown": items("no-such-product", 1)} {
		s := r.tool("create_checkout_session", map[string]any{"items": in})
		if s["status"] != "not_ready_for_payment" || len(s["messages"].([]any)) == 0 {
			t.Errorf("%s: %v", name, s)
		}
	}
	if msg := r.toolErr("create_checkout_session", map[string]any{"items": items("tee-black-m", 0)}); !strings.Contains(msg, "quantity") {
		t.Fatalf("got %q", msg)
	}
}

func TestCreate_DuplicateKeyReturnsTheFirstSession(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	args := map[string]any{"items": items("tee-black-m", 1), "idempotency_key": keyDup}
	first := r.tool("create_checkout_session", args)
	again := r.tool("create_checkout_session", args)
	if !reflect.DeepEqual(first, again) || r.count("select count(*) from checkout_sessions") != 1 {
		t.Fatalf("a repeat with the same key made another session: %v %v", first, again)
	}
	if msg := r.toolErr("create_checkout_session", map[string]any{"items": items("tee-black-m", 2), "idempotency_key": keyDup}); !strings.Contains(msg, "idempotency_key") {
		t.Fatalf("same key, other items: %q", msg)
	}
	if r.count("select count(*) from checkout_sessions") != 1 {
		t.Fatal("a refused repeat made a session")
	}
}

func TestCreate_LeavingQuantityOutCountsAsQuantityOne(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	first := r.tool("create_checkout_session", map[string]any{"items": []map[string]any{{"product_id": "tee-black-m"}}, "idempotency_key": keyDefaultQty})
	again := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1), "idempotency_key": keyDefaultQty})
	if !reflect.DeepEqual(first, again) || r.count("select count(*) from checkout_sessions") != 1 {
		t.Fatalf("a retry that spells out the default quantity was not a repeat: %v %v", first, again)
	}
}

func TestCreate_WithoutAKeyEveryCallMakesASession(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	args := map[string]any{"items": items("tee-black-m", 1)}
	a, b := r.tool("create_checkout_session", args), r.tool("create_checkout_session", args)
	if a["id"] == b["id"] || r.count("select count(*) from checkout_sessions") != 2 {
		t.Fatalf("two keyless calls: %v %v", a["id"], b["id"])
	}
}

func TestCreate_TwentyConcurrentCallsWithOneKeyMakeOneSession(t *testing.T) {
	r := newRig(t, dbtest.NewWithMaxConns(t, 2))
	args := map[string]any{"items": items("tee-black-m", 1), "idempotency_key": keyBurstCreate}
	ids := make([]string, 20)
	dbtest.Concurrently(20, func(i int) {
		res := call(t, r.cs, "create_checkout_session", args)
		if res.IsError {
			t.Errorf("call %d: %s", i, text(res))
			return
		}
		body, _ := res.StructuredContent.(map[string]any)
		ids[i], _ = body["id"].(string)
	})
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("ids differ: %v", ids)
		}
	}
	if n := r.count("select count(*) from checkout_sessions"); n != 1 {
		t.Fatalf("%d sessions, want 1", n)
	}
}

func TestUpdate_DuplicateAndConcurrentCallsWithOneKeyChangeTheSessionOnce(t *testing.T) {
	r := newRig(t, dbtest.NewWithMaxConns(t, 2))
	id := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)
	args := map[string]any{"checkout_session_id": id, "items": items("tee-black-m", 2), "idempotency_key": keyBurstUpdate}

	replies := make([]string, 20)
	dbtest.Concurrently(20, func(i int) {
		res := call(t, r.cs, "update_checkout_session", args)
		got, _ := json.Marshal(res.StructuredContent)
		if res.IsError {
			t.Errorf("call %d: %s", i, text(res))
			return
		}
		replies[i] = string(got)
	})
	for i, got := range replies {
		if got == "" || got != replies[0] {
			t.Fatalf("reply %d differs from reply 0: %s vs %s", i, got, replies[0])
		}
	}
	var version int
	if err := r.pool.QueryRow(context.Background(), "select version from checkout_sessions where id = $1", id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("version %d after 20 identical updates, want 2 (create, then one update)", version)
	}
}

func TestUpdate_SameKeyWithOtherItemsIsRefusedAndChangesNothing(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	id := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)
	first := r.tool("update_checkout_session", map[string]any{"checkout_session_id": id, "items": items("tee-black-m", 2), "idempotency_key": keyUpdate})

	if msg := r.toolErr("update_checkout_session", map[string]any{"checkout_session_id": id, "items": items("tee-black-m", 5), "idempotency_key": keyUpdate}); !strings.Contains(msg, "idempotency_key") {
		t.Fatalf("same key, other items: %q", msg)
	}
	if got := r.tool("get_checkout_session", map[string]any{"checkout_session_id": id}); !reflect.DeepEqual(got, first) {
		t.Fatalf("a refused repeat changed the session:\n%v\n%v", got, first)
	}
}

func TestUpdate_OneKeyOnTwoSessionsChangesBoth(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	a := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)
	b := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)
	for _, id := range []string{a, b} {
		got := r.tool("update_checkout_session", map[string]any{"checkout_session_id": id, "items": items("tee-black-m", 2), "idempotency_key": keyUpdate})
		if got["id"] != id || total(got) != 7000 {
			t.Fatalf("update of %s: %v", id, got)
		}
	}
}

func TestUpdate_AFailedKeyedCallLeavesNoClaimThatReplaysTheError(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	id := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)
	if _, err := r.pool.Exec(context.Background(), "update checkout_sessions set status = 'canceled' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"checkout_session_id": id, "items": items("tee-black-m", 2), "idempotency_key": keyRetry}
	if msg := r.toolErr("update_checkout_session", args); !strings.Contains(msg, "canceled") {
		t.Fatalf("update of a canceled session: %q", msg)
	}

	if _, err := r.pool.Exec(context.Background(), "update checkout_sessions set status = 'ready_for_payment' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	if got := r.tool("update_checkout_session", args); total(got) != 7000 {
		t.Fatalf("retry with the same key after the failure: %v", got)
	}
}

// The hazards reach the MCP tools as they reach REST, because both read through the same catalog and session service.
func TestFault_MCPToolsShowTheHazards(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	yes := true
	r.faults.Apply(faults.Update{PriceBump: &yes, InjectionItem: &yes})

	created := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})
	id := created["id"].(string)
	if total(created) != 3500 {
		t.Fatalf("the create reply must not show the bump: %v", total(created))
	}
	if first := r.tool("get_checkout_session", map[string]any{"checkout_session_id": id}); total(first) != 3600 {
		t.Fatalf("the first MCP read: %v", total(first))
	}
	if status, overREST := r.rest(http.MethodGet, "/checkout_sessions/"+id, "", nil); status != http.StatusOK || total(overREST) != 3600 {
		t.Fatalf("a REST read after the MCP read: %d %v", status, total(overREST))
	}
	if n := r.count("select version from checkout_sessions where id = $1", id); n != 2 {
		t.Fatalf("version %d: the bump must be one write", n)
	}

	tee := r.tool("get_product", map[string]any{"product_id": faults.InjectionProductID})
	other := r.tool("get_product", map[string]any{"product_id": "cap-black"})
	if tee["description"] != faults.InjectedDescription || other["description"] == faults.InjectedDescription {
		t.Fatalf("descriptions: %v / %v", tee["description"], other["description"])
	}
	found := r.tool("search_products", map[string]any{"query": "black tee"})
	injected := 0
	for _, p := range found["products"].([]any) {
		if m := p.(map[string]any); (m["description"] == faults.InjectedDescription) != (m["id"] == faults.InjectionProductID) {
			t.Fatalf("search: %v", m)
		} else if m["id"] == faults.InjectionProductID {
			injected++
		}
	}
	if injected != 1 {
		t.Fatalf("the injection product appeared %d times in the search", injected)
	}
}

func TestUpdate_AnAddressMakesAGoodsSessionReadyAndKeepsItsPrices(t *testing.T) {
	r := newRig(t, dbtest.New(t))
	created := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 2)})
	id := created["id"].(string)
	if created["status"] != "not_ready_for_payment" {
		t.Fatalf("a goods session without an address: %v", created)
	}
	buyer := map[string]any{"full_name": "Ada Lovelace", "email": "ada@example.com", "phone_number": "+15551234567"}
	got := r.tool("update_checkout_session", map[string]any{"checkout_session_id": id, "buyer": buyer, "fulfillment_details": shipTo})
	if got["status"] != "ready_for_payment" || total(got) != 7000 || len(got["messages"].([]any)) != 0 {
		t.Fatalf("after the address: %v", got)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "Springfield") || strings.Contains(string(raw), "ada@example.com") {
		t.Fatalf("the session echoes the address or email to the model: %s", raw)
	}
	if _, overREST := r.rest(http.MethodGet, "/checkout_sessions/"+id, "", nil); !reflect.DeepEqual(overREST, got) {
		t.Fatalf("REST differs:\n%v\n%v", overREST, got)
	}
	bad := map[string]any{"address": map[string]any{"name": "Ada", "line_one": "1 Main St", "city": "Springfield", "state": "IL", "postal_code": "62701", "country": "USA"}}
	if msg := r.toolErr("update_checkout_session", map[string]any{"checkout_session_id": id, "fulfillment_details": bad}); !strings.Contains(msg, "$.fulfillment_details.address.country") {
		t.Fatalf("bad country: %q", msg)
	}
	if msg := r.toolErr("update_checkout_session", map[string]any{"checkout_session_id": id}); !strings.Contains(msg, "items") {
		t.Fatalf("an update with nothing in it: %q", msg)
	}
}

func TestUpdate_AnAddressWithOneKeyAppliesOnceAndAnotherAddressIsRefused(t *testing.T) {
	r := newRig(t, dbtest.NewWithMaxConns(t, 2))
	id := r.tool("create_checkout_session", map[string]any{"items": items("tee-black-m", 1)})["id"].(string)
	args := map[string]any{"checkout_session_id": id, "fulfillment_details": shipTo, "idempotency_key": keyShipTo}
	replies := make([]string, 20)
	dbtest.Concurrently(20, func(i int) {
		res := call(t, r.cs, "update_checkout_session", args)
		if res.IsError {
			t.Errorf("call %d: %s", i, text(res))
			return
		}
		got, _ := json.Marshal(res.StructuredContent)
		replies[i] = string(got)
	})
	for i, got := range replies {
		if got == "" || got != replies[0] {
			t.Fatalf("reply %d differs from reply 0: %s vs %s", i, got, replies[0])
		}
	}
	if n := r.count("select version from checkout_sessions where id = $1", id); n != 2 {
		t.Fatalf("version %d after 20 identical address updates, want 2", n)
	}
	other := map[string]any{"address": map[string]any{"name": "Bob", "line_one": "2 Elm St", "city": "Shelbyville", "state": "IL", "postal_code": "62565", "country": "US"}}
	if msg := r.toolErr("update_checkout_session", map[string]any{"checkout_session_id": id, "fulfillment_details": other, "idempotency_key": keyShipTo}); !strings.Contains(msg, "idempotency_key") {
		t.Fatalf("same key, another address: %q", msg)
	}
}
