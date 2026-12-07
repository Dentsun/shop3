package catalog

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestEmbeddedCatalog_Has20GoodsAnd10NFTsInPriceRange(t *testing.T) {
	products, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	categories := map[string]int{}
	ids := map[string]bool{}
	goods, nfts := 0, 0
	for _, p := range products {
		if ids[p.ID] {
			t.Errorf("duplicate ID %q", p.ID)
		}
		ids[p.ID] = true
		if p.Image != "" {
			t.Errorf("%s: image %q, want none", p.ID, p.Image)
		}
		switch p.Kind {
		case KindGoods:
			goods++
			categories[p.Category]++
			if p.PriceBase != nil || p.PriceMinor == nil || *p.PriceMinor < 500 || *p.PriceMinor > 6000 {
				t.Errorf("%s: goods price out of 500..6000 cents", p.ID)
			}
		case KindNFT:
			nfts++
			if p.Category != "receipt-stamps" {
				t.Errorf("%s: category %q", p.ID, p.Category)
			}
			if p.PriceMinor != nil || p.PriceBase == nil || *p.PriceBase < 1_000_000 || *p.PriceBase > 5_000_000 {
				t.Errorf("%s: nft price out of 1..5 USDC", p.ID)
			}
		default:
			t.Errorf("%s: kind %q", p.ID, p.Kind)
		}
	}
	if goods != 20 || nfts != 10 {
		t.Fatalf("got %d goods and %d NFTs, want 20 and 10", goods, nfts)
	}
	if len(categories) != 4 {
		t.Errorf("goods categories %v, want exactly tees, hoodies, caps, socks", categories)
	}
	for _, c := range []string{"tees", "hoodies", "caps", "socks"} {
		if categories[c] < 3 {
			t.Errorf("category %s has %d goods, want at least 3", c, categories[c])
		}
	}
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("stamp-%02d", i)
		if !ids[id] {
			t.Errorf("missing %s", id)
		}
	}
	for _, p := range products {
		if p.ID == "tee-black-m" {
			if *p.PriceMinor != 3500 {
				t.Errorf("tee-black-m costs %d, want 3500", *p.PriceMinor)
			}
			return
		}
	}
	t.Error("tee-black-m missing")
}

func TestEmbeddedCatalog_NFTNamesFollowTheirNumber(t *testing.T) {
	products, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, p := range products {
		if p.Kind == KindNFT {
			names[p.ID] = p.Name
		}
	}
	for i := 1; i <= 10; i++ {
		id, want := fmt.Sprintf("stamp-%02d", i), fmt.Sprintf("Shop3 Receipt Stamp #%d", i)
		if got := names[id]; got != want {
			t.Errorf("%s named %q, want %q", id, got, want)
		}
	}
}

const goodsOK = `  - id: a
    kind: goods
    name: A
    description: d
    category: c
    price_minor: 100
`

func TestParse_AcceptsAValidFile(t *testing.T) {
	got, err := Parse(strings.NewReader("products:\n" + goodsOK +
		"  - id: n-1\n    kind: nft\n    name: N\n    description: d\n    category: c\n    price_base: 1000000\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Currency() != "usd" || got[1].Currency() != "usdc" {
		t.Fatalf("got %+v", got)
	}
}

func TestCatalog_ParseSizes_Goods(t *testing.T) {
	const nftOK = "  - id: n-1\n    kind: nft\n    name: N\n    description: d\n    category: c\n    price_base: 1000000\n"
	got, err := Parse(strings.NewReader("products:\n" + goodsOK + "    sizes: [S, M, L]\n" + nftOK))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"S", "M", "L"}; !slices.Equal(got[0].Sizes, want) || len(got[1].Sizes) != 0 {
		t.Fatalf("sizes %v and %v, want %v and none", got[0].Sizes, got[1].Sizes, want)
	}
	for name, sizes := range map[string]string{
		"ten entries":         "[1, 2, 3, 4, 5, 6, 7, 8, 9, 10]",
		"an 8-character size": "[12345678]",
	} {
		if _, err := Parse(strings.NewReader("products:\n" + goodsOK + "    sizes: " + sizes + "\n")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCatalog_ParseRejectsBadSizes(t *testing.T) {
	nft := strings.Replace(strings.Replace(goodsOK, "kind: goods", "kind: nft", 1), "price_minor", "price_base", 1)
	cases := []struct{ name, item, sizes string }{
		{"duplicate", goodsOK, "[M, M]"},
		{"empty entry", goodsOK, `["M", ""]`},
		{"too long", goodsOK, "[123456789]"},
		{"eleven entries", goodsOK, "[1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11]"},
		{"on an nft", nft, "[M]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader("products:\n" + tc.item + "    sizes: " + tc.sizes + "\n"))
			if err == nil || !strings.Contains(err.Error(), "sizes") {
				t.Fatalf("got %v, want an error about sizes", err)
			}
		})
	}
}

func TestEmbeddedCatalog_SizedGoodsKeepTheirSize(t *testing.T) {
	products, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"tee-black-m": {"M"}, "tee-black-l": {"L"}, "tee-navy-s": {"S"}, "hoodie-red-s": {"S"}, "cap-black": nil, "socks-black-3": nil}
	for _, p := range products {
		if w, ok := want[p.ID]; ok && !slices.Equal(p.Sizes, w) {
			t.Errorf("%s sizes %v, want %v", p.ID, p.Sizes, w)
		}
	}
}

func TestParse_RejectsBadCatalogs(t *testing.T) {
	item := func(extra string) string { return "products:\n" + extra }
	cases := []struct {
		name, yaml, wantInErr string
	}{
		{"malformed yaml", "products: [", ""},
		{"empty file", "", "no products"},
		{"empty list", "products: []\n", "no products"},
		{"truncated to a header", "products:\n", "no products"},
		{"unknown field", item(goodsOK + "    colour: red\n"), "colour"},
		{"duplicate id", item(goodsOK + goodsOK), `"a"`},
		{"uppercase id", item(strings.Replace(goodsOK, "id: a", "id: Bad_ID", 1)), "Bad_ID"},
		{"id with double dash", item(strings.Replace(goodsOK, "id: a", "id: a--b", 1)), "a--b"},
		{"id too long", item(strings.Replace(goodsOK, "id: a", "id: "+strings.Repeat("a", 65), 1)), "id"},
		{"unknown kind", item(strings.Replace(goodsOK, "kind: goods", "kind: service", 1)), `"a"`},
		{"empty name", item(strings.Replace(goodsOK, "name: A", `name: ""`, 1)), `"a"`},
		{"goods without price_minor", item(strings.Replace(goodsOK, "    price_minor: 100\n", "", 1)), `"a"`},
		{"goods with price_base", item(goodsOK + "    price_base: 5\n"), `"a"`},
		{"nft without price_base", item(strings.Replace(goodsOK, "kind: goods", "kind: nft", 1)), `"a"`},
		{"nft with price_minor", item(strings.Replace(goodsOK, "kind: goods", "kind: nft", 1) + "    price_base: 5\n"), `"a"`},
		{"zero price", item(strings.Replace(goodsOK, "100", "0", 1)), `"a"`},
		{"negative price", item(strings.Replace(goodsOK, "100", "-5", 1)), `"a"`},
		{"fractional price", item(strings.Replace(goodsOK, "100", "35.5", 1)), "whole numbers"},
		{"float with zero fraction", item(strings.Replace(goodsOK, "100", "35.0", 1)), "whole numbers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(strings.NewReader(tc.yaml))
			if err == nil {
				t.Fatalf("accepted: %+v", got)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("error %q does not mention %q", err, tc.wantInErr)
			}
		})
	}
}

func TestFilterValidate(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	valid := []Filter{
		{},
		{Query: "tee"},
		{Kind: KindGoods, MaxPriceMinor: n(3500)},
		{Kind: KindNFT, MaxPriceBase: n(0)},
		{MaxPriceMinor: n(100)},
		{MaxPriceBase: n(100)},
		{Query: strings.Repeat("é", 100)},
	}
	for _, f := range valid {
		if err := f.Validate(); err != nil {
			t.Errorf("%+v rejected: %v", f, err)
		}
	}
	invalid := map[string]Filter{
		"unknown kind":         {Kind: "shoes"},
		"negative minor":       {MaxPriceMinor: n(-1)},
		"negative base":        {MaxPriceBase: n(-1)},
		"both prices":          {MaxPriceMinor: n(1), MaxPriceBase: n(1)},
		"minor with nft":       {Kind: KindNFT, MaxPriceMinor: n(1)},
		"base with goods":      {Kind: KindGoods, MaxPriceBase: n(1)},
		"query over 100 runes": {Query: strings.Repeat("é", 101)},
	}
	for name, f := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := f.Validate(); !errors.Is(err, ErrInvalidFilter) {
				t.Fatalf("got %v, want ErrInvalidFilter", err)
			}
		})
	}
}
