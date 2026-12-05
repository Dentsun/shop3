package nftsale_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/clock"
	"github.com/Dentsun/shop3/internal/nftsale"
	"github.com/Dentsun/shop3/internal/nftsale/chaintest"
)

type catalogMap map[string]catalog.Product

func (c catalogMap) Get(_ context.Context, id string) (catalog.Product, error) {
	if p, ok := c[id]; ok {
		return p, nil
	}
	return catalog.Product{}, catalog.ErrNotFound
}

func metadataService(chain nftsale.Chain, products catalogMap) *nftsale.Service {
	return nftsale.NewService(nil, clock.NewFake(time.Unix(1_800_000_000, 0)), chain, products, nftsale.Config{})
}

func TestMetadata_DrawsTheStampFromTheChainsProduct(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 7)
	svc := metadataService(chain, catalogMap{"stamp-07": {ID: "stamp-07", Name: `Seven <b>"&"</b>`, Description: "Lucky."}})
	m, err := svc.Metadata(context.Background(), token.String())
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != `Seven <b>"&"</b>` || m.Description != "Lucky." || !strings.HasPrefix(m.Image, "data:image/svg+xml;base64,") {
		t.Fatalf("got %+v", m)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(m.Image, "data:image/svg+xml;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	svg := string(raw)
	if !strings.HasPrefix(svg, "<svg ") || !strings.Contains(svg, ">07</text>") || strings.Contains(svg, "<b>") || !strings.Contains(svg, "Seven &lt;b&gt;") {
		t.Fatalf("svg %s", svg)
	}
}

func TestMetadata_FallsBackWhenTheCatalogNoLongerListsTheProduct(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 3)
	m, err := metadataService(chain, catalogMap{}).Metadata(context.Background(), token.String())
	if err != nil || m.Name != "Receipt stamp 03" {
		t.Fatalf("got %+v, %v", m, err)
	}
}

func TestMetadata_UnknownOrMalformedTokensAreNoSuchToken(t *testing.T) {
	svc := metadataService(chaintest.New(), catalogMap{})
	for _, id := range []string{"1", "0", "-1", "abc", "01", "", "99999999999999999999999"} {
		if _, err := svc.Metadata(context.Background(), id); !errors.Is(err, nftsale.ErrNoSuchToken) {
			t.Errorf("%q: got %v", id, err)
		}
	}
}
