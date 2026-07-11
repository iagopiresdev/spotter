// Package priceguard owns the shared fail-closed price-ceiling policy.
package priceguard

import "math"

const comparisonToleranceUSD = 0.001

type State string

const (
	CeilingMissing State = "ceiling_missing"
	CeilingInvalid State = "ceiling_invalid"
	PriceUnknown   State = "price_unknown"
	PriceInvalid   State = "price_invalid"
	AboveCeiling   State = "above_ceiling"
	WithinCeiling  State = "within_ceiling"
)

func Compare(observed, ceiling *float64) State {
	switch {
	case ceiling == nil:
		return CeilingMissing
	case math.IsNaN(*ceiling) || math.IsInf(*ceiling, 0) || *ceiling <= 0:
		return CeilingInvalid
	case observed == nil:
		return PriceUnknown
	case math.IsNaN(*observed) || math.IsInf(*observed, 0) || *observed < 0:
		return PriceInvalid
	case *observed-*ceiling > comparisonToleranceUSD:
		return AboveCeiling
	default:
		return WithinCeiling
	}
}
