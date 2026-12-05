package mock

import "testing"

func TestSeededCardsAreLuhnValidAndMapToTheirCode(t *testing.T) {
	want := map[string]string{
		CardApproved: "00", CardInsufficientFunds: "51", CardOverLimit: "61",
		CardNotPermitted: "57", CardRestricted: "62", CardTimeout: "91",
	}
	if len(cards) != len(want) {
		t.Fatalf("%d seeded cards, want %d", len(cards), len(want))
	}
	for number, code := range want {
		if cards[number] != code {
			t.Errorf("card %s gives %q, want %q", number, cards[number], code)
		}
		if !luhnValid(number) {
			t.Errorf("card %s fails the Luhn check", number)
		}
	}
}

func TestLuhnValid(t *testing.T) {
	for number, want := range map[string]bool{"4000000000000002": true, "4000000000000003": false, "": false, "79927398713": true} {
		if got := luhnValid(number); got != want {
			t.Errorf("luhnValid(%q) = %v, want %v", number, got, want)
		}
	}
}
