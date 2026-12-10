package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Dentsun/shop3/internal/catalog"
)

const publicURL = "https://shop.test"

var anyUUID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

type fakeCatalog struct {
	products []catalog.Product
	filter   catalog.Filter
	err      error
}

func (f *fakeCatalog) Search(_ context.Context, filter catalog.Filter) ([]catalog.Product, error) {
	f.filter = filter
	return f.products, f.err
}

func (f *fakeCatalog) Get(_ context.Context, id string) (catalog.Product, error) {
	if f.err != nil {
		return catalog.Product{}, f.err
	}
	for _, p := range f.products {
		if p.ID == id {
			return p, nil
		}
	}
	return catalog.Product{}, catalog.ErrNotFound
}

func ptr(v int64) *int64 { return &v }

func sampleCatalog() *fakeCatalog {
	return &fakeCatalog{products: []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", PriceMinor: ptr(3500), Image: "/static/products/tee-black.png"},
		{ID: "cat-02", Kind: catalog.KindNFT, Name: "Neon Visor Cat", PriceBase: ptr(1_000_000), Image: "/static/products/cat-02.png"},
	}}
}

// connect serves the tools over HTTP from a shop with no database and returns a client session on them.
func connect(t *testing.T, cat *fakeCatalog) *sdk.ClientSession {
	t.Helper()
	srv := httptest.NewServer(NewHandler(Shop{Catalog: cat, PublicURL: publicURL}))
	t.Cleanup(srv.Close)
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "v0"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func call(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res
}

func text(res *sdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestTools_ListsTheSixAndNoPayingTool(t *testing.T) {
	cs := connect(t, sampleCatalog())
	var names []string
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
		if strings.Contains(tool.Name, "pay") || strings.Contains(tool.Name, "complete") {
			t.Errorf("paying must not be a tool, found %s", tool.Name)
		}
	}
	slices.Sort(names)
	want := []string{"create_checkout_session", "get_checkout_session", "get_order", "get_product", "search_products", "update_checkout_session"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools %v, want %v", names, want)
	}
}

func TestTools_SearchTakesTheTwoPriceCeilingsAndNoUnitlessOne(t *testing.T) {
	cs := connect(t, sampleCatalog())
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name != "search_products" {
			continue
		}
		schema, _ := json.Marshal(tool.InputSchema)
		for _, field := range []string{`"max_price_minor"`, `"max_price_base"`, `"query"`, `"kind"`} {
			if !strings.Contains(string(schema), field) {
				t.Errorf("search_products schema lacks %s: %s", field, schema)
			}
		}
		if strings.Contains(string(schema), `"max_price"`) {
			t.Errorf("search_products must not take a unit-less max_price: %s", schema)
		}
	}
}

func TestTools_UpdateTakesACPBuyerAndFulfillmentDetailsAndItemsAreOptional(t *testing.T) {
	cs := connect(t, sampleCatalog())
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name != "update_checkout_session" {
			continue
		}
		raw, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Required   []string `json:"required"`
				Properties map[string]struct {
					Required   []string                   `json:"required"`
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"properties"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(schema.Required, []string{"checkout_session_id"}) {
			t.Errorf("required %v, want only checkout_session_id: %s", schema.Required, raw)
		}
		buyer := schema.Properties["buyer"]
		for _, f := range []string{"full_name", "email", "phone_number"} {
			if _, ok := buyer.Properties[f]; !ok {
				t.Errorf("buyer lacks %s: %s", f, raw)
			}
		}
		if !slices.Equal(buyer.Required, []string{"email"}) {
			t.Errorf("buyer requires %v, want email: %s", buyer.Required, raw)
		}
		addr := schema.Properties["fulfillment_details"].Properties["address"]
		for _, f := range []string{"name", "line_one", "line_two", "city", "state", "postal_code", "country"} {
			if _, ok := addr.Properties[f]; !ok {
				t.Errorf("address lacks %s: %s", f, raw)
			}
		}
		if want := []string{"city", "country", "line_one", "name", "postal_code", "state"}; !slices.Equal(slices.Sorted(slices.Values(addr.Required)), want) {
			t.Errorf("address requires %v, want %v", addr.Required, want)
		}
		return
	}
	t.Fatal("no update_checkout_session tool")
}

func TestInstructions_SayHowToPayAndNeverToSendSecrets(t *testing.T) {
	got := connect(t, sampleCatalog()).InitializeResult().Instructions
	for _, want := range []string{"checkout session ID", "purchase_url", "x402", publicURL + "/v1/merchant", "never send"} {
		if !strings.Contains(strings.ToLower(got), strings.ToLower(want)) {
			t.Errorf("instructions lack %q:\n%s", want, got)
		}
	}
}

func TestSearchProducts_PassesTheFilterAndAddsImageAndPurchaseURLs(t *testing.T) {
	cat := sampleCatalog()
	res := call(t, connect(t, cat), "search_products", map[string]any{"query": "cat", "kind": "nft", "max_price_base": 5_000_000})
	if res.IsError {
		t.Fatal(text(res))
	}
	if cat.filter.Query != "cat" || cat.filter.Kind != "nft" || cat.filter.MaxPriceBase == nil || *cat.filter.MaxPriceBase != 5_000_000 || cat.filter.MaxPriceMinor != nil {
		t.Fatalf("filter %+v", cat.filter)
	}
	var out struct {
		Products []map[string]any `json:"products"`
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Products) != 2 {
		t.Fatalf("products %v", out.Products)
	}
	tee, nft := out.Products[0], out.Products[1]
	if tee["price_minor"] != float64(3500) || tee["currency"] != "usd" || tee["purchase_url"] != nil || tee["image_url"] != publicURL+"/static/products/tee-black.png" {
		t.Errorf("goods: %v", tee)
	}
	if nft["price_base"] != float64(1_000_000) || nft["currency"] != "usdc" || nft["purchase_url"] != publicURL+"/v1/nfts/cat-02/purchase" || nft["image_url"] != publicURL+"/static/products/cat-02.png" {
		t.Errorf("nft: %v", nft)
	}
}

func TestSearchProducts_RefusesAContradictoryFilter(t *testing.T) {
	cat := sampleCatalog()
	cat.err = errors.Join(catalog.ErrInvalidFilter, errors.New("max_price_minor and max_price_base cannot be combined"))
	res := call(t, connect(t, cat), "search_products", map[string]any{"max_price_minor": 1, "max_price_base": 1})
	if !res.IsError || !strings.Contains(text(res), "cannot be combined") {
		t.Fatalf("got error=%v %q", res.IsError, text(res))
	}
}

func TestGetProduct_ReturnsDetailsOrNotFound(t *testing.T) {
	cs := connect(t, sampleCatalog())
	res := call(t, cs, "get_product", map[string]any{"product_id": "cat-02"})
	if res.IsError || !strings.Contains(text(res), publicURL+"/v1/nfts/cat-02/purchase") || !strings.Contains(text(res), `"image_url":"`+publicURL+"/static/products/cat-02.png") {
		t.Fatalf("got error=%v %q", res.IsError, text(res))
	}
	if res := call(t, cs, "get_product", map[string]any{"product_id": "nope"}); !res.IsError || !strings.Contains(text(res), "no such product") {
		t.Fatalf("got error=%v %q", res.IsError, text(res))
	}
}

func TestTools_HideInternalErrorsFromTheModel(t *testing.T) {
	cat := sampleCatalog()
	cat.err = errors.New("dial tcp: secret-host refused")
	res := call(t, connect(t, cat), "get_product", map[string]any{"product_id": "tee-black-m"})
	if !res.IsError || strings.Contains(text(res), "secret-host") {
		t.Fatalf("got error=%v %q", res.IsError, text(res))
	}
}

func TestTools_RejectAnIdempotencyKeyThatIsNotAUUID(t *testing.T) {
	cs := connect(t, sampleCatalog())
	for _, key := range []string{"create-1", "tee-order-1", strings.Repeat("k", 256), "0198f2c4-7b1e-7000-8000-00000000000", "00000000-0000-0000-0000-000000000000", "urn:uuid:0198f2c4-7b1e-4000-8000-000000000001"} {
		for _, tool := range []string{"create_checkout_session", "update_checkout_session"} {
			args := map[string]any{"items": []map[string]any{{"product_id": "tee-black-m"}}, "idempotency_key": key}
			if tool == "update_checkout_session" {
				args["checkout_session_id"] = "cs_0198f2c47b1e70008000000000000001"
			}
			res := call(t, cs, tool, args)
			if msg := text(res); !res.IsError || !strings.Contains(msg, "idempotency_key must be") || !strings.Contains(msg, "UUID") || strings.Contains(msg, "Idempotency-Key") {
				t.Errorf("%s with key %q: error=%v %q", tool, key, res.IsError, msg)
			}
			// A model copies a literal example, and clients sharing one would then share a key.
			if msg := text(res); anyUUID.MatchString(msg) {
				t.Errorf("%s refusal carries a UUID a model could copy: %q", tool, msg)
			}
		}
	}
}
