//go:build integration

package catalog_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/dbtest"
)

func goods(id, name, desc, category string, minor int64) catalog.Product {
	return catalog.Product{ID: id, Kind: catalog.KindGoods, Name: name, Description: desc, Category: category, PriceMinor: &minor}
}

func nft(id, name string, base int64) catalog.Product {
	return catalog.Product{ID: id, Kind: catalog.KindNFT, Name: name, Description: "A plain stamp.", Category: "receipt-stamps", PriceBase: &base}
}

func fixture() []catalog.Product {
	return []catalog.Product{
		goods("tee-black-m", "Black Tee (M)", "Plain black cotton tee, medium.", "tees", 3500),
		goods("tee-white-m", "White Tee (M)", "Plain white cotton tee, medium.", "tees", 3000),
		goods("cap-red", "Red Cap", "Red cap, 100% cotton, soft_touch.", "caps", 1500),
		goods("hoodie-grey", "Grey Hoodie (L)", "Warm hoodie.", "hoodies", 5500),
		nft("stamp-01", "Shop3 Receipt Stamp #1", 1_000_000),
		nft("stamp-02", "Shop3 Receipt Stamp #2", 2_000_000),
	}
}

func snapshot(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select concat_ws('|', id, xmin::text, kind, name, description,
		category, image, price_minor, price_base, active, array_to_string(sizes, ',')) from products order by id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func activeOf(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var active bool
	if err := pool.QueryRow(context.Background(), `select active from products where id = $1`, id).Scan(&active); err != nil {
		t.Fatalf("product %s: %v", id, err)
	}
	return active
}

func ids(products []catalog.Product) []string {
	out := make([]string, 0, len(products))
	for _, p := range products {
		out = append(out, p.ID)
	}
	return out
}

func TestSeed_Integration_ReseedingChangesNothing(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	products, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Seed(ctx, products); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, pool)
	if err := store.Seed(ctx, products); err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, pool)
	if len(after) != 30 {
		t.Fatalf("%d rows, want 30", len(after))
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("reseeding rewrote a row (xmin or a column changed)")
	}
}

func TestSeed_Integration_ConcurrentSeedsMakeOneCatalog(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	products, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	// Half the shops seed the rows in reverse order: that is what deadlocks without the lock.
	reversed := slices.Clone(products)
	slices.Reverse(reversed)
	const shops = 8
	start := make(chan struct{})
	errs := make(chan error, shops)
	var wg sync.WaitGroup
	for i := range shops {
		list := products
		if i%2 == 1 {
			list = reversed
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- store.Seed(ctx, list)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent seed: %v", err)
		}
	}
	var total, active int
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where active) from products`).Scan(&total, &active); err != nil {
		t.Fatal(err)
	}
	if total != 30 || active != 30 {
		t.Fatalf("%d rows, %d active, want 30 and 30", total, active)
	}
}

func TestSeed_Integration_ChangedFileUpdatesAndDeactivates(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	a, b, c := goods("a", "Alpha", "d", "tees", 100), goods("b", "Beta", "d", "tees", 200), goods("c", "Gamma", "d", "tees", 300)
	first := []catalog.Product{a, b, c}

	if err := store.Seed(ctx, first); err != nil {
		t.Fatal(err)
	}
	cheaper := goods("a", "Alpha", "d", "tees", 150)
	if err := store.Seed(ctx, []catalog.Product{cheaper, c, goods("d", "Delta", "d", "tees", 400)}); err != nil {
		t.Fatal(err)
	}

	got, err := store.Get(ctx, "a")
	if err != nil || *got.PriceMinor != 150 {
		t.Fatalf("a: %+v, %v; want price 150", got, err)
	}
	if activeOf(t, pool, "b") {
		t.Error("b is still active")
	}
	if _, err := store.Get(ctx, "b"); !errors.Is(err, catalog.ErrNotFound) {
		t.Errorf("Get(b) = %v, want ErrNotFound", err)
	}
	listed, err := store.Search(ctx, catalog.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "d", "c"}; !reflect.DeepEqual(ids(listed), want) {
		t.Errorf("Search lists %v, want %v", ids(listed), want)
	}

	if err := store.Seed(ctx, first); err != nil {
		t.Fatal(err)
	}
	if !activeOf(t, pool, "b") {
		t.Error("b did not come back")
	}
}

func TestStore_SizesRoundTrip(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	tee := goods("tee", "Tee", "d", "tees", 100)
	tee.Sizes = []string{"S", "M", "L"}
	if err := store.Seed(ctx, []catalog.Product{tee, goods("cap", "Cap", "d", "caps", 100), nft("stamp-01", "Stamp", 1_000_000)}); err != nil {
		t.Fatal(err)
	}
	sizesOf := func(id string) []string {
		got, err := store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got.Sizes
	}
	if got := sizesOf("tee"); !slices.Equal(got, tee.Sizes) {
		t.Errorf("Get(tee) sizes %v, want %v in order", got, tee.Sizes)
	}
	if len(sizesOf("cap")) != 0 || len(sizesOf("stamp-01")) != 0 {
		t.Error("a product listed without sizes came back with some")
	}
	found, err := store.Search(ctx, catalog.Filter{Query: "tee"})
	if err != nil || len(found) != 1 || !slices.Equal(found[0].Sizes, tee.Sizes) {
		t.Errorf("Search(tee) = %+v, %v; want the sizes too", found, err)
	}

	// A sizes-only edit rewrites the row; the same list again does not.
	before := snapshot(t, pool)
	if err := store.Seed(ctx, []catalog.Product{tee, goods("cap", "Cap", "d", "caps", 100), nft("stamp-01", "Stamp", 1_000_000)}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, snapshot(t, pool)) {
		t.Error("reseeding the same sizes rewrote a row")
	}
	tee.Sizes = []string{"M", "L"}
	if err := store.Seed(ctx, []catalog.Product{tee, goods("cap", "Cap", "d", "caps", 100), nft("stamp-01", "Stamp", 1_000_000)}); err != nil {
		t.Fatal(err)
	}
	if got := sizesOf("tee"); !slices.Equal(got, tee.Sizes) {
		t.Errorf("after a sizes edit: %v, want %v", got, tee.Sizes)
	}

	// The table refuses what Parse refuses, for a seed that skipped Parse.
	bad := nft("stamp-02", "Stamp 2", 1_000_000)
	bad.Sizes = []string{"M"}
	if err := store.Seed(ctx, []catalog.Product{bad}); err == nil {
		t.Error("an NFT with sizes was stored")
	}
	tee.Sizes = []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"}
	if err := store.Seed(ctx, []catalog.Product{tee}); err == nil {
		t.Error("eleven sizes were stored")
	}
}

func TestSeed_Integration_BadProductRollsBackWholeSeed(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	both := goods("bad", "Bad", "d", "tees", 100)
	both.PriceBase = both.PriceMinor
	if err := store.Seed(ctx, []catalog.Product{goods("good", "Good", "d", "tees", 100), both}); err == nil {
		t.Fatal("Seed accepted a product that breaks the table checks")
	}
	if got := snapshot(t, pool); len(got) != 0 {
		t.Fatalf("failed seed left rows: %v", got)
	}
}

func TestSearch_Integration_Filters(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	if err := store.Seed(ctx, fixture()); err != nil {
		t.Fatal(err)
	}
	n := func(v int64) *int64 { return &v }
	allGoods := []string{"tee-black-m", "hoodie-grey", "cap-red", "tee-white-m"}
	cases := []struct {
		name string
		f    catalog.Filter
		want []string
	}{
		{"no filter lists goods before NFTs, by name", catalog.Filter{}, append(append([]string{}, allGoods...), "stamp-01", "stamp-02")},
		{"kind goods", catalog.Filter{Kind: catalog.KindGoods}, allGoods},
		{"kind nft", catalog.Filter{Kind: catalog.KindNFT}, []string{"stamp-01", "stamp-02"}},
		{"max cents equal to a price includes it, never an NFT", catalog.Filter{MaxPriceMinor: n(3500)}, []string{"tee-black-m", "cap-red", "tee-white-m"}},
		{"one cent less excludes it", catalog.Filter{MaxPriceMinor: n(3499)}, []string{"cap-red", "tee-white-m"}},
		{"max base equal to a price includes it, never goods", catalog.Filter{MaxPriceBase: n(2_000_000)}, []string{"stamp-01", "stamp-02"}},
		{"one base unit less excludes it", catalog.Filter{MaxPriceBase: n(1_999_999)}, []string{"stamp-01"}},
		{"query is case-insensitive", catalog.Filter{Query: "TEE"}, []string{"tee-black-m", "tee-white-m"}},
		{"two terms must both match", catalog.Filter{Query: "black tee"}, []string{"tee-black-m"}},
		{"a term with no match finds nothing", catalog.Filter{Query: "black zzz"}, []string{}},
		{"term matching only the category", catalog.Filter{Query: "caps"}, []string{"cap-red"}},
		{"percent is literal", catalog.Filter{Query: "%"}, []string{"cap-red"}},
		{"underscore is literal", catalog.Filter{Query: "_"}, []string{"cap-red"}},
		{"blank query is no filter", catalog.Filter{Query: "   "}, append(append([]string{}, allGoods...), "stamp-01", "stamp-02")},
		{"query, kind and price together", catalog.Filter{Query: "tee", Kind: catalog.KindGoods, MaxPriceMinor: n(3200)}, []string{"tee-white-m"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.Search(ctx, tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ids(got), tc.want) {
				t.Fatalf("got %v, want %v", ids(got), tc.want)
			}
		})
	}
	if _, err := store.Search(ctx, catalog.Filter{Kind: "shoes"}); !errors.Is(err, catalog.ErrInvalidFilter) {
		t.Fatalf("invalid filter: got %v, want ErrInvalidFilter", err)
	}
}

func TestGet_Integration_ReturnsActiveProductOnly(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	store := catalog.NewStore(pool)
	if err := store.Seed(ctx, fixture()); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "stamp-01")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != catalog.KindNFT || got.PriceMinor != nil || *got.PriceBase != 1_000_000 || got.Currency() != "usdc" {
		t.Fatalf("got %+v", got)
	}
	if _, err := store.Get(ctx, "no-such-thing"); !errors.Is(err, catalog.ErrNotFound) {
		t.Errorf("missing: got %v, want ErrNotFound", err)
	}
	if _, err := pool.Exec(ctx, `update products set active = false where id = 'cap-red'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "cap-red"); !errors.Is(err, catalog.ErrNotFound) {
		t.Errorf("inactive: got %v, want ErrNotFound", err)
	}
}
