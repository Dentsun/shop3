package web

import (
	"fmt"
	"strings"
)

// usd formats cents as dollars with integer math, never a float.
func usd(minor int64) string { return fmt.Sprintf("$%d.%02d", minor/100, minor%100) }

// usdc formats USDC base units (6 decimals) with integer math, never a float. It shows at least two decimals and
// every further digit that is not zero, so "1.50 USDC" reads like a price and no precision is ever rounded away.
func usdc(base int64) string {
	frac := strings.TrimRight(fmt.Sprintf("%06d", base%1_000_000), "0")
	if len(frac) < 2 {
		frac += strings.Repeat("0", 2-len(frac))
	}
	return fmt.Sprintf("%d.%s USDC", base/1_000_000, frac)
}

// total shows whichever total an order has: goods carry cents, NFTs carry USDC base units. The two are never converted.
func total(minor, base *int64) string {
	switch {
	case minor != nil:
		return usd(*minor)
	case base != nil:
		return usdc(*base)
	}
	return ""
}

// minus marks a formatted amount as money out, with a true minus sign (U+2212), not a hyphen.
func minus(amount string) string { return "−" + amount }
