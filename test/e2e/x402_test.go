//go:build e2e

package e2e

import (
	"bytes"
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
	return purchaseNFTBody(t, id, "", paymentHeader)
}

func purchaseNFTBody(t *testing.T, id, requestBody, paymentHeader string) (int, http.Header, []byte) {
	t.Helper()
	port := os.Getenv("SHOP3_HTTP_PORT")
	if port == "" {
		port = "8082"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+port+"/v1/nfts/"+id+"/purchase", strings.NewReader(requestBody)) //nolint:gosec // loopback test target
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
func TestE2E_X402_OffersTheTokensOwnDomain(t *testing.T) {
	status, header, _ := purchaseNFT(t, "cat-02", "")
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

// validBefore for a payment signed now: a minute past the later of this host's clock and the chain's head, because
// Anvil's clock runs ahead of the host's after a burst of blocks and the token refuses an authorization whose
// window has closed by the block's time.
func validBefore(t *testing.T) int64 {
	t.Helper()
	raw, err := chainRPC("eth_getBlockByNumber", "latest", false)
	if err != nil {
		t.Fatal(err)
	}
	var head struct {
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		t.Fatal(err)
	}
	return max(time.Now().Unix(), wordInt(t, strings.TrimPrefix(head.Timestamp, "0x")).Int64()) + 60
}

func usdcBalance(t *testing.T, addr string) int64 {
	t.Helper()
	return wordInt(t, chainCall(t, usdcAddress(), selBalanceOf+addrWord(addr))).Int64()
}

// A real buy against Anvil: the shop settles the buyer's USDC, mints to the delivery address, answers with a
// receipt, answers a repeat with the same receipt and refuses the same payment for another product. This is the only
// test of the go-ethereum adapter (ABI, signing, receipts, logs) against a real chain.
func TestE2E_X402_PurchaseSettlesAndMintsOnce(t *testing.T) {
	if os.Getenv("SHOP3_TOKEN_ADDRESS") != "" {
		t.Skip("an external token may not allow open mint")
	}
	_, header, _ := purchaseNFT(t, "cat-02", "")
	o := decodeOffer(t, header).Accepts[0]
	amount, err := strconv.ParseInt(o.Amount, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	buyer := crypto.PubkeyToAddress(key.PublicKey).Hex()
	mustSend(t, chainDeployer, usdcAddress(), selUSDCMint+addrWord(buyer)+uintWord(5_000_000))
	const deliverTo = "0x9965507D1a55bcC2695C58ba16FB37d819B0A4dc" // Anvil account 5
	shopBefore := usdcBalance(t, chainShop)

	var nonce [32]byte
	_, _ = rand.Read(nonce[:])
	signed := x402test.Header(t, key, x402test.Payment{
		Terms: x402.Terms{ChainID: 31337, Asset: common.HexToAddress(o.Asset), PayTo: common.HexToAddress(o.PayTo), Name: o.Extra.Name, Version: o.Extra.Version},
		To:    common.HexToAddress(o.PayTo), Value: amount, ValidBefore: validBefore(t), Nonce: nonce,
	})
	trackPayment(t, signed)
	buy := func(product, body string) (int, http.Header, []byte) {
		return purchaseNFTBody(t, product, body, signed)
	}

	status, h, body := buy("cat-02", `{"deliver_to":"`+deliverTo+`"}`)
	if status != http.StatusOK {
		t.Fatalf("buy: status %d %s", status, body)
	}
	var receipt map[string]string
	if err := json.Unmarshal(body, &receipt); err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(h.Get("PAYMENT-RESPONSE"))
	var settlement x402.Settlement
	if err := json.Unmarshal(raw, &settlement); err != nil || !settlement.Success || settlement.Transaction != receipt["settle_tx"] || settlement.Network != "eip155:31337" {
		t.Fatalf("PAYMENT-RESPONSE %s: %v", raw, err)
	}
	if usdcBalance(t, chainShop)-shopBefore != amount || usdcBalance(t, buyer) != 5_000_000-amount {
		t.Fatalf("USDC did not move by %d: shop %d, buyer %d", amount, usdcBalance(t, chainShop)-shopBefore, usdcBalance(t, buyer))
	}
	token, err := strconv.ParseInt(receipt["token_id"], 10, 64)
	if err != nil || token < 1 {
		t.Fatalf("receipt %s", body)
	}
	if got := wordAddr(chainCall(t, shopNFTAddress, selOwnerOf+uintWord(token))); !strings.EqualFold(got, deliverTo) {
		t.Fatalf("token %d went to %s, want %s", token, got, deliverTo)
	}
	paymentID := strings.Repeat("0", 32) + strings.TrimPrefix(receipt["payment_id"], "pay_")
	if got := wordInt(t, chainCall(t, shopNFTAddress, selTokenOfPay+paymentID)).Int64(); got != token {
		t.Fatalf("tokenOfPayment = %d, want %d", got, token)
	}

	var order map[string]any
	getJSON(t, "/v1/orders/"+receipt["order_id"], http.StatusOK, &order)
	if order["status"] != "delivered" || order["token_id"] != receipt["token_id"] || order["mint_tx"] != receipt["mint_tx"] || order["settle_tx"] != receipt["settle_tx"] {
		t.Fatalf("order %v", order)
	}
	var meta struct{ Name, Image string }
	getJSON(t, "/v1/nfts/metadata/"+receipt["token_id"], http.StatusOK, &meta)
	if meta.Name != "Neon Visor Cat" || !strings.HasPrefix(meta.Image, "http") || !strings.HasSuffix(meta.Image, "/static/products/cat-02.png") {
		t.Fatalf("metadata %+v", meta)
	}

	status, h2, again := buy("cat-02", `{"deliver_to":"`+deliverTo+`"}`)
	if status != http.StatusOK || !bytes.Equal(again, body) || h2.Get("PAYMENT-RESPONSE") != h.Get("PAYMENT-RESPONSE") {
		t.Fatalf("repeat: status %d %s", status, again)
	}
	if status, _, other := buy("cat-03", `{"deliver_to":"`+deliverTo+`"}`); status != http.StatusConflict {
		t.Fatalf("other product: status %d %s", status, other)
	}
	if usdcBalance(t, chainShop)-shopBefore != amount {
		t.Fatal("a repeat moved USDC again")
	}
}
