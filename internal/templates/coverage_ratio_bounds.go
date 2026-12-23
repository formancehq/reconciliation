package templates

import (
	"context"
	"encoding/json"
	"math/big"
	"slices"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// CoverageRatioBoundsSpec compares two signed portfolios of the same asset.
// Every named source belongs to exactly one side of the ratio.
type CoverageRatioBoundsSpec struct {
	Sources          []Source       `json:"sources"`
	NumeratorTerms   []Term         `json:"numeratorTerms"`
	DenominatorTerms []Term         `json:"denominatorTerms"`
	Ratio            RateConstraint `json:"ratio"`
}

type CoverageRatioBounds struct{}

func NewCoverageRatioBounds() *CoverageRatioBounds { return &CoverageRatioBounds{} }

func (*CoverageRatioBounds) Kind() models.TemplateKind { return models.TemplateCoverageRatioBounds }

func (*CoverageRatioBounds) parse(raw json.RawMessage) (spec CoverageRatioBoundsSpec, band ratioBand, err error) {
	if err := unmarshalSpec(raw, &spec); err != nil {
		return spec, band, err
	}
	byID, err := validateSources(spec.Sources)
	if err != nil {
		return spec, band, err
	}
	if err := requireSameAsset(spec.Sources); err != nil {
		return spec, band, err
	}
	if err := validateTerms(byID, map[string][]Term{"numeratorTerms": spec.NumeratorTerms, "denominatorTerms": spec.DenominatorTerms}); err != nil {
		return spec, band, err
	}
	band, err = spec.Ratio.band()
	return spec, band, err
}

func (t *CoverageRatioBounds) Validate(raw json.RawMessage) error {
	_, _, err := t.parse(raw)
	return err
}

func (t *CoverageRatioBounds) Queries(raw json.RawMessage) ([]Source, error) {
	spec, _, err := t.parse(raw)
	return spec.Sources, err
}

func (t *CoverageRatioBounds) Evaluate(ctx context.Context, raw json.RawMessage, ledger engine.LedgerResolver, _ []string) ([]Outcome, error) {
	spec, band, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	return evaluatePerAsset(ctx, spec.Sources, ledger, func(asset string, readings map[string]reading) Outcome {
		return coverageRatioOutcome(&spec, asset, readings, band)
	})
}

// coverageRatioOutcome is the per-asset arithmetic: the exact ratio of two
// signed portfolios against inclusive bounds.
func coverageRatioOutcome(spec *CoverageRatioBoundsSpec, asset string, readings map[string]reading, band ratioBand) Outcome {
	numerator, numeratorSources := sumTerms(spec.NumeratorTerms, readings)
	denominator, denominatorSources := sumTerms(spec.DenominatorTerms, readings)
	outcome := Outcome{Fingerprint: fingerprintFor("asset", asset), Evidence: map[string]any{
		"schemaVersion":   2,
		"operation":       "coverage_ratio_bounds",
		"asset":           asset,
		"numerator":       map[string]any{"sources": numeratorSources, "total": numerator.String()},
		"denominator":     map[string]any{"sources": denominatorSources, "total": denominator.String()},
		"effectiveBounds": band.evidence(),
	}}
	// A source that reports nothing fails the control, as in source_consensus:
	// read as zero, a missing liability would raise the ratio and could make
	// the rule pass. Coverage of a negative amount has no meaning either: two
	// overdrawn sides would pass, and the gap would change sign.
	missing := missingSources(spec.Sources, readings)
	slices.Sort(missing)
	switch {
	case len(missing) > 0:
		outcome.Evidence["missingSources"] = missing
		outcome.Evidence["undefinedReason"] = "source_missing"
		return outcome
	case denominator.Sign() == 0:
		outcome.Evidence["undefinedReason"] = "denominator_total_zero"
		return outcome
	case denominator.Sign() < 0:
		outcome.Evidence["undefinedReason"] = "denominator_total_negative"
		return outcome
	}
	observed := new(big.Rat).SetFrac(numerator, denominator)
	outcome.Evidence["observedRatio"] = ratEvidence(observed)
	// The gap, in minor units of the asset: how far the numerator is from the
	// value that would put the ratio on the bound it crossed, rounded away
	// from zero so that moving the numerator by it always reaches that bound.
	// In a band narrower than one unit of the numerator it can overshoot the
	// other bound: no integer numerator fits. The denominator is positive
	// here, so the gap is negative below the minimum ("short of coverage
	// by") and positive above the maximum.
	excursion := new(big.Int)
	bound := band.crossed(observed)
	if bound != nil {
		target := new(big.Rat).Mul(bound, new(big.Rat).SetInt(denominator))
		excursion = roundAwayFromZero(target.Sub(new(big.Rat).SetInt(numerator), target))
	}
	outcome.Passed, outcome.Gap = bound == nil, excursion.String()
	outcome.Evidence["excursion"] = outcome.Gap
	return outcome
}

// roundAwayFromZero rounds a rational to the integer away from zero.
func roundAwayFromZero(r *big.Rat) *big.Int {
	num, den := new(big.Int).Abs(r.Num()), r.Denom()
	q, m := new(big.Int).QuoRem(num, den, new(big.Int))
	if m.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	if r.Sign() < 0 {
		q.Neg(q)
	}
	return q
}
