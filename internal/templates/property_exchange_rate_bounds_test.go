package templates

import (
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// refExchangeRate is the documented definition: observed = (Q * 10^pB) /
// (B * 10^pQ), quote major units per base major unit; a missing base, then a
// missing quote, then a zero base fail as undefined; inside the inclusive band
// the gap is 0, outside it is (observed - bound) / bound in basis points,
// rounded away from zero.
func refExchangeRate(base, quote V2NamedSource, bh, qh refHolding, band refBand) refOutcome {
	evidence := map[string]any{
		"schemaVersion":   2,
		"operation":       "exchange_rate_bounds",
		"base":            refSourceEvidence(base, base.Asset, bh),
		"quote":           refSourceEvidence(quote, quote.Asset, qh),
		"effectiveBounds": band.evidence(),
	}
	o := refOutcome{fingerprint: "baseSource:" + base.ID + "|quoteSource:" + quote.ID, evidence: evidence}
	switch {
	case !bh.present:
		evidence["undefinedReason"] = "base_source_missing"
		return o
	case !qh.present:
		evidence["undefinedReason"] = "quote_source_missing"
		return o
	case bh.balance.Sign() == 0:
		evidence["undefinedReason"] = "base_balance_zero"
		return o
	}
	n := new(big.Int).Mul(qh.balance, refPow10(refPrecision(base.Asset)))
	d := new(big.Int).Mul(bh.balance, refPow10(refPrecision(quote.Asset)))
	if d.Sign() < 0 {
		n.Neg(n)
		d.Neg(d)
	}
	rn, rd := refReduce(n, d)
	evidence["observedRate"] = map[string]any{"numerator": rn, "denominator": rd}
	// d > 0: compare n*bound.den with bound.num*d.
	cmp := func(bound *big.Rat) int {
		return new(big.Int).Mul(n, bound.Denom()).Cmp(new(big.Int).Mul(bound.Num(), d))
	}
	geMin, leMax := cmp(band.min) >= 0, cmp(band.max) <= 0
	o.passed = geMin && leMax
	gap := new(big.Int)
	if !o.passed {
		bound := band.min
		if !leMax {
			bound = band.max
		}
		// 10000 * (n/d - bn/bd) / (bn/bd) = 10000 * (n*bd - bn*d) / (bn*d)
		diff := new(big.Int).Sub(new(big.Int).Mul(n, bound.Denom()), new(big.Int).Mul(bound.Num(), d))
		diff.Mul(diff, big.NewInt(10_000))
		gap = refRoundAway(diff, new(big.Int).Mul(bound.Num(), d))
	}
	evidence["excursionBps"] = gap.String()
	return o
}

func TestProperty_ExchangeRateBounds(t *testing.T) {
	t.Parallel()
	r := propRand(5)
	f := &propFailures{t: t}
	stats := propStats{}
	ev := NewExchangeRateBounds()
	for i := range propCases(30_000) {
		ctx := fmt.Sprintf("exchange_rate_bounds case %d (seed %#x)", i, propSeed)
		w := newPropWorld(r)
		ids := propIDs(r, 2)
		baseID, quoteID := ids[0], ids[1]
		if r.IntN(2) == 0 {
			baseID, quoteID = quoteID, baseID
		}
		baseAsset, quoteAsset := randAsset(r), randAsset(r)
		band := randBand(r)

		b, q := randSigned(r, 40), randSigned(r, 40)
		switch r.IntN(10) {
		case 0, 1, 2, 3: // exactly on a bound, then maybe one minor unit off
			bound := band.min
			if r.IntN(2) == 0 {
				bound = band.max
			}
			k := new(big.Int).Add(randMagnitude(r, 15), big.NewInt(1))
			if r.IntN(3) == 0 {
				k.Neg(k) // two short positions keep a positive rate
			}
			b = new(big.Int).Mul(k, bound.Denom())
			b.Mul(b, refPow10(refPrecision(baseAsset)))
			q = new(big.Int).Mul(k, bound.Num())
			q.Mul(q, refPow10(refPrecision(quoteAsset)))
			switch r.IntN(4) {
			case 0:
				q.Add(q, big.NewInt(1))
			case 1:
				q.Sub(q, big.NewInt(1))
			}
		case 4, 5: // near the band: q ≈ bound * b, plus noise
			bound := band.min
			if r.IntN(2) == 0 {
				bound = band.max
			}
			if b.Sign() == 0 {
				b.SetInt64(1)
			}
			q = new(big.Int).Mul(b, bound.Num())
			q.Mul(q, refPow10(refPrecision(quoteAsset)))
			q.Quo(q, new(big.Int).Mul(bound.Denom(), refPow10(refPrecision(baseAsset))))
			q.Add(q, big.NewInt(int64(r.IntN(5)-2)))
		case 6:
			b = new(big.Int)
		}
		bh := refHolding{balance: b, present: r.IntN(12) != 0}
		qh := refHolding{balance: q, present: r.IntN(12) != 0}
		if !bh.present {
			bh.balance = new(big.Int)
		}
		if !qh.present {
			qh.balance = new(big.Int)
		}
		base := w.fixedSource(baseID, baseAsset, bh.balance, bh.present)
		quote := w.fixedSource(quoteID, quoteAsset, qh.balance, qh.present)
		sources := []V2NamedSource{base, quote}
		if baseID != ids[0] {
			sources = []V2NamedSource{quote, base}
		}

		spec := mustJSON(t, ExchangeRateBoundsSpec{Sources: sources, BaseSource: baseID, QuoteSource: quoteID, Rate: band.constraint})
		got, ok := evalTwice(t, f, ev, spec, w, ctx)
		if !ok {
			continue
		}
		if !compareOutcomes(t, f, ctx, spec, got, []refOutcome{refExchangeRate(base, quote, bh, qh, band)}) {
			continue
		}
		o := got[0]
		countBand(stats, o, "observedRate", band)
		if refPrecision(baseAsset) != refPrecision(quoteAsset) {
			stats["mixed precisions"]++
		}
		gap := GapAmount(o.Evidence)
		if _, undefined := o.Evidence["undefinedReason"]; undefined {
			if gap != "" || o.Passed {
				f.fail("%s: undefined rate must fail with no gap (gap %q)", ctx, gap)
			}
		} else if (gap == "0") != o.Passed {
			f.fail("%s: gap %q but passed=%v", ctx, gap, o.Passed)
		}
	}
	stats.report(t, "on a bound", "inside", "outside", "gap ±1", "negative", "mixed precisions", "undefined:base_source_missing", "undefined:quote_source_missing", "undefined:base_balance_zero")
}

func exchangeEdgeSpec(baseAsset, quoteAsset string, rate RateConstraint) ExchangeRateBoundsSpec {
	return ExchangeRateBoundsSpec{
		Sources:     []V2NamedSource{edgeSource("base", baseAsset), edgeSource("quote", quoteAsset)},
		BaseSource:  "base",
		QuoteSource: "quote",
		Rate:        rate,
	}
}

func TestEdge_ExchangeRateBounds(t *testing.T) {
	t.Parallel()
	ev := NewExchangeRateBounds()
	cases := []struct {
		name                  string
		baseAsset, quoteAsset string
		base, quote           string
		rate                  RateConstraint
		passed                bool
		observed              [2]string // numerator, denominator; empty when undefined
		gap                   string
		reason                string
	}{
		// 1,000.00 EUR = 1,100.000000 USD/6: 1.1 exactly.
		{"EUR/2 vs USD/6 on the minimum", "EUR/2", "USD/6", "100000", "1100000000", RateConstraint{Min: "1.1", Max: "1.2"}, true, [2]string{"11", "10"}, "0", ""},
		{"EUR/2 vs USD/6 one minor unit below", "EUR/2", "USD/6", "100000", "1099999999", RateConstraint{Min: "1.1", Max: "1.2"}, false, [2]string{"1099999999", "1000000000"}, "-1", ""},
		{"EUR/2 vs USD/6 on the maximum", "EUR/2", "USD/6", "100000", "1200000000", RateConstraint{Min: "1.1", Max: "1.2"}, true, [2]string{"6", "5"}, "0", ""},
		{"EUR/2 vs USD/6 one minor unit above", "EUR/2", "USD/6", "100000", "1200000001", RateConstraint{Min: "1.1", Max: "1.2"}, false, [2]string{"1200000001", "1000000000"}, "1", ""},
		// 1 BTC (10^8 sats) for 15,000,000 JPY (no suffix): 15,000,000 JPY per BTC.
		{"BTC/8 vs JPY", "BTC/8", "JPY", "100000000", "15000000", RateConstraint{Target: "15000000", ToleranceBps: intPtr(0)}, true, [2]string{"15000000", "1"}, "0", ""},
		// The other way round: 1 JPY = 1/15,000,000 BTC, not a terminating decimal; 6.6667e-8 is just above it.
		{"JPY vs BTC/8 just below the minimum", "JPY", "BTC/8", "15000000", "100000000", RateConstraint{Min: "0.000000066667", Max: "1"}, false, [2]string{"1", "15000000"}, "-1", ""},
		{"10^60 base on the band", "USD/2", "EUR/2", tenPow(60), "11" + strings.Repeat("0", 59), RateConstraint{Target: "1.1", ToleranceBps: intPtr(0)}, true, [2]string{"11", "10"}, "0", ""},
		{"two short positions", "EUR/2", "USD/2", "-100000", "-110000", RateConstraint{Min: "1.1", Max: "1.1"}, true, [2]string{"11", "10"}, "0", ""},
		{"opposite signs are below any band", "EUR/2", "USD/2", "-100000", "110000", RateConstraint{Min: "1", Max: "2"}, false, [2]string{"-11", "10"}, "-21000", ""},
		{"zero quote is the rate zero", "EUR/2", "USD/2", "100000", "0", RateConstraint{Min: "1", Max: "2"}, false, [2]string{"0", "1"}, "-10000", ""},
		{"zero base is undefined", "EUR/2", "USD/2", "0", "100", RateConstraint{Min: "1", Max: "2"}, false, [2]string{}, "", "base_balance_zero"},
		{"precision 255 on both sides", "X/255", "Y/255", "1", "1", RateConstraint{Min: "1", Max: "1"}, true, [2]string{"1", "1"}, "0", ""},
		{"precision 255 against none", "X/255", "Y", "1", "1", RateConstraint{Min: "1", Max: "1"}, false, [2]string{tenPow(255), "1"}, refRoundAway(new(big.Int).Mul(new(big.Int).Sub(refPow10(255), big.NewInt(1)), big.NewInt(10_000)), big.NewInt(1)).String(), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := edgeEval(t, ev, exchangeEdgeSpec(tc.baseAsset, tc.quoteAsset, tc.rate), edgeLedger(t, map[string]map[string]string{
				"base": {tc.baseAsset: tc.base}, "quote": {tc.quoteAsset: tc.quote},
			}))
			require.Len(t, out, 1)
			require.Equal(t, "baseSource:base|quoteSource:quote", out[0].Fingerprint)
			require.Equal(t, tc.passed, out[0].Passed)
			require.Equal(t, tc.gap, GapAmount(out[0].Evidence))
			if tc.reason != "" {
				require.Equal(t, tc.reason, out[0].Evidence["undefinedReason"])
				require.NotContains(t, out[0].Evidence, "observedRate")
				return
			}
			require.Equal(t, map[string]any{"numerator": tc.observed[0], "denominator": tc.observed[1]}, out[0].Evidence["observedRate"])
		})
	}

	t.Run("missing sides", func(t *testing.T) {
		spec := exchangeEdgeSpec("EUR/2", "USD/2", RateConstraint{Min: "1", Max: "2"})
		// The base holds EUR/4, not EUR/2: missing, never rescaled.
		out := edgeEval(t, ev, spec, edgeLedger(t, map[string]map[string]string{"base": {"EUR/4": "1000000"}, "quote": {"USD/2": "100"}}))
		require.Equal(t, "base_source_missing", out[0].Evidence["undefinedReason"])
		out = edgeEval(t, ev, spec, edgeLedger(t, map[string]map[string]string{"base": {"EUR/2": "100"}, "quote": {"USD": "1"}}))
		require.Equal(t, "quote_source_missing", out[0].Evidence["undefinedReason"])
		require.False(t, out[0].Passed)
	})

	t.Run("effective bounds are exact decimals", func(t *testing.T) {
		// 18 fractional digits ± 9999 bps needs 22 digits: nothing may be rounded.
		out := edgeEval(t, ev, exchangeEdgeSpec("EUR/2", "USD/2", RateConstraint{Target: "1.000000000000000001", ToleranceBps: intPtr(9999)}),
			edgeLedger(t, map[string]map[string]string{"base": {"EUR/2": "1"}, "quote": {"USD/2": "1"}}))
		require.Equal(t, map[string]any{"min": "0.0001000000000000000001", "max": "1.9999000000000000019999"}, out[0].Evidence["effectiveBounds"])
	})

	t.Run("wildcard and same-source specs are refused", func(t *testing.T) {
		require.ErrorIs(t, ev.Validate(mustJSON(t, exchangeEdgeSpec("*", "*", RateConstraint{Min: "1", Max: "2"}))), ErrInvalidSpec)
		spec := exchangeEdgeSpec("EUR/2", "USD/2", RateConstraint{Min: "1", Max: "2"})
		spec.QuoteSource = "base"
		require.ErrorIs(t, ev.Validate(mustJSON(t, spec)), ErrInvalidSpec)
		spec = exchangeEdgeSpec("EUR/2", "USD/2", RateConstraint{Min: "1", Max: "2"})
		spec.Sources = append(spec.Sources, edgeSource("third", "GBP/2"))
		require.ErrorIs(t, ev.Validate(mustJSON(t, spec)), ErrInvalidSpec)
		for _, bad := range []string{"EUR/0", "EUR/256", "EUR/02", "eur/2", "EUR/2/2"} {
			require.ErrorIs(t, ev.Validate(mustJSON(t, exchangeEdgeSpec(bad, "USD/2", RateConstraint{Min: "1", Max: "2"}))), ErrInvalidSpec, bad)
		}
	})
}
