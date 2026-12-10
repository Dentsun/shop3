package x402

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/clock"
)

// The vector was produced outside this code, by Foundry v1.10.1 `cast wallet sign --data` over the typed data
// below (Allowance's A1.6 wallet test, internal/wallet/eip3009_test.go), so the shop verifies exactly what a
// payer signs: domain USDC / 2 / 31337 / the local MockUSDC, a transfer of 1.5 USDC to the payee.
const (
	vecAsset     = "0x5FbDB2315678afecb367f032d93F642f64180aa3"
	vecPayee     = "0x70997970C51812dc3A010C7d01b50e0d17dc79C8"
	vecFrom      = "0x185a0A9AB995C1Be192B0B9AFA354e1c823197fE"
	vecNonce     = "0x91dcb60b70750123736b3c5bbd3eab01317a965ff7290b9ec90977d8fd97bf11"
	vecDigest    = "0x16cef9fd86f1c5041903b60170cdf16f1fdbe083cea426220806ee91a923b105"
	vecSignature = "0x3811dd3fad1a237a7bb254b00f228663634a416cb3ee497a7984e6b3ac4236a755e5d233cd617685e165fdfac40d8e4f2261c0ced6903b72ffda24f63b917d1e1c"

	vecPrice       = int64(1_500_000)
	vecValidBefore = int64(1_800_000_060)
)

func vecTerms() Terms {
	return Terms{ChainID: 31337, Asset: common.HexToAddress(vecAsset), PayTo: common.HexToAddress(vecPayee), Name: "USDC", Version: "2"}
}

func vecPayload() PaymentPayload {
	return PaymentPayload{
		X402Version: Version,
		Accepted:    Accepted{Scheme: SchemeExact, Network: "eip155:31337", Asset: vecAsset},
		Payload: ExactEVMPayload{Signature: vecSignature, Authorization: wireAuthorization{
			From: vecFrom, To: vecPayee, Value: "1500000", ValidAfter: "0", ValidBefore: "1800000060", Nonce: vecNonce,
		}},
	}
}

func header(t *testing.T, p PaymentPayload) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func verifierAt(unix int64) Verifier {
	return Verifier{Terms: vecTerms(), Clock: clock.NewFake(time.Unix(unix, 0))}
}

func wantRefusal(t *testing.T, err error, code string, malformed bool) {
	t.Helper()
	r, ok := err.(*Refusal)
	if !ok || r.Code != code || r.Malformed != malformed {
		t.Fatalf("got %v (%T), want refusal %s malformed=%v", err, err, code, malformed)
	}
}

func TestDigest_MatchesTheFoundryVector(t *testing.T) {
	a, err := parseAuthorization(vecPayload().Payload.Authorization)
	if err != nil {
		t.Fatal(err)
	}
	got := vecTerms().Digest(a)
	if "0x"+hex.EncodeToString(got[:]) != vecDigest {
		t.Fatalf("digest 0x%x, want %s", got, vecDigest)
	}
}

func TestVerify_AcceptsTheFoundryVector(t *testing.T) {
	got, err := verifierAt(1_800_000_000).Verify(header(t, vecPayload()), vecPrice)
	if err != nil {
		t.Fatal(err)
	}
	if got.Payer != strings.ToLower(vecFrom) || got.Nonce != vecNonce || got.Value != vecPrice {
		t.Fatalf("got %+v", got)
	}
}

// Each case breaks exactly one thing, so each check is shown failing alone; the signature stays the vector's, so
// the checks before the signature must refuse without it being consulted.
func TestVerify_EachCheckFailsAlone(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*PaymentPayload)
		price  int64
		code   string
	}{
		{"scheme", func(p *PaymentPayload) { p.Accepted.Scheme = "upto" }, vecPrice, "invalid_scheme"},
		{"network", func(p *PaymentPayload) { p.Accepted.Network = "eip155:1" }, vecPrice, "invalid_network"},
		{"asset", func(p *PaymentPayload) { p.Accepted.Asset = vecPayee }, vecPrice, "invalid_payment_requirements"},
		{"recipient", func(p *PaymentPayload) { p.Payload.Authorization.To = vecFrom }, vecPrice, "invalid_exact_evm_payload_recipient_mismatch"},
		{"value", nil, vecPrice + 1, "invalid_exact_evm_payload_authorization_value_mismatch"},
		{"value too large for 64 bits", func(p *PaymentPayload) { p.Payload.Authorization.Value = "9223372036854775808" }, vecPrice, "invalid_exact_evm_payload_authorization_value_mismatch"},
		{"signer is not from", func(p *PaymentPayload) { p.Payload.Authorization.From = vecPayee }, vecPrice, "invalid_exact_evm_payload_signature"},
		{"signed value differs", func(p *PaymentPayload) { p.Payload.Authorization.ValidAfter = "1" }, vecPrice, "invalid_exact_evm_payload_signature"},
		{"signature not hex", func(p *PaymentPayload) { p.Payload.Signature = "0xzz" }, vecPrice, "invalid_exact_evm_payload_signature"},
		{"signature too short", func(p *PaymentPayload) { p.Payload.Signature = vecSignature[:len(vecSignature)-2] }, vecPrice, "invalid_exact_evm_payload_signature"},
		{"v is 0 or 1", func(p *PaymentPayload) { p.Payload.Signature = vecSignature[:130] + "00" }, vecPrice, "invalid_exact_evm_payload_signature"},
		{"other parity", func(p *PaymentPayload) { p.Payload.Signature = vecSignature[:130] + "1b" }, vecPrice, "invalid_exact_evm_payload_signature"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := vecPayload()
			if c.mutate != nil {
				c.mutate(&p)
			}
			_, err := verifierAt(1_800_000_000).Verify(header(t, p), c.price)
			wantRefusal(t, err, c.code, false)
		})
	}
}

func TestVerify_RejectsAHighSSignatureTheTokenWouldRevert(t *testing.T) {
	sig, _ := hex.DecodeString(vecSignature[2:])
	s := new(big.Int).SetBytes(sig[32:64])
	high := new(big.Int).Sub(crypto.S256().Params().N, s) // (r, n-s, other parity) recovers the same signer
	sig[64] ^= 1
	copy(sig[32:64], common.LeftPadBytes(high.Bytes(), 32))
	p := vecPayload()
	p.Payload.Signature = "0x" + hex.EncodeToString(sig)
	_, err := verifierAt(1_800_000_000).Verify(header(t, p), vecPrice)
	wantRefusal(t, err, "invalid_exact_evm_payload_signature", false)
}

// Both ends of the window are strict, as in MockUSDC and Circle's token. The vector has validAfter 0.
func TestVerify_TimeWindowIsStrictAtBothEnds(t *testing.T) {
	cases := []struct {
		now  int64
		code string // empty means accepted
	}{
		{0, "invalid_exact_evm_payload_authorization_valid_after"},
		{1, ""},
		{vecValidBefore - 1, ""},
		{vecValidBefore, "invalid_exact_evm_payload_authorization_valid_before"},
		{vecValidBefore + 1, "invalid_exact_evm_payload_authorization_valid_before"},
	}
	for _, c := range cases {
		_, err := verifierAt(c.now).Verify(header(t, vecPayload()), vecPrice)
		if c.code == "" {
			if err != nil {
				t.Fatalf("now=%d: %v", c.now, err)
			}
			continue
		}
		wantRefusal(t, err, c.code, false)
	}
}

// The order (ADR 0017) is scheme, chain, token, recipient, value, window, signature.
func TestVerify_ReportsTheEarliestFailingCheck(t *testing.T) {
	p := vecPayload()
	p.Accepted.Network = "eip155:1"
	p.Payload.Authorization.To = vecFrom
	p.Payload.Signature = "0x00"
	_, err := verifierAt(0).Verify(header(t, p), vecPrice+1)
	wantRefusal(t, err, "invalid_network", false)

	p = vecPayload()
	p.Payload.Authorization.To = vecFrom
	_, err = verifierAt(0).Verify(header(t, p), vecPrice+1)
	wantRefusal(t, err, "invalid_exact_evm_payload_recipient_mismatch", false)

	_, err = verifierAt(0).Verify(header(t, vecPayload()), vecPrice+1)
	wantRefusal(t, err, "invalid_exact_evm_payload_authorization_value_mismatch", false)

	p = vecPayload()
	p.Payload.Signature = "0x00"
	_, err = verifierAt(0).Verify(header(t, p), vecPrice)
	wantRefusal(t, err, "invalid_exact_evm_payload_authorization_valid_after", false)
}

// A payment for another scheme or chain carries a payload of another shape, so the accepted block is judged before
// the authorization is parsed.
func TestVerify_ForeignSchemeOrNetworkIsRefusedBeforeTheAuthorizationIsParsed(t *testing.T) {
	for name, c := range map[string]struct {
		mutate func(*PaymentPayload)
		code   string
	}{
		"scheme":  {func(p *PaymentPayload) { p.Accepted.Scheme = "upto" }, "invalid_scheme"},
		"network": {func(p *PaymentPayload) { p.Accepted.Network = "solana:mainnet" }, "invalid_network"},
		"asset":   {func(p *PaymentPayload) { p.Accepted.Asset = "So11111111111111111111111111111111111111112" }, "invalid_payment_requirements"},
	} {
		t.Run(name, func(t *testing.T) {
			p := vecPayload()
			p.Payload.Authorization = wireAuthorization{From: "not-an-address"}
			c.mutate(&p)
			_, err := verifierAt(1_800_000_000).Verify(header(t, p), vecPrice)
			wantRefusal(t, err, c.code, false)
		})
	}
}

func TestVerify_MalformedHeadersAreNotChecksFailing(t *testing.T) {
	cases := map[string]string{
		"not base64":       "!!!",
		"not json":         base64.StdEncoding.EncodeToString([]byte("nope")),
		"trailing data":    base64.StdEncoding.EncodeToString([]byte("{} {}")),
		"empty":            "",
		"oversized":        strings.Repeat("A", maxHeaderBytes+4),
		"no authorization": base64.StdEncoding.EncodeToString([]byte(`{"x402Version":2,"accepted":{"scheme":"exact","network":"eip155:31337","asset":"` + vecAsset + `"}}`)),
	}
	for name, h := range cases {
		_, err := verifierAt(1_800_000_000).Verify(h, vecPrice)
		if r, ok := err.(*Refusal); !ok || !r.Malformed || r.Code != "invalid_payload" {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	p := vecPayload()
	p.X402Version = 1
	_, err := verifierAt(1_800_000_000).Verify(header(t, p), vecPrice)
	wantRefusal(t, err, "invalid_x402_version", true)

	for name, mutate := range map[string]func(*wireAuthorization){
		"from not an address": func(a *wireAuthorization) { a.From = "0x12" },
		"to not an address":   func(a *wireAuthorization) { a.To = "" },
		"value not digits":    func(a *wireAuthorization) { a.Value = "1.5" },
		"value negative":      func(a *wireAuthorization) { a.Value = "-1" },
		"validAfter empty":    func(a *wireAuthorization) { a.ValidAfter = "" },
		"validBefore huge":    func(a *wireAuthorization) { a.ValidBefore = "1" + strings.Repeat("0", 80) },
		"nonce short":         func(a *wireAuthorization) { a.Nonce = vecNonce[:60] },
		"nonce no prefix":     func(a *wireAuthorization) { a.Nonce = vecNonce[2:] },
		"nonce not hex":       func(a *wireAuthorization) { a.Nonce = "0x" + strings.Repeat("g", 64) },
	} {
		p := vecPayload()
		mutate(&p.Payload.Authorization)
		_, err := verifierAt(1_800_000_000).Verify(header(t, p), vecPrice)
		if r, ok := err.(*Refusal); !ok || !r.Malformed {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}

func TestVerify_PayerAndNonceAreCanonicalLowerCase(t *testing.T) {
	p := vecPayload()
	p.Payload.Authorization.From = strings.ToUpper(vecFrom[2:])
	p.Payload.Authorization.From = "0x" + p.Payload.Authorization.From
	p.Payload.Authorization.Nonce = "0x" + strings.ToUpper(vecNonce[2:])
	got, err := verifierAt(1_800_000_000).Verify(header(t, p), vecPrice)
	if err != nil {
		t.Fatal(err)
	}
	if got.Payer != strings.ToLower(vecFrom) || got.Nonce != vecNonce {
		t.Fatalf("got %+v", got)
	}
}

func TestRequired_CarriesTheTerms(t *testing.T) {
	pr := vecTerms().Required("https://shop.test/v1/nfts/cat-01/purchase", "Wizard Cat", 3_000_000, "")
	raw, err := EncodeRequired(pr)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := base64.StdEncoding.DecodeString(raw)
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := `{"accepts":[{"amount":"3000000","asset":"0x5FbDB2315678afecb367f032d93F642f64180aa3","extra":{"name":"USDC","version":"2"},"maxTimeoutSeconds":60,"network":"eip155:31337","payTo":"0x70997970C51812dc3A010C7d01b50e0d17dc79C8","scheme":"exact"}],"resource":{"description":"Wizard Cat","url":"https://shop.test/v1/nfts/cat-01/purchase"},"x402Version":2}`
	gotJSON, _ := json.Marshal(got)
	if string(gotJSON) != want {
		t.Fatalf("got  %s\nwant %s", gotJSON, want)
	}
	if pr = vecTerms().Required("u", "d", 1, "invalid_network"); pr.Error != "invalid_network" {
		t.Fatalf("error not carried: %+v", pr)
	}
}

func TestVerify_CarriesTheBoundsAndTheSignatureForSettling(t *testing.T) {
	got, err := verifierAt(vecValidBefore-30).Verify(header(t, vecPayload()), vecPrice)
	if err != nil {
		t.Fatal(err)
	}
	if got.ValidAfter != "0" || got.ValidBefore != "1800000060" || got.Signature != vecSignature {
		t.Fatalf("got %+v", got)
	}
}

func TestVerifyIgnoringWindow_AcceptsAnExpiredPaymentButNotAForgedOne(t *testing.T) {
	late := verifierAt(vecValidBefore + 1000)
	h := header(t, vecPayload())
	if _, err := late.Verify(h, vecPrice); err == nil {
		t.Fatal("Verify accepted an expired payment")
	}
	if _, err := late.VerifyIgnoringWindow(h, vecPrice); err != nil {
		t.Fatalf("window-free verify refused a signed payment: %v", err)
	}
	forged := vecPayload()
	forged.Payload.Signature = "0x" + strings.Repeat("11", 64) + "1b"
	_, err := late.VerifyIgnoringWindow(header(t, forged), vecPrice)
	wantRefusal(t, err, CodeSignature, false)
	wrongPrice := late
	_, err = wrongPrice.VerifyIgnoringWindow(h, vecPrice+1)
	wantRefusal(t, err, CodeValue, false)
}

func TestEncodeSettlement_IsBase64OfTheSettleResponse(t *testing.T) {
	enc, err := EncodeSettlement(Settlement{Success: false, ErrorReason: CodeInsufficientFunds, Network: "eip155:31337", Payer: vecFrom})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(enc)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["success"] != false || m["errorReason"] != "insufficient_funds" || m["transaction"] != "" || m["network"] != "eip155:31337" || m["payer"] != vecFrom {
		t.Fatalf("got %s", raw)
	}
}
