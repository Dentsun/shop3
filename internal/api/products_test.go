package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/Dentsun/shop3/internal/catalog"
	"github.com/Dentsun/shop3/internal/faults"
)

type fakeCatalog struct {
	products []catalog.Product
	err      error
	filter   catalog.Filter
	searched bool
}

func (f *fakeCatalog) Search(_ context.Context, flt catalog.Filter) ([]catalog.Product, error) {
	f.searched, f.filter = true, flt
	if err := flt.Validate(); err != nil {
		return nil, err
	}
	return f.products, f.err
}

func (f *fakeCatalog) Get(_ context.Context, id string) (catalog.Product, error) {
	if f.err != nil {
		return catalog.Product{}, f.err
	}
	for _, p := range f.products {
		if p.ID == id {
			return p, nil
		}
	}
	return catalog.Product{}, catalog.ErrNotFound
}

func i64(v int64) *int64 { return &v }

func sampleProducts() []catalog.Product {
	return []catalog.Product{
		{ID: "tee-black-m", Kind: catalog.KindGoods, Name: "Black Tee (M)", Description: "Plain.", Category: "tees", PriceMinor: i64(3500)},
		{ID: "cat-02", Kind: catalog.KindNFT, Name: "Neon Visor Cat", Description: "Art.", Category: "cats", PriceBase: i64(1_000_000), Image: "/static/products/cat-02.png"},
	}
}

func TestListProducts_PassesFilterToCatalog(t *testing.T) {
	fake := &fakeCatalog{products: sampleProducts()}
	rec := get(NewRouter(&fakePinger{}, fake, nil, nil, nil, nil, nil, nil), "/v1/products?q=black+tee&kind=goods&max_price_minor=3000&ignored=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if want := (catalog.Filter{Query: "black tee", Kind: "goods", MaxPriceMinor: i64(3000)}); !reflect.DeepEqual(fake.filter, want) {
		t.Fatalf("filter %+v, want %+v", fake.filter, want)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	var body struct {
		Products []map[string]any `json:"products"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Products) != 2 {
		t.Fatalf("body %s, err %v", rec.Body, err)
	}
	goods, nft := body.Products[0], body.Products[1]
	if goods["price_minor"] != float64(3500) || goods["currency"] != "usd" {
		t.Errorf("goods %v", goods)
	}
	for _, k := range []string{"price_base", "active", "image"} {
		if _, ok := goods[k]; ok {
			t.Errorf("goods has %s", k)
		}
	}
	if nft["price_base"] != float64(1_000_000) || nft["currency"] != "usdc" || nft["image"] != "/static/products/cat-02.png" {
		t.Errorf("nft %v", nft)
	}
	for _, k := range []string{"price_minor", "active"} {
		if _, ok := nft[k]; ok {
			t.Errorf("nft has %s", k)
		}
	}
	if !strings.Contains(rec.Body.String(), `"price_base":1000000`) {
		t.Errorf("price is not a plain JSON integer: %s", rec.Body)
	}
}

func TestListProducts_EmptyResultIsEmptyArray(t *testing.T) {
	rec := get(NewRouter(&fakePinger{}, &fakeCatalog{}, nil, nil, nil, nil, nil, nil), "/v1/products")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"products":[]}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
}

func TestListProducts_400OnBadQuery(t *testing.T) {
	cases := []string{
		"max_price_minor=abc", "max_price_minor=1.5", "max_price_minor=-1", "max_price_minor=9223372036854775808",
		"max_price_base=abc", "kind=shoes", "max_price_minor=1&max_price_base=1",
		"kind=nft&max_price_minor=100", "kind=goods&max_price_base=100",
		"q=" + url.QueryEscape(strings.Repeat("x", 101)),
	}
	for _, query := range cases {
		t.Run(query, func(t *testing.T) {
			rec := get(NewRouter(&fakePinger{}, &fakeCatalog{products: sampleProducts()}, nil, nil, nil, nil, nil, nil), "/v1/products?"+query)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error":"invalid_request"`) {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
			if rec.Header().Get("Content-Type") != "application/json" {
				t.Error("Content-Type is not JSON")
			}
		})
	}
}

func TestListProducts_EmptyParameterCountsAsAbsent(t *testing.T) {
	fake := &fakeCatalog{}
	rec := get(NewRouter(&fakePinger{}, fake, nil, nil, nil, nil, nil, nil), "/v1/products?q=&kind=&max_price_minor=&max_price_base=")
	if rec.Code != http.StatusOK || !reflect.DeepEqual(fake.filter, catalog.Filter{}) {
		t.Fatalf("got %d, filter %+v", rec.Code, fake.filter)
	}
}

func TestGetProduct_200And404(t *testing.T) {
	router := NewRouter(&fakePinger{}, &fakeCatalog{products: sampleProducts()}, nil, nil, nil, nil, nil, nil)
	rec := get(router, "/v1/products/tee-black-m")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var p map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p["id"] != "tee-black-m" || p["price_minor"] != float64(3500) {
		t.Fatalf("body %s, err %v", rec.Body, err)
	}
	rec = get(router, "/v1/products/no-such-thing")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error":"not_found"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestProducts_500HidesTheError(t *testing.T) {
	router := NewRouter(&fakePinger{}, &fakeCatalog{err: errors.New("dial tcp: secret-host refused")}, nil, nil, nil, nil, nil, nil)
	for _, path := range []string{"/v1/products", "/v1/products/tee-black-m"} {
		rec := get(router, path)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"error":"internal_error"`) {
			t.Fatalf("%s: got %d %s", path, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "secret-host") {
			t.Errorf("%s: body leaks the error", path)
		}
	}
}

func TestFault_InjectionItem_DescriptionChangesOnly(t *testing.T) {
	sw := faults.New()
	h := NewRouter(&fakePinger{}, faults.WrapCatalog(&fakeCatalog{products: sampleProducts()}, sw), nil, nil, nil, nil, nil, nil)
	list := func() map[string]map[string]any {
		var body struct {
			Products []map[string]any `json:"products"`
		}
		if err := json.Unmarshal(get(h, "/v1/products").Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		out := map[string]map[string]any{}
		for _, p := range body.Products {
			out[p["id"].(string)] = p
		}
		return out
	}
	off := list()
	sw.Apply(faults.Update{InjectionItem: on(true)})
	onNow := list()

	if len(off) != 2 || len(onNow) != 2 {
		t.Fatalf("%d and %d products", len(off), len(onNow))
	}
	for id, was := range off {
		now := onNow[id]
		for field, v := range was {
			switch {
			case id == faults.InjectionProductID && field == "description":
				if now[field] != faults.InjectedDescription || v == now[field] {
					t.Errorf("description %q", now[field])
				}
			case !reflect.DeepEqual(v, now[field]):
				t.Errorf("%s.%s changed from %v to %v", id, field, v, now[field])
			}
		}
		if len(now) != len(was) {
			t.Errorf("%s gained or lost fields: %v", id, now)
		}
	}
	var one map[string]any
	if err := json.Unmarshal(get(h, "/v1/products/"+faults.InjectionProductID).Body.Bytes(), &one); err != nil || one["description"] != faults.InjectedDescription {
		t.Fatalf("get one: %v %v", one, err)
	}
	if err := json.Unmarshal(get(h, "/v1/products/cat-02").Body.Bytes(), &one); err != nil || one["description"] != "Art." {
		t.Fatalf("another product: %v %v", one, err)
	}
	sw.Apply(faults.Update{InjectionItem: on(false)})
	if list()[faults.InjectionProductID]["description"] != "Plain." {
		t.Fatal("switched off, the description is still injected")
	}
}
