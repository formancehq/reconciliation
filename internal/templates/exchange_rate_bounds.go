package templates

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

type ExchangeRateBoundsSpec struct {
	Sources     []Source       `json:"sources"`
	BaseSource  string         `json:"baseSource"`
	QuoteSource string         `json:"quoteSource"`
	Rate        RateConstraint `json:"rate"`
}

type ExchangeRateBounds struct{}

func NewExchangeRateBounds() *ExchangeRateBounds { return &ExchangeRateBounds{} }

func (*ExchangeRateBounds) Kind() models.TemplateKind { return models.TemplateExchangeRateBounds }

func (*ExchangeRateBounds) parse(raw json.RawMessage) (spec ExchangeRateBoundsSpec, band ratioBand, err error) {
	if err := unmarshalSpec(raw, &spec); err != nil {
		return spec, band, err
	}
	byID, err := validateSources(spec.Sources)
	if err != nil {
		return spec, band, err
	}
	_, base := byID[spec.BaseSource]
	_, quote := byID[spec.QuoteSource]
	switch {
	case len(spec.Sources) != 2:
		return spec, band, fmt.Errorf("%w: exchange_rate_bounds requires exactly two sources", ErrInvalidSpec)
	case slices.ContainsFunc(spec.Sources, Source.wildcard):
		// A rate is a statement about one pair of denominations: which asset
		// would the base be, against which quote?
		return spec, band, fmt.Errorf("%w: exchange_rate_bounds compares two named denominations, so its sources cannot use asset %q (field: sources[].asset)", ErrInvalidSpec, AssetWildcard)
	case !base:
		return spec, band, fmt.Errorf("%w: unknown base Source %q (field: baseSource)", ErrInvalidSpec, spec.BaseSource)
	case !quote:
		return spec, band, fmt.Errorf("%w: unknown quote Source %q (field: quoteSource)", ErrInvalidSpec, spec.QuoteSource)
	case spec.BaseSource == spec.QuoteSource:
		return spec, band, fmt.Errorf("%w: baseSource and quoteSource must refer to different sources", ErrInvalidSpec)
	}
	band, err = spec.Rate.band()
	return spec, band, err
}

func (t *ExchangeRateBounds) Validate(raw json.RawMessage) error {
	_, _, err := t.parse(raw)
	return err
}

func (t *ExchangeRateBounds) Queries(raw json.RawMessage) ([]Source, error) {
	spec, _, err := t.parse(raw)
	return spec.Sources, err
}

func (t *ExchangeRateBounds) Evaluate(ctx context.Context, raw json.RawMessage, ledger engine.LedgerResolver, _ []string) ([]Outcome, error) {
	spec, band, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	balances, err := readSources(ctx, spec.Sources, ledger)
	if err != nil {
		return nil, err
	}
	readings := map[string]reading{}
	for _, s := range spec.Sources {
		readings[s.ID] = s.at(s.Asset, balances[s.ID])
	}
	return []Outcome{exchangeRateOutcome(readings[spec.BaseSource], readings[spec.QuoteSource], band)}, nil
}

func exchangeRateOutcome(base, quote reading, band ratioBand) Outcome {
	outcome := Outcome{
		Fingerprint: fingerprintFor("baseSource", base.Source.ID, "quoteSource", quote.Source.ID),
		Evidence: map[string]any{
			"schemaVersion":   2,
			"operation":       "exchange_rate_bounds",
			"base":            base.evidence(),
			"quote":           quote.evidence(),
			"effectiveBounds": band.evidence(),
		},
	}
	// A source that reports nothing fails the control: reading it as zero
	// would turn a broken selector into a rate.
	undefined := ""
	switch {
	case !base.Present:
		undefined = "base_source_missing"
	case !quote.Present:
		undefined = "quote_source_missing"
	case base.Balance.Sign() == 0:
		undefined = "base_balance_zero"
	}
	if undefined != "" {
		outcome.Evidence["undefinedReason"] = undefined
		return outcome
	}
	observed := observedRate(base, quote)
	outcome.Passed, outcome.Gap = band.crossed(observed) == nil, excursionBps(observed, band).String()
	outcome.Evidence["observedRate"] = ratEvidence(observed)
	outcome.Evidence["excursionBps"] = outcome.Gap
	return outcome
}

func observedRate(base, quote reading) *big.Rat {
	numerator := new(big.Int).Mul(quote.Balance, pow10(assetPrecision(base.Source.Asset)))
	denominator := new(big.Int).Mul(base.Balance, pow10(assetPrecision(quote.Source.Asset)))
	return new(big.Rat).SetFrac(numerator, denominator)
}

func assetPrecision(asset string) int {
	if slash := strings.LastIndexByte(asset, '/'); slash >= 0 {
		precision, _ := strconv.Atoi(asset[slash+1:])
		return precision
	}
	return 0
}

func pow10(precision int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(precision)), nil)
}

// excursionBps is the gap of an observed rate, in basis points of the bound it
// crossed, rounded away from zero: negative below the band, positive above it,
// 0 inside.
func excursionBps(observed *big.Rat, band ratioBand) *big.Int {
	bound := band.crossed(observed)
	if bound == nil {
		return new(big.Int)
	}
	rel := new(big.Rat).Quo(new(big.Rat).Sub(observed, bound), bound)
	return roundAwayFromZero(rel.Mul(rel, big.NewRat(bpsScale, 1)))
}

// RateConstraint accepts exactly one shape: explicit inclusive min/max bounds,
// or a target with a symmetric basis-point tolerance.
type RateConstraint struct {
	Target       string `json:"target,omitempty"`
	ToleranceBps *int   `json:"toleranceBps,omitempty"`
	Min          string `json:"min,omitempty"`
	Max          string `json:"max,omitempty"`
}

// ratioBand is a parsed RateConstraint: inclusive bounds, both above zero.
type ratioBand struct{ min, max *big.Rat }

func (r RateConstraint) band() (ratioBand, error) {
	byTarget, byBounds := r.Target != "" || r.ToleranceBps != nil, r.Min != "" || r.Max != ""
	if byTarget == byBounds {
		return ratioBand{}, fmt.Errorf("%w: rate must set exactly one of target+toleranceBps or min+max", ErrInvalidSpec)
	}
	if byBounds {
		low, err := parsePositiveDecimal(r.Min, "rate.min")
		if err != nil {
			return ratioBand{}, err
		}
		high, err := parsePositiveDecimal(r.Max, "rate.max")
		if err != nil {
			return ratioBand{}, err
		}
		if low.Cmp(high) > 0 {
			return ratioBand{}, fmt.Errorf("%w: rate.min must be less than or equal to rate.max", ErrInvalidSpec)
		}
		return ratioBand{low, high}, nil
	}
	target, err := parsePositiveDecimal(r.Target, "rate.target")
	if err != nil {
		return ratioBand{}, err
	}
	// Below 10000: a tolerance of 100 % would make the minimum 0, so a
	// missing or zero quote or numerator would pass, and the gap to that
	// bound would have no basis points.
	if r.ToleranceBps == nil || *r.ToleranceBps < 0 || *r.ToleranceBps >= bpsScale {
		return ratioBand{}, fmt.Errorf("%w: rate.toleranceBps must be between 0 and %d", ErrInvalidSpec, bpsScale-1)
	}
	share := func(bps int) *big.Rat { return new(big.Rat).Mul(target, big.NewRat(int64(bps), bpsScale)) }
	return ratioBand{share(bpsScale - *r.ToleranceBps), share(bpsScale + *r.ToleranceBps)}, nil
}

// crossed returns the bound a ratio is beyond, or nil inside the band.
func (b ratioBand) crossed(ratio *big.Rat) *big.Rat {
	switch {
	case ratio.Cmp(b.min) < 0:
		return b.min
	case ratio.Cmp(b.max) > 0:
		return b.max
	}
	return nil
}

func (b ratioBand) evidence() map[string]any {
	return map[string]any{"min": ratDecimal(b.min), "max": ratDecimal(b.max)}
}

func ratEvidence(r *big.Rat) map[string]any {
	return map[string]any{"numerator": r.Num().String(), "denominator": r.Denom().String()}
}

func ratDecimal(value *big.Rat) string {
	// All accepted/derived rates have a denominator made only of 2 and 5, so
	// at most target-scale+4 digits are sufficient for an exact decimal.
	return strings.TrimRight(strings.TrimRight(value.FloatString(22), "0"), ".")
}

var positiveDecimalPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]{1,18})?$`)

func parsePositiveDecimal(value, field string) (*big.Rat, error) {
	if len(value) > 78 || !positiveDecimalPattern.MatchString(value) {
		return nil, fmt.Errorf("%w: %s must be a positive plain decimal string with at most 18 fractional digits", ErrInvalidSpec, field)
	}
	valueRat, ok := new(big.Rat).SetString(value)
	if !ok || valueRat.Sign() <= 0 {
		return nil, fmt.Errorf("%w: %s must be greater than zero", ErrInvalidSpec, field)
	}
	return valueRat, nil
}
