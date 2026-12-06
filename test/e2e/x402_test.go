//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/x402"
	"github.com/Dentsun/shop3/internal/x402/x402test"
)

func purchaseNFT(t *testing.T, id, paymentHeader string) (int, http.Header, []byte) {
	t.Helper()
	port := os.Getenv("SHOP3_HTTP_PORT")
	if port == "" {
		port = "8082"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+"/v1/nfts/"+id+"/purchase", nil) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatal(err)
	}
	if paymentHeader != "" {
		req.Header.Set(x402.HeaderSignature, paymentHeader)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // loopback test target
	if err != nil {
		t.Fatalf("POST purchase: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body
}

func decodeOffer(t *testing.T, h http.Header) x402.PaymentRequired {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(h.Get(x402.HeaderRequired))
	if err != nil {
		t.Fatalf("PAYMENT-REQUIRED: %v", err)
	}
	var pr x402.PaymentRequired
	if err := json.Unmarshal(raw, &pr); err != nil || len(pr.Accepts) != 1 {
		t.Fatalf("PAYMENT-REQUIRED %s: %v", raw, err)
	}
	return pr
}

// The terms' extra comes from the token on the real chain at the shop's start: the only test that proves that read.
func TestE2E_PurchaseOffersTheTokensOwnDomain(t *testing.T) {
	status, header, _ := purchaseNFT(t, "stamp-01", "")
	if status != http.StatusPaymentRequired {
		t.Fatalf("status %d, want 402", status)
	}
	o := decodeOffer(t, header).Accepts[0]
	if o.Scheme != "exact" || o.Network != "eip155:31337" || o.Amount != "1000000" || !strings.EqualFold(o.Asset, usdcAddress()) ||
		!strings.EqualFold(o.PayTo, chainShop) || o.Extra.Name != "USDC" || o.Extra.Version != "2" {
		t.Fatalf("offer %+v", o)
	}
	var merchant struct {
		X402 struct {
			Network   string `json:"network"`
			Asset     string `json:"asset"`
			PayTo     string `json:"pay_to"`
			DeliverTo bool   `json:"deliver_to"`
		} `json:"x402"`
	}
	getJSON(t, "/v1/merchant", http.StatusOK, &merchant)
	if merchant.X402.Network != o.Network || !strings.EqualFold(merchant.X402.PayTo, o.PayTo) || !strings.EqualFold(merchant.X402.Asset, o.Asset) || !merchant.X402.DeliverTo {
		t.Fatalf("descriptor %+v disagrees with the offer %+v", merchant.X402, o)
	}
}

// A payer signs what the offer says, as a real client does, and the shop accepts it once. Settling comes later.
func TestE2E_PurchaseAcceptsASignedPaymentOnce(t *testing.T) {
	_, header, _ := purchaseNFT(t, "stamp-01", "")
	o := decodeOffer(t, header).Accepts[0]
	amount, err := strconv.ParseInt(o.Amount, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	var nonce [32]byte
	_, _ = rand.Read(nonce[:])
	signed := x402test.Header(t, key, x402test.Payment{
		Terms: x402.Terms{ChainID: 31337, Asset: common.HexToAddress(o.Asset), PayTo: common.HexToAddress(o.PayTo), Name: o.Extra.Name, Version: o.Extra.Version},
		To:    common.HexToAddress(o.PayTo), Value: amount, ValidBefore: time.Now().Unix() + 60, Nonce: nonce,
	})

	if status, _, body := purchaseNFT(t, "stamp-01", signed); status != http.StatusAccepted {
		t.Fatalf("first: status %d %s", status, body)
	}
	status, _, body := purchaseNFT(t, "stamp-01", signed)
	if status != http.StatusPaymentRequired || !strings.Contains(string(body), "payment_already_used") {
		t.Fatalf("repeat: status %d %s", status, body)
	}
}
