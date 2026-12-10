package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/db"
)

// fakeCatalog is the catalog with no database: a fixed list, filtered by kind like the store.
type fakeCatalog []catalog.Product

func (f fakeCatalog) Search(_ context.Context, flt catalog.Filter) ([]catalog.Product, error) {
	var out []catalog.Product
	for _, p := range f {
		if flt.Kind == "" || p.Kind == flt.Kind {
			out = append(out, p)
		}
	}
	return out, nil
}

func cents(n int64) *int64 { return &n }

// fixture has 10 goods (one tee in three sizes) and 10 NFTs whose names sort wrongly as plain text.
func fixture() fakeCatalog {
	img := func(name string) string { return "/static/products/" + name + ".png" }
	f := fakeCatalog{
		{ID: "tee-black-s", Kind: catalog.KindGoods, Name: "Black Tee (S)", Description: "Plain black cotton tee, small.", Category: "tees", Image: img("tee-black"), PriceMinor: cents(3500), Sizes: []string{"S"}},
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "Plain black cotton tee, medium.", Category: "tees", Image: img("tee-black"), PriceMinor: cents(3500), Sizes: []string{"M"}},
		{ID: "tee-black-l", Kind: catalog.KindGoods, Name: "Black Tee (L)", Description: "Plain black cotton tee, large.", Category: "tees", Image: img("tee-black"), PriceMinor: cents(3500), Sizes: []string{"L"}},
		{ID: "zip-hoodie-black", Kind: catalog.KindGoods, Name: "Black Zip Hoodie", Description: "Zip hoodie.", Category: "hoodies", Image: img("zip-hoodie-black"), PriceMinor: cents(6000), Sizes: []string{"S", "M", "L", "XL"}},
		{ID: "cap-black", Kind: catalog.KindGoods, Name: "Black Cap", Description: "Cap.", Category: "caps", Image: img("cap-black"), PriceMinor: cents(1800)},
		{ID: "cap-cream", Kind: catalog.KindGoods, Name: "Cream Cap", Description: "Cap.", Category: "caps", Image: img("cap-cream"), PriceMinor: cents(2000)},
		{ID: "beanie-mustard", Kind: catalog.KindGoods, Name: "Mustard Beanie", Description: "Beanie.", Category: "beanies", Image: img("beanie-mustard"), PriceMinor: cents(1500)},
		{ID: "beanie-forest-green", Kind: catalog.KindGoods, Name: "Forest Green Beanie", Description: "Beanie.", Category: "beanies", Image: img("beanie-forest-green"), PriceMinor: cents(1500)},
		{ID: "bucket-hat-black", Kind: catalog.KindGoods, Name: "Black Bucket Hat", Description: "Hat.", Category: "bucket-hats", Image: img("bucket-hat-black"), PriceMinor: cents(2200)},
		{ID: "bucket-hat-navy", Kind: catalog.KindGoods, Name: "Navy Bucket Hat", Description: "Hat.", Category: "bucket-hats", Image: img("bucket-hat-navy"), PriceMinor: cents(2200)},
	}
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("cat-%02d", i)
		f = append(f, catalog.Product{ID: id, Kind: catalog.KindNFT, Name: fmt.Sprintf("Pixel Cat #%d", i),
			Description: "A cat.", Category: "cats", Image: img(id), PriceBase: cents(int64(i) * 500_000)})
	}
	return f
}

func get(t *testing.T, h http.Handler, target string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec, rec.Body.String()
}

func renderString(t *testing.T, c templ.Component) string {
	t.Helper()
	var b strings.Builder
	if err := c.Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func newHandler() http.Handler {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") })
	return New(Deps{API: api, Catalog: fixture()})
}

func assertContains(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

// Every page shares the frame: the shop theme, the tokens, the vendored fonts and the testnet strip.
func assertFrame(t *testing.T, body string) {
	t.Helper()
	assertContains(t, body,
		`<html lang="en" data-theme="shop">`,
		`<link rel="stylesheet" href="/static/tokens.css">`,
		`<link rel="stylesheet" href="/static/style.css">`,
		`href="/static/fonts/InterVariable.woff2" as="font" type="font/woff2"`,
		`href="/static/fonts/JetBrainsMonoVariable.woff2" as="font" type="font/woff2"`,
		"TESTNET ONLY · NO REAL MONEY",
		`<div class="bar-end"><a href="/bag">Bag (`,
	)
	if strings.Contains(body, "style=") || strings.Contains(body, "<style") {
		t.Error("page has an inline style, which the Content-Security-Policy blocks")
	}
	if strings.Contains(body, "http://") || strings.Contains(body, "https://") {
		t.Error("page refers to another origin")
	}
}

func TestHomeView_DoorsReceiptMotionAndOrders(t *testing.T) {
	ps, _ := fixture().Search(context.Background(), catalog.Filter{})
	base := int64(1_500_000)
	body := renderString(t, homeView(newHomePage(ps, []db.ListRecentOrdersRow{
		{ID: "ord_1", Kind: "goods", Status: "shipped", TotalMinor: cents(3500), CreatedAt: time.Date(2026, 12, 6, 17, 4, 0, 0, time.UTC)},
		{ID: "ord_2", Kind: "nft", Status: "refunding", TotalBase: &base},
		{ID: "ord_3", Kind: "goods", Status: "capture_failed", TotalMinor: cents(900)},
	})))
	assertFrame(t, body)
	assertContains(t, body,
		"Things you can hold. Things you can prove.",
		`hx-get="/shop?kind=goods&amp;sort=name"`, `hx-get="/shop?kind=nfts&amp;sort=name"`,
		"Beanies, bucket hats, caps, hoodies and tees · 10 items", "Cats, priced in USDC · 10 items",
		// the receipt prints real catalog prices; each rail keeps its own unit
		"<span>Black Tee (S)</span><span>$35.00</span>", "<span>Total</span><span>$70.00</span>", "<span>and</span><span>0.50 USDC</span>",
		"BEANIES / BUCKET HATS / CAPS / HOODIES / TEES / CATS / PAID BY CARD / PAID IN USDC / ",
		`class="hero-text mv"`, `class="ticker" aria-hidden="true"`,
		// the front page keeps its receipt, stamp, discs and doors through the design refresh (ADR 0052)
		`class="receipt mv"`, `<span class="receipt-head">SHOP3</span>`,
		`class="ring mv"`, `class="paid mv">PAID`, `class="fly fly-6 mv"`,
		`class="door door-light mv"`, `class="door door-dark mv"`,
		// the live order list keeps its 2-second poll on `/`
		`id="orders" class="wrap panel" hx-get="/" hx-select="#orders" hx-swap="outerHTML" hx-trigger="every 2s"`,
		`<div class="band"><span class="chip">`, "<h2>Recent orders</h2>",
		// status is a plain word: quiet when settled, named in colour only as an exception
		`<td class="muted">Shipped</td>`, `<td class="warn">Refunding</td>`, `<td class="neg">Capture failed</td>`,
		"1.50 USDC", "2026-12-06 17:04:00",
	)
	// anonymous: an order's page shows its buyer's address, so the front page never names or links an order (ADR 0053)
	for _, id := range []string{"ord_1", "ord_2", "ord_3", "/orders/"} {
		if strings.Contains(body, id) {
			t.Errorf("front page shows %q", id)
		}
	}
	for _, pill := range []string{"pill", "badge", "dot"} {
		if strings.Contains(body, pill) {
			t.Errorf("status drawn as a %s", pill)
		}
	}

	empty := renderString(t, homeView(newHomePage(ps, nil)))
	assertContains(t, empty, "No orders yet.")
}

func TestPages_HeadersFontsAndRouting(t *testing.T) {
	h := newHandler()
	rec, _ := get(t, h, "/shop")
	if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "font-src 'self'") || !strings.Contains(got, "style-src 'self'") || !strings.Contains(got, "img-src 'self';") || strings.Contains(got, "unsafe") {
		t.Errorf("Content-Security-Policy = %q", got)
	}
	for _, path := range []string{"/static/tokens.css", "/static/style.css", "/static/fonts/InterVariable.woff2", "/static/fonts/JetBrainsMonoVariable.woff2", "/static/fonts/LICENSE-Inter.txt", "/static/fonts/LICENSE-JetBrainsMono.txt"} {
		if rec, _ := get(t, h, path); rec.Code != http.StatusOK {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec, _ := get(t, h, "/static/products/cat-01.png"); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
		t.Errorf("product picture: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec, _ := get(t, h, "/static/fonts/InterVariable.woff2"); rec.Header().Get("Content-Type") != "font/woff2" {
		t.Errorf("woff2 Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if _, css := get(t, h, "/static/tokens.css"); !strings.Contains(css, `url("fonts/InterVariable.woff2")`) {
		t.Error("tokens.css does not load the fonts beside it")
	}
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/shop", nil),
		httptest.NewRequest(http.MethodGet, "/v1/products", nil),
		httptest.NewRequest(http.MethodGet, "/shopping", nil),
	} {
		other := httptest.NewRecorder()
		h.ServeHTTP(other, r)
		if other.Body.String() != "api" {
			t.Errorf("%s %s = %q, want the API's answer", r.Method, r.URL.Path, other.Body)
		}
	}
}
