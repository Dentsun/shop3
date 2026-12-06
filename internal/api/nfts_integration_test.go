//go:build integration

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/x402"
	"github.com/Dentsun/shop3/internal/x402/x402test"
)

func nftStack(t *testing.T) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.New(t)
	clk := clock.NewFake(nftNow)
	v := x402.Verifier{Terms: nftTerms, Clock: clk}
	cat := &fakeCatalog{products: sampleProducts()}
	return NewRouter(pool, cat, nil, nil, nil, nil, nil, NewNFTs(cat, v, x402.NewStore(pool, clk), "https://shop.test")), pool
}

func countPayments(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from payments where rail = 'x402'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPurchase_Integration_EachFailedCheckRecordsNothing(t *testing.T) {
	router, pool := nftStack(t)
	for name, mutate := range map[string]func(*x402test.Payment){
		"network":     func(p *x402test.Payment) { p.Terms.ChainID = 1 },
		"recipient":   func(p *x402test.Payment) { p.To = nftTerms.Asset },
		"value":       func(p *x402test.Payment) { p.Value++ },
		"valid_after": func(p *x402test.Payment) { p.ValidAfter = nftNow.Unix() },
		"expired":     func(p *x402test.Payment) { p.ValidBefore = nftNow.Unix() },
		"signature":   func(p *x402test.Payment) { p.Terms.Version = "3" },
	} {
		if got := purchase(router, nftPath, "", signed(t, mutate)); got.Code != http.StatusPaymentRequired {
			t.Fatalf("%s: got %d %s", name, got.Code, got.Body)
		}
	}
	for _, field := range []string{"scheme", "asset"} {
		if got := purchase(router, nftPath, "", withAccepted(t, signed(t, nil), field, "0x01")); got.Code != http.StatusPaymentRequired {
			t.Fatalf("%s: got %d %s", field, got.Code, got.Body)
		}
	}
	if got := purchase(router, nftPath, "", "!!!"); got.Code != http.StatusBadRequest {
		t.Fatalf("malformed: got %d", got.Code)
	}
	if n := countPayments(t, pool); n != 0 {
		t.Fatalf("failed checks recorded %d payments", n)
	}
}

func TestPurchase_Integration_RecordsAcceptedPaymentOnce(t *testing.T) {
	router, pool := nftStack(t)
	header := signed(t, nil)
	if got := purchase(router, nftPath, `{"deliver_to":"0xABCDEF0123456789abcdef0123456789ABCDEF01"}`, header); got.Code != http.StatusAccepted {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	var rail, status, payer, nonce, product, deliver string
	var amount int64
	var session, minor *string
	err := pool.QueryRow(context.Background(),
		`select rail, status, payer, nonce, product_id, deliver_to, amount_base, session_id, amount_minor::text from payments`).
		Scan(&rail, &status, &payer, &nonce, &product, &deliver, &amount, &session, &minor)
	if err != nil {
		t.Fatal(err)
	}
	if rail != "x402" || status != "pending" || product != "stamp-01" || amount != 1_000_000 || session != nil || minor != nil ||
		deliver != "0xabcdef0123456789abcdef0123456789abcdef01" || payer != strings.ToLower(payer) || len(nonce) != 66 {
		t.Fatalf("row: %s %s %s %s %s %s %d", rail, status, payer, nonce, product, deliver, amount)
	}

	again := purchase(router, nftPath, "", header)
	if again.Code != http.StatusPaymentRequired || errorCode(t, again) != "payment_already_used" {
		t.Fatalf("repeat: got %d %s", again.Code, again.Body)
	}
	if n := countPayments(t, pool); n != 1 {
		t.Fatalf("%d payments after a repeat", n)
	}
}

// A payer's address and the nonce may be spelled in upper or lower case; one signed payment is still one payment.
func TestPurchase_Integration_SpellingDoesNotMakeANewPayment(t *testing.T) {
	router, pool := nftStack(t)
	header := signed(t, nil)
	raw, _ := base64.StdEncoding.DecodeString(header)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	auth := m["payload"].(map[string]any)["authorization"].(map[string]any)
	auth["from"] = "0x" + strings.ToUpper(strings.TrimPrefix(auth["from"].(string), "0x"))
	auth["nonce"] = "0x" + strings.ToUpper(strings.TrimPrefix(auth["nonce"].(string), "0x"))
	respelled, _ := json.Marshal(m)

	if got := purchase(router, nftPath, "", header); got.Code != http.StatusAccepted {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	got := purchase(router, nftPath, "", base64.StdEncoding.EncodeToString(respelled))
	if got.Code != http.StatusPaymentRequired || errorCode(t, got) != "payment_already_used" || countPayments(t, pool) != 1 {
		t.Fatalf("got %d %s, %d payments", got.Code, got.Body, countPayments(t, pool))
	}
}

func TestPurchase_Integration_DifferentNoncesAreDifferentPayments(t *testing.T) {
	router, pool := nftStack(t)
	for i := byte(1); i <= 3; i++ {
		if got := purchase(router, nftPath, "", signed(t, func(p *x402test.Payment) { p.Nonce = [32]byte{i} })); got.Code != http.StatusAccepted {
			t.Fatalf("nonce %d: got %d %s", i, got.Code, got.Body)
		}
	}
	if n := countPayments(t, pool); n != 3 {
		t.Fatalf("%d payments, want 3", n)
	}
}

func TestPurchase_Integration_TwentyConcurrentCopiesMakeOnePayment(t *testing.T) {
	router, pool := nftStack(t)
	header := signed(t, nil)
	codes := make([]int, 20)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = purchase(router, nftPath, "", header).Code
		}()
	}
	close(start)
	wg.Wait()

	accepted := 0
	for _, c := range codes {
		switch c {
		case http.StatusAccepted:
			accepted++
		case http.StatusPaymentRequired:
		default:
			t.Fatalf("unexpected status %d in %v", c, codes)
		}
	}
	if accepted != 1 || countPayments(t, pool) != 1 {
		t.Fatalf("%d accepted, %d payments, want 1 and 1 (%v)", accepted, countPayments(t, pool), codes)
	}
}
