package templates

import (
	"fmt"
	"math/big"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// refCoverage is the documented definition: min <= N/D <= max with N and D the
// signed portfolio totals; a missing source, D == 0 and D < 0 fail with an
// undefinedReason and no ratio; the gap is N minus the crossed bound times D,
// rounded away from zero, in minor units.
func refCoverage(p *sourcePlan, sources []V2NamedSource, num, den []BalanceEquationTerm, band refBand) []refOutcome {
	byID := map[string]V2NamedSource{}
	for _, s := range sources {
		byID[s.ID] = s
	}
	portfolio := func(asset string, terms []BalanceEquationTerm) (*big.Int, []map[string]any, []string) {
		total := new(big.Int)
		evidence := make([]map[string]any, 0, len(terms))
		var missing []string
		for _, term := range terms {
			h := p.at(term.Source, asset)
			c := new(big.Int).Mul(h.balance, big.NewInt(term.Coefficient))
			total.Add(total, c)
			e := refSourceEvidence(byID[term.Source], asset, h)
			e["coefficient"] = term.Coefficient
			e["contribution"] = c.String()
			evidence = append(evidence, e)
			if !h.present {
				missing = append(missing, term.Source)
			}
		}
		return total, evidence, missing
	}
	var out []refOutcome
	for _, asset := range p.universe() {
		n, nEvidence, nMissing := portfolio(asset, num)
		d, dEvidence, dMissing := portfolio(asset, den)
		evidence := map[string]any{
			"schemaVersion":   2,
			"operation":       "coverage_ratio_bounds",
			"asset":           asset,
			"numerator":       map[string]any{"sources": nEvidence, "total": n.String()},
			"denominator":     map[string]any{"sources": dEvidence, "total": d.String()},
			"effectiveBounds": band.evidence(),
		}
		o := refOutcome{fingerprint: "asset:" + asset, evidence: evidence}
		missing := append(nMissing, dMissing...)
		slices.Sort(missing)
		switch {
		case len(missing) > 0:
			evidence["missingSources"] = missing
			evidence["undefinedReason"] = "source_missing"
		case d.Sign() == 0:
			evidence["undefinedReason"] = "denominator_total_zero"
		case d.Sign() < 0:
			evidence["undefinedReason"] = "denominator_total_negative"
		default:
			rn, rd := refReduce(n, d)
			evidence["observedRatio"] = map[string]any{"numerator": rn, "denominator": rd}
			// d > 0: compare n*bound.den with bound.num*d.
			geMin := new(big.Int).Mul(n, band.min.Denom()).Cmp(new(big.Int).Mul(band.min.Num(), d)) >= 0
			leMax := new(big.Int).Mul(n, band.max.Denom()).Cmp(new(big.Int).Mul(band.max.Num(), d)) <= 0
			o.passed = geMin && leMax
			gap := new(big.Int)
			if !o.passed {
				bound := band.min
				if !leMax {
					bound = band.max
				}
				// n - bound*d = (n*bound.den - bound.num*d) / bound.den
				diff := new(big.Int).Sub(new(big.Int).Mul(n, bound.Denom()), new(big.Int).Mul(bound.Num(), d))
				gap = refRoundAway(diff, bound.Denom())
			}
			evidence["excursion"] = gap.String()
		}
		out = append(out, o)
	}
	return out
}

// pinTotal makes a portfolio total exactly `total` by setting the first term's
// coefficient to ±1 and solving its balance.
func pinTotal(r *rand.Rand, p *sourcePlan, terms []BalanceEquationTerm, total *big.Int) {
	c := int64(1)
	if r.IntN(2) == 0 {
		c = -1
	}
	terms[0].Coefficient = c
	rest := new(big.Int)
	for _, term := range terms[1:] {
		rest.Add(rest, new(big.Int).Mul(p.at(term.Source, p.asset).balance, big.NewInt(term.Coefficient)))
	}
	balance := new(big.Int).Sub(total, rest)
	balance.Mul(balance, big.NewInt(c))
	p.holdings[terms[0].Source][p.asset] = refHolding{balance: balance, present: true}
}

func TestProperty_CoverageRatioBounds(t *testing.T) {
	t.Parallel()
	r := propRand(4)
	f := &propFailures{t: t}
	stats := propStats{}
	ev := NewCoverageRatioBounds()
	for i := range propCases(30_000) {
		ctx := fmt.Sprintf("coverage_ratio_bounds case %d (seed %#x)", i, propSeed)
		w := newPropWorld(r)
		n := 2 + r.IntN(5)
		wildcard := r.IntN(4) == 0
		p := planSources(r, propIDs(r, n), wildcard, 40)
		if !wildcard && r.IntN(2) == 0 {
			// Half the fixed cases have every source present, so most ratios
			// are defined.
			for _, id := range p.ids {
				if !p.holdings[id][p.asset].present {
					p.holdings[id][p.asset] = refHolding{balance: randSigned(r, 40), present: true}
				}
			}
		}
		order := r.Perm(n)
		split := 1 + r.IntN(n-1)
		var num, den []BalanceEquationTerm
		for k, idx := range order {
			term := BalanceEquationTerm{Source: p.ids[idx], Coefficient: randCoefficient(r)}
			if k < split {
				num = append(num, term)
			} else {
				den = append(den, term)
			}
		}
		band := randBand(r)

		if !wildcard {
			switch r.IntN(10) {
			case 0, 1, 2, 3: // exactly on a bound, or one minor unit off it
				bound := band.min
				if r.IntN(2) == 0 {
					bound = band.max
				}
				k := new(big.Int).Add(randMagnitude(r, 20), big.NewInt(1))
				d := new(big.Int).Mul(k, bound.Denom())
				nTotal := new(big.Int).Mul(k, bound.Num())
				nTotal.Add(nTotal, big.NewInt(int64(r.IntN(3)-1)))
				pinTotal(r, p, num, nTotal)
				pinTotal(r, p, den, d)
			case 4: // denominator exactly zero
				pinTotal(r, p, den, new(big.Int))
			case 5: // negative denominator
				pinTotal(r, p, den, new(big.Int).Neg(new(big.Int).Add(randMagnitude(r, 20), big.NewInt(1))))
			}
		}
		sources := p.register(w)

		spec := mustJSON(t, CoverageRatioBoundsSpec{Sources: sources, NumeratorTerms: num, DenominatorTerms: den, Ratio: band.constraint})
		got, ok := evalTwice(t, f, ev, spec, w, ctx)
		if !ok {
			continue
		}
		if !compareOutcomes(t, f, ctx, spec, got, refCoverage(p, sources, num, den, band)) {
			continue
		}
		for _, o := range got {
			countBand(stats, o, "observedRatio", band)
			checkCoverageGap(f, ctx, o, band)
		}
	}
	stats.report(t, "on a bound", "inside", "outside", "gap ±1", "undefined:source_missing", "undefined:denominator_total_zero", "undefined:denominator_total_negative")
}

// checkCoverageGap states the gap's contract directly: "0" exactly when the
// outcome passes, none when the ratio is undefined, and moving the numerator by
// it reaches the crossed bound while one unit less does not.
func checkCoverageGap(f *propFailures, ctx string, o Outcome, band refBand) {
	gap := GapAmount(o.Evidence)
	if _, undefined := o.Evidence["undefinedReason"]; undefined {
		if gap != "" || o.Passed {
			f.fail("%s: undefined ratio must fail with no gap (gap %q, passed %v)", ctx, gap, o.Passed)
		}
		return
	}
	if (gap == "0") != o.Passed {
		f.fail("%s: gap %q but passed=%v", ctx, gap, o.Passed)
		return
	}
	if o.Passed {
		return
	}
	n, _ := new(big.Int).SetString(o.Evidence["numerator"].(map[string]any)["total"].(string), 10)
	d, _ := new(big.Int).SetString(o.Evidence["denominator"].(map[string]any)["total"].(string), 10)
	g, _ := new(big.Int).SetString(gap, 10)
	ratio := func(numerator *big.Int) *big.Rat { return new(big.Rat).SetFrac(numerator, d) }
	moved := new(big.Int).Sub(n, g)
	short := new(big.Int).Sub(n, new(big.Int).Sub(g, big.NewInt(int64(g.Sign()))))
	if g.Sign() < 0 { // below the minimum
		if ratio(moved).Cmp(band.min) < 0 || ratio(short).Cmp(band.min) >= 0 {
			f.fail("%s: gap %s is not the smallest move reaching the minimum", ctx, gap)
		}
	} else {
		if ratio(moved).Cmp(band.max) > 0 || ratio(short).Cmp(band.max) <= 0 {
			f.fail("%s: gap %s is not the smallest move reaching the maximum", ctx, gap)
		}
	}
}

func coverageEdgeSpec(asset string, ratio RateConstraint) CoverageRatioBoundsSpec {
	return CoverageRatioBoundsSpec{
		Sources:          []V2NamedSource{edgeSource("cash", asset), edgeSource("liabilities", asset)},
		NumeratorTerms:   []BalanceEquationTerm{{Source: "cash", Coefficient: 1}},
		DenominatorTerms: []BalanceEquationTerm{{Source: "liabilities", Coefficient: 1}},
		Ratio:            ratio,
	}
}

func TestEdge_CoverageRatioBounds(t *testing.T) {
	t.Parallel()
	ev := NewCoverageRatioBounds()
	big60 := tenPow(60)
	band := RateConstraint{Min: "1", Max: "1.25"}
	cases := []struct {
		name, cash, liabilities string
		ratio                   RateConstraint
		passed                  bool
		excursion               string // "" when undefined
		reason                  string
	}{
		{"on the minimum passes", "10000", "10000", band, true, "0", ""},
		{"one minor unit below the minimum fails", "9999", "10000", band, false, "-1", ""},
		{"on the maximum passes", "12500", "10000", band, true, "0", ""},
		{"one minor unit above the maximum fails", "12501", "10000", band, false, "1", ""},
		{"10^60 on the maximum", "125" + strings.Repeat("0", 58), big60, band, true, "0", ""},
		{"10^60 one unit above", decAdd("125"+strings.Repeat("0", 58), 1), big60, band, false, "1", ""},
		{"zero numerator below a positive minimum", "0", "10000", band, false, "-10000", ""},
		{"negative numerator", "-1", "3", band, false, "-4", ""},
		{"zero denominator", "10000", "0", band, false, "", "denominator_total_zero"},
		{"negative denominator", "-12000", "-10000", band, false, "", "denominator_total_negative"},
		{"target ±9999 bps keeps a positive minimum", "1", "10000", RateConstraint{Target: "1", ToleranceBps: intPtr(9999)}, true, "0", ""},
		{"target ±9999 bps, just below", "0", "10000", RateConstraint{Target: "1", ToleranceBps: intPtr(9999)}, false, "-1", ""},
		{"18 fractional digits bound, exact", "1", "1000000000000000000", RateConstraint{Min: "0.000000000000000001", Max: "0.000000000000000001"}, true, "0", ""},
		{"narrow band overshoots", "1", "3", RateConstraint{Min: "0.4", Max: "0.5"}, false, "-1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := edgeEval(t, ev, coverageEdgeSpec("USD/2", tc.ratio), edgeLedger(t, map[string]map[string]string{
				"cash": {"USD/2": tc.cash}, "liabilities": {"USD/2": tc.liabilities},
			}))
			require.Len(t, out, 1)
			require.Equal(t, tc.passed, out[0].Passed)
			require.Equal(t, tc.excursion, GapAmount(out[0].Evidence))
			if tc.reason == "" {
				require.NotContains(t, out[0].Evidence, "undefinedReason")
			} else {
				require.Equal(t, tc.reason, out[0].Evidence["undefinedReason"])
				require.NotContains(t, out[0].Evidence, "observedRatio")
			}
		})
	}

	t.Run("a missing liability fails rather than raising the ratio", func(t *testing.T) {
		out := edgeEval(t, ev, coverageEdgeSpec("USD/2", band), edgeLedger(t, map[string]map[string]string{
			"cash": {"USD/2": "10000"}, "liabilities": {"USD/4": "1000000"},
		}))
		require.False(t, out[0].Passed)
		require.Equal(t, "source_missing", out[0].Evidence["undefinedReason"])
		require.Equal(t, []string{"liabilities"}, out[0].Evidence["missingSources"])
	})

	t.Run("wildcard keeps USD/2 and USD/4 apart", func(t *testing.T) {
		out := edgeEval(t, ev, coverageEdgeSpec("*", band), edgeLedger(t, map[string]map[string]string{
			// Summed across precisions the ratio would be 1.1; per asset it is 1 and 2.
			"cash":        {"USD/2": "10000", "USD/4": "20000"},
			"liabilities": {"USD/2": "10000", "USD/4": "10000"},
		}))
		require.Len(t, out, 2)
		require.Equal(t, "asset:USD/2", out[0].Fingerprint)
		require.True(t, out[0].Passed)
		require.Equal(t, "asset:USD/4", out[1].Fingerprint)
		require.False(t, out[1].Passed)
		require.Equal(t, "7500", out[1].Evidence["excursion"])
	})

	for _, pair := range [][2]string{{"USD/2", "USD/4"}, {"USD", "USD/2"}} {
		spec := coverageEdgeSpec(pair[0], band)
		spec.Sources[1].Asset = pair[1]
		require.ErrorIs(t, ev.Validate(mustJSON(t, spec)), ErrInvalidSpec, "%s vs %s", pair[0], pair[1])
	}
}

// TestEdge_RateConstraintValidation covers the band grammar shared by
// coverage_ratio_bounds and exchange_rate_bounds.
func TestEdge_RateConstraintValidation(t *testing.T) {
	t.Parallel()
	accepted := []RateConstraint{
		{Target: "1", ToleranceBps: intPtr(0)},
		{Target: "1", ToleranceBps: intPtr(9999)},
		{Target: "0.000000000000000001", ToleranceBps: intPtr(25)},
		{Min: "0.000000000000000001", Max: "1"},
		{Min: "1.5", Max: "1.5"},
		{Min: "0.1", Max: strings.Repeat("9", 60) + "." + strings.Repeat("9", 17)}, // 78 characters
	}
	refused := []RateConstraint{
		{Target: "1", ToleranceBps: intPtr(10_000)},
		{Target: "1", ToleranceBps: intPtr(-1)},
		{Target: "1"},
		{ToleranceBps: intPtr(1)},
		{Target: "0", ToleranceBps: intPtr(1)},
		{Target: "0.0", ToleranceBps: intPtr(1)},
		{Target: "0.0000000000000000001", ToleranceBps: intPtr(1)}, // 19 fractional digits
		{Target: "1.0000000000000000000", ToleranceBps: intPtr(1)}, // 19 fractional digits
		{Target: "1e2", ToleranceBps: intPtr(1)},
		{Target: "1E-2", ToleranceBps: intPtr(1)},
		{Target: "+1", ToleranceBps: intPtr(1)},
		{Target: "-1", ToleranceBps: intPtr(1)},
		{Target: ".5", ToleranceBps: intPtr(1)},
		{Target: "5.", ToleranceBps: intPtr(1)},
		{Target: "01", ToleranceBps: intPtr(1)},
		{Target: "1,5", ToleranceBps: intPtr(1)},
		{Target: " 1", ToleranceBps: intPtr(1)},
		{Min: "0", Max: "1"},
		{Min: "2", Max: "1"},
		{Min: "1"},
		{Max: "1"},
		{Min: "1", Max: "2", Target: "1", ToleranceBps: intPtr(1)},
		{Min: "0.1", Max: strings.Repeat("9", 61) + "." + strings.Repeat("9", 17)}, // 79 characters
		{},
	}
	for name, ev := range map[string]func(RateConstraint) error{
		"coverage_ratio_bounds": func(c RateConstraint) error {
			return NewCoverageRatioBounds().Validate(mustJSON(t, coverageEdgeSpec("USD/2", c)))
		},
		"exchange_rate_bounds": func(c RateConstraint) error {
			return NewExchangeRateBounds().Validate(mustJSON(t, exchangeEdgeSpec("EUR/2", "USD/2", c)))
		},
	} {
		for _, c := range accepted {
			require.NoError(t, ev(c), "%s: %+v", name, c)
		}
		for _, c := range refused {
			require.ErrorIs(t, ev(c), ErrInvalidSpec, "%s: %+v", name, c)
		}
	}
}
