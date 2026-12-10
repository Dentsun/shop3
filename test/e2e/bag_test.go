//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// e2ePageKey is the page key deploy/compose/compose.yml gives the shop; the P4 scan fails if it is ever logged.
const e2ePageKey = "dev-page-key-not-a-secret-0000-0000" //nolint:gosec // the documented local default

// TestP4_LogScan_CoversBagFlow buys through the Bag page's routes as a browser does, so the P4 scan that runs after
// it covers the page cookie, the page-session ID and the card token as well as the page key and the test card.
func TestP4_LogScan_CoversBagFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := time.Now().Format("20060102150405.000000")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(method, path string, form url.Values, cookie *http.Cookie) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, shopURL()+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req) //nolint:gosec // loopback test target
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, raw
	}

	added, header, _ := send(http.MethodPost, "/bag", url.Values{"product_id": {"tee-black-m"}, "key": {"e2e-bag-add-" + run}}, nil)
	var cookie *http.Cookie
	for _, line := range header.Values("Set-Cookie") {
		if c, err := http.ParseSetCookie(line); err == nil && c.Name == "shop3_page" {
			cookie = c
		}
	}
	if added != http.StatusSeeOther || cookie == nil {
		t.Fatalf("add to bag: %d, cookie %v", added, cookie != nil)
	}
	pageID, _, _ := strings.Cut(cookie.Value, ".")
	track("the Bag page's cookie", cookie.Value)
	track("a page-session ID", pageID)

	addressed, _, _ := send(http.MethodPost, "/bag/address", url.Values{"name": {"Ada Lovelace"}, "line_one": {"1 Main St"}, "city": {"Springfield"},
		"state": {"IL"}, "postal_code": {"62701"}, "country": {"US"}, "key": {"e2e-bag-address-" + run}}, cookie)
	if addressed != http.StatusSeeOther {
		t.Fatalf("address: %d", addressed)
	}

	quoted, _, raw := send(http.MethodGet, "/bag/quote", nil, cookie)
	var q struct {
		MerchantID        string `json:"merchant_id"`
		CheckoutSessionID string `json:"checkout_session_id"`
		AmountMinor       int64  `json:"amount_minor"`
		Currency          string `json:"currency"`
		ExpiresAt         string `json:"expires_at"`
	}
	if quoted != http.StatusOK || json.Unmarshal(raw, &q) != nil {
		t.Fatalf("quote: %d %s", quoted, raw)
	}

	// The browser's token call: no Authorization, as bag.js sends it to the same-origin mock.
	body, _ := json.Marshal(map[string]any{
		"card": map[string]string{"number": approvedPAN, "expiry": "2812"},
		"allowance": map[string]any{"merchant_id": q.MerchantID, "checkout_session_id": q.CheckoutSessionID,
			"max_amount_minor": q.AmountMinor, "currency": q.Currency, "expires_at": q.ExpiresAt},
	})
	treq, err := http.NewRequestWithContext(ctx, http.MethodPost, shopURL()+"/mock-acquirer/v1/acquirer/payment_tokens", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	treq.Header.Set("Content-Type", "application/json")
	treq.Header.Set("Idempotency-Key", "e2e-bag-tok-"+run)
	tresp, err := client.Do(treq) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tresp.Body.Close() }()
	traw, _ := io.ReadAll(tresp.Body)
	var tok struct {
		Token string `json:"token"`
	}
	if tresp.StatusCode != http.StatusCreated || json.Unmarshal(traw, &tok) != nil || tok.Token == "" {
		t.Fatalf("token: %d %s", tresp.StatusCode, traw)
	}
	track("the Bag page's payment token", tok.Token)

	paid, paidHeader, _ := send(http.MethodPost, "/bag/pay", url.Values{"token": {tok.Token}, "key": {"e2e-bag-pay-" + run}}, cookie)
	if loc := paidHeader.Get("Location"); paid != http.StatusSeeOther || !strings.HasPrefix(loc, "/orders/ord_") {
		t.Fatalf("pay: %d to %q: the flow did not reach the order", paid, loc)
	}
}
