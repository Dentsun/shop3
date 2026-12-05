package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
)

// These tests cover what the checkout routes decide before they touch the database, so the pool is nil.
func checkoutRouter(apiKeys ...string) http.Handler {
	svc := checkout.NewService(clock.System{}, "SHOP30000000001", "mock")
	return NewRouter(&fakePinger{}, nil, NewCheckout(svc, nil, nil, apiKeys), nil, nil, nil, nil, nil)
}

type acpError struct {
	Type              string   `json:"type"`
	Code              string   `json:"code"`
	Message           string   `json:"message"`
	Param             string   `json:"param"`
	SupportedVersions []string `json:"supported_versions"`
}

func do(h http.Handler, method, path, body string, headers map[string]string) (*httptest.ResponseRecorder, acpError) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var e acpError
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return rec, e
}

var goodHeaders = map[string]string{"API-Version": "2026-04-17", "Idempotency-Key": "k1"}

func with(h map[string]string, k, v string) map[string]string {
	out := map[string]string{}
	for hk, hv := range h {
		out[hk] = hv
	}
	if v == "" {
		delete(out, k)
	} else {
		out[k] = v
	}
	return out
}

func TestCheckout_RejectsBeforeTheDatabase(t *testing.T) {
	tests := []struct {
		name       string
		keys       []string
		path       string
		body       string
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{"missing API-Version", nil, "/checkout_sessions", `{}`, with(goodHeaders, "API-Version", ""), 400, "missing_api_version"},
		{"other API-Version", nil, "/checkout_sessions", `{}`, with(goodHeaders, "API-Version", "2025-09-29"), 400, "unsupported_api_version"},
		{"missing Idempotency-Key on create", nil, "/checkout_sessions", `{}`, with(goodHeaders, "Idempotency-Key", ""), 400, "idempotency_key_required"},
		{"missing Idempotency-Key on update", nil, "/checkout_sessions/cs_x", `{"line_items":[]}`, with(goodHeaders, "Idempotency-Key", ""), 400, "idempotency_key_required"},
		{"missing Idempotency-Key on cancel", nil, "/checkout_sessions/cs_x/cancel", ``, with(goodHeaders, "Idempotency-Key", ""), 400, "idempotency_key_required"},
		{"empty Idempotency-Key", nil, "/checkout_sessions", `{}`, map[string]string{"API-Version": "2026-04-17", "Idempotency-Key": ""}, 400, "idempotency_key_required"},
		{"Idempotency-Key over 255", nil, "/checkout_sessions", `{}`, with(goodHeaders, "Idempotency-Key", strings.Repeat("k", 256)), 400, "invalid_idempotency_key"},
		{"body not JSON", nil, "/checkout_sessions", `{`, goodHeaders, 400, "invalid_json"},
		{"quantity not a number", nil, "/checkout_sessions", `{"line_items":[{"id":"a","quantity":"x"}]}`, goodHeaders, 400, "invalid_json"},
		{"currency not usd", nil, "/checkout_sessions", `{"line_items":[],"currency":"eur"}`, goodHeaders, 400, "invalid_currency"},
		{"update without line_items", nil, "/checkout_sessions/cs_00000000000000000000000000000000", `{}`, goodHeaders, 400, "invalid_request"},
		{"body over 1 MiB", nil, "/checkout_sessions", `{"x":"` + strings.Repeat("a", 1<<20) + `"}`, goodHeaders, 413, "request_too_large"},
		{"no bearer key", []string{"secret-key"}, "/checkout_sessions", `{}`, goodHeaders, 401, "unauthorized"},
		{"wrong bearer key", []string{"secret-key"}, "/checkout_sessions", `{}`, with(goodHeaders, "Authorization", "Bearer nope"), 401, "unauthorized"},
		{"bearer without scheme", []string{"secret-key"}, "/checkout_sessions", `{}`, with(goodHeaders, "Authorization", "secret-key"), 401, "unauthorized"},
		{"401 wins over a missing version", []string{"secret-key"}, "/checkout_sessions", `{}`, map[string]string{}, 401, "unauthorized"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec, e := do(checkoutRouter(tc.keys...), http.MethodPost, tc.path, tc.body, tc.headers)
			if rec.Code != tc.wantStatus || e.Code != tc.wantCode || e.Type != "invalid_request" {
				t.Fatalf("got %d %+v, want %d %s", rec.Code, e, tc.wantStatus, tc.wantCode)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("content type %q", got)
			}
			if strings.Contains(rec.Body.String(), "secret-key") {
				t.Fatal("the reply echoes the API key")
			}
		})
	}
}

func TestCheckout_VersionErrorListsSupportedVersions(t *testing.T) {
	_, e := do(checkoutRouter(), http.MethodGet, "/checkout_sessions/cs_x", "", map[string]string{"API-Version": "1999-01-01"})
	if len(e.SupportedVersions) != 1 || e.SupportedVersions[0] != "2026-04-17" {
		t.Fatalf("%+v", e)
	}
}

func TestCheckout_MalformedSessionIDIsNotFoundWithoutTouchingTheDatabase(t *testing.T) {
	rec, e := do(checkoutRouter(), http.MethodGet, "/checkout_sessions/not-an-id", "", map[string]string{"API-Version": "2026-04-17"})
	if rec.Code != 404 || e.Code != "not_found" {
		t.Fatalf("got %d %+v", rec.Code, e)
	}
}

func TestCheckout_AuthIsNotRequiredWhenNoKeysAreSet(t *testing.T) {
	rec, _ := do(checkoutRouter(), http.MethodGet, "/checkout_sessions/not-an-id", "", map[string]string{"API-Version": "2026-04-17"})
	if rec.Code != 404 {
		t.Fatalf("got %d", rec.Code)
	}
	for _, auth := range []string{"Bearer k", "bearer k", "BEARER k"} {
		rec, _ = do(checkoutRouter("k"), http.MethodGet, "/checkout_sessions/not-an-id", "",
			map[string]string{"API-Version": "2026-04-17", "Authorization": auth})
		if rec.Code != 404 {
			t.Fatalf("with the right key as %q: got %d", auth, rec.Code)
		}
	}
}

func TestToWire_HasEveryRequiredKeyAndNoNulls(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	empty := checkout.Session{ID: "cs_a", Status: checkout.NotReadyForPayment, Currency: "usd", MerchantID: "M", PaymentProvider: "mock", ExpiresAt: now}
	full := empty
	full.Status = checkout.ReadyForPayment
	full.Items = []checkout.Item{{ID: "li_1", ProductID: "tee-black-m", Name: "Black Tee (M)", UnitAmount: 3500, Quantity: 2}}
	full.TotalMinor = 7000
	full.Messages = []checkout.Message{{Code: "not_found", Content: "no product x", Param: "$.line_items[1]"}}

	for name, s := range map[string]checkout.Session{"empty": empty, "full": full} {
		raw, err := json.Marshal(SessionBody(s))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		for _, k := range []string{"id", "protocol", "capabilities", "status", "currency", "line_items", "totals",
			"fulfillment_options", "messages", "links", "created_at", "updated_at", "expires_at"} {
			if doc[k] == nil {
				t.Errorf("%s: %q is missing or null in %s", name, k, raw)
			}
		}
		handlers := doc["capabilities"].(map[string]any)["payment"].(map[string]any)["handlers"].([]any)
		h := handlers[0].(map[string]any)
		for _, k := range []string{"id", "name", "version", "spec", "requires_delegate_payment", "requires_pci_compliance",
			"psp", "config_schema", "instrument_schemas", "config"} {
			if _, ok := h[k]; !ok {
				t.Errorf("%s: handler lacks %q", name, k)
			}
		}
		if h["id"] != "card_tokenized" || h["psp"] != "mock" || h["config"].(map[string]any)["merchant_id"] != "M" {
			t.Errorf("%s: handler %v", name, h)
		}
	}

	var doc struct {
		LineItems []struct {
			Quantity int `json:"quantity"`
			Totals   []struct {
				Type   string `json:"type"`
				Amount int64  `json:"amount"`
			} `json:"totals"`
		} `json:"line_items"`
		Totals []struct {
			Type   string `json:"type"`
			Amount int64  `json:"amount"`
		} `json:"totals"`
	}
	raw, _ := json.Marshal(SessionBody(full))
	_ = json.Unmarshal(raw, &doc)
	if doc.Totals[len(doc.Totals)-1].Type != "total" || doc.Totals[len(doc.Totals)-1].Amount != 7000 ||
		doc.LineItems[0].Quantity != 2 || doc.LineItems[0].Totals[1].Amount != 7000 {
		t.Fatalf("totals wrong in %s", raw)
	}
}
