//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/nftsale/chaintest"
	"github.com/Dentsun/shop3/internal/x402"
	"github.com/Dentsun/shop3/internal/x402/x402test"
)

// nftShop is the NFT routes on a real database and a fake chain, wired as main does.
type nftShop struct {
	router http.Handler
	pool   *pgxpool.Pool
	chain  *chaintest.Fake
	clock  *clock.Fake
	svc    *nftsale.Service
}

func nftProducts() *fakeCatalog {
	return &fakeCatalog{products: append(sampleProducts(),
		catalog.Product{ID: "cat-03", Kind: catalog.KindNFT, Name: "Arcade Cat", Description: "More.", PriceBase: i64(1_000_000)})}
}

// newNFTShop uses a 4-connection pool, so a request that held a connection across a wait would deadlock the
// concurrent tests.
func newNFTShop(t *testing.T, budget time.Duration) *nftShop {
	t.Helper()
	return newLimitedNFTShop(t, budget, 0, 0)
}

// newLimitedNFTShop is newNFTShop with the mint limits set; zero is no cap.
func newLimitedNFTShop(t *testing.T, budget time.Duration, perPayer, perDay int) *nftShop {
	t.Helper()
	s := &nftShop{pool: dbtest.NewWithMaxConns(t, 4), chain: chaintest.New(), clock: clock.NewFake(nftNow)}
	cat := nftProducts()
	s.svc = nftsale.NewService(s.pool, s.clock, s.chain, cat, nftsale.Config{
		PublicURL: "https://shop.test", PayTo: nftTerms.PayTo, SettleBudget: budget, LimitPerPayer: perPayer, LimitPerDay: perDay,
	})
	s.router = NewRouter(s.pool, cat, nil, nil, nil, nil, nil, NewNFTs(cat, x402.Verifier{Terms: nftTerms, Clock: s.clock}, s.svc, "https://shop.test"))
	return s
}

func (s *nftShop) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (s *nftShop) payments(t *testing.T) int { return s.count(t, "payments where rail = 'x402'") }

func receipt(t *testing.T, rec *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var m map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return m
}

func TestPurchase_Integration_EachFailedCheckRecordsNothing(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	for name, mutate := range map[string]func(*x402test.Payment){
		"network":     func(p *x402test.Payment) { p.Terms.ChainID = 1 },
		"recipient":   func(p *x402test.Payment) { p.To = nftTerms.Asset },
		"value":       func(p *x402test.Payment) { p.Value++ },
		"valid_after": func(p *x402test.Payment) { p.ValidAfter = nftNow.Unix() },
		"expired":     func(p *x402test.Payment) { p.ValidBefore = nftNow.Unix() },
		"signature":   func(p *x402test.Payment) { p.Terms.Version = "3" },
	} {
		if got := purchase(s.router, nftPath, "", signed(t, mutate)); got.Code != http.StatusPaymentRequired {
			t.Fatalf("%s: got %d %s", name, got.Code, got.Body)
		}
	}
	for _, field := range []string{"scheme", "asset"} {
		if got := purchase(s.router, nftPath, "", withAccepted(t, signed(t, nil), field, "0x01")); got.Code != http.StatusPaymentRequired {
			t.Fatalf("%s: got %d %s", field, got.Code, got.Body)
		}
	}
	if got := purchase(s.router, nftPath, "", "!!!"); got.Code != http.StatusBadRequest {
		t.Fatalf("malformed: got %d", got.Code)
	}
	if s.payments(t) != 0 || s.count(t, "orders") != 0 || s.chain.SettleCalls() != 0 {
		t.Fatal("failed checks recorded or sent something")
	}
}

func TestPurchase_ReceiptShape(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	got := purchase(s.router, nftPath, "", signed(t, nil))
	if got.Code != http.StatusOK {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	payer := crypto.PubkeyToAddress(testKey("payer").PublicKey)
	body := receipt(t, got)
	settlement := decodeSettlement(t, got)
	if !settlement.Success || settlement.Network != "eip155:31337" || !strings.EqualFold(settlement.Payer, payer.Hex()) || settlement.Transaction != body["settle_tx"] {
		t.Fatalf("PAYMENT-RESPONSE %+v", settlement)
	}
	if !strings.HasPrefix(body["order_id"], "ord_") || body["token_id"] != "1" || len(body["settle_tx"]) != 66 || len(body["mint_tx"]) != 66 ||
		body["deliver_to"] != strings.ToLower(payer.Hex()) || body["status"] != "delivered" || body["permalink_url"] != "https://shop.test/v1/orders/"+body["order_id"] {
		t.Fatalf("body %s", got.Body)
	}
}

func TestPurchase_DeliverToGetsTheToken(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	got := purchase(s.router, nftPath, `{"deliver_to":"0xABCDEF0123456789abcdef0123456789ABCDEF01"}`, signed(t, nil))
	if got.Code != http.StatusOK || s.chain.OwnerOf("1") != common.HexToAddress("0xabcdef0123456789abcdef0123456789abcdef01") {
		t.Fatalf("got %d %s, token went to %s", got.Code, got.Body, s.chain.OwnerOf("1"))
	}
}

func TestPurchase_P2_TwentyConcurrentCopiesMakeOneToken(t *testing.T) {
	s := newNFTShop(t, 10*time.Second)
	header := signed(t, nil)
	replies := make([]*httptest.ResponseRecorder, 20)
	dbtest.Concurrently(len(replies), func(i int) { replies[i] = purchase(s.router, nftPath, "", header) })
	for i, r := range replies {
		if r.Code != http.StatusOK || r.Body.String() != replies[0].Body.String() || r.Header().Get(x402.HeaderResponse) != replies[0].Header().Get(x402.HeaderResponse) {
			t.Fatalf("reply %d: %d %s", i, r.Code, r.Body)
		}
	}
	if s.payments(t) != 1 || s.count(t, "orders") != 1 || s.chain.SettleCalls() != 1 || s.chain.MintCalls() != 1 || s.chain.Tokens() != 1 {
		t.Fatalf("%d payments, %d orders, %d settles, %d mints", s.payments(t), s.count(t, "orders"), s.chain.SettleCalls(), s.chain.MintCalls())
	}
}

// A payer's address and the nonce may be spelled in upper or lower case; one signed payment is still one payment.
func TestPurchase_SpellingDoesNotMakeANewPayment(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	header := signed(t, nil)
	raw, _ := base64.StdEncoding.DecodeString(header)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	auth := m["payload"].(map[string]any)["authorization"].(map[string]any)
	auth["from"] = "0x" + strings.ToUpper(strings.TrimPrefix(auth["from"].(string), "0x"))
	auth["nonce"] = "0x" + strings.ToUpper(strings.TrimPrefix(auth["nonce"].(string), "0x"))
	respelled, _ := json.Marshal(m)

	first := purchase(s.router, nftPath, "", header)
	got := purchase(s.router, nftPath, "", base64.StdEncoding.EncodeToString(respelled))
	if got.Code != http.StatusOK || got.Body.String() != first.Body.String() || s.payments(t) != 1 || s.chain.Tokens() != 1 || s.chain.SettleCalls() != 1 {
		t.Fatalf("got %d %s, %d payments, %d tokens, %d settles", got.Code, got.Body, s.payments(t), s.chain.Tokens(), s.chain.SettleCalls())
	}
}

func TestPurchase_DifferentNoncesAreDifferentPurchases(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	for i := byte(1); i <= 3; i++ {
		if got := purchase(s.router, nftPath, "", signed(t, func(p *x402test.Payment) { p.Nonce = [32]byte{i} })); got.Code != http.StatusOK {
			t.Fatalf("nonce %d: got %d %s", i, got.Code, got.Body)
		}
	}
	if s.payments(t) != 3 || s.chain.Tokens() != 3 {
		t.Fatalf("%d payments, %d tokens, want 3 and 3", s.payments(t), s.chain.Tokens())
	}
}

func TestPurchase_B3_RepeatReturnsStoredReceipt(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	header := signed(t, nil)
	first := purchase(s.router, nftPath, "", header)
	again := purchase(s.router, nftPath, "", header)
	if first.Code != http.StatusOK || again.Code != http.StatusOK || again.Body.String() != first.Body.String() ||
		again.Header().Get(x402.HeaderResponse) != first.Header().Get(x402.HeaderResponse) {
		t.Fatalf("first %d %s, repeat %d %s", first.Code, first.Body, again.Code, again.Body)
	}
	if s.chain.SettleCalls() != 1 || s.chain.MintCalls() != 1 {
		t.Fatal("a repeat sent a transaction")
	}
}

func TestPurchase_B3_RepeatAfterWindowClosedReturnsReceipt(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	header := signed(t, nil)
	first := purchase(s.router, nftPath, "", header)
	s.clock.Advance(time.Hour)
	again := purchase(s.router, nftPath, "", header)
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Fatalf("repeat after the window: %d %s", again.Code, again.Body)
	}
	// A payment the shop never accepted still gets the window refusal.
	fresh := purchase(s.router, nftPath, "", signed(t, func(p *x402test.Payment) { p.ValidBefore = nftNow.Unix() + 60; p.Nonce = [32]byte{9} }))
	if fresh.Code != http.StatusPaymentRequired || errorCode(t, fresh) != "invalid_exact_evm_payload_authorization_valid_before" {
		t.Fatalf("an unrecorded expired payment: %d %s", fresh.Code, fresh.Body)
	}
}

func TestPurchase_B3_SamePaymentOtherProductIs409(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	header := signed(t, nil)
	purchase(s.router, nftPath, "", header)
	got := purchase(s.router, "/v1/nfts/cat-03/purchase", "", header)
	if got.Code != http.StatusConflict || errorCode(t, got) != "payment_already_used" || strings.Contains(got.Body.String(), "cat-02") || got.Header().Get(x402.HeaderResponse) != "" {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	if s.chain.Tokens() != 1 {
		t.Fatalf("%d tokens", s.chain.Tokens())
	}
}

func TestPurchase_B3_SamePaymentOtherDeliverToIs409(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	header := signed(t, nil)
	purchase(s.router, nftPath, "", header)
	got := purchase(s.router, nftPath, `{"deliver_to":"0xabcdef0123456789abcdef0123456789abcdef01"}`, header)
	if got.Code != http.StatusConflict || s.chain.Tokens() != 1 {
		t.Fatalf("got %d %s, %d tokens", got.Code, got.Body, s.chain.Tokens())
	}
}

func TestPurchase_B3_OmittedBodyEqualsExplicitPayerAddress(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	header := signed(t, nil)
	first := purchase(s.router, nftPath, "", header)
	payer := crypto.PubkeyToAddress(testKey("payer").PublicKey).Hex()
	for _, spelling := range []string{payer, strings.ToLower(payer), "0x" + strings.ToUpper(payer[2:])} {
		again := purchase(s.router, nftPath, `{"deliver_to":"`+spelling+`"}`, header)
		if again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
			t.Fatalf("explicit %s: %d %s", spelling, again.Code, again.Body)
		}
	}
	if s.chain.Tokens() != 1 {
		t.Fatalf("%d tokens", s.chain.Tokens())
	}
}

// Right payer and nonce, wrong signature: no receipt, in or out of the window.
func TestPurchase_ForgedRepeatGetsNoReceipt(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	purchase(s.router, nftPath, "", signed(t, nil))
	forged := signed(t, func(p *x402test.Payment) { p.Terms.Version = "3" })
	got := purchase(s.router, nftPath, "", forged)
	if got.Code != http.StatusPaymentRequired || errorCode(t, got) != "invalid_exact_evm_payload_signature" || got.Header().Get(x402.HeaderResponse) != "" {
		t.Fatalf("forged in the window: %d %s", got.Code, got.Body)
	}
	s.clock.Advance(time.Hour)
	got = purchase(s.router, nftPath, "", forged)
	if got.Code != http.StatusPaymentRequired || got.Header().Get(x402.HeaderResponse) != "" || strings.Contains(got.Body.String(), "token_id") {
		t.Fatalf("forged after the window: %d %s", got.Code, got.Body)
	}
}

func TestPurchase_MintTimeoutIs202WithPaymentResponse(t *testing.T) {
	s := newNFTShop(t, 300*time.Millisecond)
	s.chain.OnMint = func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() }
	got := purchase(s.router, nftPath, "", signed(t, nil))
	body := receipt(t, got)
	if got.Code != http.StatusAccepted || !decodeSettlement(t, got).Success || body["status"] != "settled" || body["token_id"] != "" || body["order_id"] == "" || body["permalink_url"] == "" {
		t.Fatalf("got %d %s %v", got.Code, got.Body, got.Header())
	}
}

func TestPurchase_SettleNotConfirmedIs202NoPaymentResponse(t *testing.T) {
	s := newNFTShop(t, 300*time.Millisecond)
	s.chain.OnSettle = func(ctx context.Context, _ int, _ nftsale.SettleRequest) error { <-ctx.Done(); return ctx.Err() }
	got := purchase(s.router, nftPath, "", signed(t, nil))
	if got.Code != http.StatusAccepted || got.Header().Get(x402.HeaderResponse) != "" || receipt(t, got)["status"] != "pending" {
		t.Fatalf("got %d %s %v", got.Code, got.Body, got.Header())
	}
}

func TestPurchase_SettleRevertFailsPaymentAndCancelsOrder(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	s.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeInsufficientFunds}
	header := signed(t, nil)
	got := purchase(s.router, nftPath, "", header)
	if got.Code != http.StatusPaymentRequired || errorCode(t, got) != "insufficient_funds" || decodeRequired(t, got).Error != "insufficient_funds" {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	if st := decodeSettlement(t, got); st.Success || st.ErrorReason != "insufficient_funds" {
		t.Fatalf("PAYMENT-RESPONSE %+v", st)
	}
	var status, order string
	var hasSig bool
	if err := s.pool.QueryRow(context.Background(), `select p.status, o.status, p.signature is not null from payments p join orders o on o.id = p.order_id`).Scan(&status, &order, &hasSig); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || order != "canceled" || hasSig {
		t.Fatalf("payment %s, order %s, signature kept %v", status, order, hasSig)
	}

}

func TestPurchase_RepeatOfFailedPaymentIs402SameReason(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	s.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeInsufficientFunds}
	header := signed(t, nil)
	first := purchase(s.router, nftPath, "", header)
	s.chain.SettleRevert = nil // the payer is funded now, but the stored failure stands
	again := purchase(s.router, nftPath, "", header)
	if again.Code != http.StatusPaymentRequired || errorCode(t, again) != "insufficient_funds" || again.Body.String() != first.Body.String() ||
		again.Header().Get(x402.HeaderResponse) != first.Header().Get(x402.HeaderResponse) || s.chain.SettleCalls() != 1 || s.chain.Tokens() != 0 {
		t.Fatalf("repeat: %d %s, %d settles", again.Code, again.Body, s.chain.SettleCalls())
	}
}

func TestNFTOrder_GetShowsTokenAndHashes(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	body := receipt(t, purchase(s.router, nftPath, "", signed(t, nil)))
	sh := newShopOn(t, s.pool, shopOptions{adminKey: testAdminKey})
	var order map[string]any
	getJSON(t, sh, "/v1/orders/"+body["order_id"], 200, &order)
	for _, absent := range []string{"checkout_session_id", "total_minor", "currency"} {
		if _, ok := order[absent]; ok {
			t.Errorf("an NFT order has %s: %v", absent, order)
		}
	}
	items, _ := order["items"].([]any)
	if order["kind"] != "nft" || order["status"] != "delivered" || order["total_base"] != float64(1_000_000) || order["token_id"] != "1" ||
		order["settle_tx"] != body["settle_tx"] || order["mint_tx"] != body["mint_tx"] || order["deliver_to"] != body["deliver_to"] || len(items) != 1 {
		t.Fatalf("order %v", order)
	}
	if it, _ := items[0].(map[string]any); it["unit_amount_base"] != float64(1_000_000) || it["product_id"] != "cat-02" || it["unit_amount_minor"] != nil {
		t.Fatalf("item %v", items[0])
	}
}

func TestShip_NFTOrder_409(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	orderID := receipt(t, purchase(s.router, nftPath, "", signed(t, nil)))["order_id"]
	sh := newShopOn(t, s.pool, shopOptions{adminKey: testAdminKey})
	status, body := sh.ship(orderID, "ship-nft", admin...)
	if status != http.StatusConflict || !strings.Contains(body, `"error":"wrong_state"`) || sh.acq.captures.Load() != 0 {
		t.Fatalf("ship: %d %s, %d captures", status, body, sh.acq.captures.Load())
	}
}

func TestRefund_NFTOrder_409(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	orderID := receipt(t, purchase(s.router, nftPath, "", signed(t, nil)))["order_id"]
	sh := newShopOn(t, s.pool, shopOptions{adminKey: testAdminKey})
	status, body := sh.refund(orderID, "refund-nft", admin...)
	if status != http.StatusConflict || !strings.Contains(body, `"error":"wrong_state"`) || sh.acq.reverses.Load()+sh.acq.refunds.Load() != 0 {
		t.Fatalf("refund: %d %s, %d reversals, %d refunds", status, body, sh.acq.reverses.Load(), sh.acq.refunds.Load())
	}
	if sh.countWhere("orders", "id = $1 and status = 'delivered'", orderID) != 1 {
		t.Fatal("the refused refund changed the NFT order")
	}
}

func TestMetadata_PointsAtTheCatsPictureFromTheChain(t *testing.T) {
	s := newNFTShop(t, 5*time.Second)
	body := receipt(t, purchase(s.router, nftPath, "", signed(t, nil)))
	got := get(s.router, "/v1/nfts/metadata/"+body["token_id"])
	var m nftsale.Metadata
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &m) != nil || m.Name != "Neon Visor Cat" || m.Image != "https://shop.test/static/products/cat-02.png" {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	for _, id := range []string{"999", "0", "abc", "-1"} {
		if got := get(s.router, "/v1/nfts/metadata/"+id); got.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", id, got.Code)
		}
	}
}

// P4: the signature, the header and the key never reach a log, on success, failure or 202.
func TestPurchase_P4_NoSignatureInLogs(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	run := func(name string, nonce byte, s *nftShop) {
		header := signed(t, func(p *x402test.Payment) { p.Nonce = [32]byte{nonce} })
		purchase(s.router, nftPath, "", header)
		raw, _ := base64.StdEncoding.DecodeString(header)
		var m struct{ Payload struct{ Signature string } }
		_ = json.Unmarshal(raw, &m)
		if strings.Contains(logs.String(), header) || strings.Contains(logs.String(), m.Payload.Signature[2:]) {
			t.Fatalf("%s: the payment reached the log: %s", name, logs.String())
		}
	}
	run("success", 1, newNFTShop(t, 5*time.Second))
	failing := newNFTShop(t, 5*time.Second)
	failing.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeInsufficientFunds}
	run("failure", 2, failing)
	slow := newNFTShop(t, 300*time.Millisecond)
	slow.chain.OnMint = func(context.Context, int) error { return context.DeadlineExceeded }
	run("202", 3, slow)
}

// At a cap of one sale a day, twenty copies of the first payment all get its receipt, a new payment and the offer
// get 409 sold_out_today, and the first payment still gets its receipt after its window closed.
func TestMintLimit_HTTP_RepeatsAndCopiesAtTheCapGetTheReceipt(t *testing.T) {
	s := newLimitedNFTShop(t, 10*time.Second, 3, 1)
	header := signed(t, nil)
	replies := make([]*httptest.ResponseRecorder, 20)
	dbtest.Concurrently(len(replies), func(i int) { replies[i] = purchase(s.router, nftPath, "", header) })
	for i, r := range replies {
		if r.Code != http.StatusOK || r.Body.String() != replies[0].Body.String() {
			t.Fatalf("copy %d: %d %s", i, r.Code, r.Body)
		}
	}
	soldOutToday(t, purchase(s.router, nftPath, "", signed(t, func(p *x402test.Payment) { p.Nonce = [32]byte{2} })))
	soldOutToday(t, purchase(s.router, nftPath, "", ""))
	s.clock.Advance(time.Hour)
	if again := purchase(s.router, nftPath, "", header); again.Code != http.StatusOK || again.Body.String() != replies[0].Body.String() {
		t.Fatalf("repeat after the window: %d %s", again.Code, again.Body)
	}
	if s.payments(t) != 1 || s.count(t, "orders") != 1 || s.chain.SettleCalls() != 1 || s.chain.Tokens() != 1 {
		t.Fatalf("%d payments, %d orders, %d settles, %d tokens", s.payments(t), s.count(t, "orders"), s.chain.SettleCalls(), s.chain.Tokens())
	}
}
