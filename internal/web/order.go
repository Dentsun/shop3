package web

import (
	"encoding/json"
	"fmt"

	"github.com/a-h/templ"

	"github.com/Dentsun/shop3/internal/checkout"
	"github.com/Dentsun/shop3/internal/db"
)

// orderPage is one order: its lines, total and where it is in its life.
type orderPage struct {
	ID     string
	NFT    bool
	Status string // as stored
	Lines  []orderLine
	Total  string
	Refund string // the amount sent back, with a minus sign, once the order is refunded
	ShipTo *checkout.Address
	Payout *payout // set once the acquirer has paid the order out
	Bag    int
}

// payout is the acquirer's payout that settled an order: the whole business day's payout, not this order's share, and
// the transfer that paid it, as text (the shop has no explorer URL to link it to).
type payout struct{ Line, Tx string }

// orderLine is one line: Name carries the quantity, Product is the bare name the picture's alt text uses.
type orderLine struct{ Name, Amount, Product, Image string }

// pageItem reads either kind of stored order line: goods carry unit_amount in cents, NFTs unit_amount_base.
type pageItem struct {
	Name           string `json:"name"`
	Image          string `json:"image"`
	Quantity       int    `json:"quantity"`
	UnitAmount     *int64 `json:"unit_amount"`
	UnitAmountBase *int64 `json:"unit_amount_base"`
}

func newOrderPage(o db.GetOrderForPageRow) (orderPage, error) {
	var items []pageItem
	if err := json.Unmarshal(o.Items, &items); err != nil {
		return orderPage{}, fmt.Errorf("decode order %s items: %w", o.ID, err)
	}
	p := orderPage{ID: o.ID, NFT: o.Kind == "nft", Status: o.Status, Total: total(o.TotalMinor, o.TotalBase)}
	for _, it := range items {
		q := int64(it.Quantity)
		var amount string
		switch {
		case it.UnitAmount != nil:
			amount = usd(*it.UnitAmount * q)
		case it.UnitAmountBase != nil:
			amount = usdc(*it.UnitAmountBase * q)
		}
		p.Lines = append(p.Lines, orderLine{Name: fmt.Sprintf("%s × %d", it.Name, it.Quantity), Amount: amount, Product: it.Name, Image: it.Image})
	}
	if o.Status == "refunded" {
		p.Refund = minus(p.Total) // refunds are always of the whole total
	}
	if o.ShipTo != nil {
		if err := json.Unmarshal(o.ShipTo, &p.ShipTo); err != nil {
			return orderPage{}, fmt.Errorf("decode order %s ship-to: %w", o.ID, err)
		}
	}
	if o.Status == "settled" && o.PayoutMinor != nil && o.PayoutTx != nil {
		p.Payout = &payout{Line: "Paid out " + usd(*o.PayoutMinor) + " on " + o.PayoutDate, Tx: *o.PayoutTx}
	}
	return p, nil
}

// Live is true while the order's status can still change on its own, so the page keeps polling it.
func (o orderPage) Live() bool { return o.Status == "paid" || o.Status == "refunding" }

// Steps is the order's progress line, or nil when the order left the normal path; Exception then names where it is.
func (o orderPage) Steps() []step {
	last := "Shipped"
	if o.NFT {
		last = "Delivered"
	}
	switch o.Status {
	case "paid":
		soon := "Shipping soon"
		if o.NFT {
			soon = "Delivery soon"
		}
		return []step{{"Paid", true}, {soon, false}}
	case "shipped", "delivered":
		return []step{{"Paid", true}, {last, true}}
	case "settled":
		return []step{{"Paid", true}, {"Shipped", true}, {"Paid out", true}}
	}
	return nil
}

// Poll makes the status line and the lines refresh themselves every 2 seconds while the order can still move.
func (o orderPage) Poll() templ.Attributes {
	if !o.Live() {
		return nil
	}
	return templ.Attributes{"hx-get": "/orders/" + o.ID, "hx-select": "#live", "hx-swap": "outerHTML", "hx-trigger": "every 2s"}
}

// Exception is the status word of an order off the normal path.
func (o orderPage) Exception() status { return orderStatus(o.Status) }

type step struct {
	Word string
	Done bool
}
