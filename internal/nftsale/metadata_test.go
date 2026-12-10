package nftsale_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"sync"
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
	return nftsale.NewService(nil, clock.NewFake(time.Unix(1_800_000_000, 0)), chain, products, nftsale.Config{PublicURL: "https://shop.test"})
}

func TestMetadata_ImageIsTheCatsPictureOnTheShop(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 7)
	svc := metadataService(chain, catalogMap{"cat-07": {ID: "cat-07", Name: "Plumed Knight Cat", Description: "Lucky.", Image: "/static/products/cat-07.png"}})
	m, err := svc.Metadata(context.Background(), token.String())
	if err != nil {
		t.Fatal(err)
	}
	want := nftsale.Metadata{Name: "Plumed Knight Cat", Description: "Lucky.", Image: "https://shop.test/static/products/cat-07.png"}
	if m != want {
		t.Fatalf("got %+v, want %+v", m, want)
	}
}

func TestMetadata_ProductWithoutAPicture_DrawsOneWithTheEscapedName(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 7)
	svc := metadataService(chain, catalogMap{"cat-07": {ID: "cat-07", Name: `Seven <b>"&"</b>`, Description: "Lucky."}})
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
	if err != nil || m.Name != "Cat 03" {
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

func TestMetadata_RepeatRequest_NoSecondRPCCall(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 7)
	svc := metadataService(chain, catalogMap{"cat-07": {ID: "cat-07", Name: "Seven"}})
	first, err := svc.Metadata(context.Background(), token.String())
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Metadata(context.Background(), token.String())
	if err != nil || second != first {
		t.Fatalf("got %+v, %v; want %+v", second, err, first)
	}
	if n := chain.ProductOfCalls(); n != 1 {
		t.Fatalf("ProductOf called %d times, want 1", n)
	}
}

func TestMetadata_CachesOnlyTheProduct_CatalogNameStaysLive(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 7)
	products := catalogMap{"cat-07": {ID: "cat-07", Name: "Seven"}}
	svc := metadataService(chain, products)
	if _, err := svc.Metadata(context.Background(), token.String()); err != nil {
		t.Fatal(err)
	}
	products["cat-07"] = catalog.Product{ID: "cat-07", Name: "Lucky Seven"}
	m, err := svc.Metadata(context.Background(), token.String())
	if err != nil || m.Name != "Lucky Seven" {
		t.Fatalf("got %+v, %v", m, err)
	}
}

func TestMetadata_UnmintedToken_NotCached(t *testing.T) {
	chain := chaintest.New()
	svc := metadataService(chain, catalogMap{})
	if _, err := svc.Metadata(context.Background(), "1"); !errors.Is(err, nftsale.ErrNoSuchToken) {
		t.Fatalf("got %v", err)
	}
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 3)
	if token.String() != "1" {
		t.Fatalf("token %s", token)
	}
	m, err := svc.Metadata(context.Background(), "1")
	if err != nil || m.Name != "Cat 03" {
		t.Fatalf("minted after a miss: got %+v, %v", m, err)
	}
	if n := chain.ProductOfCalls(); n != 2 {
		t.Fatalf("ProductOf called %d times, want 2", n)
	}
}

func TestMetadata_RPCError_NotCached(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 3)
	svc := metadataService(chain, catalogMap{})
	chain.ReadErr = errors.New("rpc down")
	if _, err := svc.Metadata(context.Background(), token.String()); err == nil {
		t.Fatal("want the RPC error")
	}
	chain.ReadErr = nil
	if _, err := svc.Metadata(context.Background(), token.String()); err != nil {
		t.Fatal(err)
	}
	if n := chain.ProductOfCalls(); n != 2 {
		t.Fatalf("ProductOf called %d times, want 2", n)
	}
}

func TestMetadata_CacheBounded(t *testing.T) {
	chain := chaintest.New()
	svc := metadataService(chain, catalogMap{})
	total := nftsale.MetadataCacheSize + 10
	for i := 0; i < total; i++ {
		chain.MarkMinted([32]byte{byte(i), byte(i >> 8)}, common.Address{1}, 3)
	}
	for i := 1; i <= total; i++ {
		if _, err := svc.Metadata(context.Background(), strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if n := svc.MetadataCacheLen(); n > nftsale.MetadataCacheSize {
		t.Fatalf("cache holds %d, bound is %d", n, nftsale.MetadataCacheSize)
	}
}

func TestMetadata_ConcurrentRequests(t *testing.T) {
	chain := chaintest.New()
	token := chain.MarkMinted([32]byte{1}, common.Address{1}, 7)
	svc := metadataService(chain, catalogMap{})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if m, err := svc.Metadata(context.Background(), token.String()); err != nil || m.Name != "Cat 07" {
				t.Errorf("got %+v, %v", m, err)
			}
		}()
	}
	wg.Wait()
}
