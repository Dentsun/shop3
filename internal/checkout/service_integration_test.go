//go:build integration

package checkout_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/dbtest"
)

func price(v int64) *int64 { return &v }

func seed(t *testing.T, pool *pgxpool.Pool, tee int64) {
	t.Helper()
	err := catalog.NewStore(pool).Seed(context.Background(), []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "tee", Category: "tees", PriceMinor: price(tee)},
		{ID: "cap-red", Kind: catalog.KindGoods, Name: "Red Cap", Description: "cap", Category: "caps", PriceMinor: price(1500)},
		{ID: "cat-02", Kind: catalog.KindNFT, Name: "Neon Visor Cat", Description: "A cat.", Category: "cats", PriceBase: price(1_000_000)},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func rowStatus(t *testing.T, pool *pgxpool.Pool, id string) (status string, version int) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `select status, version from checkout_sessions where id = $1`, id).Scan(&status, &version)
	if err != nil {
		t.Fatal(err)
	}
	return status, version
}

func TestSessionLifecycle(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	svc := checkout.NewService(clk, "SHOP30000000001", "mock")
	seed(t, pool, 3500)

	t.Run("create prices from the catalog and waits for an address", func(t *testing.T) {
		s, err := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "tee-black-m", Quantity: 2}, {ProductID: "cap-red", Quantity: 1}})
		if err != nil {
			t.Fatal(err)
		}
		if s.Status != checkout.NotReadyForPayment || s.TotalMinor != 8500 || len(s.Items) != 2 || s.Version != 1 || s.PaymentAttempt != 1 {
			t.Fatalf("%+v", s)
		}
		if s.MerchantID != "SHOP30000000001" || s.PaymentProvider != "mock" || !s.ExpiresAt.Equal(clk.Now().Add(checkout.SessionTTL)) {
			t.Fatalf("%+v", s)
		}
	})

	t.Run("P5: a later catalog change does not alter an open session", func(t *testing.T) {
		s, err := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "tee-black-m", Quantity: 1}})
		if err != nil {
			t.Fatal(err)
		}
		seed(t, pool, 9900) // reseed: the tee now costs more
		defer seed(t, pool, 3500)
		got, err := svc.Get(ctx, pool, s.ID)
		if err != nil || got.TotalMinor != 3500 || got.Items[0].UnitAmount != 3500 {
			t.Fatalf("session changed with the catalog: %+v err %v", got, err)
		}
	})

	t.Run("an unknown product, an NFT and an empty list make a not-ready session", func(t *testing.T) {
		for name, in := range map[string][]checkout.ItemInput{
			"unknown": {{ProductID: "nope", Quantity: 1}},
			"nft":     {{ProductID: "cat-02", Quantity: 1}},
			"empty":   nil,
		} {
			s, err := svc.Create(ctx, pool, in)
			if err != nil || s.Status != checkout.NotReadyForPayment || len(s.Messages) != 1 || s.TotalMinor != 0 {
				t.Errorf("%s: %+v err %v", name, s, err)
			}
		}
	})

	t.Run("update moves between ready and not ready and restarts the 15 minutes", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, nil)
		if _, err := shipTo(ctx, pool, svc, s.ID, nil, &home); err != nil {
			t.Fatal(err)
		}
		clk.Advance(10 * time.Minute)
		s, err := update(ctx, pool, svc, s.ID, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 3}})
		if err != nil || s.Status != checkout.ReadyForPayment || s.TotalMinor != 4500 || s.Version != 3 || len(s.Messages) != 0 {
			t.Fatalf("%+v err %v", s, err)
		}
		if !s.ExpiresAt.Equal(clk.Now().Add(checkout.SessionTTL)) {
			t.Fatalf("expiry not restarted: %v", s.ExpiresAt)
		}
		s, err = update(ctx, pool, svc, s.ID, []checkout.ItemInput{{ProductID: "nope", Quantity: 1}})
		if err != nil || s.Status != checkout.NotReadyForPayment || s.Version != 4 {
			t.Fatalf("%+v err %v", s, err)
		}
	})

	t.Run("an expired session reads canceled, the row is untouched, and it cannot be updated", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 1}})
		clk.Advance(checkout.SessionTTL - time.Microsecond)
		if got, _ := svc.Get(ctx, pool, s.ID); got.Status != checkout.NotReadyForPayment {
			t.Fatalf("one microsecond early: %q", got.Status)
		}
		clk.Advance(time.Microsecond)
		got, err := svc.Get(ctx, pool, s.ID)
		if err != nil || got.Status != checkout.Canceled {
			t.Fatalf("at expiry: %+v err %v", got, err)
		}
		if st, v := rowStatus(t, pool, s.ID); st != "not_ready_for_payment" || v != 1 {
			t.Fatalf("read rewrote the row: %s v%d", st, v)
		}
		if _, err := update(ctx, pool, svc, s.ID, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 2}}); !errors.Is(err, checkout.ErrNotOpen) {
			t.Fatalf("update of expired: %v", err)
		}
		if again, err := cancel(ctx, pool, svc, s.ID); err != nil || again.Status != checkout.Canceled {
			t.Fatalf("cancel of expired: %+v err %v", again, err)
		}
	})

	t.Run("cancel twice answers canceled both times, and a canceled session cannot be updated", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 1}})
		for range 2 {
			if got, err := cancel(ctx, pool, svc, s.ID); err != nil || got.Status != checkout.Canceled {
				t.Fatalf("%+v err %v", got, err)
			}
		}
		if st, v := rowStatus(t, pool, s.ID); st != "canceled" || v != 2 {
			t.Fatalf("the second cancel rewrote the row: %s v%d", st, v)
		}
		if _, err := update(ctx, pool, svc, s.ID, nil); !errors.Is(err, checkout.ErrNotOpen) {
			t.Fatalf("update of canceled: %v", err)
		}
	})

	t.Run("a completed session cannot be canceled, updated or expired", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 1}})
		if _, err := pool.Exec(ctx, `update checkout_sessions set status = 'completed' where id = $1`, s.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := cancel(ctx, pool, svc, s.ID); !errors.Is(err, checkout.ErrNotCancelable) {
			t.Fatalf("cancel: %v", err)
		}
		if _, err := update(ctx, pool, svc, s.ID, nil); !errors.Is(err, checkout.ErrNotOpen) {
			t.Fatalf("update: %v", err)
		}
		clk.Advance(24 * time.Hour)
		if got, _ := svc.Get(ctx, pool, s.ID); got.Status != checkout.Completed {
			t.Fatalf("completed session read %q after a day", got.Status)
		}
	})

	t.Run("unknown and malformed IDs are not found", func(t *testing.T) {
		for _, id := range []string{"cs_00000000000000000000000000000000", "nope", "cs_", "' or 1=1 --"} {
			if _, err := svc.Get(ctx, pool, id); !errors.Is(err, checkout.ErrNotFound) {
				t.Errorf("%q: %v", id, err)
			}
		}
	})

	t.Run("an update waits for a cancel that holds the row lock, then finds the session closed", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 1}})
		txA, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = txA.Rollback(ctx) }()
		if _, err := svc.Cancel(ctx, txA, s.ID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- updateInTx(ctx, pool, svc, s.ID, 2) }()
		select {
		case err := <-done:
			t.Fatalf("the update did not wait for the lock: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := txA.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if !errors.Is(err, checkout.ErrNotOpen) {
				t.Fatalf("update after the cancel: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the update never finished after the cancel committed")
		}
		if st, v := rowStatus(t, pool, s.ID); st != "canceled" || v != 2 {
			t.Fatalf("a canceled session came back: %s v%d", st, v)
		}
	})

	t.Run("twenty concurrent updates all succeed and each takes the next version", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 1}})
		var wg sync.WaitGroup
		errs := make([]error, 20)
		for i := range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = updateInTx(ctx, pool, svc, s.ID, i%5+1)
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		got, _ := svc.Get(ctx, pool, s.ID)
		if got.Version != 21 || got.TotalMinor != 1500*int64(got.Items[0].Quantity) {
			t.Fatalf("version %d, total %d, items %+v", got.Version, got.TotalMinor, got.Items)
		}
	})
}

func updateInTx(ctx context.Context, pool *pgxpool.Pool, svc *checkout.Service, id string, qty int) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := svc.Update(ctx, tx, id, []checkout.ItemInput{{ProductID: "cap-red", Quantity: qty}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// shipTo gives a session a buyer, an address or both, in its own transaction.
func shipTo(ctx context.Context, pool *pgxpool.Pool, svc *checkout.Service, id string, b *checkout.Buyer, a *checkout.Address) (checkout.Session, error) {
	return inTx(ctx, pool, func(tx pgx.Tx) (checkout.Session, error) { return svc.SetShipTo(ctx, tx, id, b, a) })
}

var home = checkout.Address{Name: "Ada Lovelace", LineOne: "1 Main St", City: "Springfield", State: "IL", PostalCode: "62701", Country: "US"}

func TestShipTo_GoodsWaitForAnAddressAndNFTsNeedNone(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	svc := checkout.NewService(clk, "SHOP30000000001", "mock")
	seed(t, pool, 3500)

	t.Run("a goods session is not ready until it has an address, and items keep it", func(t *testing.T) {
		s, err := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "tee-black-m", Quantity: 1}})
		if err != nil || s.Status != checkout.NotReadyForPayment || len(s.Messages) != 1 || s.Messages[0].Param != "$.fulfillment_details.address" {
			t.Fatalf("before the address: %+v err %v", s, err)
		}
		buyer := checkout.Buyer{FullName: "Ada Lovelace", Email: "ada@example.com"}
		if s, err = shipTo(ctx, pool, svc, s.ID, &buyer, nil); err != nil || s.Status != checkout.NotReadyForPayment || s.Buyer == nil || *s.Buyer != buyer {
			t.Fatalf("a buyer alone is not an address: %+v err %v", s, err)
		}
		clk.Advance(5 * time.Minute)
		s, err = shipTo(ctx, pool, svc, s.ID, nil, &home)
		if err != nil || s.Status != checkout.ReadyForPayment || len(s.Messages) != 0 || s.ShipTo == nil || *s.ShipTo != home || *s.Buyer != buyer {
			t.Fatalf("after the address: %+v err %v", s, err)
		}
		if s.Version != 3 || !s.ExpiresAt.Equal(clk.Now().Add(checkout.SessionTTL)) {
			t.Fatalf("an address is a change: version %d, expires %v", s.Version, s.ExpiresAt)
		}
		if s, err = update(ctx, pool, svc, s.ID, []checkout.ItemInput{{ProductID: "cap-red", Quantity: 2}}); err != nil || s.Status != checkout.ReadyForPayment || s.ShipTo == nil {
			t.Fatalf("an item change lost the address: %+v err %v", s, err)
		}
		if s, err = update(ctx, pool, svc, s.ID, nil); err != nil || s.Status != checkout.NotReadyForPayment || len(s.Messages) != 1 || s.Messages[0].Param != "$.line_items" {
			t.Fatalf("an emptied bag: %+v err %v", s, err)
		}
	})

	t.Run("an NFT-only session gets no address message and an address does not change it", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "cat-02", Quantity: 1}})
		if len(s.Messages) != 1 || s.Messages[0].Code != "unsupported" {
			t.Fatalf("%+v", s.Messages)
		}
		got, err := shipTo(ctx, pool, svc, s.ID, nil, &home)
		if err != nil || got.Status != checkout.NotReadyForPayment || !reflect.DeepEqual(got.Messages, s.Messages) {
			t.Fatalf("%+v err %v", got, err)
		}
	})

	t.Run("P5: giving an address never re-prices the session", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "tee-black-m", Quantity: 1}})
		seed(t, pool, 9900)
		defer seed(t, pool, 3500)
		got, err := shipTo(ctx, pool, svc, s.ID, nil, &home)
		if err != nil || got.TotalMinor != 3500 || got.Items[0].UnitAmount != 3500 {
			t.Fatalf("%+v err %v", got, err)
		}
	})

	t.Run("a bad address is an input error and writes nothing", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "tee-black-m", Quantity: 1}})
		bad := home
		bad.Country = "USA"
		var input *checkout.InputError
		if _, err := shipTo(ctx, pool, svc, s.ID, nil, &bad); !errors.As(err, &input) || input.Param != "$.fulfillment_details.address.country" {
			t.Fatalf("%v", err)
		}
		if st, v := rowStatus(t, pool, s.ID); st != "not_ready_for_payment" || v != 1 {
			t.Fatalf("%s v%d", st, v)
		}
	})

	t.Run("a closed session takes no address", func(t *testing.T) {
		s, _ := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "tee-black-m", Quantity: 1}})
		if _, err := cancel(ctx, pool, svc, s.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := shipTo(ctx, pool, svc, s.ID, nil, &home); !errors.Is(err, checkout.ErrNotOpen) {
			t.Fatalf("%v", err)
		}
	})
}

// update and cancel need a transaction (the row lock is held until it ends), so the tests give them one.
func update(ctx context.Context, pool *pgxpool.Pool, svc *checkout.Service, id string, in []checkout.ItemInput) (checkout.Session, error) {
	return inTx(ctx, pool, func(tx pgx.Tx) (checkout.Session, error) { return svc.Update(ctx, tx, id, in) })
}

func cancel(ctx context.Context, pool *pgxpool.Pool, svc *checkout.Service, id string) (checkout.Session, error) {
	return inTx(ctx, pool, func(tx pgx.Tx) (checkout.Session, error) { return svc.Cancel(ctx, tx, id) })
}

func inTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (checkout.Session, error)) (checkout.Session, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return checkout.Session{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	s, err := fn(tx)
	if err != nil {
		return checkout.Session{}, err
	}
	return s, tx.Commit(ctx)
}

// P5: sizes are catalog data, not session data. Editing them (or dropping them) leaves an open session as it was.
func TestCatalog_SizeEditLeavesOpenSessionAlone(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	svc := checkout.NewService(clock.NewFake(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)), "SHOP30000000001", "mock")
	store := catalog.NewStore(pool)
	tee := func(sizes ...string) catalog.Product {
		return catalog.Product{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "tee", Category: "tees", PriceMinor: price(3500), Sizes: sizes}
	}
	if err := store.Seed(ctx, []catalog.Product{tee("M")}); err != nil {
		t.Fatal(err)
	}
	s, err := svc.Create(ctx, pool, []checkout.ItemInput{{ProductID: "tee-black-m", Quantity: 2}})
	if err != nil {
		t.Fatal(err)
	}

	want, err := svc.Get(ctx, pool, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, sizes := range [][]string{{"S", "M", "L"}, nil} {
		if err := store.Seed(ctx, []catalog.Product{tee(sizes...)}); err != nil {
			t.Fatal(err)
		}
		if p, err := store.Get(ctx, "tee-black-m"); err != nil || len(p.Sizes) != len(sizes) {
			t.Fatalf("the seed did not change the sizes: %v, %v", p.Sizes, err)
		}
		got, err := svc.Get(ctx, pool, s.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("session changed with the sizes:\n got %+v\nwant %+v\nerr %v", got, want, err)
		}
	}
}
