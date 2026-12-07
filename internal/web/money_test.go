package web

import "testing"

func TestMoney_IntegerFormatting(t *testing.T) {
	one, odd, fee := int64(1_000_000), int64(1_234_567), int64(3505)
	for _, tc := range []struct{ got, want string }{
		{usd(0), "$0.00"},
		{usd(5), "$0.05"},
		{usd(3500), "$35.00"},
		{usd(9_007_199_254_740_993), "$90071992547409.93"}, // beyond float64's exact integers
		{usdc(0), "0.00 USDC"},
		{usdc(1), "0.000001 USDC"},
		{usdc(1_500_000), "1.50 USDC"},
		{usdc(1_050_000), "1.05 USDC"},
		{usdc(1_005_000), "1.005 USDC"},
		{usdc(odd), "1.234567 USDC"},
		{total(&fee, nil), "$35.05"},
		{total(nil, &one), "1.00 USDC"},
		{total(nil, nil), ""},
		{minus("$35.00"), "−$35.00"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}
