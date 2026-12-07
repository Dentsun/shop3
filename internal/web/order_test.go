package web

import (
	"strings"
	"testing"

	"github.com/Dentsun/shop3/internal/db"
)

func TestOrderView_StatusLineMoneyOutAndPolling(t *testing.T) {
	items := []byte(`[{"id":"li_1","product_id":"tee-black-m","name":"Black Tee (M)","unit_amount":3500,"quantity":2},{"id":"li_2","product_id":"socks-grey","name":"Grey Wool Socks","unit_amount":900,"quantity":1}]`)
	page := func(status string) string {
		p, err := newOrderPage(db.GetOrderForPageRow{ID: "ord_9", Kind: "goods", Status: status, Items: items, TotalMinor: cents(7900)})
		if err != nil {
			t.Fatal(err)
		}
		return renderString(t, orderView(p))
	}

	paid := page("paid")
	assertFrame(t, paid)
	assertContains(t, paid,
		`<h1 class="display">Thank you.</h1>`, `<code class="muted">ord_9</code>`,
		`<div id="live" class="live" hx-get="/orders/ord_9" hx-select="#live" hx-swap="outerHTML" hx-trigger="every 2s"><div class="steps">`,
		`<span class="done">Paid</span><span class="rule"></span> <span class="muted">Shipping soon</span>`,
		"<span>Black Tee (M) × 2</span><span>$70.00</span>", "<span>Grey Wool Socks × 1</span><span>$9.00</span>",
		`<div class="sum"><span>Total</span><span>$79.00</span></div>`,
		`<a class="back" href="/shop">Keep shopping</a>`,
	)
	if strings.Contains(paid, "−") {
		t.Error("a paid order shows money out")
	}

	shipped := page("shipped")
	assertContains(t, shipped, `<span class="done">Paid</span><span class="rule"></span> <span class="done">Shipped</span>`)
	if strings.Contains(shipped, "hx-trigger") {
		t.Error("a shipped order keeps polling")
	}

	refunded := page("refunded")
	assertContains(t, refunded, `<span class="done muted">Refunded</span>`, `<span>Refunded</span><span class="neg">`+"−"+`$79.00</span>`)
	if strings.Contains(refunded, "-$79.00") {
		t.Error("money out uses a hyphen, not U+2212")
	}
	assertContains(t, page("refund_failed"), `<span class="done neg">Refund failed</span>`)

	base := int64(1_500_000)
	nft, err := newOrderPage(db.GetOrderForPageRow{ID: "ord_8", Kind: "nft", Status: "paid", TotalBase: &base,
		Items: []byte(`[{"product_id":"stamp-03","name":"Shop3 Receipt Stamp #3","quantity":1,"unit_amount_base":1500000}]`)})
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, renderString(t, orderView(nft)), "Delivery soon", "<span>Shop3 Receipt Stamp #3 × 1</span><span>1.50 USDC</span>")
}
