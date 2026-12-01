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

// refBalanceBounds is the documented definition: one outcome per key of the
// bounds table (lexicographic order), the balance read as an explicit zero when
// the source does not hold the asset; inclusive min and max, either optional;
// excursion = balance - min below, balance - max above, 0 inside;
// breachedBound only on a failing outcome.
func refBalanceBounds(source V2NamedSource, holds map[string]refHolding, bounds map[string]BalanceBound) []refOutcome {
	assets := make([]string, 0, len(bounds))
	for a := range bounds {
		assets = append(assets, a)
	}
	slices.Sort(assets)
	out := make([]refOutcome, 0, len(assets))
	for _, asset := range assets {
		h, ok := holds[asset]
		if !ok || !h.present {
			h = refHolding{balance: new(big.Int), present: false}
		}
		b := bounds[asset]
		effective := map[string]any{}
		excursion := new(big.Int)
		breached := ""
		if b.Min != "" {
			effective["min"] = b.Min
			minimum, _ := new(big.Int).SetString(b.Min, 10)
			if h.balance.Cmp(minimum) < 0 {
				breached = "min"
				excursion.Sub(h.balance, minimum)
			}
		}
		if b.Max != "" {
			effective["max"] = b.Max
			maximum, _ := new(big.Int).SetString(b.Max, 10)
			if h.balance.Cmp(maximum) > 0 {
				breached = "max"
				excursion.Sub(h.balance, maximum)
			}
		}
		evidence := map[string]any{
			"schemaVersion":   2,
			"operation":       "balance_bounds",
			"asset":           asset,
			"source":          refSourceEvidence(source, asset, h),
			"effectiveBounds": effective,
			"excursion":       excursion.String(),
		}
		if breached != "" {
			evidence["breachedBound"] = breached
		}
		out = append(out, refOutcome{fingerprint: "asset:" + asset, passed: breached == "", evidence: evidence})
	}
	return out
}

// randBoundNear draws one bound around a balance: min only, max only, both or
// min == max, each side often exactly on the balance or one unit off it.
func randBoundNear(r *rand.Rand, balance *big.Int) BalanceBound {
	near := func() *big.Int {
		switch r.IntN(5) {
		case 0, 1:
			return new(big.Int).Set(balance)
		case 2:
			return new(big.Int).Add(balance, big.NewInt(1))
		case 3:
			return new(big.Int).Sub(balance, big.NewInt(1))
		default:
			return randSigned(r, 62)
		}
	}
	switch r.IntN(4) {
	case 0:
		return BalanceBound{Min: near().String()}
	case 1:
		return BalanceBound{Max: near().String()}
	case 2:
		v := near().String()
		return BalanceBound{Min: v, Max: v}
	default:
		lo, hi := near(), near()
		if lo.Cmp(hi) > 0 {
			lo, hi = hi, lo
		}
		return BalanceBound{Min: lo.String(), Max: hi.String()}
	}
}

func TestProperty_BalanceBounds(t *testing.T) {
	t.Parallel()
	r := propRand(3)
	f := &propFailures{t: t}
	stats := propStats{}
	ev := NewBalanceBounds()
	for i := range propCases(30_000) {
		ctx := fmt.Sprintf("balance_bounds case %d (seed %#x)", i, propSeed)
		w := newPropWorld(r)
		id := propIDs(r, 1)[0]
		holds := map[string]refHolding{}
		bounds := map[string]BalanceBound{}
		var source V2NamedSource
		if r.IntN(3) == 0 {
			// Wildcard: the table names some held assets and some that are not.
			pool := randAssetPool(r)
			ledgerHolds := map[string]*big.Int{}
			for _, a := range pool {
				if r.IntN(3) != 0 {
					v := randSigned(r, 62)
					holds[a] = refHolding{balance: v, present: true}
					ledgerHolds[a] = v
				}
			}
			for _, a := range pool {
				if r.IntN(3) != 0 || len(bounds) == 0 {
					balance := new(big.Int)
					if h, ok := holds[a]; ok {
						balance = h.balance
					}
					bounds[a] = randBoundNear(r, balance)
				}
			}
			source = w.ledgerSource(id, AssetWildcard, ledgerHolds)
		} else {
			asset := randAsset(r)
			h := refHolding{balance: new(big.Int), present: false}
			if r.IntN(6) != 0 {
				h = refHolding{balance: randSigned(r, 62), present: true}
			}
			holds[asset] = h
			bounds[asset] = randBoundNear(r, h.balance)
			source = w.fixedSource(id, asset, h.balance, h.present)
		}

		spec := mustJSON(t, BalanceBoundsSpec{Source: source, Bounds: bounds})
		got, ok := evalTwice(t, f, ev, spec, w, ctx)
		if !ok {
			continue
		}
		if !compareOutcomes(t, f, ctx, spec, got, refBalanceBounds(source, holds, bounds)) {
			continue
		}
		for _, o := range got {
			stats[fmt.Sprint("passed=", o.Passed)]++
			bal := o.Evidence["source"].(map[string]any)["balance"]
			eff := o.Evidence["effectiveBounds"].(map[string]any)
			if bal == eff["min"] || bal == eff["max"] {
				stats["on a bound"]++
			}
			if e := o.Evidence["excursion"]; e == "1" || e == "-1" {
				stats["excursion ±1"]++
			}
			if o.Evidence["source"].(map[string]any)["present"] == false {
				stats["not held"]++
			}
			if gap := GapAmount(o.Evidence); (gap == "0") != o.Passed {
				f.fail("%s: gap %q but passed=%v", ctx, gap, o.Passed)
			}
		}
	}
	stats.report(t, "passed=true", "passed=false", "on a bound", "excursion ±1", "not held")
}

func TestEdge_BalanceBounds(t *testing.T) {
	t.Parallel()
	ev := NewBalanceBounds()
	big60 := tenPow(60)
	cases := []struct {
		name      string
		balance   string // "" = the source does not hold the asset
		bound     BalanceBound
		passed    bool
		excursion string
		breached  string
	}{
		{"on the minimum", "100", BalanceBound{Min: "100"}, true, "0", ""},
		{"one below the minimum", "99", BalanceBound{Min: "100"}, false, "-1", "min"},
		{"on the maximum", "100", BalanceBound{Max: "100"}, true, "0", ""},
		{"one above the maximum", "101", BalanceBound{Max: "100"}, false, "1", "max"},
		{"min == max, equal", "-7", BalanceBound{Min: "-7", Max: "-7"}, true, "0", ""},
		{"min == max, below", "-8", BalanceBound{Min: "-7", Max: "-7"}, false, "-1", "min"},
		{"min == max, above", "-6", BalanceBound{Min: "-7", Max: "-7"}, false, "1", "max"},
		{"max only is unbounded below", "-" + big60, BalanceBound{Max: "0"}, true, "0", ""},
		{"min only is unbounded above", big60, BalanceBound{Min: "0"}, true, "0", ""},
		{"10^60 one above the ceiling", decAdd(big60, 1), BalanceBound{Min: "-" + big60, Max: big60}, false, "1", "max"},
		{"-10^60 one below the floor", decAdd("-"+big60, -1), BalanceBound{Min: "-" + big60, Max: big60}, false, "-1", "min"},
		{"not held reads zero: floor breached", "", BalanceBound{Min: "100000"}, false, "-100000", "min"},
		{"not held reads zero: ceiling of zero holds", "", BalanceBound{Max: "0"}, true, "0", ""},
		{"held zero on a floor of 1", "0", BalanceBound{Min: "1"}, false, "-1", "min"},
		{"negative liability band", "-500001", BalanceBound{Min: "-500000", Max: "0"}, false, "-1", "min"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			held := map[string]string{"USD/4": "999"} // same base, other precision: never read
			if tc.balance != "" {
				held["USD/2"] = tc.balance
			}
			out := edgeEval(t, ev, BalanceBoundsSpec{Source: edgeSource("s", "USD/2"), Bounds: map[string]BalanceBound{"USD/2": tc.bound}},
				edgeLedger(t, map[string]map[string]string{"s": held}))
			require.Len(t, out, 1)
			require.Equal(t, "asset:USD/2", out[0].Fingerprint)
			require.Equal(t, tc.passed, out[0].Passed)
			require.Equal(t, tc.excursion, out[0].Evidence["excursion"])
			if tc.breached == "" {
				require.NotContains(t, out[0].Evidence, "breachedBound")
			} else {
				require.Equal(t, tc.breached, out[0].Evidence["breachedBound"])
			}
			src := out[0].Evidence["source"].(map[string]any)
			require.Equal(t, tc.balance != "", src["present"])
		})
	}

	t.Run("wildcard checks the declared table, per exact asset", func(t *testing.T) {
		out := edgeEval(t, ev, BalanceBoundsSpec{
			Source: edgeSource("s", "*"),
			Bounds: map[string]BalanceBound{
				"USD/2": {Min: "100"},
				"USD/4": {Min: "100"},
				"USD":   {Min: "1"},
			},
		}, edgeLedger(t, map[string]map[string]string{"s": {"USD/2": "100", "USD/4": "99", "EUR/2": "-5"}}))
		require.Len(t, out, 3)
		require.Equal(t, []string{"asset:USD", "asset:USD/2", "asset:USD/4"},
			[]string{out[0].Fingerprint, out[1].Fingerprint, out[2].Fingerprint})
		require.False(t, out[0].Passed, "USD not held: explicit zero below 1")
		require.True(t, out[1].Passed)
		require.False(t, out[2].Passed)
		require.Equal(t, "-1", out[2].Evidence["excursion"])
	})

	t.Run("validation", func(t *testing.T) {
		valid := func(asset string, bounds map[string]BalanceBound) error {
			return ev.Validate(mustJSON(t, BalanceBoundsSpec{Source: edgeSource("s", asset), Bounds: bounds}))
		}
		require.NoError(t, valid("USD/2", map[string]BalanceBound{"USD/2": {Min: "-" + strings.Repeat("9", 78)}}))
		require.NoError(t, valid("USD/2", map[string]BalanceBound{"USD/2": {Max: strings.Repeat("9", 78)}}))
		require.NoError(t, valid("USD", map[string]BalanceBound{"USD": {Min: "0", Max: "0"}}))
		for name, bounds := range map[string]map[string]BalanceBound{
			"79 digits":                   {"USD/2": {Max: strings.Repeat("9", 79)}},
			"no side":                     {"USD/2": {}},
			"min > max":                   {"USD/2": {Min: "1", Max: "0"}},
			"decimal":                     {"USD/2": {Min: "1.5"}},
			"exponent":                    {"USD/2": {Min: "1e3"}},
			"leading zero":                {"USD/2": {Min: "01"}},
			"plus sign":                   {"USD/2": {Min: "+1"}},
			"other precision than source": {"USD/4": {Min: "1"}},
			"suffix absent on the key":    {"USD": {Min: "1"}},
			"two keys on a fixed source":  {"USD/2": {Min: "1"}, "EUR/2": {Min: "1"}},
			"empty table":                 {},
		} {
			require.ErrorIs(t, valid("USD/2", bounds), ErrInvalidSpec, name)
		}
		for _, key := range []string{"*", "usd", "USD/0", "USD/256", "JPY/0"} {
			require.ErrorIs(t, valid("*", map[string]BalanceBound{key: {Min: "1"}}), ErrInvalidSpec, key)
		}
		tooMany := map[string]BalanceBound{}
		for i := range 257 {
			tooMany[fmt.Sprintf("A%d", i)] = BalanceBound{Min: "0"}
		}
		require.ErrorIs(t, valid("*", tooMany), ErrInvalidSpec)
		delete(tooMany, "A0")
		require.NoError(t, valid("*", tooMany))
	})
}
