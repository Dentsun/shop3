//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestB1_MCPClientSearchesAndCreatesACheckoutThatReadsBackOverREST drives the running shop as any MCP client would.
func TestB1_MCPClientSearchesAndCreatesACheckoutThatReadsBackOverREST(t *testing.T) {
	port := os.Getenv("SHOP3_HTTP_PORT")
	if port == "" {
		port = "8082"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "e2e-client", Version: "v0"}, nil)
	cs, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: "http://127.0.0.1:" + port + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	tools := 0
	for _, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools++
	}
	if tools != 6 {
		t.Fatalf("%d tools, want 6", tools)
	}

	structured := func(name string, args map[string]any) map[string]any {
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		raw, _ := json.Marshal(res.StructuredContent)
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	found := structured("search_products", map[string]any{"query": "tee", "kind": "goods", "max_price_minor": 3500})
	products, _ := found["products"].([]any)
	if len(products) == 0 {
		t.Fatalf("search found nothing: %v", found)
	}
	for _, p := range products {
		if url, _ := p.(map[string]any)["image_url"].(string); !strings.HasPrefix(url, "http") || !strings.Contains(url, "/static/products/") {
			t.Errorf("product without an absolute image_url: %v", p)
		}
	}
	created := structured("create_checkout_session", map[string]any{
		"items": []map[string]any{{"product_id": "tee-black-m", "quantity": 2}}, "idempotency_key": uuid.NewString(),
	})
	id, _ := created["id"].(string)
	if created["status"] != "not_ready_for_payment" || id == "" {
		t.Fatalf("a goods session without an address: %v", created)
	}
	created = structured("update_checkout_session", map[string]any{
		"checkout_session_id": id, "idempotency_key": uuid.NewString(), "fulfillment_details": map[string]any{"address": map[string]any{
			"name": "Ada Lovelace", "line_one": "1 Main St", "city": "Springfield", "state": "IL", "postal_code": "62701", "country": "US",
		}},
	})
	if created["status"] != "ready_for_payment" {
		t.Fatalf("after the address: %v", created)
	}

	var overREST map[string]any
	getJSON(t, "/checkout_sessions/"+id, 200, &overREST)
	if !reflect.DeepEqual(overREST, created) {
		t.Fatalf("REST read differs from the MCP create:\n%v\n%v", overREST, created)
	}

	var merchant map[string]any
	getJSON(t, "/v1/merchant", 200, &merchant)
	handler := created["capabilities"].(map[string]any)["payment"].(map[string]any)["handlers"].([]any)[0].(map[string]any)
	if merchant["merchant_id"] != handler["config"].(map[string]any)["merchant_id"] || merchant["payment_provider"] != handler["psp"] {
		t.Fatalf("descriptor %v does not match the session's merchant and provider", merchant)
	}
}
