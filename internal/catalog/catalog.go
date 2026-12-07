// Package catalog holds the shop's products: the seed file, its validation and the Postgres store.
package catalog

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Product kinds.
const (
	KindGoods = "goods"
	KindNFT   = "nft"
)

const (
	maxIDLength    = 64
	maxQueryLength = 100
	maxSizes       = 10
	maxSizeLength  = 8
)

var (
	// ErrNotFound means no active product has the ID.
	ErrNotFound = errors.New("product not found")
	// ErrInvalidFilter means the search filter is contradictory or out of range.
	ErrInvalidFilter = errors.New("invalid filter")

	idPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

//go:embed catalog.yaml
var embedded []byte

// Product is one item for sale. Goods are priced in USD cents, NFTs in USDC base units, and the two are never converted.
type Product struct {
	ID          string `yaml:"id"`
	Kind        string `yaml:"kind"`
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Category    string `yaml:"category"`
	Image       string `yaml:"image"`
	PriceMinor  *int64 `yaml:"price_minor"` // USD cents, goods only
	PriceBase   *int64 `yaml:"price_base"`  // USDC base units, NFTs only
	// Sizes the product is sold in, in display order. Goods only; empty means no size choice.
	Sizes []string `yaml:"sizes"`
}

// Currency is "usd" for goods and "usdc" for NFTs.
func (p Product) Currency() string {
	if p.Kind == KindNFT {
		return "usdc"
	}
	return "usd"
}

// Filter narrows a product search. Each price filter applies only to products priced in its unit.
type Filter struct {
	Query         string // every whitespace-separated term must appear in the name, description or category
	Kind          string // "", "goods" or "nft"
	MaxPriceMinor *int64
	MaxPriceBase  *int64
}

// Validate rejects contradictory or out-of-range filters. Errors wrap ErrInvalidFilter.
func (f Filter) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidFilter, fmt.Sprintf(format, args...))
	}
	switch {
	case f.Kind != "" && f.Kind != KindGoods && f.Kind != KindNFT:
		return bad("kind must be goods or nft")
	case f.MaxPriceMinor != nil && *f.MaxPriceMinor < 0:
		return bad("max_price_minor must not be negative")
	case f.MaxPriceBase != nil && *f.MaxPriceBase < 0:
		return bad("max_price_base must not be negative")
	case f.MaxPriceMinor != nil && f.MaxPriceBase != nil:
		return bad("max_price_minor and max_price_base cannot be combined")
	case f.MaxPriceMinor != nil && f.Kind == KindNFT:
		return bad("max_price_minor does not apply to kind nft")
	case f.MaxPriceBase != nil && f.Kind == KindGoods:
		return bad("max_price_base does not apply to kind goods")
	case utf8.RuneCountInString(f.Query) > maxQueryLength:
		return bad("q must be at most %d characters", maxQueryLength)
	}
	return nil
}

// Embedded parses the catalog.yaml compiled into the binary.
func Embedded() ([]Product, error) { return Parse(bytes.NewReader(embedded)) }

// Parse reads a seed file strictly. An empty file is an error: seeding it would deactivate the whole shop.
func Parse(r io.Reader) ([]Product, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	var file struct {
		Products []Product `yaml:"products"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	if len(file.Products) == 0 {
		return nil, errors.New("catalog: no products")
	}
	prices, err := priceNodes(raw)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(file.Products))
	for i, p := range file.Products {
		if err := validate(p); err != nil {
			return nil, fmt.Errorf("catalog: product %d (%q): %w", i+1, p.ID, err)
		}
		if !prices[i].integers() {
			return nil, fmt.Errorf("catalog: product %d (%q): prices must be whole numbers", i+1, p.ID)
		}
		if seen[p.ID] {
			return nil, fmt.Errorf("catalog: product %d (%q): duplicate id", i+1, p.ID)
		}
		seen[p.ID] = true
	}
	return file.Products, nil
}

type priceNode struct {
	PriceMinor yaml.Node `yaml:"price_minor"`
	PriceBase  yaml.Node `yaml:"price_base"`
}

// integers is false for a price written as a float: the decoder would silently truncate 35.5 to 35.
func (n priceNode) integers() bool {
	for _, v := range []yaml.Node{n.PriceMinor, n.PriceBase} {
		if v.Kind != 0 && v.Tag != "!!int" && v.Tag != "!!null" {
			return false
		}
	}
	return true
}

func priceNodes(raw []byte) ([]priceNode, error) {
	var file struct {
		Products []priceNode `yaml:"products"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	return file.Products, nil
}

// ValidID reports whether id has the shape of a product ID: lowercase letters, digits and single dashes, at most 64 characters.
func ValidID(id string) bool { return len(id) <= maxIDLength && idPattern.MatchString(id) }

func validate(p Product) error {
	if !ValidID(p.ID) {
		return fmt.Errorf("id must be lowercase letters, digits and single dashes, at most %d characters", maxIDLength)
	}
	if p.Name == "" {
		return errors.New("name is empty")
	}
	if (p.PriceMinor != nil && *p.PriceMinor <= 0) || (p.PriceBase != nil && *p.PriceBase <= 0) {
		return errors.New("price must be positive")
	}
	switch p.Kind {
	case KindGoods:
		if p.PriceMinor == nil || p.PriceBase != nil {
			return errors.New("goods need price_minor and no price_base")
		}
	case KindNFT:
		if p.PriceBase == nil || p.PriceMinor != nil {
			return errors.New("nft needs price_base and no price_minor")
		}
	default:
		return fmt.Errorf("kind %q is not goods or nft", p.Kind)
	}
	return validateSizes(p)
}

func validateSizes(p Product) error {
	switch {
	case len(p.Sizes) == 0:
		return nil
	case p.Kind == KindNFT:
		return errors.New("sizes are for goods only")
	case len(p.Sizes) > maxSizes:
		return fmt.Errorf("sizes has %d entries, at most %d", len(p.Sizes), maxSizes)
	}
	for i, s := range p.Sizes {
		if n := utf8.RuneCountInString(s); n == 0 || n > maxSizeLength {
			return fmt.Errorf("sizes entry %q must be 1 to %d characters", s, maxSizeLength)
		}
		if slices.Contains(p.Sizes[:i], s) {
			return fmt.Errorf("sizes has %q twice", s)
		}
	}
	return nil
}
