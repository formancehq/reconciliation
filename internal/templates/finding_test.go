package templates

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An alert moves when its gap does. A failure without a gap gives a finding
// instead, which stays the same while the balances around the problem move.
func TestAFailureWithoutAGapGivesAFinding(t *testing.T) {
	r := func(id string, balance int64, present bool) reading {
		return reading{Source: Source{ID: id, Asset: "USD/2"}, Balance: big.NewInt(balance), Present: present}
	}
	band := ratioBand{big.NewRat(1, 1), big.NewRat(5, 4)}
	spec := &CoverageRatioBoundsSpec{
		Sources:          []Source{{ID: "cash"}, {ID: "reserve"}, {ID: "liabilities"}},
		NumeratorTerms:   []Term{{Source: "cash", Coefficient: 1}, {Source: "reserve", Coefficient: 1}},
		DenominatorTerms: []Term{{Source: "liabilities", Coefficient: 1}},
	}
	coverage := func(cash int64, reserve bool, liabilities int64, present bool) Outcome {
		return coverageRatioOutcome(spec, "USD/2", map[string]reading{
			"cash": r("cash", cash, true), "reserve": r("reserve", 0, reserve), "liabilities": r("liabilities", liabilities, present),
		}, band)
	}

	missing := coverage(100, true, 0, false)
	assert.Equal(t, "source_missing liabilities", missing.Finding)
	assert.Equal(t, missing.Finding, coverage(900, true, 0, false).Finding, "the other balances do not count")
	assert.Equal(t, "source_missing liabilities reserve", coverage(100, false, 0, false).Finding, "another source is missing")
	assert.Equal(t, "denominator_total_zero", coverage(100, true, 0, true).Finding)
	assert.Equal(t, "denominator_total_negative", coverage(100, true, -5, true).Finding)
	assert.Equal(t, "base_source_missing", exchangeRateOutcome(r("eur", 0, false), r("usd", 5, true), band).Finding)

	for name, o := range map[string]Outcome{
		"coverage": coverage(1, true, 100, true), "rate": exchangeRateOutcome(r("eur", 100, true), r("usd", 1, true), band),
	} {
		assert.NotEmpty(t, o.Gap, name)
		assert.Empty(t, o.Finding, "%s: a gap needs no finding", name)
	}
}

// With one alert for the rule, only the accounts above their limit tell two
// failures apart.
func TestTheFindingOfARuleOnAccounts(t *testing.T) {
	tally := func(vs ...accountVerdict) string {
		c := newAccountTally()
		for _, v := range vs {
			c.add(v)
		}
		return c.finding()
	}
	above := func(n int64) accountVerdict { return accountVerdict{state: accountAbove, balance: big.NewInt(n)} }
	within := func(n int64) accountVerdict { return accountVerdict{state: accountWithin, balance: big.NewInt(n)} }

	first := tally(above(100), within(3))
	require.Equal(t, "1 above, 0 unreadable, 100 0", first)
	assert.Equal(t, first, tally(above(100), within(9), within(2)), "an account within its limit moves")
	assert.NotEqual(t, first, tally(above(120), within(3)), "the account above moves")
	assert.NotEqual(t, first, tally(above(50), above(50)), "as much, on two accounts")
	assert.NotEqual(t, first, tally(above(100), above(-7)), "another one, on the other side")
}
