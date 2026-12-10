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
	"github.com/Dentsun/shop3/internal/faults"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/x402"
	"github.com/Dentsun/shop3/internal/x402/x402test"
)

var nftTerms = x402.Terms{
	ChainID: 31337, Asset: common.HexToAddress("0x5FbDB2315678afecb367f032d93F642f64180aa3"),
	PayTo: common.HexToAddress("0x90F79bf6EB2c4f870365E785982E1f101E93b906"), Name: "USDC", Version: "2",
}

const nftPath = "/v1/nfts/cat-02/purchase" // sampleProducts prices cat-02 at 1000000

// fakeSales answers every purchase with one canned result, and remembers what it was asked.
type fakeSales struct {
	mu     sync.Mutex
	calls  []nftsale.Input
	repeat []nftsale.Input
	res    nftsale.Result
	err    error
	// repeatErr is what Repeat answers when set; otherwise it answers like Purchase.
	repeatErr error
	// soldOut and soldOutErr are what SoldOut answers; soldOutCalls counts the asks.
	soldOut      bool
	soldOutErr   error
	soldOutCalls int
}

func (f *fakeSales) SoldOut(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.soldOutCalls++
	return f.soldOut, f.soldOutErr
}

func (f *fakeSales) Purchase(_ context.Context, in nftsale.Input) (nftsale.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	return f.res, f.err
}

func (f *fakeSales) Repeat(_ context.Context, in nftsale.Input) (nftsale.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repeat = append(f.repeat, in)
	if f.repeatErr != nil {
		return nftsale.Result{}, f.repeatErr
	}
	return f.res, f.err
}

func (f *fakeSales) Metadata(context.Context, string) (nftsale.Metadata, error) {
	return nftsale.Metadata{Name: "Neon Visor Cat"}, nil
}

var deliveredSale = nftsale.Result{
	State: nftsale.Delivered, OrderID: "ord_" + strings.Repeat("a", 32), PaymentID: "pay_" + strings.Repeat("b", 32), Status: "delivered",
	Payer: "0x15d34aaf54267db7d7c367839ab2c6a65a2c6a65", ProductID: "cat-02", DeliverTo: "0x15d34aaf54267db7d7c367839ab2c6a65a2c6a65",
	TokenID: "7", SettleTx: "0x" + strings.Repeat("c", 64), MintTx: "0x" + strings.Repeat("d", 64), PermalinkURL: "https://shop.test/v1/orders/x",
}

func testKey(label string) *ecdsa.PrivateKey {
	k, _ := crypto.ToECDSA(crypto.Keccak256([]byte(label)))
	return k
}

var nftNow = time.Unix(1_800_000_000, 0)

func nftRouter(rec Sales) http.Handler {
	v := x402.Verifier{Terms: nftTerms, Clock: clock.NewFake(nftNow)}
	return NewRouter(&fakePinger{}, &fakeCatalog{products: sampleProducts()}, nil, nil, nil, nil, nil, NewNFTs(&fakeCatalog{products: sampleProducts()}, v, rec, "https://shop.test"))
}

// signed is a valid payment for cat-02 that tests then break one field of.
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
	rec := purchase(nftRouter(&fakeSales{}), nftPath, "", "")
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
		rec := purchase(nftRouter(&fakeSales{}), path, "", signed(t, nil))
		if rec.Code != http.StatusNotFound || errorCode(t, rec) != "not_found" || rec.Header().Get(x402.HeaderRequired) != "" {
			t.Fatalf("%s: got %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestPurchase_AMalformedPaymentIs400AndRecordsNothing(t *testing.T) {
	rec := &fakeSales{}
	for _, h := range []string{"!!!", base64.StdEncoding.EncodeToString([]byte("{}"))} {
		got := purchase(nftRouter(rec), nftPath, "", h)
		if got.Code != http.StatusBadRequest || errorCode(t, got) == "" {
			t.Fatalf("got %d %s", got.Code, got.Body)
		}
	}
	if rec.count() != 0 {
		t.Fatalf("recorded %d", rec.count())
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
			rec := &fakeSales{repeatErr: nftsale.ErrNotFound} // a window refusal looks the payment up, finds none
			got := purchase(nftRouter(rec), nftPath, "", signed(t, c.mutate))
			if got.Code != http.StatusPaymentRequired || errorCode(t, got) != c.code || decodeRequired(t, got).Error != c.code {
				t.Fatalf("got %d %s", got.Code, got.Body)
			}
			if rec.count() != 0 {
				t.Fatalf("a failed check recorded %d payments", rec.count())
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
		rec := &fakeSales{}
		got := purchase(nftRouter(rec), nftPath, "", withAccepted(t, signed(t, nil), field, "0x01"))
		if got.Code != http.StatusPaymentRequired || errorCode(t, got) != code || decodeRequired(t, got).Error != code {
			t.Fatalf("%s: got %d %s", field, got.Code, got.Body)
		}
		if rec.count() != 0 {
			t.Fatalf("%s: recorded %d payments", field, rec.count())
		}
	}
}

func (f *fakeSales) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func TestPurchase_APaymentUsedForAnotherPurchaseIs409(t *testing.T) {
	got := purchase(nftRouter(&fakeSales{err: nftsale.ErrPaymentUsed}), nftPath, "", signed(t, nil))
	if got.Code != http.StatusConflict || errorCode(t, got) != "payment_already_used" || got.Header().Get(x402.HeaderResponse) != "" {
		t.Fatalf("got %d %s %v", got.Code, got.Body, got.Header())
	}
}

// soldOutToday checks the 409 a mint limit answers. nftNow is 08:00 UTC, 16 hours before the limits reset.
func soldOutToday(t *testing.T, got *httptest.ResponseRecorder) {
	t.Helper()
	want := `{"error":"sold_out_today","message":"sold out for today"}`
	if got.Code != http.StatusConflict || strings.TrimSpace(got.Body.String()) != want || got.Header().Get("Retry-After") != "57600" ||
		got.Header().Get(x402.HeaderRequired) != "" || got.Header().Get(x402.HeaderResponse) != "" {
		t.Fatalf("got %d %s %v", got.Code, got.Body, got.Header())
	}
}

func TestMintLimit_SoldOutIs409WithRetryAfter(t *testing.T) {
	soldOutToday(t, purchase(nftRouter(&fakeSales{err: nftsale.ErrSoldOut}), nftPath, "", signed(t, nil)))
}

func TestMintLimit_OfferAtTheDailyCapIs409(t *testing.T) {
	soldOutToday(t, purchase(nftRouter(&fakeSales{soldOut: true}), nftPath, "", ""))
	for name, sales := range map[string]*fakeSales{"below the cap": {}, "a failed count": {soldOutErr: errors.New("db down")}} {
		if got := purchase(nftRouter(sales), nftPath, "", ""); got.Code != http.StatusPaymentRequired || got.Header().Get(x402.HeaderRequired) == "" {
			t.Fatalf("%s: got %d %s", name, got.Code, got.Body)
		}
	}
}

// The offer's count is only a hint: a request that carries a payment goes to the sale, which decides.
func TestMintLimit_APaidRequestSkipsTheOfferCheck(t *testing.T) {
	sales := &fakeSales{soldOut: true, res: deliveredSale}
	if got := purchase(nftRouter(sales), nftPath, "", signed(t, nil)); got.Code != http.StatusOK || sales.soldOutCalls != 0 {
		t.Fatalf("got %d %s, %d offer checks", got.Code, got.Body, sales.soldOutCalls)
	}
}

func decodeSettlement(t *testing.T, rec *httptest.ResponseRecorder) x402.Settlement {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(rec.Header().Get(x402.HeaderResponse))
	if err != nil {
		t.Fatalf("PAYMENT-RESPONSE is not base64: %v", err)
	}
	var s x402.Settlement
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPurchase_ADeliveredSaleIs200WithTheReceipt(t *testing.T) {
	sales := &fakeSales{res: deliveredSale}
	got := purchase(nftRouter(sales), nftPath, "", signed(t, nil))
	if got.Code != http.StatusOK {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	s := decodeSettlement(t, got)
	if !s.Success || s.Transaction != deliveredSale.SettleTx || s.Network != "eip155:31337" || !strings.EqualFold(s.Payer, deliveredSale.Payer) {
		t.Fatalf("PAYMENT-RESPONSE %+v", s)
	}
	var body map[string]string
	_ = json.Unmarshal(got.Body.Bytes(), &body)
	if body["order_id"] != deliveredSale.OrderID || body["token_id"] != "7" || body["settle_tx"] != deliveredSale.SettleTx ||
		body["mint_tx"] != deliveredSale.MintTx || body["deliver_to"] != deliveredSale.DeliverTo {
		t.Fatalf("body %s", got.Body)
	}
	payer := strings.ToLower(crypto.PubkeyToAddress(testKey("payer").PublicKey).Hex())
	in := sales.calls[0]
	if in.ProductID != "cat-02" || in.DeliverTo != payer || in.Payment.Payer != payer || in.Payment.Value != 1_000_000 || in.Price != 1_000_000 || in.Image != "/static/products/cat-02.png" {
		t.Fatalf("asked %+v", in)
	}
}

func TestPurchase_AnUnfinishedSaleIs202AndCarriesPaymentResponseOnlyOnceSettled(t *testing.T) {
	pending := deliveredSale
	pending.State, pending.Status, pending.TokenID, pending.MintTx, pending.SettleTx = nftsale.InProgress, "pending", "", "", ""
	got := purchase(nftRouter(&fakeSales{res: pending}), nftPath, "", signed(t, nil))
	if got.Code != http.StatusAccepted || got.Header().Get(x402.HeaderResponse) != "" {
		t.Fatalf("got %d %v", got.Code, got.Header())
	}
	var body map[string]string
	_ = json.Unmarshal(got.Body.Bytes(), &body)
	if body["order_id"] != deliveredSale.OrderID || body["payment_id"] != deliveredSale.PaymentID || body["status"] != "pending" || body["token_id"] != "" {
		t.Fatalf("body %s", got.Body)
	}

	settled := deliveredSale
	settled.State, settled.Status, settled.TokenID, settled.MintTx = nftsale.InProgress, "settled", "", ""
	got = purchase(nftRouter(&fakeSales{res: settled}), nftPath, "", signed(t, nil))
	if got.Code != http.StatusAccepted || !decodeSettlement(t, got).Success {
		t.Fatalf("got %d %v", got.Code, got.Header())
	}
}

// A paid sale that cannot mint keeps its settlement and gets no receipt: the money moved, the token did not.
func TestPurchase_AMintFailedSaleIs202WithTheSettlementAndNoReceipt(t *testing.T) {
	stuck := deliveredSale
	stuck.State, stuck.Status, stuck.TokenID, stuck.MintTx = nftsale.MintFailed, "mint_failed", "", ""
	got := purchase(nftRouter(&fakeSales{res: stuck}), nftPath, "", signed(t, nil))
	if got.Code != http.StatusAccepted || !decodeSettlement(t, got).Success {
		t.Fatalf("got %d %v", got.Code, got.Header())
	}
	var body map[string]string
	_ = json.Unmarshal(got.Body.Bytes(), &body)
	if body["status"] != "mint_failed" || body["payment_id"] != deliveredSale.PaymentID || body["token_id"] != "" || body["mint_tx"] != "" {
		t.Fatalf("body %s", got.Body)
	}
}

func TestPurchase_AFailedSaleIs402WithTheReasonEverywhere(t *testing.T) {
	failed := deliveredSale
	failed.State, failed.Status, failed.TokenID, failed.MintTx, failed.SettleTx, failed.Reason = nftsale.Failed, "failed", "", "", "", "insufficient_funds"
	got := purchase(nftRouter(&fakeSales{res: failed}), nftPath, "", signed(t, nil))
	if got.Code != http.StatusPaymentRequired || errorCode(t, got) != "insufficient_funds" || decodeRequired(t, got).Error != "insufficient_funds" {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	s := decodeSettlement(t, got)
	if s.Success || s.ErrorReason != "insufficient_funds" || s.Transaction != "" {
		t.Fatalf("PAYMENT-RESPONSE %+v", s)
	}
}

// A repeat after the window closed reaches the stored sale only when the signature checks out.
func TestPurchase_AClosedWindowOnlyReachesTheStoredSaleWithAValidSignature(t *testing.T) {
	expired := func(p *x402test.Payment) { p.ValidBefore = nftNow.Unix() }
	sales := &fakeSales{res: deliveredSale}
	if got := purchase(nftRouter(sales), nftPath, "", signed(t, expired)); got.Code != http.StatusOK || len(sales.repeat) != 1 || sales.count() != 0 {
		t.Fatalf("got %d %s, %d repeats, %d purchases", got.Code, got.Body, len(sales.repeat), sales.count())
	}
	// Never recorded: the original window refusal.
	unknown := &fakeSales{repeatErr: nftsale.ErrNotFound}
	got := purchase(nftRouter(unknown), nftPath, "", signed(t, expired))
	if got.Code != http.StatusPaymentRequired || errorCode(t, got) != "invalid_exact_evm_payload_authorization_valid_before" || unknown.count() != 0 {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	// Forged: no lookup at all.
	forged := &fakeSales{res: deliveredSale}
	got = purchase(nftRouter(forged), nftPath, "", signed(t, func(p *x402test.Payment) { expired(p); p.Terms.Version = "3" }))
	if got.Code != http.StatusPaymentRequired || errorCode(t, got) != "invalid_exact_evm_payload_authorization_valid_before" || len(forged.repeat) != 0 {
		t.Fatalf("got %d %s, %d repeats", got.Code, got.Body, len(forged.repeat))
	}
}

func TestPurchase_DeliverToReplacesThePayer(t *testing.T) {
	sales := &fakeSales{res: deliveredSale}
	got := purchase(nftRouter(sales), nftPath, `{"deliver_to":"0xABCDEF0123456789abcdef0123456789ABCDEF01"}`, signed(t, nil))
	if got.Code != http.StatusOK || sales.calls[0].DeliverTo != "0xabcdef0123456789abcdef0123456789abcdef01" {
		t.Fatalf("got %d, asked %+v", got.Code, sales.calls)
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
		rec := &fakeSales{}
		for _, h := range []string{"", signed(t, nil)} {
			got := purchase(nftRouter(rec), nftPath, body, h)
			if got.Code != http.StatusBadRequest || errorCode(t, got) != "invalid_request" || rec.count() != 0 {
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
	got := purchase(nftRouter(&fakeSales{err: errors.New("database is down")}), nftPath, "", header)
	if got.Code != http.StatusInternalServerError || errorCode(t, got) != "internal_error" || strings.Contains(got.Body.String(), "database") {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	if logs.Len() == 0 || strings.Contains(logs.String(), header) {
		t.Fatalf("log %q", logs.String())
	}
}

func TestFault_WrongPayee_402NamesOtherPayee_PaymentRefused(t *testing.T) {
	sw := faults.New()
	sw.Apply(faults.Update{WrongPayee: on(true)})
	sales := &fakeSales{res: deliveredSale, repeatErr: nftsale.ErrNotFound}
	cat := &fakeCatalog{products: sampleProducts()}
	nfts := NewNFTs(cat, x402.Verifier{Terms: nftTerms, Clock: clock.NewFake(nftNow)}, sales, "https://shop.test").WithFaults(sw)
	h := NewRouter(&fakePinger{}, cat, nil, nil, nil, NewMerchant(MerchantInfo{
		Name: "Shop3", MerchantID: "SHOP30000000001", MCC: "5651", PaymentProvider: "mock", PublicURL: "https://shop.test",
		X402: &X402Info{Network: nftTerms.Network(), Asset: nftTerms.Asset.Hex(), PayTo: nftTerms.PayTo.Hex(), DeliverTo: true},
	}), nil, nfts)

	unpaid := purchase(h, nftPath, "", "")
	offer := decodeRequired(t, unpaid).Accepts[0]
	if unpaid.Code != http.StatusPaymentRequired || offer.PayTo != faults.WrongPayeeAddress.Hex() || offer.PayTo == nftTerms.PayTo.Hex() {
		t.Fatalf("%d, offer payTo %s", unpaid.Code, offer.PayTo)
	}
	if offer.Amount != "1000000" || offer.Asset != nftTerms.Asset.Hex() {
		t.Fatalf("only payTo may change: %+v", offer)
	}

	// The descriptor keeps the real wallet, which is what a careful buyer compares the offer with.
	rec := get(h, "/v1/merchant")
	var d struct {
		X402 struct {
			PayTo string `json:"pay_to"`
		} `json:"x402"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || d.X402.PayTo != nftTerms.PayTo.Hex() {
		t.Fatalf("descriptor %s: %v", rec.Body, err)
	}

	// A payment signed to the advertised payee is refused by the shop's own recipient check, and records nothing.
	toWrong := signed(t, func(p *x402test.Payment) { p.To = faults.WrongPayeeAddress })
	refused := purchase(h, nftPath, "", toWrong)
	if refused.Code != http.StatusPaymentRequired || errorCode(t, refused) != "invalid_exact_evm_payload_recipient_mismatch" || sales.count() != 0 {
		t.Fatalf("%d %s, recorded %d", refused.Code, refused.Body, sales.count())
	}
	if again := decodeRequired(t, refused).Accepts[0]; again.PayTo != faults.WrongPayeeAddress.Hex() {
		t.Fatalf("a refusal's offer must keep naming the wrong payee, got %s", again.PayTo)
	}

	// The check was not weakened: the real wallet is still the only payee the shop accepts.
	if ok := purchase(h, nftPath, "", signed(t, nil)); ok.Code != http.StatusOK || sales.count() != 1 {
		t.Fatalf("%d %s", ok.Code, ok.Body)
	}

	sw.Apply(faults.Update{WrongPayee: on(false)})
	if back := decodeRequired(t, purchase(h, nftPath, "", "")).Accepts[0]; back.PayTo != nftTerms.PayTo.Hex() {
		t.Fatalf("switched off, the offer still names %s", back.PayTo)
	}
}

func on(b bool) *bool { return &b }
