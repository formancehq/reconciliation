package templates

// Runs the golden cases in testdata/golden against this package's templates.
//
// The cases describe the target semantics of reconciliation v3, independent
// of any implementation: the re-implementation (S5, S6) reuses the JSON files
// with its own harness. Every case runs natively: the spec is passed to the
// template as written, per-asset `tolerances` included.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

type goldenFile struct {
	Template string       `json:"template"`
	Cases    []goldenCase `json:"cases"`
}

type goldenCase struct {
	Name            string                `json:"name"`
	Spec            json.RawMessage       `json:"spec"`
	Reads           map[string]goldenRead `json:"reads"`
	Expect          []map[string]any      `json:"expect"`
	Invalid         bool                  `json:"invalid"`
	EvaluationError bool                  `json:"evaluationError"`
}

type goldenRead struct {
	Balances map[string]string `json:"balances"`
	Accounts []struct {
		Address  string            `json:"address"`
		Input    string            `json:"input"`
		Output   string            `json:"output"`
		Metadata map[string]string `json:"metadata"`
	} `json:"accounts"`
}

func TestGolden(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, files)

	registry := DefaultRegistry()
	for _, path := range files {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		var file goldenFile
		require.NoError(t, json.Unmarshal(raw, &file), path)

		evaluator, err := registry.Get(models.TemplateKind(file.Template))
		require.NoError(t, err, path)

		t.Run(file.Template, func(t *testing.T) {
			for _, tc := range file.Cases {
				t.Run(tc.Name, func(t *testing.T) { runGoldenCase(t, evaluator, tc) })
			}
		})
	}
}

func runGoldenCase(t *testing.T, evaluator Evaluator, tc goldenCase) {
	spec := tc.Spec

	if err := evaluator.Validate(spec); err != nil {
		require.ErrorIs(t, err, ErrInvalidSpec)
		require.True(t, tc.Invalid, "spec rejected: %v", err)
		return
	}
	require.False(t, tc.Invalid, "spec accepted, want it rejected")

	ledger, err := newGoldenLedger(evaluator, spec, tc.Reads)
	require.NoError(t, err)
	eng, resolvers := newTestEngine(t, ledger)

	outcomes, err := evaluator.Evaluate(t.Context(), spec, eng, resolvers, engine.EvalInput{})
	if tc.EvaluationError {
		require.Error(t, err)
		return
	}
	require.NoError(t, err)

	got := make([]string, 0, len(outcomes))
	for _, o := range outcomes {
		got = append(got, o.Fingerprint)
	}
	want := make([]string, 0, len(tc.Expect))
	for _, e := range tc.Expect {
		// A template whose outcome is not per asset names its fingerprint.
		if fp, ok := e["fingerprint"].(string); ok {
			want = append(want, fp)
			continue
		}
		want = append(want, fingerprintFor("asset", e["asset"].(string)))
	}
	require.Equal(t, want, got, "one outcome per expected asset, sorted by asset")

	for i, e := range tc.Expect {
		o := outcomes[i]
		assert.Equal(t, e["passed"], o.Passed, "%s: passed", o.Fingerprint)
		for field, value := range e {
			if field == "asset" || field == "passed" || field == "fingerprint" {
				continue
			}
			wantJSON, _ := json.Marshal(value)
			gotJSON, _ := json.Marshal(o.Evidence[field])
			assert.JSONEq(t, string(wantJSON), string(gotJSON), "%s: evidence %s", o.Fingerprint, field)
		}
	}
}

// goldenLedger serves each source's reads, keyed by ledger and compacted query.
type goldenLedger struct {
	balances map[string]map[string]*big.Int
	accounts map[string][]engine.Account
	holdings map[string][]engine.Holding
}

func newGoldenLedger(evaluator Evaluator, spec json.RawMessage, reads map[string]goldenRead) (*goldenLedger, error) {
	l := &goldenLedger{balances: map[string]map[string]*big.Int{}, accounts: map[string][]engine.Account{}, holdings: map[string][]engine.Holding{}}
	var shape struct {
		Sources []V2NamedSource `json:"sources"`
		Source  *V2NamedSource  `json:"source"`
		// account_differences checks each account of one source.
		Accounts *V2NamedSource `json:"accounts"`
	}
	if err := json.Unmarshal(spec, &shape); err != nil {
		return nil, err
	}
	sources := shape.Sources
	if shape.Source != nil {
		sources = append(sources, *shape.Source)
	}
	if s := shape.Accounts; s != nil {
		key, err := goldenKey(s.Ledger, s.Query)
		if err != nil {
			return nil, err
		}
		for _, a := range reads[s.ID].Accounts {
			in, okIn := new(big.Int).SetString(a.Input, 10)
			out, okOut := new(big.Int).SetString(a.Output, 10)
			if !okIn || !okOut {
				return nil, fmt.Errorf("account %s: input %q and output %q must be integers", a.Address, a.Input, a.Output)
			}
			l.holdings[key+"|"+s.Asset] = append(l.holdings[key+"|"+s.Asset], engine.Holding{Address: a.Address, Input: in, Output: out, Metadata: a.Metadata})
		}
	}
	for _, s := range sources {
		key, err := goldenKey(s.Ledger, s.Query)
		if err != nil {
			return nil, err
		}
		read := reads[s.ID]
		l.balances[key] = map[string]*big.Int{}
		for asset, amount := range read.Balances {
			n, ok := new(big.Int).SetString(amount, 10)
			if !ok {
				return nil, fmt.Errorf("source %s: amount %q is not an integer", s.ID, amount)
			}
			l.balances[key][asset] = n
		}
		for _, a := range read.Accounts {
			l.accounts[key] = append(l.accounts[key], engine.Account{Address: a.Address, Ledger: s.Ledger, Metadata: a.Metadata})
		}
	}
	return l, nil
}

func goldenKey(ledger string, query json.RawMessage) (string, error) {
	b, err := goldenCompact(query)
	if err != nil {
		return "", err
	}
	return ledger + "|" + string(b), nil
}

func goldenCompact(raw json.RawMessage) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func (l *goldenLedger) AggregateBalance(_ context.Context, ledger string, query json.RawMessage) (map[string]*big.Int, error) {
	key, err := goldenKey(ledger, query)
	if err != nil {
		return nil, err
	}
	b, ok := l.balances[key]
	if !ok {
		return nil, errors.New("golden: unexpected read " + key)
	}
	return b, nil
}

func (l *goldenLedger) ListAccounts(_ context.Context, ledger string, query json.RawMessage, _ int) ([]engine.Account, error) {
	key, err := goldenKey(ledger, query)
	if err != nil {
		return nil, err
	}
	return l.accounts[key], nil
}

func (l *goldenLedger) ListHoldings(_ context.Context, ledger string, query json.RawMessage, asset string, limit int) (engine.Holdings, error) {
	key, err := goldenKey(ledger, query)
	if err != nil {
		return engine.Holdings{}, err
	}
	accounts := l.holdings[key+"|"+asset]
	if len(accounts) > limit {
		return engine.Holdings{}, errors.New("golden: over the accounts budget")
	}
	return engine.Holdings{Accounts: accounts}, nil
}
