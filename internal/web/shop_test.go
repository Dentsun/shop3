package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestShopPage_GoodsGridSortAndCount(t *testing.T) {
	h := newHandler()
	rec, body := get(t, h, "/shop?kind=goods")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /shop: %d %s", rec.Code, body)
	}
	assertFrame(t, body)
	assertContains(t, body,
		`<a aria-current="page" href="/shop?kind=goods&amp;sort=name" hx-get="/shop?kind=goods&amp;sort=name" hx-push-url="true" hx-select="#page" hx-swap="outerHTML" hx-target="#page">Goods</a>`,
		`<h1 class="title">Goods</h1>`,
		`<summary aria-label="Sort">`,
		`hx-get="/shop?kind=goods&amp;sort=low" hx-push-url="true" hx-select="#shop" hx-swap="outerHTML" hx-target="#shop"`,
		`hx-get="/shop?kind=goods&amp;sort=high"`,
		`<span>10 items. Showing 8.</span>`,
		`hx-get="/shop?kind=goods&amp;show=16&amp;sort=name"`, // Show more
		`<div class="art-goods"><img src="/static/products/tee-black.png" alt="Black Tee (S)"></div>`,
		`href="/products/cap-black"`,
	)
	if strings.Contains(body, "Pixel Cat") {
		t.Error("goods grid lists an NFT")
	}
	if got := strings.Count(body, `class="tile"`); got != 8 {
		t.Errorf("grid shows %d tiles, want 8", got)
	}

	_, all := get(t, h, "/shop?kind=goods&sort=low&show=16")
	assertContains(t, all, "<span>10 items.</span>", `<a aria-current="page" href="/shop?kind=goods&amp;sort=low"`)
	if strings.Contains(all, "Show more") {
		t.Error("Show more offered with every item shown")
	}
	if strings.Index(all, "Forest Green Beanie") > strings.Index(all, "Black Cap") || strings.Index(all, "Black Cap") > strings.Index(all, "Black Zip Hoodie") {
		t.Error("price, low to high is out of order")
	}
}

func TestShopPage_NFTsSquarePixelPicturesInUSDC(t *testing.T) {
	_, body := get(t, newHandler(), "/shop?kind=nfts&show=10")
	assertContains(t, body, `<h1 class="title">NFTs</h1>`, `<a aria-current="page" href="/shop?kind=nfts&amp;sort=name"`, `<div class="art-nft"><img class="pixel" src="/static/products/cat-01.png" alt="Pixel Cat #1"></div>`, "0.50 USDC", "5.00 USDC", "<span>10 items.</span>")
	if strings.Index(body, "Cat #9<") > strings.Index(body, "Cat #10<") {
		t.Error("names with numbers sort as text: #10 before #9")
	}
	if strings.Contains(body, "art-goods") {
		t.Error("NFT grid shows a goods tile")
	}
}

func TestShopPage_RejectsUnknownQuery(t *testing.T) {
	for _, q := range []string{"kind=shoes", "sort=random", "show=0", "show=x"} {
		if rec, _ := get(t, newHandler(), "/shop?"+q); rec.Code != http.StatusBadRequest {
			t.Errorf("/shop?%s: %d, want 400", q, rec.Code)
		}
	}
}

func TestNaturalCompare(t *testing.T) {
	names := []string{"Cat #10", "Cat #2", "Cat #1", "Black Tee", "Cat #02x"}
	slices.SortFunc(names, naturalCompare)
	want := []string{"Black Tee", "Cat #1", "Cat #2", "Cat #02x", "Cat #10"}
	if !slices.Equal(names, want) {
		t.Errorf("got %q, want %q", names, want)
	}
}

func TestShopQuery_URLRoundTrip(t *testing.T) {
	q := shopQuery{Kind: kindNFTs, Sort: sortHigh, Show: 16}
	u, _ := url.Parse(q.URL())
	got, err := parseShopQuery(u.Query())
	if err != nil || got != q {
		t.Errorf("round trip: %+v, %v", got, err)
	}
}
