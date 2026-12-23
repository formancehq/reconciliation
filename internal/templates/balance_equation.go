package templates

import (
	"context"
	"encoding/json"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// BalanceEquationSpec asserts that a signed, integer-weighted sum of named
// balances is zero within the absolute tolerance of each asset, in minor
// units (an asset without an entry is checked exactly). A+B=C is represented
// by coefficients +1,+1,-1.
type BalanceEquationSpec struct {
	Sources    []Source   `json:"sources"`
	Terms      []Term     `json:"terms"`
	Tolerances Tolerances `json:"tolerances,omitempty"`
}

type BalanceEquation struct{}

func NewBalanceEquation() *BalanceEquation { return &BalanceEquation{} }

func (*BalanceEquation) Kind() models.TemplateKind { return models.TemplateBalanceEquation }

func (*BalanceEquation) parse(raw json.RawMessage) (spec BalanceEquationSpec, tolerances map[string]*big.Int, err error) {
	if err := unmarshalSpec(raw, &spec); err != nil {
		return spec, nil, err
	}
	byID, err := validateSources(spec.Sources)
	if err != nil {
		return spec, nil, err
	}
	if err := validateTerms(byID, map[string][]Term{"terms": spec.Terms}); err != nil {
		return spec, nil, err
	}
	if err := requireSameAsset(spec.Sources); err != nil {
		return spec, nil, err
	}
	tolerances, err = parseTolerances(spec.Tolerances, spec.Sources[0].Asset)
	return spec, tolerances, err
}

func (t *BalanceEquation) Validate(raw json.RawMessage) error {
	_, _, err := t.parse(raw)
	return err
}

func (t *BalanceEquation) Queries(raw json.RawMessage) ([]Source, error) {
	spec, _, err := t.parse(raw)
	return spec.Sources, err
}

func (t *BalanceEquation) Evaluate(ctx context.Context, raw json.RawMessage, ledger engine.LedgerResolver, _ []string) ([]Outcome, error) {
	spec, tolerances, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	return evaluatePerAsset(ctx, spec.Sources, ledger, func(asset string, readings map[string]reading) Outcome {
		residual, sources := sumTerms(spec.Terms, readings)
		absolute, tolerance := new(big.Int).Abs(residual), toleranceFor(tolerances, asset)
		return Outcome{
			Fingerprint: fingerprintFor("asset", asset),
			Passed:      absolute.Cmp(tolerance) <= 0,
			Gap:         residual.String(),
			Evidence: map[string]any{
				"schemaVersion":    2,
				"operation":        "balance_equation",
				"asset":            asset,
				"sources":          sources,
				"residual":         residual.String(),
				"absoluteResidual": absolute.String(),
				"tolerance":        tolerance.String(),
			},
		}
	})
}
