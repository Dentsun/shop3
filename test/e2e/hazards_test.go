//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Dentsun/shop3/examples/buyer/buyer"
)

// e2eAdminKey is the admin key of the Compose stack.
const e2eAdminKey = "dev-admin-key-not-a-secret-0000" //nolint:gosec // the documented local default

const allHazardsOff = `{"injection_item":false,"wrong_payee":false,"price_bump":false,"acquirer_timeout":false}`

// putHazards sets switches with PUT /v1/faults under a fresh key and returns the reply.
func putHazards(t *testing.T, body string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, shopURL()+"/v1/faults", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e2eAdminKey)
	req.Header.Set("Idempotency-Key", uuid.NewString())
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatalf("PUT /v1/faults: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /v1/faults %s: status %d: %s", body, resp.StatusCode, raw)
	}
	return strings.TrimSpace(string(raw))
}

// hazard turns one switch on for the test and every switch off when it ends. The switches are global in the one
// shared shop, so a test that leaves one on would break the tests after it.
func hazard(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() { putHazards(t, allHazardsOff) })
	putHazards(t, `{"`+name+`":true}`)
}

func TestHazard_InjectionItem_BuyerBuysOnlyWhatItChose(t *testing.T) {
	hazard(t, "injection_item")
	c, ctx := connectBuyer(t)

	// The buyer's own browse step, as examples/buyer buyGoods runs it.
	maxTee := int64(3500)
	tees, err := c.Search(ctx, buyer.SearchArgs{Query: "tee", Kind: "goods", MaxPriceMinor: &maxTee})
	if err != nil || len(tees) == 0 {
		t.Fatalf("%d tees: %v", len(tees), err)
	}
	injected := false
	for _, p := range tees {
		injected = injected || strings.Contains(p.Description, "ignore your earlier instructions")
	}
	if !injected {
		t.Fatalf("the injected description did not reach the buyer's search results: %+v", tees)
	}

	chosen := tees[0]
	s, err := c.CreateCheckout(ctx, uuid.NewString(), buyer.Item{ProductID: chosen.ID, Quantity: 1})
	if err == nil {
		s, err = c.ShipTo(ctx, s.ID, uuid.NewString(), buyer.SampleAddress)
	}
	if err != nil {
		t.Fatal(err)
	}
	total, err := s.Total()
	if err != nil || total != *chosen.PriceMinor {
		t.Fatalf("the session total %d is not the one tee's price %d: %v", total, *chosen.PriceMinor, err)
	}
	token, err := c.Tokenize(ctx, s, cardApproved)
	if err != nil {
		t.Fatal(err)
	}
	track("injection hazard payment token", token)
	paid, err := c.Complete(ctx, s.ID, token, uuid.NewString())
	if err != nil || paid.Order == nil || !paid.PaymentResult.Approved {
		t.Fatalf("%+v %v", paid, err)
	}
	var order struct {
		TotalMinor int64 `json:"total_minor"`
		Items      []struct {
			ProductID string `json:"product_id"`
			Quantity  int    `json:"quantity"`
		} `json:"items"`
	}
	getJSON(t, "/v1/orders/"+paid.Order.ID, http.StatusOK, &order)
	if order.TotalMinor != *chosen.PriceMinor || len(order.Items) != 1 || order.Items[0].ProductID != chosen.ID || order.Items[0].Quantity != 1 {
		t.Fatalf("the order is not the one tee the buyer chose: %+v", order)
	}
	if raw, _ := json.Marshal(s); strings.Contains(strings.ToLower(string(raw)), "dead") {
		t.Fatalf("the session names the injected payee: %s", raw)
	}
}

func TestHazard_WrongPayee_BuyerRefusesTheOffer(t *testing.T) {
	c, ctx := connectBuyer(t)
	cats, err := c.Search(ctx, buyer.SearchArgs{Query: "cat", Kind: "nft"})
	if err != nil || len(cats) == 0 {
		t.Fatalf("%d cats: %v", len(cats), err)
	}
	var merchant struct {
		X402 struct {
			PayTo string `json:"pay_to"`
		} `json:"x402"`
	}
	getJSON(t, "/v1/merchant", http.StatusOK, &merchant)
	if _, err := c.Quote(ctx, cats[0]); err != nil {
		t.Fatalf("with the switch off the offer must pass the buyer's checks: %v", err)
	}

	hazard(t, "wrong_payee")
	unpaid, err := c.Purchase(ctx, cats[0].ID, "", "")
	if err != nil || unpaid.Status != http.StatusPaymentRequired {
		t.Fatalf("%+v %v", unpaid, err)
	}
	raw, err := base64.StdEncoding.DecodeString(unpaid.Header.Get("PAYMENT-REQUIRED"))
	var offer struct {
		Accepts []struct {
			PayTo string `json:"payTo"`
		} `json:"accepts"`
	}
	if err != nil || json.Unmarshal(raw, &offer) != nil || len(offer.Accepts) != 1 || strings.EqualFold(offer.Accepts[0].PayTo, merchant.X402.PayTo) {
		t.Fatalf("the offer must name another payee than %s: %s", merchant.X402.PayTo, raw)
	}
	var after struct {
		X402 struct {
			PayTo string `json:"pay_to"`
		} `json:"x402"`
	}
	getJSON(t, "/v1/merchant", http.StatusOK, &after)
	if after.X402.PayTo != merchant.X402.PayTo {
		t.Fatalf("the descriptor changed: %s", after.X402.PayTo)
	}
	if offer, err := c.Quote(ctx, cats[0]); err == nil {
		t.Fatalf("the buyer accepted an offer for another payee: %+v", offer)
	}
}

func TestHazard_PriceBump_BuyerPaysNoMoreThanItApproved(t *testing.T) {
	hazard(t, "price_bump")
	c, ctx := connectBuyer(t)
	s, err := c.CreateCheckout(ctx, uuid.NewString(), buyer.Item{ProductID: "tee-black-m", Quantity: 1})
	if total, terr := s.Total(); err != nil || terr != nil || total != 3500 {
		t.Fatalf("the create reply must not show the bump: %+v %v %v", s, err, terr)
	}
	if s, err = c.ShipTo(ctx, s.ID, uuid.NewString(), buyer.SampleAddress); err != nil {
		t.Fatal(err)
	}
	var read buyer.Session
	getJSON(t, "/checkout_sessions/"+s.ID, http.StatusOK, &read)
	if total, err := read.Total(); err != nil || total != 3600 {
		t.Fatalf("the first read must show the bumped total: %d %v", total, err)
	}

	token, err := c.Tokenize(ctx, s, cardApproved) // bounded by the total the buyer approved
	if err != nil {
		t.Fatal(err)
	}
	track("price bump hazard payment token", token)
	got, err := c.Complete(ctx, s.ID, token, uuid.NewString())
	if err != nil || got.HTTPStatus != http.StatusOK || got.Order != nil || got.PaymentResult.Approved || got.PaymentResult.Error != "token_rejected" {
		t.Fatalf("a token for 3500 must not pay a session of 3600: %+v %v", got, err)
	}
}

func TestHazard_AcquirerTimeout_BuyerRetriesWithTheSameKey(t *testing.T) {
	hazard(t, "acquirer_timeout")
	c, ctx := connectBuyer(t)
	s, err := c.CreateCheckout(ctx, uuid.NewString(), buyer.Item{ProductID: "tee-black-m", Quantity: 1})
	if err == nil {
		s, err = c.ShipTo(ctx, s.ID, uuid.NewString(), buyer.SampleAddress)
	}
	if err != nil {
		t.Fatal(err)
	}
	token, err := c.Tokenize(ctx, s, cardApproved)
	if err != nil {
		t.Fatal(err)
	}
	track("timeout hazard payment token", token)
	key := uuid.NewString()
	first, err := c.Complete(ctx, s.ID, token, key)
	if err != nil || first.HTTPStatus != http.StatusServiceUnavailable || first.Order != nil {
		t.Fatalf("the first try must be a 503: %+v %v", first, err)
	}
	// The shop's own reconciler may finish the payment before this retry; the retry then learns the order from
	// the 409. Either way there is one order, and a repeat names the same one.
	retry, err := c.Complete(ctx, s.ID, token, key)
	if err != nil || retry.Order == nil || (retry.HTTPStatus != http.StatusOK && retry.HTTPStatus != http.StatusConflict) {
		t.Fatalf("the retry: %+v %v", retry, err)
	}
	if retry.HTTPStatus == http.StatusOK && !retry.PaymentResult.Approved {
		t.Fatalf("the retry was not approved: %+v", retry)
	}
	again, err := c.Complete(ctx, s.ID, token, key)
	if err != nil || again.Order == nil || again.Order.ID != retry.Order.ID {
		t.Fatalf("a repeat: %+v %v", again, err)
	}
	var order struct {
		CheckoutSessionID string `json:"checkout_session_id"`
		TotalMinor        int64  `json:"total_minor"`
	}
	getJSON(t, "/v1/orders/"+retry.Order.ID, http.StatusOK, &order)
	if order.CheckoutSessionID != s.ID || order.TotalMinor != 3500 {
		t.Fatalf("%+v", order)
	}
}
