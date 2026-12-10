//go:build integration

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/db"
	"github.com/Dentsun/shop3/internal/dbtest"
)

// htmxSHA256 is the hash ADR 0029 records for the vendored htmx 2.0.11.
const htmxSHA256 = "d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717"

func orderID(n int) string { return fmt.Sprintf("ord_%032x", n) }

func TestPage_ShowsCatalogAndRecentOrders(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	cents, base := int64(3500), int64(1_500_000)
	store := catalog.NewStore(pool)
	if err := store.Seed(ctx, []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "tee", Category: "tees", PriceMinor: &cents},
		{ID: "cat-03", Kind: catalog.KindNFT, Name: "Arcade Cat", Description: "cat", Category: "cats", Image: "/static/products/cat-03.png", PriceBase: &base},
	}); err != nil {
		t.Fatal(err)
	}

	// 25 card orders, then an NFT order that is the newest of all. The page lists 20.
	q := db.New(pool)
	start := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	const approvalCode = "APPR42"
	for i := 1; i <= 25; i++ {
		err := q.InsertOrder(ctx, db.InsertOrderParams{
			ID: orderID(i), Kind: "goods", CheckoutSessionID: fmt.Sprintf("cs_%d", i), Items: []byte(`[]`), TotalMinor: 3500,
			ApprovalCode: &[]string{approvalCode}[0], Now: start.Add(time.Duration(i) * time.Second),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	deliverTo := "0x00000000000000000000000000000000deadbeef"
	if err := q.InsertNFTOrder(ctx, db.InsertNFTOrderParams{
		ID: orderID(100), Items: []byte(`[{"product_id":"cat-03","name":"Arcade Cat","image":"/static/products/cat-03.png","quantity":1,"unit_amount_base":1500000}]`), TotalBase: &base, DeliverTo: &deliverTo, Now: start.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	h := New(Deps{API: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") }), Catalog: store, DB: pool})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()

	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET /: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, want := range []string{
		"Paid", "1.50 USDC", `hx-trigger="every 2s"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The list is anonymous (ADR 0053): rows are told apart by their creation times, newest first.
	if strings.Contains(body, "ord_") || strings.Contains(body, "/orders/") {
		t.Error("front page names or links an order")
	}
	if strings.Contains(body, "2026-12-05 12:00:06") {
		t.Error("page lists a 21st order")
	}
	orders := body[strings.Index(body, `id="orders"`):]
	if n := strings.Count(orders, "<tr>") - 1; n != 20 { // minus the header row
		t.Errorf("page lists %d orders, want 20", n)
	}
	nft, o25, o7 := strings.Index(body, "2026-12-05 13:00:00"), strings.Index(body, "2026-12-05 12:00:25"), strings.Index(body, "2026-12-05 12:00:07")
	if nft < 0 || o25 < 0 || o7 < 0 || nft > o25 || o25 > o7 {
		t.Error("orders are not newest first")
	}
	// The order page reads its own explicit columns, so it can show no more than the list does.
	orderPage := httptest.NewRecorder()
	h.ServeHTTP(orderPage, httptest.NewRequest(http.MethodGet, "/orders/"+orderID(100), nil))
	if orderPage.Code != http.StatusOK || !strings.Contains(orderPage.Body.String(), `<img class="pixel" src="/static/products/cat-03.png" alt="Arcade Cat"><span>Arcade Cat × 1</span><span>1.50 USDC</span>`) {
		t.Errorf("GET /orders/%s: %d %s", orderID(100), orderPage.Code, orderPage.Body)
	}
	goodsPage := httptest.NewRecorder()
	h.ServeHTTP(goodsPage, httptest.NewRequest(http.MethodGet, "/orders/"+orderID(1), nil))
	missing := httptest.NewRecorder()
	h.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/orders/"+orderID(999), nil))
	if missing.Code != http.StatusNotFound {
		t.Errorf("unknown order: %d, want 404", missing.Code)
	}
	for name, page := range map[string]string{"/": body, "order " + orderID(100): orderPage.Body.String(), "order " + orderID(1): goodsPage.Body.String()} {
		page = strings.ReplaceAll(page, "/static/tokens.css", "") // the design tokens stylesheet, not a payment token
		for _, leaked := range []string{deliverTo, approvalCode, "cs_1", "Authorization", "token"} {
			if strings.Contains(page, leaked) {
				t.Errorf("%s shows %q", name, leaked)
			}
		}
	}

	shop := httptest.NewRecorder()
	h.ServeHTTP(shop, httptest.NewRequest(http.MethodGet, "/shop?kind=goods", nil))
	nfts := httptest.NewRecorder()
	h.ServeHTTP(nfts, httptest.NewRequest(http.MethodGet, "/shop?kind=nfts", nil))
	for _, want := range []string{"Black Tee (M)", "$35.00"} { // the catalog, each money kind in its own unit
		if !strings.Contains(shop.Body.String(), want) {
			t.Errorf("goods grid lacks %q", want)
		}
	}
	for _, want := range []string{"Arcade Cat", "1.50 USDC"} {
		if !strings.Contains(nfts.Body.String(), want) {
			t.Errorf("NFT grid lacks %q", want)
		}
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}

	asset := httptest.NewRecorder()
	h.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/static/htmx.min.js", nil))
	if sum := sha256.Sum256(asset.Body.Bytes()); asset.Code != http.StatusOK || hex.EncodeToString(sum[:]) != htmxSHA256 {
		t.Errorf("/static/htmx.min.js: %d, sha256 %x", asset.Code, sum)
	}

	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/healthz", nil),
		httptest.NewRequest(http.MethodPost, "/", nil),
		httptest.NewRequest(http.MethodGet, "/v1//orders", nil), // an unclean path reaches the API as sent
	} {
		other := httptest.NewRecorder()
		h.ServeHTTP(other, r)
		if other.Body.String() != "api" {
			t.Errorf("%s %s = %q, want the API's answer", r.Method, r.URL.Path, other.Body)
		}
	}
}

// A settled order's page shows the payout it read from its own row, and an unsettled one shows none.
func TestOrderPage_ShowsThePayoutOfASettledOrder(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	q := db.New(pool)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	const lifecycle, tx = "202612050000042", "0x5c504ed432cb51138bcf09aa5e8a410dd4a1e204ef84bfed1be16dfba1b22060"
	for i, status := range []string{"settled", "shipped"} {
		id := orderID(i + 1)
		if err := q.InsertOrder(ctx, db.InsertOrderParams{ID: id, Kind: "goods", CheckoutSessionID: fmt.Sprintf("cs_%d", i), Items: []byte(`[]`), TotalMinor: 3500,
			LifecycleID: &[]string{fmt.Sprintf("20261205000004%d", i+2)}[0], Now: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `update orders set status = 'shipped' where id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if status == "settled" {
			if _, err := pool.Exec(ctx, `update orders set lifecycle_id = $2 where id = $1`, id, lifecycle); err != nil {
				t.Fatal(err)
			}
			n, err := q.SettleOrders(ctx, db.SettleOrdersParams{PayoutDate: "2026-12-05", PayoutMinor: 9770, PayoutTx: tx, Now: now, LifecycleIds: []string{lifecycle}})
			if err != nil || n != 1 {
				t.Fatalf("settle: %d, %v", n, err)
			}
		}
	}
	h := New(Deps{API: http.NotFoundHandler(), Catalog: catalog.NewStore(pool), DB: pool})
	get := func(n int) string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders/"+orderID(n), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET order %d: %d", n, rec.Code)
		}
		return rec.Body.String()
	}
	settled, shipped := get(1), get(2)
	for _, want := range []string{`<span class="done">Paid out</span>`, `<p>Paid out $97.70 on 2026-12-05</p>`, `<code class="muted">` + tx + `</code>`} {
		if !strings.Contains(settled, want) {
			t.Errorf("the settled order's page lacks %q", want)
		}
	}
	if strings.Contains(settled, lifecycle) || strings.Contains(shipped, "Paid out") || strings.Contains(shipped, tx) {
		t.Error("a page shows a lifecycle ID, or a payout for an order that is not settled")
	}
}
