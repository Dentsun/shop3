package buyer

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
)

// Offer is the one way the shop's 402 says it accepts payment (x402 v2, exact scheme).
type Offer struct {
	Scheme            string `json:"scheme"`
	Network           string `json:"network"`
	Amount            string `json:"amount"`
	Asset             string `json:"asset"`
	PayTo             string `json:"payTo"`
	MaxTimeoutSeconds int    `json:"maxTimeoutSeconds"`
	Extra             struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"extra"`
}

// Quote asks for the price of an NFT by sending the purchase request unpaid, and returns the 402's offer. It
// refuses an offer that pays anyone but the shop's published wallet, names another chain or token, or asks for more
// than the catalog price, or gives a signing window outside 1 to 600 seconds, because signing is final.
func (c *Client) Quote(ctx context.Context, p Product) (Offer, error) {
	if p.PriceBase == nil {
		return Offer{}, fmt.Errorf("%s is not an NFT", p.ID)
	}
	r, err := c.Purchase(ctx, p.ID, "", "")
	if err != nil {
		return Offer{}, err
	}
	if r.Status != http.StatusPaymentRequired {
		return Offer{}, fmt.Errorf("the unpaid request got status %d, want 402", r.Status)
	}
	raw, err := base64.StdEncoding.DecodeString(r.Header.Get("PAYMENT-REQUIRED"))
	if err != nil {
		return Offer{}, fmt.Errorf("PAYMENT-REQUIRED: %w", err)
	}
	var required struct {
		X402Version int     `json:"x402Version"`
		Accepts     []Offer `json:"accepts"`
	}
	if err := json.Unmarshal(raw, &required); err != nil || required.X402Version != 2 || len(required.Accepts) != 1 {
		return Offer{}, fmt.Errorf("PAYMENT-REQUIRED is not one x402 v2 offer: %s", raw)
	}
	o := required.Accepts[0]

	var d struct {
		X402 struct {
			Network string `json:"network"`
			Asset   string `json:"asset"`
			PayTo   string `json:"pay_to"`
		} `json:"x402"`
	}
	if _, err := c.GetJSON(ctx, "/v1/merchant", &d); err != nil {
		return Offer{}, err
	}
	if o.Scheme != "exact" || o.Network != d.X402.Network || !strings.EqualFold(o.Asset, d.X402.Asset) || !strings.EqualFold(o.PayTo, d.X402.PayTo) {
		return Offer{}, fmt.Errorf("the offer %+v differs from the shop's descriptor %+v", o, d.X402)
	}
	if o.Amount != strconv.FormatInt(*p.PriceBase, 10) {
		return Offer{}, fmt.Errorf("the offer asks %s base units for a %d base unit NFT", o.Amount, *p.PriceBase)
	}
	if o.MaxTimeoutSeconds < 1 || o.MaxTimeoutSeconds > 600 {
		return Offer{}, fmt.Errorf("the offer's signing window of %d seconds is not between 1 and 600", o.MaxTimeoutSeconds)
	}
	return o, nil
}

// Purchase sends POST /v1/nfts/{id}/purchase. An empty payment sends it unpaid; an empty deliverTo delivers the NFT
// to the payer.
func (c *Client) Purchase(ctx context.Context, productID, deliverTo, payment string) (Reply, error) {
	body := ""
	if deliverTo != "" {
		b, _ := json.Marshal(map[string]string{"deliver_to": deliverTo})
		body = string(b)
	}
	header := map[string]string{}
	if payment != "" {
		header["PAYMENT-SIGNATURE"] = payment
	}
	return c.do(ctx, http.MethodPost, c.URL+"/v1/nfts/"+productID+"/purchase", body, header)
}

// PurchaseUntilDone is Purchase, resent every interval for as long as the shop answers 202 (the sale is still being
// confirmed). A repeat of the same payment never charges twice: it returns the stored receipt.
func (c *Client) PurchaseUntilDone(ctx context.Context, productID, deliverTo, payment string, every time.Duration) (Reply, error) {
	for {
		r, err := c.Purchase(ctx, productID, deliverTo, payment)
		if err != nil || r.Status != http.StatusAccepted {
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(every):
		}
	}
}

// Receipt is the body of a successful purchase.
type Receipt struct {
	OrderID   string `json:"order_id"`
	PaymentID string `json:"payment_id"`
	TokenID   string `json:"token_id"`
	SettleTx  string `json:"settle_tx"`
	MintTx    string `json:"mint_tx"`
	DeliverTo string `json:"deliver_to"`
}

// Receipt parses a 200 purchase reply.
func (r Reply) Receipt() (Receipt, error) {
	var out Receipt
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil || out.TokenID == "" {
		return Receipt{}, fmt.Errorf("purchase: status %d: %s", r.Status, r.Body)
	}
	return out, nil
}

// Wallet is a payer's key. Paying needs no gas: it only signs, and the shop sends the transaction.
type Wallet struct{ key *ecdsa.PrivateKey }

// NewWallet loads the 64-digit hex key, or makes a fresh one when hexKey is empty.
func NewWallet(hexKey string) (*Wallet, error) {
	if hexKey == "" {
		k, err := crypto.GenerateKey()
		return &Wallet{k}, err
	}
	k, err := crypto.HexToECDSA(strings.TrimPrefix(hexKey, "0x"))
	if err != nil {
		return nil, errors.New("the wallet key is not 64 hex digits")
	}
	return &Wallet{k}, nil
}

// Address is the wallet's public address.
func (w *Wallet) Address() common.Address { return crypto.PubkeyToAddress(w.key.PublicKey) }

// KeyHex is the private key, for a caller that must keep it out of logs and so needs to know it.
func (w *Wallet) KeyHex() string { return common.Bytes2Hex(crypto.FromECDSA(w.key)) }

// Sign returns the PAYMENT-SIGNATURE value for an offer: an EIP-3009 transferWithAuthorization of exactly the
// offered amount to the offered payee, signed over the token's own EIP-712 domain (the offer's extra).
func (w *Wallet) Sign(o Offer, validBefore time.Time) (string, error) {
	chain, ok := strings.CutPrefix(o.Network, "eip155:")
	if !ok {
		return "", fmt.Errorf("network %q is not an EVM chain", o.Network)
	}
	chainID, err := strconv.ParseInt(chain, 10, 64)
	if err != nil {
		return "", fmt.Errorf("network %q: %w", o.Network, err)
	}
	value, ok := new(big.Int).SetString(o.Amount, 10)
	if !ok || !common.IsHexAddress(o.Asset) || !common.IsHexAddress(o.PayTo) {
		return "", errors.New("the offer has a malformed amount or address")
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	from, deadline := w.Address(), big.NewInt(validBefore.Unix())
	digest, _, err := apitypes.TypedDataAndHash(apitypes.TypedData{
		PrimaryType: "TransferWithAuthorization",
		Types: apitypes.Types{
			"EIP712Domain": {{Name: "name", Type: "string"}, {Name: "version", Type: "string"}, {Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"}},
			"TransferWithAuthorization": {
				{Name: "from", Type: "address"}, {Name: "to", Type: "address"}, {Name: "value", Type: "uint256"},
				{Name: "validAfter", Type: "uint256"}, {Name: "validBefore", Type: "uint256"}, {Name: "nonce", Type: "bytes32"},
			},
		},
		Domain: apitypes.TypedDataDomain{Name: o.Extra.Name, Version: o.Extra.Version, ChainId: math.NewHexOrDecimal256(chainID), VerifyingContract: o.Asset},
		Message: apitypes.TypedDataMessage{
			"from": from.Hex(), "to": o.PayTo, "value": (*math.HexOrDecimal256)(value),
			"validAfter": (*math.HexOrDecimal256)(big.NewInt(0)), "validBefore": (*math.HexOrDecimal256)(deadline), "nonce": hexutil.Bytes(nonce[:]),
		},
	})
	if err != nil {
		return "", err
	}
	sig, err := crypto.Sign(digest, w.key)
	if err != nil {
		return "", err
	}
	sig[64] += 27
	body, err := json.Marshal(map[string]any{
		"x402Version": 2,
		"accepted":    o,
		"payload": map[string]any{
			"signature": hexutil.Encode(sig),
			"authorization": map[string]string{
				"from": from.Hex(), "to": o.PayTo, "value": o.Amount, "validAfter": "0",
				"validBefore": deadline.String(), "nonce": hexutil.Encode(nonce[:]),
			},
		},
	})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(body), nil
}

// Fund mints USDC to a wallet through a development chain's unlocked first account: it works on Anvil with the
// shop's MockUSDC and nowhere else.
func Fund(ctx context.Context, rpcURL, token string, to common.Address, baseUnits int64) error {
	const (
		anvilAccount0 = "0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"
		mintSelector  = "40c10f19" // mint(address,uint256)
	)
	node, err := rpc.DialContext(ctx, rpcURL)
	if err != nil {
		return err
	}
	defer node.Close()
	data := mintSelector + common.Bytes2Hex(common.LeftPadBytes(to.Bytes(), 32)) + common.Bytes2Hex(common.LeftPadBytes(big.NewInt(baseUnits).Bytes(), 32))
	var hash string
	if err := node.CallContext(ctx, &hash, "eth_sendTransaction", map[string]string{"from": anvilAccount0, "to": token, "data": "0x" + data}); err != nil {
		return fmt.Errorf("fund the wallet: %w", err)
	}
	for ctx.Err() == nil {
		var receipt struct {
			Status string `json:"status"`
		}
		if err := node.CallContext(ctx, &receipt, "eth_getTransactionReceipt", hash); err != nil {
			return err
		}
		switch receipt.Status {
		case "0x1":
			return nil
		case "":
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		default:
			return fmt.Errorf("the mint transaction %s failed", hash)
		}
	}
	return ctx.Err()
}
