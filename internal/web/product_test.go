package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Dentsun/shop3/internal/catalog"
)

// A name that ends in "(M)" is only text: the size choice comes from the catalog's sizes field.
func TestProductPage_SizesFromCatalog(t *testing.T) {
	ps := []catalog.Product{
		{ID: "tee-a-m", Kind: catalog.KindGoods, Name: "A Tee (M)", Category: "tees", PriceMinor: cents(100)},
		{ID: "tee-a-l", Kind: catalog.KindGoods, Name: "A Tee (L)", Category: "tees", PriceMinor: cents(100)},
		{ID: "tee-b-m", Kind: catalog.KindGoods, Name: "B Tee (M)", Category: "tees", PriceMinor: cents(100), Sizes: []string{"M"}},
		{ID: "tee-b-l", Kind: catalog.KindGoods, Name: "B Tee (L)", Category: "tees", PriceMinor: cents(100), Sizes: []string{"L"}},
		{ID: "tee-c", Kind: catalog.KindGoods, Name: "C Tee", Category: "tees", PriceMinor: cents(100), Sizes: []string{"S", "M"}},
	}
	p, ok := newProductPage("tee-a-m", ps)
	if !ok || len(p.Sizes) != 0 || p.Title != "A Tee (M)" {
		t.Errorf("sizes empty in the catalog: title %q, tiles %v", p.Title, p.Sizes)
	}
	p, _ = newProductPage("tee-b-l", ps)
	if p.Title != "B Tee" || len(p.Sizes) != 2 || p.Sizes[0].ID != "tee-b-m" || p.Sizes[1].ID != "tee-b-l" || !p.Sizes[1].Current {
		t.Errorf("sizes M and L in the catalog: title %q, tiles %+v", p.Title, p.Sizes)
	}
	p, _ = newProductPage("tee-c", ps)
	if p.Title != "C Tee" || len(p.Sizes) != 2 || p.Sizes[0].Size != "S" || p.Sizes[1].Size != "M" || p.Sizes[0].ID != "tee-c" {
		t.Errorf("one product with two sizes: title %q, tiles %+v", p.Title, p.Sizes)
	}
}

func TestProductPage_SizesAndAddToBag(t *testing.T) {
	rec, body := get(t, newHandler(), "/products/tee-black-m")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /products/tee-black-m: %d", rec.Code)
	}
	assertFrame(t, body)
	assertContains(t, body,
		`<h1 class="title">Black Tee</h1>`, `<span class="price-lg">$35.00</span>`, "Plain black cotton tee, medium.",
		`<a class="back" href="/shop?kind=goods&amp;sort=name">Back to shop</a>`,
		`<div class="art-goods"><img src="/static/products/tee-black.png" alt="Black Tee (M)"></div>`, "<code>tee-black-m</code>",
		`hx-get="/products/tee-black-s" hx-push-url="true" hx-select="#page" hx-swap="outerHTML" hx-target="#page">S</a>`,
		`<a aria-current="page" href="/products/tee-black-m"`,
	)
	if strings.Index(body, ">S</a>") > strings.Index(body, ">M</a>") || strings.Index(body, ">M</a>") > strings.Index(body, ">L</a>") {
		t.Error("sizes are not in S, M, L order")
	}
	// Goods add the product of the size on show; the form posts only the product and a fresh key.
	assertContains(t, body, `<form method="post" action="/bag"><input type="hidden" name="product_id" value="tee-black-m"> <input type="hidden" name="key" value="pk_`,
		`<button type="submit" class="btn">Add to bag</button>`)

	_, cap := get(t, newHandler(), "/products/cap-black")
	if strings.Contains(cap, `class="sizes"`) {
		t.Error("a product without sizes shows size tiles")
	}
	_, nft := get(t, newHandler(), "/products/cat-03")
	assertContains(t, nft, `<div class="art-nft"><img class="pixel" src="/static/products/cat-03.png" alt="Pixel Cat #3"></div>`, "1.50 USDC", `href="/shop?kind=nfts&amp;sort=name"`)
	if strings.Contains(nft, "Add to bag") {
		t.Error("an NFT offers the bag; NFTs are sold over x402 only")
	}

	if rec, _ := get(t, newHandler(), "/products/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown product: %d, want 404", rec.Code)
	}
}
