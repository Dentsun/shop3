package x402

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/clock"
)

const (
	// A signed payment's header is untrusted input; real ones are well under 2 KiB.
	maxHeaderBytes       = 16 << 10
	maxAuthorizationBits = 256 // the token signs uint256 values
)

var (
	domainTypeHash = crypto.Keccak256Hash([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"))
	// Matches contracts/src/MockUSDC.sol and Circle's FiatToken.
	transferTypeHash = crypto.Keccak256Hash([]byte("TransferWithAuthorization(address from,address to,uint256 value,uint256 validAfter,uint256 validBefore,bytes32 nonce)"))
	// The token reverts on a signature with s above this (the low-s form), so the shop must not accept one.
	halfCurveOrder = new(big.Int).Rsh(crypto.S256().Params().N, 1)
)

// Error codes are the published x402 v2 names, except CodePaymentUsed, which the protocol has no name for.
const (
	CodeInvalidPayload = "invalid_payload"
	CodeInvalidVersion = "invalid_x402_version"
	CodeInvalidScheme  = "invalid_scheme"
	CodeInvalidNetwork = "invalid_network"
	CodeInvalidAsset   = "invalid_payment_requirements"
	CodeRecipient      = "invalid_exact_evm_payload_recipient_mismatch"
	CodeValue          = "invalid_exact_evm_payload_authorization_value_mismatch"
	CodeValidAfter     = "invalid_exact_evm_payload_authorization_valid_after"
	CodeValidBefore    = "invalid_exact_evm_payload_authorization_valid_before"
	CodeSignature      = "invalid_exact_evm_payload_signature"
	CodePaymentUsed    = "payment_already_used"
	// Settlement failures (published names): the payer is short, or the transaction failed for another reason.
	CodeInsufficientFunds       = "insufficient_funds"
	CodeInvalidTransactionState = "invalid_transaction_state"
)

var messages = map[string]string{
	CodeInvalidPayload: "the PAYMENT-SIGNATURE header is not a well-formed x402 payment",
	CodeInvalidVersion: "only x402 version 2 is supported",
	CodeInvalidScheme:  "only the exact scheme is offered",
	CodeInvalidNetwork: "the payment names a chain the shop did not offer",
	CodeInvalidAsset:   "the payment names a token the shop did not offer",
	CodeRecipient:      "the authorization pays someone other than the shop's wallet",
	CodeValue:          "the authorization's value is not the price",
	CodeValidAfter:     "the authorization is not valid yet",
	CodeValidBefore:    "the authorization has expired",
	CodeSignature:      "the signature does not recover to the authorization's from address",
	CodePaymentUsed:    "this signed payment was already accepted",

	CodeInsufficientFunds:       "the payer does not hold enough USDC for the payment",
	CodeInvalidTransactionState: "the settlement transaction failed on the chain",
}

// Refusal says which check a payment failed. Malformed means the header was not a payment at all (a 400, not a 402).
type Refusal struct {
	Code      string
	Malformed bool
}

func (r *Refusal) Error() string { return r.Code }

// Message is a sentence for the payer.
func (r *Refusal) Message() string {
	if m, ok := messages[r.Code]; ok {
		return m
	}
	return "the payment could not be settled"
}

// Refuse returns the refusal for code, for a check that runs outside Verify.
func Refuse(code string) *Refusal { return &Refusal{Code: code} }

func malformed(code string) *Refusal { return &Refusal{Code: code, Malformed: true} }

type wireAuthorization struct {
	From        string `json:"from"`
	To          string `json:"to"`
	Value       string `json:"value"`
	ValidAfter  string `json:"validAfter"`
	ValidBefore string `json:"validBefore"`
	Nonce       string `json:"nonce"`
}

// Accepted is the part of the payer's echo of the offer that the shop checks.
type Accepted struct {
	Scheme  string `json:"scheme"`
	Network string `json:"network"`
	Asset   string `json:"asset"`
}

// ExactEVMPayload is the scheme-specific part of a payment: the signature and what it signs.
type ExactEVMPayload struct {
	Signature     string            `json:"signature"`
	Authorization wireAuthorization `json:"authorization"`
}

// PaymentPayload is the content of the PAYMENT-SIGNATURE header.
type PaymentPayload struct {
	X402Version int             `json:"x402Version"`
	Accepted    Accepted        `json:"accepted"`
	Payload     ExactEVMPayload `json:"payload"`
}

// Authorization is the EIP-3009 transferWithAuthorization message, parsed.
type Authorization struct {
	From, To    common.Address
	Value       *big.Int
	ValidAfter  *big.Int
	ValidBefore *big.Int
	Nonce       [32]byte
}

// Digest is the EIP-712 hash the payer signs: keccak256(0x1901 || domainSeparator || structHash).
func (t Terms) Digest(a Authorization) [32]byte {
	separator := crypto.Keccak256(
		domainTypeHash[:], crypto.Keccak256([]byte(t.Name)), crypto.Keccak256([]byte(t.Version)),
		math.U256Bytes(big.NewInt(t.ChainID)), common.LeftPadBytes(t.Asset[:], 32),
	)
	structHash := crypto.Keccak256(
		transferTypeHash[:], common.LeftPadBytes(a.From[:], 32), common.LeftPadBytes(a.To[:], 32),
		math.U256Bytes(a.Value), math.U256Bytes(a.ValidAfter), math.U256Bytes(a.ValidBefore), a.Nonce[:],
	)
	return crypto.Keccak256Hash([]byte{0x19, 0x01}, separator, structHash)
}

// Verified is a payment that passed every check that needs no database. Payer and Nonce are lower-case hex, the
// one form that is stored, so one signed payment cannot be accepted twice under two spellings. ValidAfter and
// ValidBefore are the authorization's bounds as decimal text, and Signature its lower-case hex: what the settle
// step needs to submit it.
type Verified struct {
	Payer       string
	Nonce       string
	Value       int64
	ValidAfter  string
	ValidBefore string
	Signature   string
}

// Verifier checks signed payments against the shop's terms.
type Verifier struct {
	Terms Terms
	Clock clock.Clock
}

// Verify runs the shop's checks in order (ADR 0017) and stops at the first that fails: scheme, chain, token,
// recipient, value, time window, signature. The three that judge the accepted block run before the authorization
// is parsed, so a payment for another scheme or chain gets its own code, not invalid_payload. The last check, that
// (payer, nonce) was never accepted, is the insert that records the payment (Store.Record), because only a unique
// index can make it hold under concurrent requests.
// price is the product's price in token base units. The error is a *Refusal.
func (v Verifier) Verify(header string, price int64) (Verified, error) {
	return v.verify(header, price, true)
}

// VerifyIgnoringWindow runs every check of Verify except the time window. It is for a payment the shop may have
// accepted before: the stored receipt must still be reachable after the window closed, but only by a payer who
// can prove the signature (the payer's address alone must not buy a receipt).
func (v Verifier) VerifyIgnoringWindow(header string, price int64) (Verified, error) {
	return v.verify(header, price, false)
}

func (v Verifier) verify(header string, price int64, checkWindow bool) (Verified, error) {
	p, err := decodePayment(header)
	if err != nil {
		return Verified{}, err
	}
	switch {
	case p.Accepted.Scheme != SchemeExact:
		return Verified{}, Refuse(CodeInvalidScheme)
	case p.Accepted.Network != v.Terms.Network():
		return Verified{}, Refuse(CodeInvalidNetwork)
	case !strings.EqualFold(p.Accepted.Asset, v.Terms.Asset.Hex()):
		return Verified{}, Refuse(CodeInvalidAsset)
	}
	a, err := parseAuthorization(p.Payload.Authorization)
	if err != nil {
		return Verified{}, err
	}
	switch {
	case a.To != v.Terms.PayTo:
		return Verified{}, Refuse(CodeRecipient)
	case !a.Value.IsInt64() || a.Value.Int64() != price:
		return Verified{}, Refuse(CodeValue)
	}
	if now := big.NewInt(v.Clock.Now().Unix()); checkWindow {
		switch {
		case now.Cmp(a.ValidAfter) <= 0:
			return Verified{}, Refuse(CodeValidAfter)
		case now.Cmp(a.ValidBefore) >= 0:
			return Verified{}, Refuse(CodeValidBefore)
		}
	}
	digest := v.Terms.Digest(a)
	if !signedBy(a.From, digest, p.Payload.Signature) {
		return Verified{}, Refuse(CodeSignature)
	}
	return Verified{
		Payer: strings.ToLower(a.From.Hex()), Nonce: "0x" + common.Bytes2Hex(a.Nonce[:]), Value: price,
		ValidAfter: a.ValidAfter.String(), ValidBefore: a.ValidBefore.String(), Signature: strings.ToLower(p.Payload.Signature),
	}, nil
}

func decodePayment(header string) (PaymentPayload, error) {
	var p PaymentPayload
	if header == "" || len(header) > maxHeaderBytes {
		return p, malformed(CodeInvalidPayload)
	}
	raw, err := base64.StdEncoding.DecodeString(header)
	if err != nil {
		return p, malformed(CodeInvalidPayload)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&p); err != nil || dec.More() {
		return p, malformed(CodeInvalidPayload)
	}
	if p.X402Version != Version {
		return p, malformed(CodeInvalidVersion)
	}
	return p, nil
}

func parseAuthorization(w wireAuthorization) (Authorization, error) {
	var a Authorization
	if !common.IsHexAddress(w.From) || !common.IsHexAddress(w.To) || !strings.HasPrefix(w.From, "0x") || !strings.HasPrefix(w.To, "0x") {
		return a, malformed(CodeInvalidPayload)
	}
	a.From, a.To = common.HexToAddress(w.From), common.HexToAddress(w.To)
	var ok1, ok2, ok3 bool
	a.Value, ok1 = decimal(w.Value)
	a.ValidAfter, ok2 = decimal(w.ValidAfter)
	a.ValidBefore, ok3 = decimal(w.ValidBefore)
	nonce, err := hexutil.Decode(w.Nonce)
	if !ok1 || !ok2 || !ok3 || err != nil || len(nonce) != 32 {
		return a, malformed(CodeInvalidPayload)
	}
	copy(a.Nonce[:], nonce)
	return a, nil
}

// decimal reads a run of digits that fits a uint256, the type the token signs.
func decimal(s string) (*big.Int, bool) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return nil, false
	}
	n, ok := new(big.Int).SetString(s, 10)
	return n, ok && n.BitLen() <= maxAuthorizationBits
}

// signedBy reports whether sig is a 65-byte signature (v 27 or 28, low s) of digest by from, the form the token's
// ecrecover accepts.
func signedBy(from common.Address, digest [32]byte, sig string) bool {
	raw, err := hexutil.Decode(sig)
	if err != nil || len(raw) != 65 || (raw[64] != 27 && raw[64] != 28) || from == (common.Address{}) {
		return false
	}
	if new(big.Int).SetBytes(raw[32:64]).Cmp(halfCurveOrder) > 0 {
		return false
	}
	raw[64] -= 27
	pub, err := crypto.SigToPub(digest[:], raw)
	return err == nil && crypto.PubkeyToAddress(*pub) == from
}
