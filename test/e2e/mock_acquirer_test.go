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

// The Compose stack runs the mock acquirer with its development merchant ID and key.
const (
	e2eMerchant = "SHOP30000000001"
	e2eAPIKey   = "dev-acquirer-key-not-a-secret-0000" //nolint:gosec // the documented local default
	approvedPAN = "4000000000000002"
)

func acquirerPost(t *testing.T, path, key, body string, wantStatus int, into any) {
	t.Helper()
	port := os.Getenv("SHOP3_HTTP_PORT")
	if port == "" {
		port = "8082"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+"/mock-acquirer"+path, strings.NewReader(body)) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Authorization", "Bearer "+e2eAPIKey)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("POST %s: status %d, want %d: %s", path, resp.StatusCode, wantStatus, raw)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("POST %s: %v: %s", path, err, raw)
	}
}

func TestE2E_MockAcquirerTokenAuthorizeReverse(t *testing.T) {
	run := time.Now().Format("20060102150405.000000")
	session := "cs_e2e_" + run
	expires := time.Now().UTC().Add(4 * time.Minute).Format(time.RFC3339)
	var token struct {
		Token string `json:"token"`
	}
	acquirerPost(t, "/v1/acquirer/payment_tokens", "e2e-tok-"+run, `{"card":{"number":"`+approvedPAN+`","expiry":"2812"},"allowance":{"merchant_id":"`+
		e2eMerchant+`","checkout_session_id":"`+session+`","max_amount_minor":3500,"currency":"USD","expires_at":"`+expires+`"}}`, http.StatusCreated, &token)

	track("the mock acquirer test's payment token", token.Token)
	var auth struct {
		Approved    bool   `json:"approved"`
		LifecycleID string `json:"lifecycle_id"`
	}
	authBody := `{"token":"` + token.Token + `","merchant_id":"` + e2eMerchant + `","checkout_session_id":"` + session + `","amount_minor":3500,"currency":"USD"}`
	acquirerPost(t, "/v1/acquirer/authorizations", "e2e-auth-"+run, authBody, http.StatusOK, &auth)
	if !auth.Approved || len(auth.LifecycleID) != 15 {
		t.Fatalf("%+v", auth)
	}

	var spent struct {
		Error string `json:"error"`
	}
	acquirerPost(t, "/v1/acquirer/authorizations", "e2e-auth-again-"+run, authBody, http.StatusUnprocessableEntity, &spent)
	if spent.Error != "token_rejected" {
		t.Fatalf("a spent token: %+v", spent)
	}

	var reversed struct {
		ResponseCode string `json:"response_code"`
	}
	acquirerPost(t, "/v1/acquirer/reversals", "e2e-rev-"+run, `{"lifecycle_id":"`+auth.LifecycleID+`"}`, http.StatusOK, &reversed)
	if reversed.ResponseCode != "00" {
		t.Fatalf("%+v", reversed)
	}
}
