package templates

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/models"
)

// withField returns spec with one more top-level field.
func withField(t *testing.T, spec json.RawMessage, name, value string) json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(spec, &m))
	m[name] = json.RawMessage(value)
	return mustJSON(t, m)
}

func TestUnmarshalSpec_RejectsUnknownFields(t *testing.T) {
	t.Parallel()
	registry := DefaultRegistry()
	for kind, tc := range queriesCases {
		t.Run(string(kind), func(t *testing.T) {
			ev, err := registry.Get(kind)
			require.NoError(t, err)
			require.NoError(t, ev.Validate(tc.spec), "the base spec is valid")

			err = ev.Validate(withField(t, tc.spec, "colour", `"blue"`))
			require.ErrorIs(t, err, ErrInvalidSpec)
			require.ErrorContains(t, err, `unknown field "colour"`)

			// A field nested in a source is refused too.
			var m map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(tc.spec, &m))
			key := "sources"
			for _, one := range []string{"source", "accounts"} {
				if _, ok := m[one]; ok {
					key = one
				}
			}
			nested := strings.Replace(string(m[key]), `"ledger":`, `"ledgr":"x","ledger":`, 1)
			err = ev.Validate(withField(t, tc.spec, key, nested))
			require.ErrorIs(t, err, ErrInvalidSpec)
			require.ErrorContains(t, err, `unknown field "ledgr"`)

			// So is a key written twice, of which decoding keeps the last one.
			twice := strings.Replace(string(m[key]), `"ledger":`, `"ledger":"other","ledger":`, 1)
			err = ev.Validate(withField(t, tc.spec, key, twice))
			require.ErrorIs(t, err, ErrInvalidSpec)
			require.ErrorContains(t, err, `"ledger" is written twice`)

			// One JSON value, nothing after it.
			err = ev.Validate(append(append(json.RawMessage{}, tc.spec...), []byte(` {}`)...))
			require.ErrorIs(t, err, ErrInvalidSpec)
		})
	}
}

func TestUnmarshalSpec_ScalarToleranceWasReplaced(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"balance_equation", "source_consensus"} {
		ev, err := DefaultRegistry().Get(models.TemplateKind(kind))
		require.NoError(t, err)
		spec := withField(t, queriesCases[models.TemplateKind(kind)].spec, "tolerance", `"5"`)
		err = ev.Validate(spec)
		require.ErrorIs(t, err, ErrInvalidSpec, kind)
		require.ErrorContains(t, err, "tolerance was replaced by tolerances, a map of asset to an integer in minor units", kind)
	}
	// A template that never had a tolerance names the field like any other.
	ev, err := DefaultRegistry().Get(models.TemplateKind("balance_bounds"))
	require.NoError(t, err)
	err = ev.Validate(withField(t, queriesCases[models.TemplateKind("balance_bounds")].spec, "tolerance", `"5"`))
	require.ErrorIs(t, err, ErrInvalidSpec)
	require.ErrorContains(t, err, `unknown field "tolerance"`)
}

func TestTolerances_Validation(t *testing.T) {
	t.Parallel()
	equation := func(asset string, tolerances Tolerances) json.RawMessage {
		return mustJSON(t, BalanceEquationSpec{
			Sources:    []V2NamedSource{edgeSource("a", asset), edgeSource("b", asset)},
			Terms:      []BalanceEquationTerm{{Source: "a", Coefficient: 1}, {Source: "b", Coefficient: -1}},
			Tolerances: tolerances,
		})
	}
	consensus := func(asset string, tolerances Tolerances) json.RawMessage {
		return mustJSON(t, SourceConsensusSpec{
			Sources:    []V2NamedSource{edgeSource("a", asset), edgeSource("b", asset)},
			Tolerances: tolerances,
		})
	}
	many := Tolerances{}
	for i := range maxToleranceEntries + 1 {
		many[fmt.Sprintf("A%d/2", i)] = "1"
	}
	for _, build := range []struct {
		ev   Evaluator
		spec func(string, Tolerances) json.RawMessage
	}{{NewBalanceEquation(), equation}, {NewSourceConsensus(), consensus}} {
		ev := build.ev
		for _, ok := range []struct {
			asset      string
			tolerances Tolerances
		}{
			{"USD/2", nil},
			{"USD/2", Tolerances{}},
			{"USD/2", Tolerances{"USD/2": "0"}},
			{"USD/2", Tolerances{"USD/2": strings.Repeat("9", 78)}},
			{"*", Tolerances{"USD/2": "5", "JPY": "0", "BTC/8": "1000"}},
		} {
			require.NoError(t, ev.Validate(build.spec(ok.asset, ok.tolerances)), "%s %v", ok.asset, ok.tolerances)
		}
		for _, bad := range []struct {
			asset      string
			tolerances Tolerances
			message    string
		}{
			{"USD/2", Tolerances{"*": "5"}, "never *"},
			{"*", Tolerances{"*": "5"}, "never *"},
			{"*", Tolerances{"usd/2": "5"}, "valid asset code"},
			{"*", Tolerances{"USD/2 ": "5"}, "valid asset code"},
			{"*", Tolerances{"": "5"}, "valid asset code"},
			{"USD/2", Tolerances{"EUR/2": "5"}, "the sources declare USD/2"},
			{"USD/2", Tolerances{"USD/4": "5"}, "the sources declare USD/2"},
			{"USD/2", Tolerances{"USD/2": "-1"}, `tolerances["USD/2"] must be a non-negative`},
			{"USD/2", Tolerances{"USD/2": "0.5"}, "non-negative base-10 integer"},
			{"USD/2", Tolerances{"USD/2": ""}, "non-negative base-10 integer"},
			{"USD/2", Tolerances{"USD/2": "05"}, "non-negative base-10 integer"},
			{"USD/2", Tolerances{"USD/2": strings.Repeat("9", 79)}, "at most 78 digits"},
			{"*", many, "at most 256 entries"},
		} {
			err := ev.Validate(build.spec(bad.asset, bad.tolerances))
			require.ErrorIs(t, err, ErrInvalidSpec, "%s %v", bad.asset, bad.tolerances)
			require.ErrorContains(t, err, bad.message)
		}
		// A number is not an integer string.
		err := ev.Validate(withField(t, build.spec("USD/2", nil), "tolerances", `{"USD/2": 5}`))
		require.ErrorIs(t, err, ErrInvalidSpec)
	}
}

// Under the wildcard each outcome looks up its own asset, an asset without an
// entry is exact, and the evidence reports the tolerance applied.
func TestTolerances_PerAssetUnderWildcard(t *testing.T) {
	t.Parallel()
	tolerances := Tolerances{"USD/2": "100", "GBP/2": "7"} // GBP/2 is held by no source
	big60 := tenPow(60)

	equation := edgeEval(t, NewBalanceEquation(), BalanceEquationSpec{
		Sources:    []V2NamedSource{edgeSource("a", "*"), edgeSource("b", "*")},
		Terms:      []BalanceEquationTerm{{Source: "a", Coefficient: 1}, {Source: "b", Coefficient: -1}},
		Tolerances: tolerances,
	}, edgeLedger(t, map[string]map[string]string{
		"a": {"USD/2": decAdd(big60, 100), "JPY": "2", "EUR/2": "10"},
		"b": {"USD/2": big60, "JPY": "0", "EUR/2": "10"},
	}))
	require.Len(t, equation, 3)
	for i, want := range []struct {
		fingerprint, residual, tolerance string
		passed                           bool
	}{
		{"asset:EUR/2", "0", "0", true},
		{"asset:JPY", "2", "0", false},
		{"asset:USD/2", "100", "100", true},
	} {
		require.Equal(t, want.fingerprint, equation[i].Fingerprint)
		require.Equal(t, want.residual, equation[i].Evidence["residual"])
		require.Equal(t, want.tolerance, equation[i].Evidence["tolerance"])
		require.Equal(t, want.passed, equation[i].Passed, want.fingerprint)
	}

	consensus := edgeEval(t, NewSourceConsensus(), SourceConsensusSpec{
		Sources:    []V2NamedSource{edgeSource("a", "*"), edgeSource("b", "*")},
		Tolerances: tolerances,
	}, edgeLedger(t, map[string]map[string]string{
		"a": {"USD/2": "101", "JPY": "2"},
		"b": {"USD/2": "0", "JPY": "0"},
	}))
	require.Len(t, consensus, 2)
	require.Equal(t, "asset:JPY", consensus[0].Fingerprint)
	require.Equal(t, "0", consensus[0].Evidence["tolerance"])
	require.False(t, consensus[0].Passed, "JPY has no entry: a spread of 2 fails")
	require.Equal(t, "asset:USD/2", consensus[1].Fingerprint)
	require.Equal(t, "100", consensus[1].Evidence["tolerance"])
	require.Equal(t, "101", consensus[1].Evidence["spread"])
	require.False(t, consensus[1].Passed, "101 > 100")
}
