package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/x402"
	"github.com/Dentsun/shop3/internal/x402/x402test"
)

var nftTerms = x402.Terms{
	ChainID: 31337, Asset: common.HexToAddress("0x5FbDB2315678afecb367f032d93F642f64180aa3"),
	PayTo: common.HexToAddress("0x90F79bf6EB2c4f870365E785982E1f101E93b906"), Name: "USDC", Version: "2",
}

const nftPath = "/v1/nfts/stamp-01/purchase" // sampleProducts prices stamp-01 at 1000000

type recorded struct {
	v         x402.Verified
	productID string
	deliverTo string
}

type fakeRecorder struct {
	mu    sync.Mutex
	calls []recorded
	err   error
}

func (f *fakeRecorder) Record(_ context.Context, v x402.Verified, productID, deliverTo string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, recorded{v, productID, deliverTo})
	return "pay_test", f.err
}

func testKey(label string) *ecdsa.PrivateKey {
	k, _ := crypto.ToECDSA(crypto.Keccak256([]byte(label)))
	return k
}

var nftNow = time.Unix(1_800_000_000, 0)

func nftRouter(rec *fakeRecorder) http.Handler {
	v := x402.Verifier{Terms: nftTerms, Clock: clock.NewFake(nftNow)}
	return NewRouter(&fakePinger{}, &fakeCatalog{products: sampleProducts()}, nil, nil, nil, nil, nil, NewNFTs(&fakeCatalog{products: sampleProducts()}, v, rec, "https://shop.test"))
}

// signed is a valid payment for stamp-01 that tests then break one field of.
func signed(t *testing.T, mutate func(*x402test.Payment)) string {
	t.Helper()
	p := x402test.Payment{Terms: nftTerms, To: nftTerms.PayTo, Value: 1_000_000, ValidBefore: nftNow.Unix() + 60, Nonce: [32]byte{1}}
	if mutate != nil {
		mutate(&p)
	}
	return x402test.Header(t, testKey("payer"), p)
}

func purchase(h http.Handler, path, body, paymentHeader string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if paymentHeader != "" {
		req.Header.Set(x402.HeaderSignature, paymentHeader)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeRequired(t *testing.T, rec *httptest.ResponseRecorder) x402.PaymentRequired {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(rec.Header().Get(x402.HeaderRequired))
	if err != nil {
		t.Fatalf("PAYMENT-REQUIRED is not base64: %v", err)
	}
	var pr x402.PaymentRequired
	if err := json.Unmarshal(raw, &pr); err != nil {
		t.Fatal(err)
	}
	return pr
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return body["error"]
}

func TestPurchase_UnpaidAnswers402WithTheTerms(t *testing.T) {
	rec := purchase(nftRouter(&fakeRecorder{}), nftPath, "", "")
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("got %d", rec.Code)
	}
	pr := decodeRequired(t, rec)
	if pr.X402Version != 2 || pr.Error != "payment_required" || pr.Resource.URL != "https://shop.test"+nftPath || len(pr.Accepts) != 1 {
		t.Fatalf("got %+v", pr)
	}
	o := pr.Accepts[0]
	if o.Scheme != "exact" || o.Network != "eip155:31337" || o.Amount != "1000000" || o.Asset != nftTerms.Asset.Hex() ||
		o.PayTo != nftTerms.PayTo.Hex() || o.Extra.Name != "USDC" || o.Extra.Version != "2" {
		t.Fatalf("got %+v", o)
	}
	if errorCode(t, rec) != "payment_required" {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestPurchase_OnlyAnActiveNFTIsForSale(t *testing.T) {
	for _, path := range []string{"/v1/nfts/tee-black-m/purchase", "/v1/nfts/no-such/purchase"} {
		rec := purchase(nftRouter(&fakeRecorder{}), path, "", signed(t, nil))
		if rec.Code != http.StatusNotFound || errorCode(t, rec) != "not_found" || rec.Header().Get(x402.HeaderRequired) != "" {
			t.Fatalf("%s: got %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestPurchase_AMalformedPaymentIs400AndRecordsNothing(t *testing.T) {
	rec := &fakeRecorder{}
	for _, h := range []string{"!!!", base64.StdEncoding.EncodeToString([]byte("{}"))} {
		got := purchase(nftRouter(rec), nftPath, "", h)
		if got.Code != http.StatusBadRequest || errorCode(t, got) == "" {
			t.Fatalf("got %d %s", got.Code, got.Body)
		}
	}
	if len(rec.calls) != 0 {
		t.Fatalf("recorded %d", len(rec.calls))
	}
}

// One test per check, each failing alone: the answer is a 402 that names the check in the header and the body.
func TestPurchase_AFailedCheckAnswers402AndRecordsNothing(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*x402test.Payment)
		code   string
	}{
		{"network", func(p *x402test.Payment) { p.Terms.ChainID = 1 }, "invalid_network"},
		{"recipient", func(p *x402test.Payment) { p.To = common.HexToAddress("0x01") }, "invalid_exact_evm_payload_recipient_mismatch"},
		{"value", func(p *x402test.Payment) { p.Value = 999_999 }, "invalid_exact_evm_payload_authorization_value_mismatch"},
		{"not yet valid", func(p *x402test.Payment) { p.ValidAfter = nftNow.Unix() }, "invalid_exact_evm_payload_authorization_valid_after"},
		{"expired", func(p *x402test.Payment) { p.ValidBefore = nftNow.Unix() }, "invalid_exact_evm_payload_authorization_valid_before"},
		{"signature", func(p *x402test.Payment) { p.Terms.Name = "Other" }, "invalid_exact_evm_payload_signature"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &fakeRecorder{}
			got := purchase(nftRouter(rec), nftPath, "", signed(t, c.mutate))
			if got.Code != http.StatusPaymentRequired || errorCode(t, got) != c.code || decodeRequired(t, got).Error != c.code {
				t.Fatalf("got %d %s", got.Code, got.Body)
			}
			if len(rec.calls) != 0 {
				t.Fatalf("a failed check recorded %d payments", len(rec.calls))
			}
		})
	}
}

// withAccepted rewrites one field of the signed header's accepted block, which x402test.Payment cannot set.
func withAccepted(t *testing.T, header, field, value string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(header)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["accepted"].(map[string]any)[field] = value
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(out)
}

func TestPurchase_AWrongSchemeOrAssetAnswers402AndRecordsNothing(t *testing.T) {
	for field, code := range map[string]string{"scheme": "invalid_scheme", "asset": "invalid_payment_requirements"} {
		rec := &fakeRecorder{}
		got := purchase(nftRouter(rec), nftPath, "", withAccepted(t, signed(t, nil), field, "0x01"))
		if got.Code != http.StatusPaymentRequired || errorCode(t, got) != code || decodeRequired(t, got).Error != code {
			t.Fatalf("%s: got %d %s", field, got.Code, got.Body)
		}
		if len(rec.calls) != 0 {
			t.Fatalf("%s: recorded %d payments", field, len(rec.calls))
		}
	}
}

func TestPurchase_ARepeatedPaymentIs402(t *testing.T) {
	rec := &fakeRecorder{err: x402.Refuse(x402.CodePaymentUsed)}
	got := purchase(nftRouter(rec), nftPath, "", signed(t, nil))
	if got.Code != http.StatusPaymentRequired || errorCode(t, got) != "payment_already_used" {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
}

func TestPurchase_AcceptedPaymentIsRecordedAndNotYetSettled(t *testing.T) {
	rec := &fakeRecorder{}
	got := purchase(nftRouter(rec), nftPath, "", signed(t, nil))
	if got.Code != http.StatusAccepted || got.Header().Get("PAYMENT-RESPONSE") != "" {
		t.Fatalf("got %d %v", got.Code, got.Header())
	}
	payer := strings.ToLower(crypto.PubkeyToAddress(testKey("payer").PublicKey).Hex())
	if len(rec.calls) != 1 || rec.calls[0].productID != "stamp-01" || rec.calls[0].deliverTo != payer || rec.calls[0].v.Payer != payer || rec.calls[0].v.Value != 1_000_000 {
		t.Fatalf("recorded %+v", rec.calls)
	}
	var body map[string]string
	_ = json.Unmarshal(got.Body.Bytes(), &body)
	if body["payment_id"] != "pay_test" || body["status"] != "pending" {
		t.Fatalf("body %s", got.Body)
	}
}

func TestPurchase_DeliverToReplacesThePayer(t *testing.T) {
	rec := &fakeRecorder{}
	got := purchase(nftRouter(rec), nftPath, `{"deliver_to":"0xABCDEF0123456789abcdef0123456789ABCDEF01"}`, signed(t, nil))
	if got.Code != http.StatusAccepted || rec.calls[0].deliverTo != "0xabcdef0123456789abcdef0123456789abcdef01" {
		t.Fatalf("got %d, recorded %+v", got.Code, rec.calls)
	}
}

func TestPurchase_ABadBodyIs400BeforeAnyPaymentIsRead(t *testing.T) {
	for name, body := range map[string]string{
		"not json":         "nope",
		"not an address":   `{"deliver_to":"0x12"}`,
		"zero address":     `{"deliver_to":"0x0000000000000000000000000000000000000000"}`,
		"no prefix":        `{"deliver_to":"abcdef0123456789abcdef0123456789abcdef01"}`,
		"unknown field":    `{"deliver":"0xabcdef0123456789abcdef0123456789abcdef01"}`,
		"trailing content": `{} {}`,
	} {
		rec := &fakeRecorder{}
		for _, h := range []string{"", signed(t, nil)} {
			got := purchase(nftRouter(rec), nftPath, body, h)
			if got.Code != http.StatusBadRequest || errorCode(t, got) != "invalid_request" || len(rec.calls) != 0 {
				t.Fatalf("%s: got %d %s", name, got.Code, got.Body)
			}
		}
	}
}

// P4: a signed payment is never logged, on the error path included.
func TestPurchase_NeverLogsThePayment(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)

	header := signed(t, nil)
	got := purchase(nftRouter(&fakeRecorder{err: errors.New("database is down")}), nftPath, "", header)
	if got.Code != http.StatusInternalServerError || errorCode(t, got) != "internal_error" || strings.Contains(got.Body.String(), "database") {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	if logs.Len() == 0 || strings.Contains(logs.String(), header) {
		t.Fatalf("log %q", logs.String())
	}
}
