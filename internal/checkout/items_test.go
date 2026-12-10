package checkout

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Dentsun/shop3/internal/catalog"
)

func ptr(v int64) *int64 { return &v }

func fakeLookup(_ context.Context, id string) (catalog.Product, error) {
	switch id {
	case "tee-black-m":
		return catalog.Product{ID: id, Kind: catalog.KindGoods, Name: "Black Tee (M)", Image: "/static/products/tee-black.png", PriceMinor: ptr(3500)}, nil
	case "cap-cream":
		return catalog.Product{ID: id, Kind: catalog.KindGoods, Name: "Cream Cap", PriceMinor: ptr(1250)}, nil
	case "cat-02":
		return catalog.Product{ID: id, Kind: catalog.KindNFT, Name: "Neon Visor Cat", PriceBase: ptr(1000000)}, nil
	}
	return catalog.Product{}, catalog.ErrNotFound
}

func TestPrice_CopiesNamePictureAndUnitPriceAndTotals(t *testing.T) {
	items, msgs, total, err := price(context.Background(), fakeLookup,
		[]ItemInput{{"tee-black-m", 2}, {"cap-cream", 1}, {"tee-black-m", 1}})
	if err != nil || len(msgs) != 0 {
		t.Fatalf("err %v, messages %v", err, msgs)
	}
	if total != 3500*2+1250+3500 || len(items) != 3 {
		t.Fatalf("total %d, items %v", total, items)
	}
	want := Item{ID: "li_1", ProductID: "tee-black-m", Name: "Black Tee (M)", Image: "/static/products/tee-black.png", UnitAmount: 3500, Quantity: 2}
	if items[0] != want {
		t.Fatalf("got %+v, want %+v", items[0], want)
	}
	if items[2].ID != "li_3" {
		t.Fatalf("a repeated product gets its own line, got %+v", items[2])
	}
}

func TestPrice_ProblemsBecomeMessagesNotErrors(t *testing.T) {
	tests := []struct {
		name      string
		in        []ItemInput
		wantCode  string
		wantParam string
		wantItems int
	}{
		{"empty list", nil, "missing", "$.line_items", 0},
		{"unknown product", []ItemInput{{"nope", 1}}, "not_found", "$.line_items[0]", 0},
		{"nft", []ItemInput{{"cat-02", 1}}, "unsupported", "$.line_items[0]", 0},
		{"one bad among good", []ItemInput{{"cap-cream", 1}, {"nope", 1}}, "not_found", "$.line_items[1]", 1},
	}
	for _, tc := range tests {
		items, msgs, _, err := price(context.Background(), fakeLookup, tc.in)
		if err != nil || len(msgs) != 1 || msgs[0].Code != tc.wantCode || msgs[0].Param != tc.wantParam || len(items) != tc.wantItems {
			t.Errorf("%s: items %v, messages %v, err %v", tc.name, items, msgs, err)
		}
	}
}

func TestPrice_RejectsMalformedInput(t *testing.T) {
	tooMany := make([]ItemInput, MaxItems+1)
	for i := range tooMany {
		tooMany[i] = ItemInput{"cap-cream", 1}
	}
	tests := map[string][]ItemInput{
		"too many lines":    tooMany,
		"zero quantity":     {{"cap-cream", 0}},
		"negative quantity": {{"cap-cream", -1}},
		"huge quantity":     {{"cap-cream", MaxQuantity + 1}},
		"empty id":          {{"", 1}},
		"id with a space":   {{"cap navy", 1}},
		"uppercase id":      {{"Cap-Navy", 1}},
		"overlong id":       {{strings.Repeat("a", 65), 1}},
	}
	for name, in := range tests {
		_, _, _, err := price(context.Background(), fakeLookup, in)
		var ie *InputError
		if !errors.As(err, &ie) {
			t.Errorf("%s: want InputError, got %v", name, err)
		}
	}
}

func TestPrice_LookupFailureIsAnError(t *testing.T) {
	boom := errors.New("db down")
	_, _, _, err := price(context.Background(), func(context.Context, string) (catalog.Product, error) {
		return catalog.Product{}, boom
	}, []ItemInput{{"cap-cream", 1}})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}
