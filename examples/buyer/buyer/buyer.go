// Package buyer is the sample buyer: what an agent does against the shop, with nothing but the public contracts.
// It browses and opens a checkout over MCP, pays goods with a one-time token it gets from the payment provider
// itself, and buys an NFT with a wallet over x402. Its non-test code imports nothing from the shop's own packages, so
// a test that drives it also tests that the shop works for a client that has never read its code. Its tests use the
// shop's verifier on purpose, as the cross-check of the signing.
package buyer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// DevAcquirerKey is the merchant key the shop's built-in mock acquirer accepts: a public development default.
const DevAcquirerKey = "dev-acquirer-key-not-a-secret-0000" //nolint:gosec // the documented local default

const acpVersion = "2026-04-17"

// Client talks to one shop.
type Client struct {
	// URL is the shop's base URL, with no trailing slash.
	URL string
	// AcquirerKey is the bearer key for the mock acquirer the shop names as its payment provider.
	AcquirerKey string
	HTTP        *http.Client
	mcp         *sdk.ClientSession
}

// Connect opens the MCP session at the shop's /mcp.
func Connect(ctx context.Context, shopURL string) (*Client, error) {
	shopURL = strings.TrimRight(shopURL, "/")
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "shop3-sample-buyer", Version: "v1"}, nil).
		Connect(ctx, &sdk.StreamableClientTransport{Endpoint: shopURL + "/mcp"}, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to %s/mcp: %w", shopURL, err)
	}
	return &Client{URL: shopURL, AcquirerKey: DevAcquirerKey, HTTP: &http.Client{Timeout: 30 * time.Second}, mcp: cs}, nil
}

// Close ends the MCP session.
func (c *Client) Close() error { return c.mcp.Close() }

// Product is a catalog entry as search_products returns it.
type Product struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
	PriceMinor  *int64 `json:"price_minor"`
	PriceBase   *int64 `json:"price_base"`
	PurchaseURL string `json:"purchase_url"`
}

// SearchArgs are the filters of search_products; zero values are left out.
type SearchArgs struct {
	Query         string `json:"query,omitempty"`
	Kind          string `json:"kind,omitempty"`
	MaxPriceMinor *int64 `json:"max_price_minor,omitempty"`
	MaxPriceBase  *int64 `json:"max_price_base,omitempty"`
}

// ToolCount is how many tools the shop's MCP server lists.
func (c *Client) ToolCount(ctx context.Context) (int, error) {
	n := 0
	for _, err := range c.mcp.Tools(ctx, nil) {
		if err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

func (c *Client) call(ctx context.Context, tool string, args, out any) error {
	res, err := c.mcp.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}
	if res.IsError {
		var msg []string
		for _, part := range res.Content {
			if t, ok := part.(*sdk.TextContent); ok {
				msg = append(msg, t.Text)
			}
		}
		return fmt.Errorf("%s: %s", tool, strings.Join(msg, " "))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Search runs search_products.
func (c *Client) Search(ctx context.Context, args SearchArgs) ([]Product, error) {
	var out struct {
		Products []Product `json:"products"`
	}
	if err := c.call(ctx, "search_products", args, &out); err != nil {
		return nil, err
	}
	return out.Products, nil
}

// Session is a checkout session as ACP 2026-04-17 shapes it, reduced to what the buyer reads.
type Session struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Currency string `json:"currency"`
	Totals   []struct {
		Type   string `json:"type"`
		Amount int64  `json:"amount"`
	} `json:"totals"`
	Capabilities struct {
		Payment struct {
			Handlers []struct {
				ID     string `json:"id"`
				PSP    string `json:"psp"`
				Config struct {
					MerchantID string `json:"merchant_id"`
				} `json:"config"`
			} `json:"handlers"`
		} `json:"payment"`
	} `json:"capabilities"`
}

// Total is the amount to pay, in cents: the totals entry of type total.
func (s Session) Total() (int64, error) {
	for _, t := range s.Totals {
		if t.Type == "total" {
			return t.Amount, nil
		}
	}
	return 0, errors.New("the session has no total")
}

// Item is one line of a checkout.
type Item struct {
	ProductID string `json:"product_id"`
	Quantity  int    `json:"quantity"`
}

// CreateCheckout opens a session over MCP with a fresh idempotency key.
func (c *Client) CreateCheckout(ctx context.Context, idempotencyKey string, items ...Item) (Session, error) {
	var s Session
	err := c.call(ctx, "create_checkout_session", map[string]any{"items": items, "idempotency_key": idempotencyKey}, &s)
	return s, err
}

// Address is where goods go, in ACP's fulfillment address shape. Country is a two-letter code.
type Address struct {
	Name       string `json:"name"`
	LineOne    string `json:"line_one"`
	LineTwo    string `json:"line_two,omitempty"`
	City       string `json:"city"`
	State      string `json:"state"`
	PostalCode string `json:"postal_code"`
	Country    string `json:"country"`
}

// SampleAddress is a made-up address for the demo and the tests.
var SampleAddress = Address{Name: "Ada Lovelace", LineOne: "1 Main St", City: "Springfield", State: "IL", PostalCode: "62701", Country: "US"}

// ShipTo gives a session its fulfillment address over MCP, as ACP's fulfillment_details. The shop holds a session with
// goods at not_ready_for_payment until it has one.
func (c *Client) ShipTo(ctx context.Context, sessionID, idempotencyKey string, to Address) (Session, error) {
	var s Session
	err := c.call(ctx, "update_checkout_session", map[string]any{
		"checkout_session_id": sessionID, "fulfillment_details": map[string]any{"address": to}, "idempotency_key": idempotencyKey,
	}, &s)
	return s, err
}

// providerURL maps the provider a session names to where its API is. The buyer knows the mock only.
func (c *Client) providerURL(psp string) (string, error) {
	if psp == "mock" {
		return c.URL + "/mock-acquirer", nil
	}
	return "", fmt.Errorf("this buyer does not know the payment provider %q", psp)
}

// Reply is an HTTP answer kept whole, so a test can compare repeats byte for byte.
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
}

func (c *Client) do(ctx context.Context, method, url, body string, header map[string]string) (Reply, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req) //nolint:gosec // the URL is the shop the caller chose
	if err != nil {
		return Reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return Reply{Status: resp.StatusCode, Header: resp.Header, Body: raw}, err
}

// Tokenize turns a test card into a one-time payment token for exactly this session's total, at the provider the
// session names. The card number goes to the provider and never to the shop.
func (c *Client) Tokenize(ctx context.Context, s Session, cardNumber string) (string, error) {
	h := s.Capabilities.Payment.Handlers
	if len(h) == 0 {
		return "", errors.New("the session accepts no payment handler")
	}
	base, err := c.providerURL(h[0].PSP)
	if err != nil {
		return "", err
	}
	total, err := s.Total()
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"card": map[string]string{"number": cardNumber, "expiry": "2812"},
		"allowance": map[string]any{
			"merchant_id": h[0].Config.MerchantID, "checkout_session_id": s.ID, "max_amount_minor": total,
			"currency": strings.ToUpper(s.Currency), "expires_at": time.Now().UTC().Add(4 * time.Minute).Format(time.RFC3339),
		},
	})
	if err != nil {
		return "", err
	}
	r, err := c.do(ctx, http.MethodPost, base+"/v1/acquirer/payment_tokens", string(body), map[string]string{
		"Authorization": "Bearer " + c.AcquirerKey, "Idempotency-Key": uuid.NewString(), "Content-Type": "application/json",
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"token"`
	}
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &out) != nil || out.Token == "" {
		return "", fmt.Errorf("payment token: status %d: %s", r.Status, r.Body)
	}
	return out.Token, nil
}

// Completion is the shop's answer to complete.
type Completion struct {
	Status        string               `json:"status"`
	Replayed      bool                 `json:"-"`
	HTTPStatus    int                  `json:"-"`
	Order         *struct{ ID string } `json:"order"`
	PaymentResult struct {
		Approved     bool   `json:"approved"`
		ResponseCode string `json:"response_code"`
		Error        string `json:"error"`
	} `json:"payment_result"`
}

// Complete pays a session with a token under an idempotency key. Sending it again with the same key and token is
// how a buyer retries safely.
func (c *Client) Complete(ctx context.Context, sessionID, token, idempotencyKey string) (Completion, error) {
	body, err := json.Marshal(map[string]any{"payment_data": map[string]any{
		"handler_id": "card_tokenized",
		"instrument": map[string]any{"type": "card", "credential": map[string]string{"type": "spt", "token": token}},
	}})
	if err != nil {
		return Completion{}, err
	}
	r, err := c.do(ctx, http.MethodPost, c.URL+"/checkout_sessions/"+sessionID+"/complete", string(body), map[string]string{
		"API-Version": acpVersion, "Idempotency-Key": idempotencyKey, "Content-Type": "application/json",
	})
	if err != nil {
		return Completion{}, err
	}
	var out Completion
	if err := json.Unmarshal(r.Body, &out); err != nil {
		return Completion{}, fmt.Errorf("complete: status %d: %s", r.Status, r.Body)
	}
	out.HTTPStatus, out.Replayed = r.Status, r.Header.Get("Idempotent-Replayed") == "true"
	return out, nil
}

// GetJSON reads a shop route into out and returns the status.
func (c *Client) GetJSON(ctx context.Context, path string, out any) (int, error) {
	r, err := c.do(ctx, http.MethodGet, c.URL+path, "", map[string]string{"API-Version": acpVersion})
	if err != nil {
		return 0, err
	}
	if out != nil && r.Status == http.StatusOK {
		if err := json.Unmarshal(r.Body, out); err != nil {
			return r.Status, err
		}
	}
	return r.Status, nil
}

// Money prints cents as dollars for a person to read.
func Money(minor int64) string { return fmt.Sprintf("$%d.%02d", minor/100, minor%100) }
