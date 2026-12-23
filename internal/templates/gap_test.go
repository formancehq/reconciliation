package templates

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRoundAwayFromZero(t *testing.T) {
	require.Equal(t, "2", roundAwayFromZero(big.NewRat(3, 2)).String())
	require.Equal(t, "-2", roundAwayFromZero(big.NewRat(-3, 2)).String())
	require.Equal(t, "3", roundAwayFromZero(big.NewRat(3, 1)).String())
	require.Equal(t, "0", roundAwayFromZero(new(big.Rat)).String())
}

func TestRateExcursionBps(t *testing.T) {
	band := ratioBand{big.NewRat(10773, 10000), big.NewRat(10827, 10000)} // 1.0773–1.0827
	require.Equal(t, "0", excursionBps(big.NewRat(108, 100), band).String(), "inside the band")
	// 1.0900 is above 1.0827 by 0.0073 / 1.0827 = 67.42… bps → 68.
	require.Equal(t, "68", excursionBps(big.NewRat(109, 100), band).String())
	// 1.0700 is below 1.0773 by 0.0073 / 1.0773 = 67.76… bps → -68.
	require.Equal(t, "-68", excursionBps(big.NewRat(107, 100), band).String())
}

// The coverage gap is how far the numerator is from the bound it crossed, in
// minor units, rounded so that moving the numerator by it is enough.
func TestCoverageExcursion(t *testing.T) {
	spec := &CoverageRatioBoundsSpec{
		NumeratorTerms:   []Term{{Source: "cash", Coefficient: 1}},
		DenominatorTerms: []Term{{Source: "liabilities", Coefficient: 1}},
	}
	outcome := func(cash, liabilities int64) Outcome {
		resolved := map[string]reading{
			"cash":        {Source: Source{ID: "cash", Asset: "USD/2"}, Balance: big.NewInt(cash), Present: true},
			"liabilities": {Source: Source{ID: "liabilities", Asset: "USD/2"}, Balance: big.NewInt(liabilities), Present: true},
		}
		return coverageRatioOutcome(spec, "USD/2", resolved, ratioBand{big.NewRat(1, 1), big.NewRat(5, 4)})
	}
	short := outcome(90_00, 100_00) // ratio 0.9, min 1: short of 10.00
	require.False(t, short.Passed)
	require.Equal(t, "-1000", short.Evidence["excursion"])
	over := outcome(130_01, 100_00) // ratio 1.3001, max 1.25: 5.01 over
	require.Equal(t, "501", over.Evidence["excursion"])
	odd := outcome(1, 3) // 1/3 < 1: needs 3 - 1 = 2
	require.Equal(t, "-2", odd.Evidence["excursion"])
	inside := outcome(110_00, 100_00)
	require.True(t, inside.Passed)
	require.Equal(t, "0", inside.Evidence["excursion"])
	require.Equal(t, "-1000", short.Gap)
}
