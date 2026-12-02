package templates

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// SourceConsensusSpec checks that independent records of the same asset all
// exist and agree: the max-minus-min spread stays within the tolerance of the
// asset, in minor units (an asset without an entry is checked exactly).
type SourceConsensusSpec struct {
	Sources    []V2NamedSource `json:"sources"`
	Tolerances Tolerances      `json:"tolerances,omitempty"`
}

type SourceConsensus struct{}

func NewSourceConsensus() *SourceConsensus { return &SourceConsensus{} }

func (*SourceConsensus) Kind() models.TemplateKind { return models.TemplateSourceConsensus }

func (t *SourceConsensus) Validate(raw json.RawMessage) error {
	var spec SourceConsensusSpec
	if err := unmarshalSpec(raw, &spec); err != nil {
		return err
	}
	if _, err := validateV2Sources(spec.Sources); err != nil {
		return err
	}
	if err := requireSameSourceAsset(spec.Sources, "source_consensus"); err != nil {
		return err
	}
	_, err := parseTolerances(spec.Tolerances, spec.Sources[0].Asset)
	return err
}

func (*SourceConsensus) Queries(raw json.RawMessage) ([]SourceSpec, error) {
	var spec SourceConsensusSpec
	if err := unmarshalSpec(raw, &spec); err != nil {
		return nil, err
	}
	return v2Queries(spec.Sources), nil
}

func (t *SourceConsensus) Evaluate(ctx context.Context, raw json.RawMessage, eng *engine.Engine, resolvers engine.Resolvers, _ engine.EvalInput) ([]Outcome, error) {
	var spec SourceConsensusSpec
	if err := unmarshalSpec(raw, &spec); err != nil {
		return nil, err
	}
	if err := requireResolvers(resolvers, "ledger"); err != nil {
		return nil, err
	}
	if len(spec.Sources) == 0 {
		return nil, fmt.Errorf("%w: sources are required", ErrInvalidSpec)
	}
	tolerances, err := parseTolerances(spec.Tolerances, spec.Sources[0].Asset)
	if err != nil {
		return nil, err
	}

	return evaluatePerAsset(ctx, spec.Sources, resolvers, eng.MaxAccountsScanned(),
		func(asset string, resolvedSources map[string]resolvedV2Source) (Outcome, error) {
			return sourceConsensusOutcome(&spec, asset, resolvedSources, toleranceFor(tolerances, asset)), nil
		})
}

// sourceConsensusOutcome is the per-asset arithmetic: every source must be
// present and the widest spread must stay within the asset's tolerance.
func sourceConsensusOutcome(
	spec *SourceConsensusSpec,
	asset string,
	resolvedSources map[string]resolvedV2Source,
	tolerance *big.Int,
) Outcome {
	sourceEvidence := make([]map[string]any, 0, len(spec.Sources))
	missing := make([]string, 0)
	var minimum, maximum *resolvedV2Source
	for _, source := range spec.Sources {
		resolved := resolvedSources[source.ID]
		sourceEvidence = append(sourceEvidence, resolved.evidence())
		if !resolved.Present {
			missing = append(missing, source.ID)
		}
		if minimum == nil || resolved.Balance.Cmp(minimum.Balance) < 0 {
			candidate := resolved
			minimum = &candidate
		}
		if maximum == nil || resolved.Balance.Cmp(maximum.Balance) > 0 {
			candidate := resolved
			maximum = &candidate
		}
	}

	spread := new(big.Int).Sub(maximum.Balance, minimum.Balance)
	return Outcome{
		Fingerprint: fingerprintFor("asset", asset),
		Passed:      len(missing) == 0 && spread.Cmp(tolerance) <= 0,
		Evidence: map[string]any{
			"schemaVersion":  2,
			"operation":      "source_consensus",
			"asset":          asset,
			"sources":        sourceEvidence,
			"minimumSource":  minimum.Spec.ID,
			"minimumBalance": minimum.Balance.String(),
			"maximumSource":  maximum.Spec.ID,
			"maximumBalance": maximum.Balance.String(),
			"spread":         spread.String(),
			"tolerance":      tolerance.String(),
			"missingSources": missing,
		},
	}
}

func requireSameSourceAsset(sources []V2NamedSource, operation string) error {
	asset := sources[0].Asset
	for i := 1; i < len(sources); i++ {
		if sources[i].Asset != asset {
			return fmt.Errorf("%w: %s sources must declare the same asset (field: sources[%d].asset)", ErrInvalidSpec, operation, i)
		}
	}
	return nil
}
