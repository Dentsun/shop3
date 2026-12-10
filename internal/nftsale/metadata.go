package nftsale

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"math/big"
	"regexp"

	"github.com/Dentsun/shop3/internal/catalog"
)

// ErrNoSuchToken means the token ID is malformed or the chain has no such token.
var ErrNoSuchToken = errors.New("no such token")

// MetadataCacheSize bounds how many tokens' products the metadata route remembers.
const MetadataCacheSize = 4096

var tokenIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// Metadata is the ERC-721 token metadata the shop serves for a token.
type Metadata struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Image       string `json:"image"`
}

// Metadata describes tokenID. The product comes from the chain (productOf), so a token the database has not seen
// yet still resolves; the catalog supplies the name and the picture, served by the shop under PublicURL. A product
// the catalog no longer lists falls back to "Cat NN", and one without a picture gets a drawing inlined as a data URI.
func (s *Service) Metadata(ctx context.Context, tokenID string) (Metadata, error) {
	if !tokenIDPattern.MatchString(tokenID) {
		return Metadata{}, ErrNoSuchToken
	}
	number, err := s.productNumber(ctx, tokenID)
	if err != nil {
		return Metadata{}, err
	}
	name, description, image := fmt.Sprintf("Cat %02d", number), "A Shop3 cat.", ""
	if p, err := s.products.Get(ctx, fmt.Sprintf("cat-%02d", number)); err == nil {
		name, description = p.Name, p.Description
		if p.Image != "" {
			image = s.cfg.PublicURL + p.Image
		}
	} else if !errors.Is(err, catalog.ErrNotFound) {
		return Metadata{}, fmt.Errorf("read product: %w", err)
	}
	if image == "" {
		image = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(drawPlaceholder(number, name))
	}
	return Metadata{Name: name, Description: description, Image: image}, nil
}

// productNumber is the product a token was minted for. A token's product never changes once minted, so a valid
// answer is kept and a repeat request makes no RPC call (the public route would otherwise spend the RPC key on every
// hit). Misses and errors are not kept: the token may be minted a moment later. One replica, so in process is enough.
func (s *Service) productNumber(ctx context.Context, tokenID string) (uint64, error) {
	s.tokensMu.Lock()
	number, ok := s.tokens[tokenID]
	s.tokensMu.Unlock()
	if ok {
		return number, nil
	}
	id, _ := new(big.Int).SetString(tokenID, 10)
	product, err := s.chain.ProductOf(ctx, id)
	if err != nil {
		return 0, err
	}
	if product.Sign() == 0 || !product.IsUint64() || product.Uint64() > 99 {
		return 0, ErrNoSuchToken
	}
	number = product.Uint64()
	s.tokensMu.Lock()
	if len(s.tokens) >= MetadataCacheSize {
		for k := range s.tokens { // shortcut: evicts an arbitrary entry, upgrade to LRU if hit rates ever matter
			delete(s.tokens, k)
			break
		}
	}
	s.tokens[tokenID] = number
	s.tokensMu.Unlock()
	return number, nil
}

func drawPlaceholder(number uint64, name string) []byte {
	var escaped bytes.Buffer
	_ = xml.EscapeText(&escaped, []byte(name))
	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="400" height="400" viewBox="0 0 400 400">`+
		`<rect width="400" height="400" fill="#f4e3a1"/><rect x="20" y="20" width="360" height="360" fill="none" stroke="#7a5c00" stroke-width="6" stroke-dasharray="14 8"/>`+
		`<text x="200" y="230" font-family="sans-serif" font-size="150" font-weight="700" text-anchor="middle" fill="#7a5c00">%02d</text>`+
		`<text x="200" y="320" font-family="sans-serif" font-size="24" text-anchor="middle" fill="#3d2e00">%s</text></svg>`, number, escaped.String()))
}
