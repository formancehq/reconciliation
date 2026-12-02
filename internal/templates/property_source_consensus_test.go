package templates

import (
	"fmt"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// refSourceConsensus is the documented definition: every source present AND
// max - min <= tolerances[asset] (0 without an entry); ties for min or max go
// to the first source in request order; missingSources lists absent sources in
// request order.
func refSourceConsensus(p *sourcePlan, sources []V2NamedSource, tolerances Tolerances) []refOutcome {
	var out []refOutcome
	for _, asset := range p.universe() {
		tol := refTolerance(tolerances, asset)
		evidence := make([]map[string]any, 0, len(sources))
		missing := []string{}
		minI, maxI := 0, 0
		for i, s := range sources {
			h := p.at(s.ID, asset)
			evidence = append(evidence, refSourceEvidence(s, asset, h))
			if !h.present {
				missing = append(missing, s.ID)
			}
			if h.balance.Cmp(p.at(sources[minI].ID, asset).balance) < 0 {
				minI = i
			}
			if h.balance.Cmp(p.at(sources[maxI].ID, asset).balance) > 0 {
				maxI = i
			}
		}
		lo, hi := p.at(sources[minI].ID, asset).balance, p.at(sources[maxI].ID, asset).balance
		spread := new(big.Int).Sub(hi, lo)
		out = append(out, refOutcome{
			fingerprint: "asset:" + asset,
			passed:      len(missing) == 0 && spread.Cmp(tol) <= 0,
			evidence: map[string]any{
				"schemaVersion":  2,
				"operation":      "source_consensus",
				"asset":          asset,
				"sources":        evidence,
				"minimumSource":  sources[minI].ID,
				"minimumBalance": lo.String(),
				"maximumSource":  sources[maxI].ID,
				"maximumBalance": hi.String(),
				"spread":         spread.String(),
				"tolerance":      tol.String(),
				"missingSources": missing,
			},
		})
	}
	return out
}

// tieBalances replaces balances with draws from a tiny set so ties for the
// minimum and maximum are frequent.
func tieBalances(r *rand.Rand, p *sourcePlan) {
	pool := []*big.Int{big.NewInt(0), big.NewInt(-5), big.NewInt(5), randSigned(r, 62)}
	for id, assets := range p.holdings {
		for a, h := range assets {
			if h.present {
				p.holdings[id][a] = refHolding{balance: new(big.Int).Set(pool[r.IntN(len(pool))]), present: true}
			}
		}
	}
}

func TestProperty_SourceConsensus(t *testing.T) {
	t.Parallel()
	r := propRand(2)
	f := &propFailures{t: t}
	stats := propStats{}
	ev := NewSourceConsensus()
	for i := range propCases(30_000) {
		ctx := fmt.Sprintf("source_consensus case %d (seed %#x)", i, propSeed)
		w := newPropWorld(r)
		n := 2 + r.IntN(5)
		if r.IntN(100) == 0 {
			n = 32
		}
		p := planSources(r, propIDs(r, n), r.IntN(4) == 0, 62)
		if r.IntN(3) == 0 {
			tieBalances(r, p)
		}
		sources := p.register(w)

		spreads := map[string]*big.Int{}
		for _, o := range refSourceConsensus(p, sources, nil) {
			spreads[o.evidence["asset"].(string)], _ = new(big.Int).SetString(o.evidence["spread"].(string), 10)
		}
		tolerances := randTolerances(r, p, spreads)

		spec := mustJSON(t, SourceConsensusSpec{Sources: sources, Tolerances: tolerances})
		got, ok := evalTwice(t, f, ev, spec, w, ctx)
		if !ok {
			continue
		}
		if !compareOutcomes(t, f, ctx, spec, got, refSourceConsensus(p, sources, tolerances)) {
			continue
		}
		for _, o := range got {
			stats[fmt.Sprint("passed=", o.Passed)]++
			if o.Evidence["spread"] == o.Evidence["tolerance"] {
				stats["spread == tolerance"]++
			}
			if len(o.Evidence["missingSources"].([]string)) > 0 {
				stats["missing"]++
			}
			if len(got) > 1 {
				stats["wildcard fan-out"]++
			}
			if _, ok := tolerances[o.Evidence["asset"].(string)]; !ok {
				stats["asset without entry"]++
			}
			s := o.Evidence["spread"].(string)
			if GapAmount(o.Evidence) != s {
				f.fail("%s: gap %q, want the spread %q", ctx, GapAmount(o.Evidence), s)
			}
			if strings.HasPrefix(s, "-") {
				f.fail("%s: negative spread %s", ctx, s)
			}
			if s == "0" && len(o.Evidence["missingSources"].([]string)) == 0 && !o.Passed {
				f.fail("%s: a zero spread with every source present must pass", ctx)
			}
		}
	}
	stats.report(t, "passed=true", "passed=false", "spread == tolerance", "missing", "wildcard fan-out", "asset without entry")
}

func TestEdge_SourceConsensus(t *testing.T) {
	t.Parallel()
	ev := NewSourceConsensus()
	big60 := tenPow(60)
	three := func(asset string) []V2NamedSource {
		return []V2NamedSource{edgeSource("a", asset), edgeSource("b", asset), edgeSource("c", asset)}
	}
	cases := []struct {
		name      string
		reads     map[string]map[string]string
		tolerance string
		passed    bool
		spread    string
		minimum   string
		maximum   string
		missing   []string
	}{
		{"all zero", map[string]map[string]string{"a": {"USD/2": "0"}, "b": {"USD/2": "0"}, "c": {"USD/2": "0"}}, "0", true, "0", "a", "a", []string{}},
		{"spread == tolerance passes", map[string]map[string]string{"a": {"USD/2": "100"}, "b": {"USD/2": "50"}, "c": {"USD/2": "150"}}, "100", true, "100", "b", "c", []string{}},
		{"spread == tolerance + 1 fails", map[string]map[string]string{"a": {"USD/2": "100"}, "b": {"USD/2": "49"}, "c": {"USD/2": "150"}}, "100", false, "101", "b", "c", []string{}},
		{"negative balances", map[string]map[string]string{"a": {"USD/2": "-" + big60}, "b": {"USD/2": decAdd("-"+big60, 3)}, "c": {"USD/2": "-" + big60}}, "3", true, "3", "a", "b", []string{}},
		{"10^60 off by one minor unit", map[string]map[string]string{"a": {"USD/2": big60}, "b": {"USD/2": big60}, "c": {"USD/2": decAdd(big60, 1)}}, "0", false, "1", "a", "c", []string{}},
		{"ties go to the first source", map[string]map[string]string{"a": {"USD/2": "7"}, "b": {"USD/2": "7"}, "c": {"USD/2": "7"}}, "0", true, "0", "a", "a", []string{}},
		{"missing source fails inside the spread", map[string]map[string]string{"a": {"USD/2": "0"}, "c": {"USD/2": "0"}}, "1000", false, "0", "a", "a", []string{"b"}},
		{"same base other precision is missing", map[string]map[string]string{"a": {"USD/2": "100"}, "b": {"USD/4": "10000"}, "c": {"USD/2": "100"}}, "1000", false, "100", "b", "a", []string{"b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := edgeEval(t, ev, SourceConsensusSpec{Sources: three("USD/2"), Tolerances: Tolerances{"USD/2": tc.tolerance}}, edgeLedger(t, tc.reads))
			require.Len(t, out, 1)
			require.Equal(t, "asset:USD/2", out[0].Fingerprint)
			require.Equal(t, tc.passed, out[0].Passed)
			require.Equal(t, tc.spread, out[0].Evidence["spread"])
			require.Equal(t, tc.minimum, out[0].Evidence["minimumSource"])
			require.Equal(t, tc.maximum, out[0].Evidence["maximumSource"])
			require.Equal(t, tc.missing, out[0].Evidence["missingSources"])
		})
	}

	for _, pair := range [][2]string{{"USD/2", "USD/4"}, {"USD", "USD/2"}, {"BTC/8", "BTC/18"}} {
		err := ev.Validate(mustJSON(t, SourceConsensusSpec{
			Sources: []V2NamedSource{edgeSource("a", pair[0]), edgeSource("b", pair[1])},
		}))
		require.ErrorIs(t, err, ErrInvalidSpec, "%s vs %s", pair[0], pair[1])
	}
	for _, bad := range []string{"-1", "1.5", "1e2", strings.Repeat("1", 79), ""} {
		err := ev.Validate(mustJSON(t, SourceConsensusSpec{Sources: three("USD/2"), Tolerances: Tolerances{"USD/2": bad}}))
		require.ErrorIs(t, err, ErrInvalidSpec, "tolerance %q", bad)
	}

	// Wildcard: USD/2 and USD/4 are two outcomes; 1.00 USD/2 never meets
	// 1.0000 USD/4.
	out := edgeEval(t, ev, SourceConsensusSpec{Sources: three("*")}, edgeLedger(t, map[string]map[string]string{
		"a": {"USD/2": "100", "USD/4": "10000"},
		"b": {"USD/2": "100", "USD/4": "10000"},
		"c": {"USD/4": "10000", "USD/2": "100"},
	}))
	require.Len(t, out, 2)
	require.Equal(t, "asset:USD/2", out[0].Fingerprint)
	require.Equal(t, "asset:USD/4", out[1].Fingerprint)
	require.True(t, out[0].Passed)
	require.True(t, out[1].Passed)
	require.Equal(t, "100", out[0].Evidence["maximumBalance"])
	require.Equal(t, "10000", out[1].Evidence["maximumBalance"])
}
