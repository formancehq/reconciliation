package templates

import (
	"context"
	"encoding/json"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// SourceConsensusSpec checks that independent records of the same asset all
// exist and agree: the max-minus-min spread stays within the tolerance of the
// asset, in minor units (an asset without an entry is checked exactly).
type SourceConsensusSpec struct {
	Sources    []Source   `json:"sources"`
	Tolerances Tolerances `json:"tolerances,omitempty"`
}

type SourceConsensus struct{}

func NewSourceConsensus() *SourceConsensus { return &SourceConsensus{} }

func (*SourceConsensus) Kind() models.TemplateKind { return models.TemplateSourceConsensus }

func (*SourceConsensus) parse(raw json.RawMessage) (spec SourceConsensusSpec, tolerances map[string]*big.Int, err error) {
	if err := unmarshalSpec(raw, &spec); err != nil {
		return spec, nil, err
	}
	if _, err := validateSources(spec.Sources); err != nil {
		return spec, nil, err
	}
	if err := requireSameAsset(spec.Sources); err != nil {
		return spec, nil, err
	}
	tolerances, err = parseTolerances(spec.Tolerances, spec.Sources[0].Asset)
	return spec, tolerances, err
}

func (t *SourceConsensus) Validate(raw json.RawMessage) error {
	_, _, err := t.parse(raw)
	return err
}

func (t *SourceConsensus) Queries(raw json.RawMessage) ([]Source, error) {
	spec, _, err := t.parse(raw)
	return spec.Sources, err
}

func (t *SourceConsensus) Evaluate(ctx context.Context, raw json.RawMessage, ledger engine.LedgerResolver, _ []string) ([]Outcome, error) {
	spec, tolerances, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	return evaluatePerAsset(ctx, spec.Sources, ledger, func(asset string, readings map[string]reading) Outcome {
		return sourceConsensusOutcome(spec.Sources, asset, readings, toleranceFor(tolerances, asset))
	})
}

// sourceConsensusOutcome is the per-asset arithmetic: every source must be
// present and the widest spread must stay within the asset's tolerance.
func sourceConsensusOutcome(sources []Source, asset string, readings map[string]reading, tolerance *big.Int) Outcome {
	evidence := make([]map[string]any, 0, len(sources))
	lowest, highest := readings[sources[0].ID], readings[sources[0].ID]
	for _, source := range sources {
		r := readings[source.ID]
		evidence = append(evidence, r.evidence())
		if r.Balance.Cmp(lowest.Balance) < 0 {
			lowest = r
		}
		if r.Balance.Cmp(highest.Balance) > 0 {
			highest = r
		}
	}
	missing := missingSources(sources, readings)
	spread := new(big.Int).Sub(highest.Balance, lowest.Balance)
	return Outcome{
		Fingerprint: fingerprintFor("asset", asset),
		Passed:      len(missing) == 0 && spread.Cmp(tolerance) <= 0,
		Gap:         spread.String(),
		Evidence: map[string]any{
			"schemaVersion":  2,
			"operation":      "source_consensus",
			"asset":          asset,
			"sources":        evidence,
			"minimumSource":  lowest.Source.ID,
			"minimumBalance": lowest.Balance.String(),
			"maximumSource":  highest.Source.ID,
			"maximumBalance": highest.Balance.String(),
			"spread":         spread.String(),
			"tolerance":      tolerance.String(),
			"missingSources": missing,
		},
	}
}
