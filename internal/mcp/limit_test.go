package mcp

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/ratelimit"
)

// limited serves the tools from a shop with no database and an address cap. The mutating tools are refused before
// they reach the database, or answer their key check, so these tests need neither a pool nor a session.
func limited(t *testing.T, perMinute int, cat *fakeCatalog) (*sdk.ClientSession, *clock.Fake) {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	srv := httptest.NewServer(NewHandler(Shop{Catalog: cat, PublicURL: publicURL, AddressLimit: ratelimit.New(clk, perMinute)}))
	t.Cleanup(srv.Close)
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "v0"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, clk
}

// mutating returns the arguments of a mutating tool; with badKey the call is refused for its key, after the limit
// check and before the database.
func mutating(tool string, badKey bool) map[string]any {
	args := map[string]any{"items": []map[string]any{{"product_id": "tee-black-m"}}}
	if tool == "update_checkout_session" {
		args["checkout_session_id"] = "cs_" + strings.Repeat("0", 32)
	}
	if badKey {
		args["idempotency_key"] = "not-a-uuid"
	}
	return args
}

func TestMCP_CreateOverAddressLimit_Refused(t *testing.T) {
	cs, clk := limited(t, 2, sampleCatalog())
	tools := []string{"create_checkout_session", "update_checkout_session"}
	for _, tool := range tools { // both tools draw on the one address bucket
		if res := call(t, cs, tool, mutating(tool, true)); !res.IsError || strings.Contains(text(res), "too many") {
			t.Fatalf("%s under the cap: %q, want the key refusal", tool, text(res))
		}
	}
	for _, tool := range tools {
		res := call(t, cs, tool, mutating(tool, false))
		if !res.IsError || !strings.Contains(text(res), "too many requests") || !strings.Contains(text(res), "30 seconds") {
			t.Fatalf("%s over the cap: error=%v %q", tool, res.IsError, text(res))
		}
	}
	clk.Advance(30 * time.Second)
	if res := call(t, cs, "create_checkout_session", mutating("create_checkout_session", true)); strings.Contains(text(res), "too many") {
		t.Fatalf("after the wait: %q", text(res))
	}
}

func TestMCP_ReadToolsNotLimited(t *testing.T) {
	cs, _ := limited(t, 1, sampleCatalog()) // only the tools that need the database are left out: they are no different here
	for i := range 5 {
		for tool, args := range map[string]map[string]any{
			"search_products": {}, "get_product": {"product_id": "tee-black-m"},
		} {
			if res := call(t, cs, tool, args); res.IsError {
				t.Fatalf("%s call %d: %s", tool, i+1, text(res))
			}
		}
	}
}

// loopbackRequest is an MCP initialize call as a proxy on the same host sends it: the shop sees a loopback local
// address while Host names the public site.
func loopbackRequest(shop Shop) *httptest.ResponseRecorder {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	r.Host = "shop.example"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8082}))
	rec := httptest.NewRecorder()
	NewHandler(shop).ServeHTTP(rec, r)
	return rec
}

func TestMCP_PublicHostBehindProxy_Accepted(t *testing.T) {
	cat := sampleCatalog()
	if rec := loopbackRequest(Shop{Catalog: cat, PublicURL: publicURL, TrustProxy: true}); rec.Code != http.StatusOK {
		t.Fatalf("behind a trusted proxy: %d %s", rec.Code, rec.Body)
	}
	// Without the proxy setting the SDK's loopback guard stays on, so a local run keeps it.
	if rec := loopbackRequest(Shop{Catalog: cat, PublicURL: publicURL}); rec.Code != http.StatusForbidden {
		t.Fatalf("local: %d, want 403", rec.Code)
	}
}

type forwardedAs string

func (f forwardedAs) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Forwarded-For", string(f))
	return http.DefaultTransport.RoundTrip(r)
}

func TestMCP_LimitIsPerAddress(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	srv := httptest.NewServer(NewHandler(Shop{
		Catalog: sampleCatalog(), PublicURL: publicURL, AddressLimit: ratelimit.New(clk, 1), TrustProxy: true,
	}))
	t.Cleanup(srv.Close)
	session := func(ip string) *sdk.ClientSession {
		client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "v0"}, nil)
		cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
			Endpoint: srv.URL, HTTPClient: &http.Client{Transport: forwardedAs("203.0.113.9, " + ip)},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		return cs
	}
	a, b := session("198.51.100.1"), session("198.51.100.2")
	args := mutating("create_checkout_session", true)
	if res := call(t, a, "create_checkout_session", args); strings.Contains(text(res), "too many") {
		t.Fatalf("first call from A: %q", text(res))
	}
	if res := call(t, a, "create_checkout_session", args); !strings.Contains(text(res), "too many") {
		t.Fatalf("second call from A: %q, want the limit", text(res))
	}
	if res := call(t, b, "create_checkout_session", args); strings.Contains(text(res), "too many") {
		t.Fatalf("first call from B shares A's bucket: %q", text(res))
	}
}
