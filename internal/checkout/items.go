package checkout

import (
	"context"
	"errors"
	"fmt"

	"github.com/Dentsun/shop3/internal/catalog"
)

// Limits keep totals below the acquirer's 999999999999 maximum, assuming catalog prices stay small: 20 lines of 100 units each.
const (
	MaxItems    = 20
	MaxQuantity = 100
)

// ItemInput is one requested line: a product and how many.
type ItemInput struct {
	ProductID string
	Quantity  int
}

// InputError is a request the caller must fix, as opposed to a session that is merely not ready for payment.
type InputError struct {
	Param   string // RFC 9535 JSONPath
	Message string
}

func (e *InputError) Error() string { return e.Message }

// Item is a priced line. Name, picture and unit price are copied from the catalog when the session is written and
// never read back from it, so a later catalog change does not alter the session (P5).
type Item struct {
	ID         string `json:"id"`
	ProductID  string `json:"product_id"`
	Name       string `json:"name"`
	Image      string `json:"image,omitempty"` // the picture path on the shop, empty on lines written before pictures
	UnitAmount int64  `json:"unit_amount"`     // USD cents
	Quantity   int    `json:"quantity"`
}

// Message tells the payer why a session is not ready.
type Message struct {
	Code    string `json:"code"`
	Content string `json:"content"`
	Param   string `json:"param,omitempty"`
}

type lookupFunc func(ctx context.Context, id string) (catalog.Product, error)

// price turns requested lines into priced ones. An unknown product, an NFT or an empty list is a message, not an
// error: the session is still made, as not_ready_for_payment.
func price(ctx context.Context, lookup lookupFunc, in []ItemInput) (items []Item, msgs []Message, total int64, err error) {
	if len(in) > MaxItems {
		return nil, nil, 0, &InputError{"$.line_items", fmt.Sprintf("at most %d line items", MaxItems)}
	}
	items = []Item{}
	msgs = []Message{}
	if len(in) == 0 {
		msgs = append(msgs, Message{Code: "missing", Content: "add at least one item", Param: "$.line_items"})
	}
	for i, it := range in {
		param := fmt.Sprintf("$.line_items[%d]", i)
		if it.ProductID == "" {
			return nil, nil, 0, &InputError{param + ".id", "item id is required"}
		}
		if !catalog.ValidID(it.ProductID) {
			return nil, nil, 0, &InputError{param + ".id", "item id is not a valid product ID"}
		}
		if it.Quantity < 1 || it.Quantity > MaxQuantity {
			return nil, nil, 0, &InputError{param + ".quantity", fmt.Sprintf("quantity must be from 1 to %d", MaxQuantity)}
		}
		p, err := lookup(ctx, it.ProductID)
		switch {
		case errors.Is(err, catalog.ErrNotFound):
			msgs = append(msgs, Message{Code: "not_found", Content: "no product " + it.ProductID, Param: param})
			continue
		case err != nil:
			return nil, nil, 0, err
		case p.Kind != catalog.KindGoods:
			msgs = append(msgs, Message{Code: "unsupported",
				Content: p.ID + " is an NFT: buy it over x402 at its purchase URL, not through a checkout session", Param: param})
			continue
		}
		items = append(items, Item{
			ID: fmt.Sprintf("li_%d", i+1), ProductID: p.ID, Name: p.Name, Image: p.Image, UnitAmount: *p.PriceMinor, Quantity: it.Quantity,
		})
		total += *p.PriceMinor * int64(it.Quantity)
	}
	return items, msgs, total, nil
}
