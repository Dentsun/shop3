package acquirer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

const maxReplyBytes = 1 << 20

// HTTPClient speaks the acquirer contract over HTTP: to the built-in mock, in process, or to network-sim.
type HTTPClient struct {
	name    string
	baseURL string
	apiKey  string
	hc      *http.Client
}

// NewHTTP returns an Acquirer that calls baseURL with the merchant API key. baseURL has no trailing slash and
// stops before /v1/acquirer. A refusal carries only the contract's error code; a failure to get an answer is
// CodeUnavailable with a generic message, so no URL, body or key reaches a log.
func NewHTTP(name, baseURL, apiKey string, hc *http.Client) Acquirer {
	return &HTTPClient{name: name, baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, hc: hc}
}

// Name implements Acquirer.
func (c *HTTPClient) Name() string { return c.name }

// Authorize implements Acquirer.
func (c *HTTPClient) Authorize(ctx context.Context, r AuthRequest) (AuthResult, error) {
	var out struct {
		Approved     bool   `json:"approved"`
		ResponseCode string `json:"response_code"`
		ApprovalCode string `json:"approval_code"`
		LifecycleID  string `json:"lifecycle_id"`
	}
	err := c.call(ctx, "authorizations", r.Key, struct {
		Token             string `json:"token"`
		MerchantID        string `json:"merchant_id"`
		CheckoutSessionID string `json:"checkout_session_id"`
		AmountMinor       int64  `json:"amount_minor"`
		Currency          string `json:"currency"`
	}{r.Token, r.MerchantID, r.SessionID, r.AmountMinor, r.Currency}, &out)
	return AuthResult(out), err
}

// Reverse implements Acquirer.
func (c *HTTPClient) Reverse(ctx context.Context, lifecycleID, key string) error {
	return c.call(ctx, "reversals", key, struct {
		LifecycleID string `json:"lifecycle_id"`
	}{lifecycleID}, nil)
}

// Capture implements Acquirer.
func (c *HTTPClient) Capture(ctx context.Context, lifecycleID string, amountMinor int64, final bool, key string) (CaptureResult, error) {
	var out struct {
		CaptureID    string `json:"capture_id"`
		BusinessDate string `json:"business_date"`
	}
	err := c.call(ctx, "captures", key, struct {
		LifecycleID string `json:"lifecycle_id"`
		AmountMinor int64  `json:"amount_minor"`
		Final       bool   `json:"final"`
	}{lifecycleID, amountMinor, final}, &out)
	return CaptureResult(out), err
}

// Refund implements Acquirer.
func (c *HTTPClient) Refund(ctx context.Context, lifecycleID string, amountMinor int64, key string) (RefundResult, error) {
	var out struct {
		RefundID     string `json:"refund_id"`
		BusinessDate string `json:"business_date"`
	}
	err := c.call(ctx, "refunds", key, struct {
		LifecycleID string `json:"lifecycle_id"`
		AmountMinor int64  `json:"amount_minor"`
	}{lifecycleID, amountMinor}, &out)
	return RefundResult(out), err
}

// call POSTs body and decodes a 2xx reply into out (nil: any 2xx will do).
func (c *HTTPClient) call(ctx context.Context, operation, key string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("acquirer: encode %s: %w", operation, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/acquirer/"+operation, bytes.NewReader(payload))
	if err != nil {
		return unavailable()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Idempotency-Key", key)
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))

	resp, err := c.hc.Do(req)
	if err != nil {
		return unavailable() // the cause names the URL
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes))
	if err != nil {
		return unavailable()
	}
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		if out != nil && json.Unmarshal(raw, out) != nil {
			return unavailable()
		}
		return nil
	}
	var refusal struct {
		Error string `json:"error"`
	}
	if resp.StatusCode >= http.StatusInternalServerError || json.Unmarshal(raw, &refusal) != nil || refusal.Error == "" ||
		refusal.Error == CodeUnavailable || refusal.Error == CodeRateLimited {
		return unavailable()
	}
	return &Error{Code: refusal.Error, Message: fmt.Sprintf("the acquirer answered HTTP %d", resp.StatusCode)}
}

func unavailable() error {
	return &Error{Code: CodeUnavailable, Message: "the acquirer could not be reached or did not answer"}
}
