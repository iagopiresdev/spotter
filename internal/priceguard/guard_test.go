package priceguard

import (
	"math"
	"testing"
)

func TestCompareFailsClosedAndAppliesSharedTolerance(t *testing.T) {
	finite := 10.0
	above := 10.01
	withinTolerance := 10.001
	zero := 0.0
	negative := -1.0
	nan := math.NaN()
	infinity := math.Inf(1)
	for name, test := range map[string]struct {
		observed *float64
		ceiling  *float64
		want     State
	}{
		"missing ceiling":  {observed: &finite, want: CeilingMissing},
		"invalid ceiling":  {observed: &finite, ceiling: &zero, want: CeilingInvalid},
		"NaN ceiling":      {observed: &finite, ceiling: &nan, want: CeilingInvalid},
		"missing price":    {ceiling: &finite, want: PriceUnknown},
		"negative price":   {observed: &negative, ceiling: &finite, want: PriceInvalid},
		"NaN price":        {observed: &nan, ceiling: &finite, want: PriceInvalid},
		"infinite price":   {observed: &infinity, ceiling: &finite, want: PriceInvalid},
		"above ceiling":    {observed: &above, ceiling: &finite, want: AboveCeiling},
		"within tolerance": {observed: &withinTolerance, ceiling: &finite, want: WithinCeiling},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Compare(test.observed, test.ceiling); got != test.want {
				t.Fatalf("Compare() = %q, want %q", got, test.want)
			}
		})
	}
}
