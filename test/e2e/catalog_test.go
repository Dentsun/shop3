//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"
)

type product struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	PriceMinor *int64 `json:"price_minor"`
	PriceBase  *int64 `json:"price_base"`
	Currency   string `json:"currency"`
}

func getJSON(t *testing.T, path string, wantStatus int, out any) {
	t.Helper()
	port := os.Getenv("SHOP3_HTTP_PORT")
	if port == "" {
		port = "8082"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+path, nil) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("API-Version", "2026-04-17") // only the checkout routes read it
	resp, err := http.DefaultClient.Do(req)     //nolint:gosec // loopback test target
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != wantStatus {
		t.Fatalf("GET %s: status %d, want %d", path, resp.StatusCode, wantStatus)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
	}
}

func listProducts(t *testing.T, query string) []product {
	t.Helper()
	var body struct {
		Products []product `json:"products"`
	}
	getJSON(t, "/v1/products"+query, http.StatusOK, &body)
	return body.Products
}

func TestE2E_CatalogIsSeededAndSearchable(t *testing.T) {
	if got := len(listProducts(t, "")); got != 30 {
		t.Fatalf("%d products, want 30", got)
	}

	nfts := listProducts(t, "?kind=nft")
	if len(nfts) != 10 {
		t.Fatalf("%d NFTs, want 10", len(nfts))
	}
	for _, p := range nfts {
		if p.PriceBase == nil || p.PriceMinor != nil || p.Currency != "usdc" {
			t.Errorf("NFT %s: %+v", p.ID, p)
		}
	}

	cheapTees := listProducts(t, "?q=tee&max_price_minor=3500")
	if len(cheapTees) == 0 {
		t.Fatal("no tees up to 3500 cents")
	}
	for _, p := range cheapTees {
		if p.Kind != "goods" || p.PriceMinor == nil || *p.PriceMinor > 3500 {
			t.Errorf("tee search returned %+v", p)
		}
	}

	var tee product
	getJSON(t, "/v1/products/tee-black-m", http.StatusOK, &tee)
	if tee.PriceMinor == nil || *tee.PriceMinor != 3500 {
		t.Errorf("tee-black-m: %+v", tee)
	}
	getJSON(t, "/v1/products/no-such-thing", http.StatusNotFound, nil)
}
