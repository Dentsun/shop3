package mock

// The seeded test cards, one per rule. Every number is Luhn valid and belongs to no real issuer.
const (
	CardApproved          = "4000000000000002"
	CardInsufficientFunds = "4000000000000010" // 51
	CardOverLimit         = "4000000000000028" // 61
	CardNotPermitted      = "4000000000000036" // 57
	CardRestricted        = "4000000000000044" // 62
	CardTimeout           = "4000000000000051" // 91, the issuer never answered
)

// cards maps a card number to the response code its rule gives. Any other number is an unknown card.
var cards = map[string]string{
	CardApproved:          responseApproved,
	CardInsufficientFunds: "51",
	CardOverLimit:         "61",
	CardNotPermitted:      "57",
	CardRestricted:        "62",
	CardTimeout:           responseTimeout,
}

const (
	responseApproved = "00"
	responseTimeout  = "91"
)

func luhnValid(number string) bool {
	sum, double := 0, false
	for i := len(number) - 1; i >= 0; i-- {
		d := int(number[i] - '0')
		if d < 0 || d > 9 {
			return false
		}
		if double {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return number != "" && sum%10 == 0
}
