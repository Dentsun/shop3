//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Anvil's default accounts, public everywhere. Account 3 is the shop's wallet (ADR 0016).
const (
	chainDeployer  = "0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"
	chainShop      = "0x90F79bf6EB2c4f870365E785982E1f101E93b906"
	chainBuyer     = "0x15d34AAf54267DB7D7c367839AAf71A00a2C6A65"
	defaultUSDC    = "0x5FbDB2315678afecb367f032d93F642f64180aa3"
	shopNFTAddress = "0x057ef64E23666F000b34aE31332854aCBd1c8544"

	selName       = "0x06fdde03"
	selVersion    = "0x54fd4d50"
	selDecimals   = "0x313ce567"
	selBalanceOf  = "0x70a08231"
	selUSDCMint   = "0x40c10f19"
	selOwner      = "0x8da5cb5b"
	selOwnerOf    = "0x6352211e"
	selNFTMint    = "0x1e458bee"
	selTokenOfPay = "0xe9857305"
	selProductOf  = "0x4f4f6576"
)

func chainURL() string {
	port := os.Getenv("SHOP3_ANVIL_PORT")
	if port == "" {
		port = "8547"
	}
	return "http://127.0.0.1:" + port
}

// usdcAddress is the token the deploy step used: the one named by SHOP3_TOKEN_ADDRESS, else MockUSDC.
func usdcAddress() string {
	if a := os.Getenv("SHOP3_TOKEN_ADDRESS"); a != "" {
		return a
	}
	return defaultUSDC
}

func chainRPC(method string, params ...any) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, chainURL(), bytes.NewReader(body)) //nolint:gosec // loopback test target
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req) //nolint:gosec // loopback test target
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, errors.New(out.Error.Message)
	}
	return out.Result, nil
}

func chainCall(t *testing.T, to, data string) string {
	t.Helper()
	raw, err := chainRPC("eth_call", map[string]string{"to": to, "data": data}, "latest")
	if err != nil {
		t.Fatalf("eth_call %s: %v", data[:10], err)
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(out, "0x")
}

// chainSend sends from an unlocked Anvil account and waits for the receipt. Anvil refuses a call that would
// revert while estimating gas, so a refused mint comes back as an error and no transaction is mined.
func chainSend(from, to, data string) error {
	raw, err := chainRPC("eth_sendTransaction", map[string]string{"from": from, "to": to, "data": data})
	if err != nil {
		return err
	}
	var hash string
	if err := json.Unmarshal(raw, &hash); err != nil {
		return err
	}
	for range 50 {
		raw, err := chainRPC("eth_getTransactionReceipt", hash)
		if err != nil {
			return err
		}
		if string(raw) != "null" {
			var receipt struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(raw, &receipt); err != nil {
				return err
			}
			if receipt.Status != "0x1" {
				return errors.New("receipt status " + receipt.Status)
			}
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("no receipt for " + hash)
}

func mustSend(t *testing.T, from, to, data string) {
	t.Helper()
	if err := chainSend(from, to, data); err != nil {
		t.Fatalf("send %s: %v", data[:10], err)
	}
}

func addrWord(addr string) string {
	return strings.Repeat("0", 24) + strings.ToLower(strings.TrimPrefix(addr, "0x"))
}

func uintWord(n int64) string { return fmt.Sprintf("%064x", n) }

func wordInt(t *testing.T, word string) *big.Int {
	t.Helper()
	n, ok := new(big.Int).SetString(word, 16)
	if !ok {
		t.Fatalf("not a hex word: %q", word)
	}
	return n
}

// wordAddr reads an address from a 32-byte word, lowercase with 0x.
func wordAddr(word string) string { return "0x" + word[len(word)-40:] }

func abiString(t *testing.T, word string) string {
	t.Helper()
	if len(word) < 128 {
		t.Fatalf("string result too short: %q", word)
	}
	length := int(wordInt(t, word[64:128]).Int64())
	if len(word) < 128+length*2 {
		t.Fatalf("string result truncated: %q", word)
	}
	raw, err := hex.DecodeString(word[128 : 128+length*2])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func randomPaymentID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func nftMintData(to string, product int64, paymentID string) string {
	return selNFTMint + addrWord(to) + uintWord(product) + paymentID
}

func TestE2E_ChainHasTheContractsAndAFundedShopWallet(t *testing.T) {
	raw, err := chainRPC("eth_chainId")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `"0x7a69"` {
		t.Errorf("eth_chainId = %s, want 0x7a69", raw)
	}

	if got := abiString(t, chainCall(t, usdcAddress(), selName)); got != "USDC" {
		t.Errorf("token name() = %q, want USDC", got)
	}
	if got := abiString(t, chainCall(t, usdcAddress(), selVersion)); got != "2" {
		t.Errorf("token version() = %q, want 2", got)
	}
	if got := wordInt(t, chainCall(t, usdcAddress(), selDecimals)); got.Int64() != 6 {
		t.Errorf("token decimals() = %s, want 6", got)
	}

	if got := wordAddr(chainCall(t, shopNFTAddress, selOwner)); !strings.EqualFold(got, chainShop) {
		t.Errorf("ShopNFT owner() = %s, want the shop wallet %s", got, chainShop)
	}
	if got := abiString(t, chainCall(t, shopNFTAddress, selName)); got != "Shop3 Receipt Stamp" {
		t.Errorf("ShopNFT name() = %q", got)
	}

	raw, err = chainRPC("eth_getBalance", chainShop, "latest")
	if err != nil {
		t.Fatal(err)
	}
	var balance string
	if err := json.Unmarshal(raw, &balance); err != nil {
		t.Fatal(err)
	}
	if wordInt(t, strings.TrimPrefix(balance, "0x")).Sign() <= 0 {
		t.Errorf("shop wallet has no ETH for gas: %s", balance)
	}
}

func TestE2E_BuyerCanBeMintedUSDC(t *testing.T) {
	if os.Getenv("SHOP3_TOKEN_ADDRESS") != "" {
		t.Skip("an external token may not allow open mint")
	}
	const amount = 5_000_000
	buyer := addrWord(chainBuyer)
	before := wordInt(t, chainCall(t, usdcAddress(), selBalanceOf+buyer))
	mustSend(t, chainDeployer, usdcAddress(), selUSDCMint+buyer+uintWord(amount))
	after := wordInt(t, chainCall(t, usdcAddress(), selBalanceOf+buyer))
	if got := new(big.Int).Sub(after, before).Int64(); got != amount {
		t.Errorf("buyer balance rose by %d, want %d", got, amount)
	}
}

// P2, the on-chain half: a payment ID mints once, however the repeat is phrased.
func TestE2E_P2_ShopWalletMintsOncePerPayment(t *testing.T) {
	payment := randomPaymentID(t)
	mustSend(t, chainShop, shopNFTAddress, nftMintData(chainBuyer, 7, payment))

	tokenID := wordInt(t, chainCall(t, shopNFTAddress, selTokenOfPay+payment))
	if tokenID.Sign() == 0 {
		t.Fatal("tokenOfPayment is zero after a successful mint")
	}
	id := uintWord(tokenID.Int64())
	if got := wordAddr(chainCall(t, shopNFTAddress, selOwnerOf+id)); !strings.EqualFold(got, chainBuyer) {
		t.Errorf("ownerOf = %s, want the buyer", got)
	}
	if got := wordInt(t, chainCall(t, shopNFTAddress, selProductOf+id)); got.Int64() != 7 {
		t.Errorf("productOf = %s, want 7", got)
	}

	if err := chainSend(chainShop, shopNFTAddress, nftMintData(chainBuyer, 7, payment)); err == nil {
		t.Error("the same payment minted a second time")
	}
	if err := chainSend(chainShop, shopNFTAddress, nftMintData(chainDeployer, 8, payment)); err == nil {
		t.Error("the same payment minted for another product and address")
	}
	if got := wordInt(t, chainCall(t, shopNFTAddress, selTokenOfPay+payment)); got.Cmp(tokenID) != 0 {
		t.Errorf("tokenOfPayment changed to %s, want %s", got, tokenID)
	}
}

func TestE2E_OnlyTheShopWalletMints(t *testing.T) {
	payment := randomPaymentID(t)
	if err := chainSend(chainBuyer, shopNFTAddress, nftMintData(chainBuyer, 7, payment)); err == nil {
		t.Error("a stranger minted")
	}
	if got := wordInt(t, chainCall(t, shopNFTAddress, selTokenOfPay+payment)); got.Sign() != 0 {
		t.Errorf("tokenOfPayment = %s after a refused mint, want 0", got)
	}
}
