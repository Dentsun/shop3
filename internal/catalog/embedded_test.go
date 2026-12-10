package catalog

import (
	"fmt"
	"os"
	"slices"
	"testing"
)

// picturesDir is where the web package serves product pictures from, under /static/products/.
const picturesDir = "../web/static/products"

func embeddedProducts(t *testing.T) []Product {
	t.Helper()
	products, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return products
}

func TestEmbeddedCatalog_EveryProductHasAPictureAndEveryPictureAProduct(t *testing.T) {
	files, err := os.ReadDir(picturesDir)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := map[string]bool{}
	for _, f := range files {
		onDisk["/static/products/"+f.Name()] = true
	}
	used := map[string]bool{}
	for _, p := range embeddedProducts(t) {
		if !onDisk[p.Image] {
			t.Errorf("%s: image %q has no file in %s", p.ID, p.Image, picturesDir)
		}
		used[p.Image] = true
	}
	for path := range onDisk {
		if !used[path] {
			t.Errorf("%s belongs to no product", path)
		}
	}
	if len(onDisk) != 64 {
		t.Errorf("%d pictures, want the sheet's 64", len(onDisk))
	}
}

func TestEmbeddedCatalog_ImageIsNamedForTheProduct(t *testing.T) {
	for _, p := range embeddedProducts(t) {
		want := "/static/products/" + p.ID + ".png"
		if p.ID == "tee-black-m" || p.ID == "tee-black-l" {
			want = "/static/products/tee-black.png" // one picture, sold per size
		}
		if p.Image != want {
			t.Errorf("%s: image %q, want %q", p.ID, p.Image, want)
		}
	}
}

func TestEmbeddedCatalog_Has33GoodsAnd32Cats(t *testing.T) {
	goods, cats := 0, map[string]bool{}
	for _, p := range embeddedProducts(t) {
		switch p.Kind {
		case KindGoods:
			goods++
		case KindNFT:
			cats[p.ID] = true
		}
	}
	if goods != 33 { // 32 pictures, the Black Tee sold as two products
		t.Errorf("%d goods, want 33", goods)
	}
	for i := 1; i <= 32; i++ {
		if id := fmt.Sprintf("cat-%02d", i); !cats[id] {
			t.Errorf("missing %s", id)
		}
	}
	if len(cats) != 32 {
		t.Errorf("%d NFTs, want 32", len(cats))
	}
}

func TestEmbeddedCatalog_PricesFollowTheCategory(t *testing.T) {
	products := embeddedProducts(t)
	goods := map[string][]int64{
		"tees": {3500}, "long-sleeves": {4200}, "crewnecks": {4800}, "hoodies": {5500, 6000}, "jackets": {7500, 8500},
		"caps": {1800, 2000}, "bucket-hats": {2200}, "beanies": {1500},
	}
	cats := map[string]int64{
		"cat-01": 3_000_000, "cat-17": 3_000_000, "cat-30": 3_000_000, "cat-32": 3_000_000,
		"cat-04": 2_000_000, "cat-12": 2_000_000, "cat-16": 2_000_000,
	}
	seen := map[string]bool{}
	for _, p := range products {
		seen[p.Category] = true
		switch p.Kind {
		case KindGoods:
			if p.PriceMinor == nil || !slices.Contains(goods[p.Category], *p.PriceMinor) {
				t.Errorf("%s (%s): price_minor %v, want one of %v", p.ID, p.Category, p.PriceMinor, goods[p.Category])
			}
		case KindNFT:
			want, ok := cats[p.ID]
			if !ok {
				want = 1_000_000
			}
			if p.Category != "cats" || p.PriceBase == nil || *p.PriceBase != want {
				t.Errorf("%s: category %q price_base %v, want cats at %d", p.ID, p.Category, p.PriceBase, want)
			}
		}
	}
	for c := range goods {
		if !seen[c] {
			t.Errorf("no goods in category %s", c)
		}
	}
	for id, want := range map[string]int64{"tee-black-m": 3500, "tee-black-l": 3500, "cap-black": 1800} {
		i := slices.IndexFunc(products, func(p Product) bool { return p.ID == id })
		if i < 0 || *products[i].PriceMinor != want {
			t.Errorf("%s missing or not at %d: other repos buy it", id, want)
		}
	}
}

func TestEmbeddedCatalog_ApparelComesInFourSizesHeadwearInNone(t *testing.T) {
	apparel := []string{"tees", "long-sleeves", "crewnecks", "hoodies", "jackets"}
	for _, p := range embeddedProducts(t) {
		var want []string
		switch {
		case p.ID == "tee-black-m":
			want = []string{"M"}
		case p.ID == "tee-black-l":
			want = []string{"L"}
		case slices.Contains(apparel, p.Category):
			want = []string{"S", "M", "L", "XL"}
		}
		if !slices.Equal(p.Sizes, want) {
			t.Errorf("%s (%s): sizes %v, want %v", p.ID, p.Category, p.Sizes, want)
		}
	}
}
