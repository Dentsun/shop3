//go:build integration

package nftsale_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/Dentsun/shop3/internal/dbtest"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/x402"
)

// buy runs one sale to its end and returns only its error.
func buy(t *testing.T, r *rig, in nftsale.Input) error {
	t.Helper()
	res, err := r.svc.Purchase(context.Background(), in)
	if err == nil && res.State != nftsale.Delivered && res.State != nftsale.Failed {
		t.Fatalf("sale not finished: %+v", res)
	}
	return err
}

func TestMintLimit_PerPayerCapAtThree(t *testing.T) {
	r := newLimitedRig(t, 5*time.Second, 3, 50)
	for i := range 3 {
		if err := buy(t, r, r.input("stamp-01", nil)); err != nil {
			t.Fatalf("sale %d: %v", i+1, err)
		}
	}
	if err := buy(t, r, r.input("stamp-01", nil)); !errors.Is(err, nftsale.ErrSoldOut) {
		t.Fatalf("fourth sale to one payer: %v, want ErrSoldOut", err)
	}
	other, _ := crypto.ToECDSA(crypto.Keccak256([]byte("another payer")))
	if err := buy(t, r, r.inputFrom(other, "stamp-01", nil)); err != nil {
		t.Fatalf("another payer was refused: %v", err)
	}
}

func TestMintLimit_DailyCapAtFifty(t *testing.T) {
	r := newLimitedRig(t, 5*time.Second, 3, 2) // the daily cap set low; the default is 50
	for i, label := range []string{"payer a", "payer b"} {
		key, _ := crypto.ToECDSA(crypto.Keccak256([]byte(label)))
		if err := buy(t, r, r.inputFrom(key, "stamp-01", nil)); err != nil {
			t.Fatalf("sale %d: %v", i+1, err)
		}
	}
	key, _ := crypto.ToECDSA(crypto.Keccak256([]byte("payer c")))
	if err := buy(t, r, r.inputFrom(key, "stamp-01", nil)); !errors.Is(err, nftsale.ErrSoldOut) {
		t.Fatalf("a new payer past the daily cap: %v, want ErrSoldOut", err)
	}
	if sold, err := r.svc.SoldOut(context.Background()); err != nil || !sold {
		t.Fatalf("SoldOut = %v, %v; want true", sold, err)
	}
}

func TestMintLimit_ConcurrentNeverExceedsCap(t *testing.T) {
	r := newLimitedRig(t, 10*time.Second, 0, 20)
	inputs := make([]nftsale.Input, 30)
	for i := range inputs {
		inputs[i] = r.input("stamp-01", nil)
	}
	errs := make([]error, len(inputs))
	dbtest.Concurrently(len(inputs), func(i int) { _, errs[i] = r.svc.Purchase(context.Background(), inputs[i]) })
	soldOut := 0
	for i, err := range errs {
		switch {
		case errors.Is(err, nftsale.ErrSoldOut):
			soldOut++
		case err != nil:
			t.Fatalf("sale %d: %v", i, err)
		}
	}
	if got := r.count("payments"); got != 20 || soldOut != 10 || r.chain.Tokens() != 20 {
		t.Fatalf("%d recorded, %d sold out, %d tokens; want 20, 10, 20", got, soldOut, r.chain.Tokens())
	}
}

// A buyer who already paid gets the stored receipt, whatever the count is now.
func TestMintLimit_RepeatAfterCapReturnsStoredReceipt(t *testing.T) {
	r := newLimitedRig(t, 5*time.Second, 1, 50)
	in := r.input("stamp-01", nil)
	first, err := r.svc.Purchase(context.Background(), in)
	if err != nil || first.State != nftsale.Delivered {
		t.Fatalf("first: %+v, %v", first, err)
	}
	if err := buy(t, r, r.input("stamp-01", nil)); !errors.Is(err, nftsale.ErrSoldOut) {
		t.Fatalf("payer not at the cap: %v", err)
	}
	again, err := r.svc.Purchase(context.Background(), in)
	if err != nil || again != first {
		t.Fatalf("repeat at the cap: %+v, %v; want %+v", again, err, first)
	}
	if r.chain.SettleCalls() != 1 || r.chain.MintCalls() != 1 {
		t.Fatal("a repeat sent a transaction")
	}
}

func TestMintLimit_SoldOutRecordsNothing(t *testing.T) {
	r := newLimitedRig(t, 5*time.Second, 1, 50)
	if err := buy(t, r, r.input("stamp-01", nil)); err != nil {
		t.Fatal(err)
	}
	if err := buy(t, r, r.input("stamp-02", nil)); !errors.Is(err, nftsale.ErrSoldOut) {
		t.Fatalf("got %v, want ErrSoldOut", err)
	}
	if r.count("payments") != 1 || r.count("orders") != 1 || r.chain.SettleCalls() != 1 || r.chain.MintCalls() != 1 {
		t.Fatalf("a refused sale left %d payments, %d orders, %d settles, %d mints",
			r.count("payments"), r.count("orders"), r.chain.SettleCalls(), r.chain.MintCalls())
	}
}

func TestMintLimit_FailedPaymentFreesASlot(t *testing.T) {
	r := newLimitedRig(t, 5*time.Second, 1, 1)
	r.chain.SettleRevert = &nftsale.Revert{Reason: x402.CodeInsufficientFunds}
	res, err := r.svc.Purchase(context.Background(), r.input("stamp-01", nil))
	if err != nil || res.State != nftsale.Failed {
		t.Fatalf("first: %+v, %v; want failed", res, err)
	}
	r.chain.SettleRevert = nil
	if err := buy(t, r, r.input("stamp-01", nil)); err != nil {
		t.Fatalf("a failed payment kept its slot: %v", err)
	}
}

func TestMintLimit_ResetsAtUTCMidnight(t *testing.T) {
	r := newLimitedRig(t, 5*time.Second, 1, 50)
	if err := buy(t, r, r.input("stamp-01", nil)); err != nil {
		t.Fatal(err)
	}
	midnight := nftsale.DayStart(r.clock.Now()).Add(24 * time.Hour)
	r.clock.Advance(midnight.Sub(r.clock.Now()) - time.Second)
	if err := buy(t, r, r.input("stamp-01", nil)); !errors.Is(err, nftsale.ErrSoldOut) {
		t.Fatalf("a second before midnight: %v, want ErrSoldOut", err)
	}
	r.clock.Advance(time.Second)
	if err := buy(t, r, r.input("stamp-01", nil)); err != nil {
		t.Fatalf("at UTC midnight: %v", err)
	}
}

func TestMintLimit_SurvivesRestart(t *testing.T) {
	r := newLimitedRig(t, 5*time.Second, 1, 50)
	if err := buy(t, r, r.input("stamp-01", nil)); err != nil {
		t.Fatal(err)
	}
	r.svc = r.newService(5 * time.Second)
	if err := buy(t, r, r.input("stamp-01", nil)); !errors.Is(err, nftsale.ErrSoldOut) {
		t.Fatalf("after a restart: %v, want ErrSoldOut", err)
	}
}
