//go:build integration

package nftsale_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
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

var (
	terms = x402.Terms{
		ChainID: 31337, Asset: common.HexToAddress("0x5FbDB2315678afecb367f032d93F642f64180aa3"),
		PayTo: common.HexToAddress("0x90F79bf6EB2c4f870365E785982E1f101E93b906"), Name: "USDC", Version: "2",
	}
	start = time.Unix(1_800_000_000, 0)
)

const price = int64(1_000_000)

type fakeCatalog map[string]catalog.Product

func (f fakeCatalog) Get(_ context.Context, id string) (catalog.Product, error) {
	if p, ok := f[id]; ok {
		return p, nil
	}
	return catalog.Product{}, catalog.ErrNotFound
}

func stampCatalog() fakeCatalog {
	p := price
	return fakeCatalog{
		"stamp-01": {ID: "stamp-01", Kind: catalog.KindNFT, Name: "Stamp <One> & Co", Description: "Art.", PriceBase: &p},
		"stamp-02": {ID: "stamp-02", Kind: catalog.KindNFT, Name: "Stamp Two", Description: "More art.", PriceBase: &p},
	}
}

type rig struct {
	t        *testing.T
	pool     *pgxpool.Pool
	chain    *chaintest.Fake
	clock    *clock.Fake
	svc      *nftsale.Service
	verifier x402.Verifier
	nonce    byte
	// perPayer and perDay are the mint limits every service of the rig gets; zero is no cap.
	perPayer, perDay int
}

// newRig is a service on a fresh database and an empty fake chain. budget shortens the request's wait.
func newRig(t *testing.T, budget time.Duration) *rig {
	t.Helper()
	r := &rig{t: t, pool: dbtest.New(t), chain: chaintest.New(), clock: clock.NewFake(start)}
	r.chain.HeadClock = r.clock.Now
	r.verifier = x402.Verifier{Terms: terms, Clock: r.clock}
	r.svc = r.newService(budget)
	return r
}

// newLimitedRig is newRig with the mint limits set.
func newLimitedRig(t *testing.T, budget time.Duration, perPayer, perDay int) *rig {
	t.Helper()
	r := newRig(t, budget)
	r.perPayer, r.perDay = perPayer, perDay
	r.svc = r.newService(budget)
	return r
}

// newService is another process on the same database and chain.
func (r *rig) newService(budget time.Duration) *nftsale.Service {
	return nftsale.NewService(r.pool, r.clock, r.chain, stampCatalog(), nftsale.Config{
		PublicURL: "https://shop.test", PayTo: terms.PayTo, SettleBudget: budget, LimitPerPayer: r.perPayer, LimitPerDay: r.perDay,
	})
}

func payerKey() *ecdsa.PrivateKey {
	k, _ := crypto.ToECDSA(crypto.Keccak256([]byte("nftsale payer")))
	return k
}

func payerAddress() common.Address { return crypto.PubkeyToAddress(payerKey().PublicKey) }

// input is a verified, signed payment for productID with a fresh nonce.
func (r *rig) input(productID string, mutate func(*x402test.Payment)) nftsale.Input {
	r.t.Helper()
	return r.inputFrom(payerKey(), productID, mutate)
}

// inputFrom is input signed by key, another payer.
func (r *rig) inputFrom(key *ecdsa.PrivateKey, productID string, mutate func(*x402test.Payment)) nftsale.Input {
	r.t.Helper()
	r.nonce++
	p := x402test.Payment{Terms: terms, To: terms.PayTo, Value: price, ValidBefore: r.clock.Now().Unix() + 60, Nonce: [32]byte{r.nonce}}
	if mutate != nil {
		mutate(&p)
	}
	v, err := r.verifier.Verify(x402test.Header(r.t, key, p), price)
	if err != nil {
		r.t.Fatal(err)
	}
	return nftsale.Input{Payment: v, ProductID: productID, Name: "Stamp", Price: price, DeliverTo: v.Payer}
}

type paymentRow struct {
	Status   string
	Reason   string
	HasSig   bool
	SettleTx string
	MintTx   string
	Order    string
	Token    int64
	// MintAttempts is the count of failed mint attempts.
	MintAttempts int
}

func (r *rig) row(paymentID string) paymentRow {
	r.t.Helper()
	var p paymentRow
	var reason, settle, mint *string
	var token *int64
	err := r.pool.QueryRow(context.Background(), `
		select p.status, p.response_code, p.signature is not null, p.settle_tx, p.mint_tx, o.status, o.token_id, p.mint_attempts
		from payments p join orders o on o.id = p.order_id where p.id = $1`, paymentID).
		Scan(&p.Status, &reason, &p.HasSig, &settle, &mint, &p.Order, &token, &p.MintAttempts)
	if err != nil {
		r.t.Fatal(err)
	}
	for ptr, dst := range map[*string]*string{reason: &p.Reason, settle: &p.SettleTx, mint: &p.MintTx} {
		if ptr != nil {
			*dst = *ptr
		}
	}
	if token != nil {
		p.Token = *token
	}
	return p
}

func (r *rig) count(table string) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// chainID is the payment's UUID bytes left-padded to 32, as the contract keys it.
func chainID(paymentID string) [32]byte {
	var out [32]byte
	raw, _ := hex.DecodeString(strings.TrimPrefix(paymentID, "pay_"))
	copy(out[16:], raw)
	return out
}
