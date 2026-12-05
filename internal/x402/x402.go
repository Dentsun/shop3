// Package x402 is the shop's side of x402 version 2 with the exact scheme on EVM (ADR 0017): the payment terms it
// offers and the checks it runs on a signed EIP-3009 authorization. It holds no keys and makes no transactions.
package x402

import (
	"encoding/base64"
	"encoding/json"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
)

// Header names of the HTTP transport.
const (
	HeaderRequired  = "PAYMENT-REQUIRED"
	HeaderSignature = "PAYMENT-SIGNATURE"
	HeaderResponse  = "PAYMENT-RESPONSE"
)

const (
	// Version is the only protocol version the shop speaks.
	Version = 2
	// SchemeExact is the only scheme the shop offers.
	SchemeExact = "exact"
	// MaxTimeoutSeconds is the offered window for a payer to sign and send.
	MaxTimeoutSeconds = 60
)

// Terms are the shop's offer for one chain: what it accepts and where. Name and Version are the token's EIP-712
// domain, read from the token at start.
type Terms struct {
	ChainID int64
	Asset   common.Address
	PayTo   common.Address
	Name    string
	Version string
}

// Network is the chain's CAIP-2 name.
func (t Terms) Network() string { return "eip155:" + strconv.FormatInt(t.ChainID, 10) }

// ResourceInfo describes what is being sold.
type ResourceInfo struct {
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`
}

// Extra is the token's EIP-712 signing domain, which the payer needs to build its signature.
type Extra struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Requirements is one way the shop accepts payment.
type Requirements struct {
	Scheme            string `json:"scheme"`
	Network           string `json:"network"`
	Amount            string `json:"amount"`
	Asset             string `json:"asset"`
	PayTo             string `json:"payTo"`
	MaxTimeoutSeconds int    `json:"maxTimeoutSeconds"`
	Extra             Extra  `json:"extra"`
}

// PaymentRequired is the content of the PAYMENT-REQUIRED header.
type PaymentRequired struct {
	X402Version int            `json:"x402Version"`
	Error       string         `json:"error,omitempty"`
	Resource    ResourceInfo   `json:"resource"`
	Accepts     []Requirements `json:"accepts"`
}

// Required builds the offer for a resource priced at amount token base units. A non-empty errCode names the
// check a previous attempt failed.
func (t Terms) Required(resourceURL, description string, amount int64, errCode string) PaymentRequired {
	return PaymentRequired{
		X402Version: Version, Error: errCode,
		Resource: ResourceInfo{URL: resourceURL, Description: description},
		Accepts: []Requirements{{
			Scheme: SchemeExact, Network: t.Network(), Amount: strconv.FormatInt(amount, 10),
			Asset: t.Asset.Hex(), PayTo: t.PayTo.Hex(), MaxTimeoutSeconds: MaxTimeoutSeconds,
			Extra: Extra{Name: t.Name, Version: t.Version},
		}},
	}
}

// EncodeRequired returns the PAYMENT-REQUIRED header value: base64 of the JSON.
func EncodeRequired(p PaymentRequired) (string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// Settlement is the content of the PAYMENT-RESPONSE header (x402 v2 SettleResponse). Transaction is empty when
// nothing was broadcast, and ErrorReason is set only on failure.
type Settlement struct {
	Success     bool   `json:"success"`
	ErrorReason string `json:"errorReason,omitempty"`
	Transaction string `json:"transaction"`
	Network     string `json:"network"`
	Payer       string `json:"payer,omitempty"`
}

// EncodeSettlement returns the PAYMENT-RESPONSE header value: base64 of the JSON.
func EncodeSettlement(s Settlement) (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}
