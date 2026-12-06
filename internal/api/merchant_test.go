package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func merchantRouter() http.Handler {
	return NewRouter(&fakePinger{}, nil, nil, nil, nil, NewMerchant(MerchantInfo{
		Name: "Shop3", MerchantID: "SHOP30000000001", MCC: "5651", PaymentProvider: "mock", PublicURL: "https://shop.test",
	}), nil)
}

func TestMerchant_DescribesTheShop(t *testing.T) {
	rec := get(merchantRouter(), "/v1/merchant")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("got %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"name": "Shop3", "merchant_id": "SHOP30000000001", "category": "5651", "payment_provider": "mock",
		"checkout": map[string]any{"base_url": "https://shop.test", "api_version": "2026-04-17"},
		"mcp_url":  "https://shop.test/mcp",
	}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("got %s\nwant %s", gotJSON, wantJSON)
	}
}

func TestMerchant_NeedsNoLogin(t *testing.T) {
	router := NewRouter(&fakePinger{}, nil, NewCheckout(nil, nil, nil, []string{"secret-key"}), nil, nil, NewMerchant(MerchantInfo{PublicURL: "https://shop.test"}), nil)
	if rec := get(router, "/v1/merchant"); rec.Code != http.StatusOK {
		t.Fatalf("got %d without a key", rec.Code)
	}
}

func TestRouter_LeavesOutMerchantAndMCPWhenNil(t *testing.T) {
	router := NewRouter(&fakePinger{}, nil, nil, nil, nil, nil, nil)
	for _, path := range []string{"/v1/merchant", "/mcp"} {
		if rec := get(router, path); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: got %d", path, rec.Code)
		}
	}
}

func TestRouter_MountsTheMCPHandlerOnAnyMethod(t *testing.T) {
	var methods []string
	mcp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		w.WriteHeader(http.StatusTeapot)
	})
	router := NewRouter(&fakePinger{}, nil, nil, nil, nil, nil, mcp)
	for _, m := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		rec := httptestDo(router, m, "/mcp")
		if rec.Code != http.StatusTeapot {
			t.Fatalf("%s /mcp: got %d", m, rec.Code)
		}
	}
	if len(methods) != 3 {
		t.Fatalf("handler saw %v", methods)
	}
}
