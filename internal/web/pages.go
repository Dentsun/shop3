package web

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/a-h/templ"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/db"
)

// productRow is one product as the pages show it.
type productRow struct {
	ID, Name, Category, Description, Price string
	Sizes                                  []string
	NFT                                    bool
	Stamp                                  int // 1 to 10: the stamp colour of an NFT until real art exists
}

// Label is the text in a product's placeholder tile.
func (p productRow) Label() string { return strings.ToUpper(strings.ReplaceAll(p.Category, "-", " ")) }

// productRows turns catalog products into rows. NFT stamp colours follow ID order, so a product keeps its colour
// whatever the page's sort.
func productRows(ps []catalog.Product) []productRow {
	var nftIDs []string
	for _, p := range ps {
		if p.Kind == catalog.KindNFT {
			nftIDs = append(nftIDs, p.ID)
		}
	}
	slices.Sort(nftIDs)
	rows := make([]productRow, len(ps))
	for i, p := range ps {
		rows[i] = productRow{ID: p.ID, Name: p.Name, Category: p.Category, Description: p.Description, Price: total(p.PriceMinor, p.PriceBase), Sizes: p.Sizes, NFT: p.Kind == catalog.KindNFT}
		if rows[i].NFT {
			n, _ := slices.BinarySearch(nftIDs, p.ID)
			rows[i].Stamp = n%10 + 1
		}
	}
	return rows
}

// orderRow is one line of the recent-orders table. It holds only what the page may show: no payer, delivery or card data.
type orderRow struct {
	ID, Kind, Total, Created string
	Status                   status
}

// status is an order status as the pages print it: a plain word, toned only when it is an exception.
type status struct {
	Word string
	Tone string // a class: "muted" for every settled state, "warn" or "neg" for an exception that needs a look
}

func orderStatus(s string) status {
	switch s {
	case "refunding":
		return status{Word: "Refunding", Tone: "warn"}
	case "capture_failed":
		return status{Word: "Capture failed", Tone: "neg"}
	case "refund_failed":
		return status{Word: "Refund failed", Tone: "neg"}
	}
	return status{Word: sentence(s), Tone: "muted"}
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	r := []rune(strings.ReplaceAll(s, "_", " "))
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// homePage is the front page: the two doors into the shop, the receipt art and the live order list.
type homePage struct {
	Goods, NFTs door
	Receipt     receipt
	Ticker      string
	Orders      []orderRow
	Bag         int
}

type door struct {
	Count int
	Blurb string // the categories, as a sentence
}

// receipt is the front page's printed receipt, drawn from real catalog prices.
type receipt struct {
	Lines          []receiptLine
	Total, AndAlso string
}

type receiptLine struct{ Name, Price string }

func newHomePage(ps []catalog.Product, orders []db.ListRecentOrdersRow) homePage {
	var goods, nfts []catalog.Product
	for _, p := range ps {
		if p.Kind == catalog.KindNFT {
			nfts = append(nfts, p)
		} else {
			goods = append(goods, p)
		}
	}
	h := homePage{
		Goods:  door{Count: len(goods), Blurb: categoryList(goods)},
		NFTs:   door{Count: len(nfts), Blurb: categoryList(nfts)},
		Orders: make([]orderRow, len(orders)),
	}
	// Two goods and one NFT: the receipt shows both rails, each in its own unit and never added together.
	var minor, base int64
	for _, p := range slices.Concat(goods[:min(2, len(goods))], nfts[:min(1, len(nfts))]) {
		h.Receipt.Lines = append(h.Receipt.Lines, receiptLine{Name: p.Name, Price: total(p.PriceMinor, p.PriceBase)})
		if p.PriceMinor != nil {
			minor += *p.PriceMinor
		} else if p.PriceBase != nil {
			base += *p.PriceBase
		}
	}
	switch {
	case minor > 0 && base > 0:
		h.Receipt.Total, h.Receipt.AndAlso = usd(minor), usdc(base)
	case minor > 0:
		h.Receipt.Total = usd(minor)
	case base > 0:
		h.Receipt.Total = usdc(base)
	}
	var words []string
	for _, c := range slices.Concat(categories(goods), categories(nfts)) {
		words = append(words, strings.ToUpper(strings.ReplaceAll(c, "-", " ")))
	}
	words = append(words, "PAID BY CARD", "PAID IN USDC")
	h.Ticker = strings.Repeat(strings.Join(words, " / ")+" / ", 9)
	for i, o := range orders {
		h.Orders[i] = orderRow{ID: o.ID, Kind: o.Kind, Status: orderStatus(o.Status), Total: total(o.TotalMinor, o.TotalBase), Created: o.CreatedAt.UTC().Format("2006-01-02 15:04:05")}
	}
	return h
}

// categories lists the products' categories once each, alphabetically: the catalog API orders by name, not by
// the seed file.
func categories(ps []catalog.Product) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Category)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// categoryList writes categories as a sentence: "Caps, hoodies, socks and tees".
func categoryList(ps []catalog.Product) string {
	cs := categories(ps)
	for i := range cs {
		cs[i] = strings.ReplaceAll(cs[i], "-", " ")
	}
	if len(cs) == 0 {
		return ""
	}
	s := cs[len(cs)-1]
	if len(cs) > 1 {
		s = strings.Join(cs[:len(cs)-1], ", ") + " and " + s
	}
	return sentence(s)
}

// swap makes a link fetch href with htmx and replace target with the same element from the answer, pushing the URL
// so Back works. The href stays, so the link still works where htmx does not run.
func swap(href, target string, current bool) templ.Attributes {
	a := templ.Attributes{"href": href, "hx-get": href, "hx-target": target, "hx-select": target, "hx-swap": "outerHTML", "hx-push-url": "true"}
	if current {
		a["aria-current"] = "page"
	}
	return a
}

func stampClass(n int) string { return "stamp-" + strconv.Itoa(n) }
