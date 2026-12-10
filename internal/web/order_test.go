package web

import (
	"strings"
	"testing"

	"github.com/Dentsun/shop3/internal/db"
)

func TestOrderView_StatusLineMoneyOutAndPolling(t *testing.T) {
	items := []byte(`[{"id":"li_1","product_id":"tee-black-m","name":"Black Tee (M)","image":"/static/products/tee-black.png","unit_amount":3500,"quantity":2},{"id":"li_2","product_id":"beanie-mustard","name":"Mustard Beanie","unit_amount":900,"quantity":1}]`)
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
		`<div><img src="/static/products/tee-black.png" alt="Black Tee (M)"><span>Black Tee (M) × 2</span><span>$70.00</span></div>`,
		// a line written before pictures shows none
		"<div><span>Mustard Beanie × 1</span><span>$9.00</span></div>",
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
		Items: []byte(`[{"product_id":"cat-03","name":"Arcade Cat","image":"/static/products/cat-03.png","quantity":1,"unit_amount_base":1500000}]`)})
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, renderString(t, orderView(nft)), "Delivery soon", `<img class="pixel" src="/static/products/cat-03.png" alt="Arcade Cat"><span>Arcade Cat × 1</span><span>1.50 USDC</span>`)
}

func TestOrderView_ShowsShipTo(t *testing.T) {
	items := []byte(`[{"id":"li_1","product_id":"tee-black-m","name":"Black Tee (M)","unit_amount":3500,"quantity":1}]`)
	shipTo := []byte(`{"name":"Ada Lovelace","line_one":"1 Main St","line_two":"Apt <2>","city":"Springfield","state":"IL","postal_code":"62701","country":"US"}`)
	p, err := newOrderPage(db.GetOrderForPageRow{ID: "ord_9", Kind: "goods", Status: "paid", Items: items, TotalMinor: cents(3500), ShipTo: shipTo})
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, renderString(t, orderView(p)),
		`<section class="ship-to"><span class="eyebrow">SHIP TO</span><address>Ada Lovelace<br>1 Main St<br>Apt &lt;2&gt;<br>Springfield, IL 62701<br>US</address></section>`)

	p, err = newOrderPage(db.GetOrderForPageRow{ID: "ord_9", Kind: "goods", Status: "paid", Items: items, TotalMinor: cents(3500)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(renderString(t, orderView(p)), "SHIP TO") {
		t.Error("an order without an address shows a Ship to section")
	}
}

func TestOrderView_SettledShowsThePayout(t *testing.T) {
	items := []byte(`[{"id":"li_1","product_id":"tee-black-m","name":"Black Tee (M)","unit_amount":3500,"quantity":1}]`)
	minor, tx := int64(9770), "0x5c504ed432cb51138bcf09aa5e8a410dd4a1e204ef84bfed1be16dfba1b22060"
	p, err := newOrderPage(db.GetOrderForPageRow{ID: "ord_9", Kind: "goods", Status: "settled", Items: items, TotalMinor: cents(3500),
		PayoutDate: "2026-12-05", PayoutMinor: &minor, PayoutTx: &tx})
	if err != nil {
		t.Fatal(err)
	}
	html := renderString(t, orderView(p))
	assertContains(t, html,
		`<span class="done">Paid</span><span class="rule"></span> <span class="done">Shipped</span><span class="rule"></span> <span class="done">Paid out</span>`,
		`<section class="payout"><span class="eyebrow">PAID OUT</span><p>Paid out $97.70 on 2026-12-05</p><code class="muted">`+tx+`</code>`,
	)
	if strings.Contains(html, "hx-trigger") {
		t.Error("a settled order keeps polling")
	}
	if strings.Contains(html, "<a href=\"http") {
		t.Error("the transfer hash links nowhere: the shop has no explorer URL")
	}

	// Only a settled order shows a payout: a refunded one keeps its payout columns but is not "paid out".
	p, err = newOrderPage(db.GetOrderForPageRow{ID: "ord_9", Kind: "goods", Status: "refunded", Items: items, TotalMinor: cents(3500),
		PayoutDate: "2026-12-05", PayoutMinor: &minor, PayoutTx: &tx})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(renderString(t, orderView(p)), "Paid out") {
		t.Error("a refunded order shows a payout")
	}
	if got := orderStatus("settled"); got.Word != "Settled" || got.Tone != "muted" {
		t.Errorf("settled in a list: %+v", got)
	}
}
