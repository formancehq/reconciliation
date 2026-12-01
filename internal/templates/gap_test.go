package templates

import (
	"encoding/json"
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGapAmount(t *testing.T) {
	require.Equal(t, "-50", GapAmount(map[string]any{"residual": "-50"}))
	require.Equal(t, "4500", GapAmount(map[string]any{"excursion": "4500", "residual": "x"}))
	require.Equal(t, "12", GapAmount(map[string]any{"spread": "12"}))
	require.Equal(t, "", GapAmount(map[string]any{"observedRate": "1.2"}), "exchange rate bounds report no gap")
	require.Equal(t, "", GapAmount(map[string]any{"residual": "1.5"}), "not an integer")
	require.Equal(t, "-7", GapAmountJSON(json.RawMessage(`{"residual":"-7"}`)))
	require.Equal(t, "", GapAmountJSON(nil))
	require.Equal(t, "", GapAmountJSON(json.RawMessage(`null`)))
}

func TestRoundAwayFromZero(t *testing.T) {
	require.Equal(t, "2", roundAwayFromZero(big.NewRat(3, 2)).String())
	require.Equal(t, "-2", roundAwayFromZero(big.NewRat(-3, 2)).String())
	require.Equal(t, "3", roundAwayFromZero(big.NewRat(3, 1)).String())
	require.Equal(t, "0", roundAwayFromZero(new(big.Rat)).String())
}

func TestRateExcursionBps(t *testing.T) {
	lo, hi := big.NewRat(10773, 10000), big.NewRat(10827, 10000) // 1.0773–1.0827
	require.Equal(t, "0", rateExcursionBps(big.NewRat(108, 100), lo, hi).String(), "inside the band")
	// 1.0900 is above 1.0827 by 0.0073 / 1.0827 = 67.42… bps → 68.
	require.Equal(t, "68", rateExcursionBps(big.NewRat(109, 100), lo, hi).String())
	// 1.0700 is below 1.0773 by 0.0073 / 1.0773 = 67.76… bps → -68.
	require.Equal(t, "-68", rateExcursionBps(big.NewRat(107, 100), lo, hi).String())
}

// The coverage gap is how far the numerator is from the bound it crossed, in
// minor units, rounded so that moving the numerator by it is enough.
func TestCoverageExcursion(t *testing.T) {
	spec := &CoverageRatioBoundsSpec{
		NumeratorTerms:   []BalanceEquationTerm{{Source: "cash", Coefficient: 1}},
		DenominatorTerms: []BalanceEquationTerm{{Source: "liabilities", Coefficient: 1}},
	}
	outcome := func(cash, liabilities int64) Outcome {
		resolved := map[string]resolvedV2Source{
			"cash":        {Spec: V2NamedSource{ID: "cash", Asset: "USD/2"}, Balance: big.NewInt(cash), Present: true},
			"liabilities": {Spec: V2NamedSource{ID: "liabilities", Asset: "USD/2"}, Balance: big.NewInt(liabilities), Present: true},
		}
		return coverageRatioOutcome(spec, "USD/2", resolved, big.NewRat(1, 1), big.NewRat(5, 4))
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
	require.Equal(t, "-1000", GapAmount(short.Evidence))
}
