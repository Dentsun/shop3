package web

import "fmt"

// usd formats cents as dollars with integer math, never a float.
func usd(minor int64) string { return fmt.Sprintf("$%d.%02d", minor/100, minor%100) }

// usdc formats USDC base units (6 decimals) with integer math, never a float.
func usdc(base int64) string { return fmt.Sprintf("%d.%06d USDC", base/1_000_000, base%1_000_000) }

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
