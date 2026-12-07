package web

import (
	"net/http"
	"strings"
	"testing"
)

func TestProductPage_SizesAndNoBag(t *testing.T) {
	rec, body := get(t, newHandler(), "/products/tee-black-m")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /products/tee-black-m: %d", rec.Code)
	}
	assertFrame(t, body)
	assertContains(t, body,
		`<h1 class="title">Black Tee</h1>`, `<span class="price-lg">$35.00</span>`, "Plain black cotton tee, medium.",
		`<a class="back" href="/shop?kind=goods&amp;sort=name">Back to shop</a>`,
		`<div class="art-goods">`, "<code>tee-black-m</code>",
		`hx-get="/products/tee-black-s" hx-push-url="true" hx-select="#page" hx-swap="outerHTML" hx-target="#page">S</a>`,
		`<a aria-current="page" href="/products/tee-black-m"`,
	)
	if strings.Index(body, ">S</a>") > strings.Index(body, ">M</a>") || strings.Index(body, ">M</a>") > strings.Index(body, ">L</a>") {
		t.Error("sizes are not in S, M, L order")
	}
	if strings.Contains(body, "Add to bag") || strings.Contains(body, "Bag (") {
		t.Error("page offers a bag the shop does not have")
	}

	_, cap := get(t, newHandler(), "/products/cap-black")
	if strings.Contains(cap, `class="sizes"`) {
		t.Error("a product without sizes shows size tiles")
	}
	_, nft := get(t, newHandler(), "/products/stamp-03")
	assertContains(t, nft, `<div class="art-nft"><span class="stamp stamp-3"></span></div>`, "1.50 USDC", `href="/shop?kind=nfts&amp;sort=name"`)

	if rec, _ := get(t, newHandler(), "/products/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown product: %d, want 404", rec.Code)
	}
}
