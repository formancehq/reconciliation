package templates

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// refBalanceEquation is the documented definition:
// abs(sum(coefficient_i * balance_i)) <= tolerances[asset], per asset, an
// asset without an entry being checked exactly.
func refBalanceEquation(p *sourcePlan, sources []V2NamedSource, terms []BalanceEquationTerm, tolerances Tolerances) []refOutcome {
	byID := map[string]V2NamedSource{}
	for _, s := range sources {
		byID[s.ID] = s
	}
	var out []refOutcome
	for _, asset := range p.universe() {
		tol := refTolerance(tolerances, asset)
		residual := new(big.Int)
		evidence := make([]map[string]any, 0, len(terms))
		for _, term := range terms {
			h := p.at(term.Source, asset)
			contribution := new(big.Int).Mul(h.balance, big.NewInt(term.Coefficient))
			residual.Add(residual, contribution)
			e := refSourceEvidence(byID[term.Source], asset, h)
			e["coefficient"] = term.Coefficient
			e["contribution"] = contribution.String()
			evidence = append(evidence, e)
		}
		abs := refAbs(residual)
		out = append(out, refOutcome{
			fingerprint: "asset:" + asset,
			passed:      abs.Cmp(tol) <= 0,
			evidence: map[string]any{
				"schemaVersion":    2,
				"operation":        "balance_equation",
				"asset":            asset,
				"sources":          evidence,
				"residual":         residual.String(),
				"absoluteResidual": abs.String(),
				"tolerance":        tol.String(),
			},
		})
	}
	return out
}

func TestProperty_BalanceEquation(t *testing.T) {
	t.Parallel()
	r := propRand(1)
	f := &propFailures{t: t}
	stats := propStats{}
	ev := NewBalanceEquation()
	for i := range propCases(30_000) {
		ctx := fmt.Sprintf("balance_equation case %d (seed %#x)", i, propSeed)
		w := newPropWorld(r)
		n := 2 + r.IntN(5)
		if r.IntN(100) == 0 {
			n = 32
		}
		p := planSources(r, propIDs(r, n), r.IntN(4) == 0, 62)
		sources := p.register(w)
		terms := make([]BalanceEquationTerm, 0, n)
		for _, k := range r.Perm(n) { // term order differs from source order
			terms = append(terms, BalanceEquationTerm{Source: p.ids[k], Coefficient: randCoefficient(r)})
		}

		// Aim each asset's tolerance at its own residual so equality is hit often.
		gaps := map[string]*big.Int{}
		for _, o := range refBalanceEquation(p, sources, terms, nil) {
			gaps[o.evidence["asset"].(string)] = o.residualOf()
		}
		tolerances := randTolerances(r, p, gaps)

		spec := mustJSON(t, BalanceEquationSpec{Sources: sources, Terms: terms, Tolerances: tolerances})
		got, ok := evalTwice(t, f, ev, spec, w, ctx)
		if !ok {
			continue
		}
		want := refBalanceEquation(p, sources, terms, tolerances)
		if !compareOutcomes(t, f, ctx, spec, got, want) {
			continue
		}
		for _, o := range got {
			stats[fmt.Sprint("passed=", o.Passed)]++
			if o.Evidence["absoluteResidual"] == o.Evidence["tolerance"] {
				stats["residual == tolerance"]++
			}
			if len(o.Evidence["absoluteResidual"].(string)) > 19 {
				stats["beyond int64"]++
			}
			if len(got) > 1 {
				stats["wildcard fan-out"]++
			}
			if _, ok := tolerances[o.Evidence["asset"].(string)]; !ok {
				stats["asset without entry"]++
			}
			residual := o.Evidence["residual"].(string)
			if GapAmount(o.Evidence) != residual {
				f.fail("%s: gap %q, want the residual %q", ctx, GapAmount(o.Evidence), residual)
			}
			if residual == "0" && !o.Passed {
				f.fail("%s: a zero residual must pass\nspec: %s", ctx, spec)
			}
		}
	}
	stats.report(t, "passed=true", "passed=false", "residual == tolerance", "beyond int64", "wildcard fan-out", "asset without entry")
}

func (o refOutcome) residualOf() *big.Int {
	n, _ := new(big.Int).SetString(o.evidence["residual"].(string), 10)
	return n
}

func TestEdge_BalanceEquation_ToleranceBoundary(t *testing.T) {
	t.Parallel()
	ev := NewBalanceEquation()
	big60 := tenPow(60)
	cases := []struct {
		name      string
		a, b      string
		coef      int64
		tolerance string
		residual  string
		passed    bool
	}{
		{"zero balances, zero tolerance", "0", "0", -1, "0", "0", true},
		{"residual == tolerance passes", "1050", "1000", -1, "50", "50", true},
		{"residual == tolerance + 1 fails", "1051", "1000", -1, "50", "51", false},
		{"negative residual == -tolerance passes", "950", "1000", -1, "50", "-50", true},
		{"negative residual == -(tolerance + 1) fails", "949", "1000", -1, "50", "-51", false},
		{"10^60 exact", big60, big60, -1, "0", "0", true},
		{"10^60 off by one minor unit fails", decAdd(big60, 1), big60, -1, "0", "1", false},
		{"10^60 tolerance hit exactly", decAdd(big60, -7), "-" + big60, 1, "7", "-7", true},
		{"negative balances add up", "-" + big60, "-" + big60, -1, "0", "0", true},
		{"MaxInt64 coefficient beyond int64", "0", big60, 1<<63 - 1, "0", new(big.Int).Mul(refPow10(60), big.NewInt(1<<63-1)).String(), false},
		{"78-digit tolerance", big60, "0", 1, strings.Repeat("9", 78), big60, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// residual = a + coef*b
			out := edgeEval(t, ev, BalanceEquationSpec{
				Sources:    []V2NamedSource{edgeSource("a", "USD/2"), edgeSource("b", "USD/2")},
				Terms:      []BalanceEquationTerm{{Source: "a", Coefficient: 1}, {Source: "b", Coefficient: tc.coef}},
				Tolerances: Tolerances{"USD/2": tc.tolerance},
			}, edgeLedger(t, map[string]map[string]string{"a": {"USD/2": tc.a}, "b": {"USD/2": tc.b}}))
			require.Len(t, out, 1)
			require.Equal(t, tc.residual, out[0].Evidence["residual"])
			require.Equal(t, strings.TrimPrefix(tc.residual, "-"), out[0].Evidence["absoluteResidual"])
			require.Equal(t, tc.passed, out[0].Passed)
		})
	}
}

func TestEdge_BalanceEquation_AssetsAreComparedExactly(t *testing.T) {
	t.Parallel()
	ev := NewBalanceEquation()
	for _, pair := range [][2]string{{"USD/2", "USD/4"}, {"USD", "USD/2"}, {"USD/2", "EUR/2"}, {"USD/2", "*"}} {
		t.Run(pair[0]+" vs "+pair[1], func(t *testing.T) {
			err := ev.Validate(mustJSON(t, BalanceEquationSpec{
				Sources: []V2NamedSource{edgeSource("a", pair[0]), edgeSource("b", pair[1])},
				Terms:   []BalanceEquationTerm{{Source: "a", Coefficient: 1}, {Source: "b", Coefficient: -1}},
			}))
			require.ErrorIs(t, err, ErrInvalidSpec)
		})
	}
	// A fixed USD/2 source ignores the USD/4 and USD volumes of the same account
	// set: they are other assets, never rescaled or added.
	out := edgeEval(t, ev, BalanceEquationSpec{
		Sources: []V2NamedSource{edgeSource("a", "USD/2"), edgeSource("b", "USD/2")},
		Terms:   []BalanceEquationTerm{{Source: "a", Coefficient: 1}, {Source: "b", Coefficient: -1}},
	}, edgeLedger(t, map[string]map[string]string{
		"a": {"USD/2": "100", "USD/4": "10000", "USD": "1"},
		"b": {"USD/2": "100"},
	}))
	require.Len(t, out, 1)
	require.True(t, out[0].Passed)
	require.Equal(t, "0", out[0].Evidence["residual"])
}

func TestEdge_BalanceEquation_WildcardNeverMixesPrecisions(t *testing.T) {
	t.Parallel()
	out := edgeEval(t, NewBalanceEquation(), BalanceEquationSpec{
		Sources: []V2NamedSource{edgeSource("a", "*"), edgeSource("b", "*")},
		Terms:   []BalanceEquationTerm{{Source: "a", Coefficient: 1}, {Source: "b", Coefficient: -1}},
	}, edgeLedger(t, map[string]map[string]string{
		// 1.00 USD/2 == 1.0000 USD/4 in value, but they are different assets.
		"a": {"USD/2": "100", "USD/4": "0"},
		"b": {"USD/4": "10000", "USD": "0"},
	}))
	require.Len(t, out, 3)
	require.Equal(t, []string{"asset:USD", "asset:USD/2", "asset:USD/4"},
		[]string{out[0].Fingerprint, out[1].Fingerprint, out[2].Fingerprint})
	require.True(t, out[0].Passed, "USD: held zero on b, absent on a")
	require.Equal(t, "100", out[1].Evidence["residual"])
	require.Equal(t, "-10000", out[2].Evidence["residual"])
	require.False(t, out[1].Passed)
	require.False(t, out[2].Passed)
}

func TestEdge_BalanceEquation_ToleranceAndCoefficientValidation(t *testing.T) {
	t.Parallel()
	ev := NewBalanceEquation()
	spec := func(tolerance string, coef int64) []byte {
		return mustJSON(t, BalanceEquationSpec{
			Sources:    []V2NamedSource{edgeSource("a", "USD/2"), edgeSource("b", "USD/2")},
			Terms:      []BalanceEquationTerm{{Source: "a", Coefficient: coef}, {Source: "b", Coefficient: -1}},
			Tolerances: Tolerances{"USD/2": tolerance},
		})
	}
	for _, ok := range []string{"0", "1", strings.Repeat("9", 78)} {
		require.NoError(t, ev.Validate(spec(ok, 1)), ok)
	}
	for _, bad := range []string{"", "-1", "01", "1.0", "1e3", "+1", " 1", "1 ", strings.Repeat("9", 79), "0x10"} {
		require.ErrorIs(t, ev.Validate(spec(bad, 1)), ErrInvalidSpec, "tolerance %q", bad)
	}
	require.NoError(t, ev.Validate(spec("0", 1<<63-1)))
	require.NoError(t, ev.Validate(spec("0", -(1<<63-1))))
	require.ErrorIs(t, ev.Validate(spec("0", 0)), ErrInvalidSpec)
	require.ErrorIs(t, ev.Validate(spec("0", -1<<63)), ErrInvalidSpec, "MinInt64 has no positive counterpart")
	// A coefficient beyond int64 does not decode.
	raw := strings.Replace(string(spec("0", 1)), `"coefficient":1`, `"coefficient":9223372036854775808`, 1)
	err := ev.Validate([]byte(raw))
	require.True(t, errors.Is(err, ErrInvalidSpec), "got %v", err)
}
