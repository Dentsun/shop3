package web

import (
	"cmp"
	"slices"
	"strings"

	"github.com/Dentsun/shop3/internal/catalog"
)

// sizeOrder ranks the common clothing sizes; any other size follows them in the order the catalog lists it.
var sizeOrder = []string{"XS", "S", "M", "L", "XL"}

// productPage is one product, with the size choice its catalog entry offers.
type productPage struct {
	Product productRow
	Title   string // the name without its size, when the catalog lists one
	Back    string // the shop page this product is listed on
	Sizes   []sizeTile
	AddKey  string // the idempotency key of the Add to bag form, new at each render
	Bag     int
}

type sizeTile struct {
	Size, ID string
	Current  bool
}

// newProductPage finds id among ps, or returns false.
// Sizes come only from the catalog's sizes field. A product sold per size ("Black Tee (M)", sizes [M]) is grouped with
// the products in its category whose name, minus their own size, is the same.
func newProductPage(id string, ps []catalog.Product) (productPage, bool) {
	rows := productRows(ps)
	i := slices.IndexFunc(rows, func(r productRow) bool { return r.ID == id })
	if i < 0 {
		return productPage{}, false
	}
	p := productPage{Product: rows[i], Title: baseName(rows[i]), Back: shopQuery{Kind: kindGoods, Sort: sortName, Show: shopPageSize}.URL()}
	if p.Product.NFT {
		p.Back = shopQuery{Kind: kindNFTs, Sort: sortName, Show: shopPageSize}.URL()
	}
	if len(p.Product.Sizes) == 0 {
		return p, true
	}
	for _, r := range rows {
		if r.Category != p.Product.Category || baseName(r) != p.Title {
			continue
		}
		for _, z := range r.Sizes {
			p.Sizes = append(p.Sizes, sizeTile{Size: z, ID: r.ID, Current: r.ID == id})
		}
	}
	slices.SortStableFunc(p.Sizes, func(a, b sizeTile) int { return cmp.Compare(sizeRank(a.Size), sizeRank(b.Size)) })
	return p, true
}

// baseName is the name without the " (M)" that says the product's own size. A product with several sizes, or none,
// keeps its whole name.
func baseName(r productRow) string {
	if len(r.Sizes) != 1 {
		return r.Name
	}
	return strings.TrimSuffix(r.Name, " ("+r.Sizes[0]+")")
}

func sizeRank(s string) int {
	if i := slices.Index(sizeOrder, s); i >= 0 {
		return i
	}
	return len(sizeOrder)
}
