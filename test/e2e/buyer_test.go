//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Dentsun/shop3/examples/buyer/buyer"
)

// Test cards of the shop's built-in mock acquirer: approved, and declined with 51 (insufficient funds).
const (
	cardApproved = "4000000000000002"
	cardDeclined = "4000000000000010"
)

func shopURL() string {
	port := os.Getenv("SHOP3_HTTP_PORT")
	if port == "" {
		port = "8082"
	}
	return "http://127.0.0.1:" + port
}

func connectBuyer(t *testing.T) (*buyer.Client, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	c, err := buyer.Connect(ctx, shopURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, ctx
}

// TestB2_TestCardPaysADecliningCardIsRefusedAndRepeatsMakeOneOrder is P1 end to end through the sample buyer: a decline,
// then twenty concurrent copies of the approved payment that must make one order.
func TestB2_TestCardPaysADecliningCardIsRefusedAndRepeatsMakeOneOrder(t *testing.T) {
	c, ctx := connectBuyer(t)
	s, err := c.CreateCheckout(ctx, uuid.NewString(), buyer.Item{ProductID: "tee-black-m", Quantity: 1})
	if err != nil || s.Status != "not_ready_for_payment" {
		t.Fatalf("a goods session without an address: %+v %v", s, err)
	}
	if s, err = c.ShipTo(ctx, s.ID, uuid.NewString(), buyer.SampleAddress); err != nil || s.Status != "ready_for_payment" {
		t.Fatalf("after the address: %+v %v", s, err)
	}

	badToken, err := c.Tokenize(ctx, s, cardDeclined)
	if err != nil {
		t.Fatal(err)
	}
	track("declined card's payment token", badToken)
	declined, err := c.Complete(ctx, s.ID, badToken, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if declined.HTTPStatus != http.StatusOK || declined.Status != "ready_for_payment" || declined.Order != nil ||
		declined.PaymentResult.Approved || declined.PaymentResult.ResponseCode != "51" {
		t.Fatalf("a declined card: %+v", declined)
	}
	var open buyer.Session
	getJSON(t, "/checkout_sessions/"+s.ID, http.StatusOK, &open)
	if open.Status != "ready_for_payment" {
		t.Fatalf("the session after a decline: %s", open.Status)
	}

	goodToken, err := c.Tokenize(ctx, s, cardApproved)
	if err != nil {
		t.Fatal(err)
	}
	track("approved card's payment token", goodToken)
	// Twenty copies of the approved payment, one token and one key, are released together: they race for the session
	// and the idempotency claim, and exactly one of them may make the order.
	const copies = 20
	key := uuid.NewString()
	results := make([]buyer.Completion, copies)
	failures := make([]error, copies)
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := range copies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-release
			results[i], failures[i] = c.Complete(ctx, s.ID, goodToken, key)
		}()
	}
	close(release)
	wg.Wait()
	replays := 0
	for i, got := range results {
		if failures[i] != nil || got.HTTPStatus != http.StatusOK || got.Order == nil || got.Order.ID != results[0].Order.ID {
			t.Fatalf("copy %d: %+v, error %v", i, got, failures[i])
		}
		if got.Replayed {
			replays++
		}
	}
	if replays < copies-1 {
		t.Fatalf("%d of %d copies were replays; only one may have done the work", replays, copies)
	}
	first := results[0]
	if first.Status != "completed" || !first.PaymentResult.Approved {
		t.Fatalf("the approved card: %+v", first)
	}

	twice, err := c.Complete(ctx, s.ID, goodToken, key)
	if err != nil || twice.Order == nil || twice.Order.ID != first.Order.ID || !twice.Replayed {
		t.Fatalf("the same payment sent again: %+v %v", twice, err)
	}

	if other, err := c.Complete(ctx, s.ID, goodToken, uuid.NewString()); err != nil || other.HTTPStatus != http.StatusConflict || other.Order == nil || other.Order.ID != first.Order.ID {
		t.Fatalf("the completed session paid again under a new key must answer 409 with the order: %+v %v", other, err)
	}

	var order map[string]any
	getJSON(t, "/v1/orders/"+first.Order.ID, http.StatusOK, &order)
	if order["checkout_session_id"] != s.ID || order["total_minor"] != float64(3500) {
		t.Fatalf("order %v", order)
	}
}

// TestB3_PlainX402WalletBuysAnNFTWithNoGateway is P2 end to end through the sample buyer, whose signer shares no code
// with the shop's verifier.
func TestB3_PlainX402WalletBuysAnNFTWithNoGateway(t *testing.T) {
	if os.Getenv("SHOP3_TOKEN_ADDRESS") != "" {
		t.Skip("an external token may not allow open mint")
	}
	c, ctx := connectBuyer(t)
	cats, err := c.Search(ctx, buyer.SearchArgs{Query: "cat", Kind: "nft"})
	if err != nil || len(cats) < 2 {
		t.Fatalf("%d cats: %v", len(cats), err)
	}
	// The same payment for a differently priced NFT fails the value check (402), so the 409 needs an equal price.
	wanted := cats[0]
	i := slices.IndexFunc(cats[1:], func(p buyer.Product) bool { return *p.PriceBase == *wanted.PriceBase }) + 1
	if i == 0 {
		t.Fatal("no second NFT at the first one's price")
	}
	other := cats[i]

	unpaid, err := c.Purchase(ctx, wanted.ID, "", "")
	if err != nil || unpaid.Status != http.StatusPaymentRequired || unpaid.Header.Get("PAYMENT-REQUIRED") == "" {
		t.Fatalf("the unpaid request: %+v %v", unpaid, err)
	}
	offer, err := c.Quote(ctx, wanted)
	if err != nil {
		t.Fatal(err)
	}
	price := *wanted.PriceBase

	wallet, err := buyer.NewWallet("")
	if err != nil {
		t.Fatal(err)
	}
	track("buyer wallet key", wallet.KeyHex())
	const funded = 5_000_000
	if err := buyer.Fund(ctx, chainURL(), usdcAddress(), wallet.Address(), funded); err != nil {
		t.Fatal(err)
	}
	shopBefore := usdcBalance(t, chainShop)

	payment, err := wallet.Sign(offer, time.Unix(validBefore(t), 0))
	if err != nil {
		t.Fatal(err)
	}
	trackPayment(t, payment)
	reply, err := c.Purchase(ctx, wanted.ID, "", payment)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := reply.Receipt()
	if err != nil {
		t.Fatal(err)
	}
	if got := usdcBalance(t, chainShop) - shopBefore; got != price {
		t.Fatalf("the shop's wallet gained %d, want %d", got, price)
	}
	if got := usdcBalance(t, wallet.Address().Hex()); got != funded-price {
		t.Fatalf("the buyer holds %d, want %d", got, funded-price)
	}
	token, err := strconv.ParseInt(receipt.TokenID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if owner := wordAddr(chainCall(t, shopNFTAddress, selOwnerOf+uintWord(token))); !strings.EqualFold(owner, wallet.Address().Hex()) {
		t.Fatalf("token %d is at %s, want the buyer %s", token, owner, wallet.Address())
	}

	again, err := c.Purchase(ctx, wanted.ID, "", payment)
	if err != nil || again.Status != http.StatusOK || string(again.Body) != string(reply.Body) || again.Header.Get("PAYMENT-RESPONSE") != reply.Header.Get("PAYMENT-RESPONSE") {
		t.Fatalf("the same payment sent again: %+v %v", again, err)
	}
	if refused, err := c.Purchase(ctx, other.ID, "", payment); err != nil || refused.Status != http.StatusConflict {
		t.Fatalf("the same payment for another product: %+v %v", refused, err)
	}
	if got := usdcBalance(t, chainShop) - shopBefore; got != price {
		t.Fatalf("a repeat moved USDC again: the shop gained %d, want %d", got, price)
	}
}

// TestB1_SampleBuyerSearchesAndCreatesACheckoutThatReadsBackOverREST is B1 through the sample buyer; the raw MCP
// client test beside it stays as the any-client check.
func TestB1_SampleBuyerSearchesAndCreatesACheckoutThatReadsBackOverREST(t *testing.T) {
	c, ctx := connectBuyer(t)
	if n, err := c.ToolCount(ctx); err != nil || n != 6 {
		t.Fatalf("%d tools: %v", n, err)
	}
	ceiling := int64(3500)
	if tees, err := c.Search(ctx, buyer.SearchArgs{Query: "tee", Kind: "goods", MaxPriceMinor: &ceiling}); err != nil || len(tees) == 0 {
		t.Fatalf("%d tees: %v", len(tees), err)
	}
	created, err := c.CreateCheckout(ctx, uuid.NewString(), buyer.Item{ProductID: "tee-black-m", Quantity: 2})
	if err == nil {
		created, err = c.ShipTo(ctx, created.ID, uuid.NewString(), buyer.SampleAddress)
	}
	if total, terr := created.Total(); err != nil || terr != nil || created.Status != "ready_for_payment" || total != 7000 {
		t.Fatalf("%+v %v %v", created, err, terr)
	}
	var overREST buyer.Session
	getJSON(t, "/checkout_sessions/"+created.ID, http.StatusOK, &overREST)
	if !reflect.DeepEqual(overREST, created) {
		t.Fatalf("REST read differs from the MCP create:\n%+v\n%+v", overREST, created)
	}
	var merchant struct {
		MerchantID      string `json:"merchant_id"`
		PaymentProvider string `json:"payment_provider"`
	}
	getJSON(t, "/v1/merchant", http.StatusOK, &merchant)
	handler := created.Capabilities.Payment.Handlers[0]
	if merchant.MerchantID != handler.Config.MerchantID || merchant.PaymentProvider != handler.PSP {
		t.Fatalf("descriptor %+v does not match the session's merchant and provider", merchant)
	}
}
