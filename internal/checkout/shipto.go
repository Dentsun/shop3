package checkout

import (
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Field limits. ACP sets none; these keep a row and a page small.
const (
	maxText       = 100
	maxPostalCode = 20
	maxPhone      = 32
	maxEmail      = 254
)

// addressParam is where the address sits in an ACP update request, and the param of the message that asks for it.
const addressParam = "$.fulfillment_details.address"

var countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)

// Buyer is who a session is for, in ACP's buyer shape; the shop keeps these three fields only.
type Buyer struct {
	FullName    string `json:"full_name,omitempty"`
	Email       string `json:"email"`
	PhoneNumber string `json:"phone_number,omitempty"`
}

// Address is where a session's goods go, in ACP's address shape. Country is an ISO 3166-1 alpha-2 code.
type Address struct {
	Name       string `json:"name"`
	LineOne    string `json:"line_one"`
	LineTwo    string `json:"line_two,omitempty"`
	City       string `json:"city"`
	State      string `json:"state"`
	PostalCode string `json:"postal_code"`
	Country    string `json:"country"`
}

type field struct {
	value    *string
	name     string
	max      int
	required bool
}

// cleanFields trims each field and refuses one that is missing, too long, or not plain text.
func cleanFields(param string, fields []field) error {
	for _, f := range fields {
		*f.value = strings.TrimSpace(*f.value)
		v, at := *f.value, param+"."+f.name
		switch {
		case !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl):
			return &InputError{at, f.name + " must be plain text"}
		case f.required && v == "":
			return &InputError{at, f.name + " is required"}
		case utf8.RuneCountInString(v) > f.max:
			return &InputError{at, fmt.Sprintf("%s must be at most %d characters", f.name, f.max)}
		}
	}
	return nil
}

// Clean trims every field and upper-cases the country, or returns an InputError for the first field the shop cannot
// ship to: missing, too long, not plain text, or a country that is not two letters.
func (a Address) Clean() (Address, error) {
	err := cleanFields(addressParam, []field{
		{&a.Name, "name", maxText, true}, {&a.LineOne, "line_one", maxText, true}, {&a.LineTwo, "line_two", maxText, false},
		{&a.City, "city", maxText, true}, {&a.State, "state", maxText, true},
		{&a.PostalCode, "postal_code", maxPostalCode, true}, {&a.Country, "country", 2, true},
	})
	if err != nil {
		return Address{}, err
	}
	if a.Country = strings.ToUpper(a.Country); !countryPattern.MatchString(a.Country) {
		return Address{}, &InputError{addressParam + ".country", "country must be a two-letter code, for example US"}
	}
	return a, nil
}

func (b Buyer) clean() (Buyer, error) {
	err := cleanFields("$.buyer", []field{
		{&b.FullName, "full_name", maxText, false}, {&b.Email, "email", maxEmail, true}, {&b.PhoneNumber, "phone_number", maxPhone, false},
	})
	if err != nil {
		return Buyer{}, err
	}
	if parsed, err := mail.ParseAddress(b.Email); err != nil || parsed.Name != "" || parsed.Address != b.Email {
		return Buyer{}, &InputError{"$.buyer.email", "email must be an address like name@example.com"}
	}
	return b, nil
}

// addressMessages asks for an address when the session holds goods and has none. An empty or NFT-only session
// already says what it lacks, and ships nothing.
func addressMessages(items []Item, addr *Address) []Message {
	if len(items) == 0 || addr != nil {
		return nil
	}
	return []Message{{Code: "missing", Content: "add a fulfillment address to ship the goods to", Param: addressParam}}
}
