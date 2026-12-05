// Package x402test signs x402 payments for tests.
package x402test

import (
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strconv"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/x402"
)

// Payment is what a test payer signs; zero ValidBefore and Nonce are the caller's to set.
type Payment struct {
	Terms       x402.Terms
	To          common.Address
	Value       int64
	ValidAfter  int64
	ValidBefore int64
	Nonce       [32]byte
}

// Header returns a PAYMENT-SIGNATURE value signed by key, with the option and authorization the terms describe.
func Header(t testing.TB, key *ecdsa.PrivateKey, p Payment) string {
	t.Helper()
	from := crypto.PubkeyToAddress(key.PublicKey)
	a := x402.Authorization{
		From: from, To: p.To, Value: big.NewInt(p.Value),
		ValidAfter: big.NewInt(p.ValidAfter), ValidBefore: big.NewInt(p.ValidBefore), Nonce: p.Nonce,
	}
	digest := p.Terms.Digest(a)
	sig, err := crypto.Sign(digest[:], key)
	if err != nil {
		t.Fatal(err)
	}
	sig[64] += 27
	body, err := json.Marshal(map[string]any{
		"x402Version": x402.Version,
		"accepted":    map[string]any{"scheme": x402.SchemeExact, "network": p.Terms.Network(), "asset": p.Terms.Asset.Hex()},
		"payload": map[string]any{
			"signature": "0x" + common.Bytes2Hex(sig),
			"authorization": map[string]string{
				"from": from.Hex(), "to": p.To.Hex(), "value": strconv.FormatInt(p.Value, 10),
				"validAfter": strconv.FormatInt(p.ValidAfter, 10), "validBefore": strconv.FormatInt(p.ValidBefore, 10),
				"nonce": "0x" + common.Bytes2Hex(p.Nonce[:]),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(body)
}
