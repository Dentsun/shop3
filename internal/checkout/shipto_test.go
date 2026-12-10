package checkout

import (
	"errors"
	"strings"
	"testing"
)

func home() Address {
	return Address{Name: "Ada Lovelace", LineOne: "1 Main St", City: "Springfield", State: "IL", PostalCode: "62701", Country: "US"}
}

func TestAddress_CleanTrimsAndUpperCasesTheCountry(t *testing.T) {
	a := home()
	a.Name, a.Country, a.LineTwo = "  Ada Lovelace ", "us", " "
	got, err := a.clean()
	if err != nil {
		t.Fatal(err)
	}
	if want := home(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAddress_CleanRefusesWhatTheShopCannotShipTo(t *testing.T) {
	for name, tc := range map[string]struct {
		edit  func(*Address)
		param string
	}{
		"no name":            {func(a *Address) { a.Name = " " }, "$.fulfillment_details.address.name"},
		"no line one":        {func(a *Address) { a.LineOne = "" }, "$.fulfillment_details.address.line_one"},
		"no city":            {func(a *Address) { a.City = "" }, "$.fulfillment_details.address.city"},
		"no state":           {func(a *Address) { a.State = "" }, "$.fulfillment_details.address.state"},
		"no postal code":     {func(a *Address) { a.PostalCode = "" }, "$.fulfillment_details.address.postal_code"},
		"no country":         {func(a *Address) { a.Country = "" }, "$.fulfillment_details.address.country"},
		"three-letter code":  {func(a *Address) { a.Country = "USA" }, "$.fulfillment_details.address.country"},
		"digits for country": {func(a *Address) { a.Country = "U1" }, "$.fulfillment_details.address.country"},
		"long line two":      {func(a *Address) { a.LineTwo = strings.Repeat("x", maxText+1) }, "$.fulfillment_details.address.line_two"},
		"long postal code":   {func(a *Address) { a.PostalCode = strings.Repeat("9", maxPostalCode+1) }, "$.fulfillment_details.address.postal_code"},
		"control character":  {func(a *Address) { a.City = "Spring\x00field" }, "$.fulfillment_details.address.city"},
		"invalid utf-8":      {func(a *Address) { a.LineOne = "\xff" }, "$.fulfillment_details.address.line_one"},
	} {
		a := home()
		tc.edit(&a)
		_, err := a.clean()
		var input *InputError
		if !errors.As(err, &input) || input.Param != tc.param {
			t.Errorf("%s: err %v, want an InputError at %s", name, err, tc.param)
		}
	}
}

func TestBuyer_CleanNeedsAnEmailAndBoundsEveryField(t *testing.T) {
	ok := Buyer{FullName: " Ada Lovelace ", Email: "ada@example.com", PhoneNumber: "+15551234567"}
	got, err := ok.clean()
	if err != nil || got.FullName != "Ada Lovelace" {
		t.Fatalf("%+v %v", got, err)
	}
	for name, tc := range map[string]struct {
		b     Buyer
		param string
	}{
		"no email":     {Buyer{FullName: "Ada"}, "$.buyer.email"},
		"not an email": {Buyer{Email: "ada at example"}, "$.buyer.email"},
		"named email":  {Buyer{Email: "Ada <ada@example.com>"}, "$.buyer.email"},
		"long name":    {Buyer{Email: "ada@example.com", FullName: strings.Repeat("a", maxText+1)}, "$.buyer.full_name"},
		"long phone":   {Buyer{Email: "ada@example.com", PhoneNumber: strings.Repeat("1", maxPhone+1)}, "$.buyer.phone_number"},
	} {
		_, err := tc.b.clean()
		var input *InputError
		if !errors.As(err, &input) || input.Param != tc.param {
			t.Errorf("%s: err %v, want an InputError at %s", name, err, tc.param)
		}
	}
}

func TestAddressMessage_OnlyGoodsNeedAnAddress(t *testing.T) {
	goods := []Item{{ProductID: "tee-black-m", Quantity: 1}}
	a := home()
	if m := addressMessages(goods, nil); len(m) != 1 || m[0].Code != "missing" || m[0].Param != addressParam {
		t.Fatalf("goods without an address: %+v", m)
	}
	if m := addressMessages(goods, &a); len(m) != 0 {
		t.Fatalf("goods with an address: %+v", m)
	}
	if m := addressMessages(nil, nil); len(m) != 0 {
		t.Fatalf("no goods: %+v", m)
	}
}
