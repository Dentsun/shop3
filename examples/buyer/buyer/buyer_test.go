package buyer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/x402"
)

const (
	assetAddr = "0x5FbDB2315678afecb367f032d93F642f64180aa3"
	shopAddr  = "0x90F79bf6EB2c4f870365E785982E1f101E93b906"
	thiefAddr = "0x15d34AAf54267DB7D7c367839AAf71A00a2C6A65"
	price     = int64(1_000_000)
)

func terms(payTo string) x402.Terms {
	return x402.Terms{ChainID: 31337, Asset: common.HexToAddress(assetAddr), PayTo: common.HexToAddress(payTo), Name: "USDC", Version: "2"}
}

// fakeShop serves the descriptor and a 402 for cat-02 that pays offerPayTo the offered amount.
func fakeShop(t *testing.T, offerPayTo string, offerAmount int64) *Client {
	t.Helper()
	return fakeShopWindow(t, offerPayTo, offerAmount, x402.MaxTimeoutSeconds)
}

// fakeShopWindow is fakeShop with the offer's signing window set to timeout seconds.
func fakeShopWindow(t *testing.T, offerPayTo string, offerAmount int64, timeout int) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/merchant", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"x402": map[string]any{"network": "eip155:31337", "asset": assetAddr, "pay_to": shopAddr}})
	})
	mux.HandleFunc("POST /v1/nfts/cat-02/purchase", func(w http.ResponseWriter, _ *http.Request) {
		required := terms(offerPayTo).Required("http://shop/v1/nfts/cat-02/purchase", "Neon Visor Cat", offerAmount, "")
		required.Accepts[0].MaxTimeoutSeconds = timeout
		h, err := x402.EncodeRequired(required)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("PAYMENT-REQUIRED", h)
		w.WriteHeader(http.StatusPaymentRequired)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &Client{URL: srv.URL, HTTP: srv.Client()}
}

func neonVisorCat() Product { p := price; return Product{ID: "cat-02", Kind: "nft", PriceBase: &p} }

func TestQuote_AcceptsTheShopsOwnOffer(t *testing.T) {
	o, err := fakeShop(t, shopAddr, price).Quote(context.Background(), neonVisorCat())
	if err != nil || o.Amount != "1000000" || o.Extra.Name != "USDC" {
		t.Fatalf("%+v %v", o, err)
	}
}

func TestQuote_RefusesAnOfferThatPaysSomeoneElseOrOvercharges(t *testing.T) {
	for name, c := range map[string]*Client{
		"another payee":  fakeShop(t, thiefAddr, price),
		"a higher price": fakeShop(t, shopAddr, price+1),
	} {
		if _, err := c.Quote(context.Background(), neonVisorCat()); err == nil {
			t.Errorf("%s: the buyer would have signed", name)
		}
	}
}

func TestQuote_RefusesAnAbsurdSigningWindow(t *testing.T) {
	for _, window := range []int{0, -1, 601, 1 << 40} {
		if _, err := fakeShopWindow(t, shopAddr, price, window).Quote(context.Background(), neonVisorCat()); err == nil {
			t.Errorf("a %d second window: the buyer would have signed", window)
		}
	}
	if _, err := fakeShopWindow(t, shopAddr, price, 600).Quote(context.Background(), neonVisorCat()); err != nil {
		t.Errorf("a 600 second window: %v", err)
	}
}

// The shop's verifier is written separately from the buyer's signer, so this is the cross-check of the EIP-712 encoding.
func TestSign_TheShopsVerifierAcceptsTheBuyersPayment(t *testing.T) {
	c := fakeShop(t, shopAddr, price)
	offer, err := c.Quote(context.Background(), neonVisorCat())
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWallet("")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	header, err := w.Sign(offer, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	v := x402.Verifier{Terms: terms(shopAddr), Clock: clock.NewFake(now)}
	got, err := v.Verify(header, price)
	if err != nil || !strings.EqualFold(got.Payer, w.Address().Hex()) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := v.Verify(header, price+1); err == nil {
		t.Fatal("a payment for another price verified")
	}
}

func TestTokenize_GoesToTheProviderTheSessionNamesForExactlyTheTotal(t *testing.T) {
	var got struct {
		Card      map[string]string `json:"card"`
		Allowance map[string]any    `json:"allowance"`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mock-acquirer/v1/acquirer/payment_tokens", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		if r.Header.Get("Authorization") != "Bearer "+DevAcquirerKey {
			t.Errorf("Authorization %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"tok_x"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := &Client{URL: srv.URL, AcquirerKey: DevAcquirerKey, HTTP: srv.Client()}

	var s Session
	session := `{"id":"cs_1","currency":"usd","totals":[{"type":"subtotal","amount":6000},{"type":"total","amount":7000}],
		"capabilities":{"payment":{"handlers":[{"id":"card_tokenized","psp":"mock","config":{"merchant_id":"SHOP30000000001"}}]}}}`
	if err := json.Unmarshal([]byte(session), &s); err != nil {
		t.Fatal(err)
	}
	token, err := c.Tokenize(context.Background(), s, "4000000000000002")
	if err != nil || token != "tok_x" {
		t.Fatalf("%q %v", token, err)
	}
	if got.Allowance["max_amount_minor"] != float64(7000) || got.Allowance["merchant_id"] != "SHOP30000000001" ||
		got.Allowance["checkout_session_id"] != "cs_1" || got.Allowance["currency"] != "USD" {
		t.Fatalf("allowance %v", got.Allowance)
	}

	s.Capabilities.Payment.Handlers[0].PSP = "network-sim"
	if _, err := c.Tokenize(context.Background(), s, "4000000000000002"); err == nil {
		t.Fatal("a provider the buyer does not know was used")
	}
}

// A public chain can take longer than the shop's 20 second budget, which answers 202; the same payment then returns
// the stored receipt once the sale is done.
func TestPurchaseUntilDone_ResendsTheSamePaymentWhileTheShopAnswers202(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("PAYMENT-SIGNATURE"))
		mu.Unlock()
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_, _ = w.Write([]byte(`{"token_id":"1"}`))
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, HTTP: srv.Client()}
	r, err := c.PurchaseUntilDone(context.Background(), "cat-02", "", "signed", time.Millisecond)
	if err != nil || r.Status != http.StatusOK || calls.Load() != 3 {
		t.Fatalf("%+v after %d calls: %v", r, calls.Load(), err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, h := range seen {
		if h != "signed" {
			t.Fatalf("a resend carried %q", h)
		}
	}
}

func TestPurchaseUntilDone_GivesUpWhenTheContextEnds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := (&Client{URL: srv.URL, HTTP: srv.Client()}).PurchaseUntilDone(ctx, "cat-02", "", "signed", time.Millisecond); err == nil {
		t.Fatal("no error after the context ended")
	}
}
