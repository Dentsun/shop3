package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Dentsun/shop3/internal/catalog"
)

// shopPageSize is how many tiles the shop shows first, and how many more each "Show more" adds.
const shopPageSize = 8

// URL values of the shop's kind switch. The page says "nfts"; the catalog says "nft".
const (
	kindGoods = "goods"
	kindNFTs  = "nfts"
)

// The shop's sort orders.
const (
	sortName = "name"
	sortLow  = "low"
	sortHigh = "high"
)

var errBadQuery = errors.New("bad query")

// shopQuery is the shop's URL: which kind, which order and how many tiles.
type shopQuery struct {
	Kind, Sort string
	Show       int
}

func parseShopQuery(q url.Values) (shopQuery, error) {
	s := shopQuery{Kind: cmp.Or(q.Get("kind"), kindGoods), Sort: cmp.Or(q.Get("sort"), sortName), Show: shopPageSize}
	if s.Kind != kindGoods && s.Kind != kindNFTs {
		return s, fmt.Errorf("%w: kind must be goods or nfts", errBadQuery)
	}
	if s.Sort != sortName && s.Sort != sortLow && s.Sort != sortHigh {
		return s, fmt.Errorf("%w: sort must be name, low or high", errBadQuery)
	}
	if v := q.Get("show"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return s, fmt.Errorf("%w: show must be a positive whole number", errBadQuery)
		}
		s.Show = n
	}
	return s, nil
}

// URL is the shop's address for the query. The default page size is left out, so the plain link stays short.
func (s shopQuery) URL() string {
	v := url.Values{"kind": {s.Kind}, "sort": {s.Sort}}
	if s.Show != shopPageSize {
		v.Set("show", strconv.Itoa(s.Show))
	}
	return "/shop?" + v.Encode()
}

// shopPage is the grid: the tiles shown, how many exist, and the query that shows more.
type shopPage struct {
	Query shopQuery
	Items []productRow
	Total int
	Bag   int
}

// newShopPage sorts and cuts the kind's products.
// shortcut: sorts and pages the whole kind in memory on every request; move the sort and limit into the catalog
// query once a kind holds hundreds of products.
func newShopPage(q shopQuery, ps []catalog.Product) shopPage {
	ps = slices.Clone(ps)
	price := func(p catalog.Product) int64 { return *cmp.Or(p.PriceMinor, p.PriceBase, new(int64)) }
	slices.SortStableFunc(ps, func(a, b catalog.Product) int {
		switch q.Sort {
		case sortLow:
			return cmp.Or(cmp.Compare(price(a), price(b)), naturalCompare(a.Name, b.Name))
		case sortHigh:
			return cmp.Or(cmp.Compare(price(b), price(a)), naturalCompare(a.Name, b.Name))
		}
		return naturalCompare(a.Name, b.Name)
	})
	rows := productRows(ps)
	return shopPage{Query: q, Items: rows[:min(q.Show, len(rows))], Total: len(rows)}
}

// Count is the footer line: "20 items. Showing 8." while some are hidden, "20 items." once all are shown.
func (s shopPage) Count() string {
	n := fmt.Sprintf("%d items.", s.Total)
	if s.Total == 1 {
		n = "1 item."
	}
	if len(s.Items) < s.Total {
		n += fmt.Sprintf(" Showing %d.", len(s.Items))
	}
	return n
}

// MoreURL is the address of "Show more", which adds the next tiles, or "" once everything is shown.
func (s shopPage) MoreURL() string {
	if len(s.Items) >= s.Total {
		return ""
	}
	q := s.Query
	q.Show = len(s.Items) + shopPageSize
	return q.URL()
}

// With returns the shop query with another kind or sort; either resets the paging.
func (s shopQuery) With(kind, sort string) shopQuery {
	return shopQuery{Kind: cmp.Or(kind, s.Kind), Sort: cmp.Or(sort, s.Sort), Show: shopPageSize}
}

// naturalCompare orders names with numbers by value, so "Cat #10" comes after "Cat #9".
func naturalCompare(a, b string) int {
	for a != "" && b != "" {
		da, dn := leadingDigits(a), leadingDigits(b)
		if da != "" && dn != "" {
			na, nb := strings.TrimLeft(da, "0"), strings.TrimLeft(dn, "0")
			if c := cmp.Or(cmp.Compare(len(na), len(nb)), strings.Compare(na, nb)); c != 0 {
				return c
			}
			a, b = a[len(da):], b[len(dn):]
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

// kindHeading names the kind on show, as the grid's heading and in its title.
func kindHeading(kind string) string {
	if kind == kindNFTs {
		return "NFTs"
	}
	return "Goods"
}

func shopTitle(kind string) string { return kindHeading(kind) + " · Shop3" }
