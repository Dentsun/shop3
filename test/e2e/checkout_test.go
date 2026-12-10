//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

type checkoutSession struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Totals []struct {
		Type   string `json:"type"`
		Amount int64  `json:"amount"`
	} `json:"totals"`
	Capabilities struct {
		Payment struct {
			Handlers []struct {
				ID     string `json:"id"`
				Psp    string `json:"psp"`
				Config struct {
					MerchantID string `json:"merchant_id"`
				} `json:"config"`
			} `json:"handlers"`
		} `json:"payment"`
	} `json:"capabilities"`
}

func postCheckout(t *testing.T, path, key, body string, wantStatus int) (checkoutSession, http.Header) {
	t.Helper()
	port := os.Getenv("SHOP3_HTTP_PORT")
	if port == "" {
		port = "8082"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+path, strings.NewReader(body)) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("API-Version", "2026-04-17")
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("POST %s: status %d, want %d: %s", path, resp.StatusCode, wantStatus, raw)
	}
	var s checkoutSession
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return s, resp.Header
}

func TestE2E_CheckoutSessionLifecycle(t *testing.T) {
	key := time.Now().Format("20060102150405.000000")
	s, _ := postCheckout(t, "/checkout_sessions", "e2e-create-"+key, `{"line_items":[{"id":"tee-black-m","quantity":2}]}`, http.StatusCreated)
	if s.Status != "not_ready_for_payment" || s.Totals[len(s.Totals)-1].Amount != 7000 {
		t.Fatalf("a goods session without an address: %+v", s)
	}
	h := s.Capabilities.Payment.Handlers
	if len(h) != 1 || h[0].ID != "card_tokenized" || h[0].Psp != "mock" || h[0].Config.MerchantID != "SHOP30000000001" {
		t.Fatalf("handlers: %+v", h)
	}

	again, header := postCheckout(t, "/checkout_sessions", "e2e-create-"+key, `{"line_items":[{"id":"tee-black-m","quantity":2}]}`, http.StatusCreated)
	if again.ID != s.ID || header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: %+v %v", again, header)
	}

	shipTo := `{"fulfillment_details":{"address":{"name":"Ada Lovelace","line_one":"1 Main St","city":"Springfield","state":"IL","postal_code":"62701","country":"US"}}}`
	if shipped, _ := postCheckout(t, "/checkout_sessions/"+s.ID, "e2e-ship-"+key, shipTo, http.StatusOK); shipped.Status != "ready_for_payment" {
		t.Fatalf("after the address: %+v", shipped)
	}

	var read checkoutSession
	getJSON(t, "/checkout_sessions/"+s.ID, http.StatusOK, &read)
	if read.ID != s.ID || read.Status != "ready_for_payment" {
		t.Fatalf("%+v", read)
	}

	canceled, _ := postCheckout(t, "/checkout_sessions/"+s.ID+"/cancel", "e2e-cancel-"+key, ``, http.StatusOK)
	if canceled.Status != "canceled" {
		t.Fatalf("%+v", canceled)
	}
}
