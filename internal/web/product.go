package web

import (
	"cmp"
	"regexp"
	"slices"

	"github.com/Dentsun/shop3/internal/catalog"
)

// sizeSuffix finds a clothing size at the end of a product name: "Black Tee (M)".
var sizeSuffix = regexp.MustCompile(`^(.+) \((XS|S|M|L|XL)\)$`)

var sizeOrder = []string{"XS", "S", "M", "L", "XL"}

// productPage is one product, with its other sizes when the catalog has them.
type productPage struct {
	Product productRow
	Title   string // the name without its size, when it has one
	Back    string // the shop page this product is listed on
	Sizes   []sizeTile
}

type sizeTile struct {
	Size, ID string
	Current  bool
}

// newProductPage finds id among ps, or returns false.
// shortcut: sizes are read from the "(M)" in product names, since the catalog has no variant field; add a variant
// group to the catalog when products need sizes the name cannot carry.
func newProductPage(id string, ps []catalog.Product) (productPage, bool) {
	rows := productRows(ps)
	i := slices.IndexFunc(rows, func(r productRow) bool { return r.ID == id })
	if i < 0 {
		return productPage{}, false
	}
	p := productPage{Product: rows[i], Title: rows[i].Name, Back: shopQuery{Kind: kindGoods, Sort: sortName, Show: shopPageSize}.URL()}
	if p.Product.NFT {
		p.Back = shopQuery{Kind: kindNFTs, Sort: sortName, Show: shopPageSize}.URL()
	}
	m := sizeSuffix.FindStringSubmatch(p.Product.Name)
	if m == nil {
		return p, true
	}
	p.Title = m[1]
	for _, r := range rows {
		if o := sizeSuffix.FindStringSubmatch(r.Name); o != nil && o[1] == m[1] && r.Category == p.Product.Category {
			p.Sizes = append(p.Sizes, sizeTile{Size: o[2], ID: r.ID, Current: r.ID == id})
		}
	}
	slices.SortFunc(p.Sizes, func(a, b sizeTile) int {
		return cmp.Compare(slices.Index(sizeOrder, a.Size), slices.Index(sizeOrder, b.Size))
	})
	return p, true
}
