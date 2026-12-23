package templates

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strings"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// BalanceBound is one asset's inclusive limits, signed base-10 integers in
// minor units. Either side may be empty, which means unbounded on that side,
// not zero. At least one must be set.
type BalanceBound struct {
	Min string `json:"min,omitempty"`
	Max string `json:"max,omitempty"`
}

// BalanceBoundsSpec asserts that one source's balance stays inside inclusive
// limits, asset by asset.
//
// The assets checked are declared, not discovered: exactly the keys of Bounds,
// wildcard or not. A floor of 100,000 USD on a set that has drained to nothing
// must keep failing, and an asset with no volume is absent from what the ledger
// returns: discovered, its outcome would vanish and its alert would resolve.
type BalanceBoundsSpec struct {
	Source Source                  `json:"source"`
	Bounds map[string]BalanceBound `json:"bounds"`
}

const maxBalanceBoundsAssets = 256

type BalanceBounds struct{}

func NewBalanceBounds() *BalanceBounds { return &BalanceBounds{} }

func (*BalanceBounds) Kind() models.TemplateKind { return models.TemplateBalanceBounds }

func (*BalanceBounds) parse(raw json.RawMessage) (spec BalanceBoundsSpec, limits map[string]bounds, err error) {
	if err := unmarshalSpec(raw, &spec); err != nil {
		return spec, nil, err
	}
	if err := spec.Source.validate("source"); err != nil {
		return spec, nil, err
	}
	if len(spec.Bounds) == 0 || len(spec.Bounds) > maxBalanceBoundsAssets {
		return spec, nil, fmt.Errorf("%w: bounds must contain at least one asset and at most %d (got %d) (field: bounds)", ErrInvalidSpec, maxBalanceBoundsAssets, len(spec.Bounds))
	}
	limits = make(map[string]bounds, len(spec.Bounds))
	for _, asset := range sortedKeys(spec.Bounds) {
		switch {
		case asset == AssetWildcard:
			return spec, nil, fmt.Errorf(`%w: %q is not a bounds key — a bound is denominated, so name every asset you want checked and declare asset %q on the source (fields: bounds, source.asset)`,
				ErrInvalidSpec, AssetWildcard, AssetWildcard)
		case !engine.ValidAssetCode(asset):
			return spec, nil, fmt.Errorf("%w: bounds key %q is not a valid asset code (field: bounds)", ErrInvalidSpec, asset)
		}
		if limits[asset], err = parseBounds(spec.Bounds[asset], fmt.Sprintf("bounds[%s]", asset)); err != nil {
			return spec, nil, err
		}
	}
	// A source naming one denomination can only be bounded in that denomination;
	// bounding several is what the wildcard is for.
	if _, ok := limits[spec.Source.Asset]; !spec.Source.wildcard() && (!ok || len(limits) != 1) {
		return spec, nil, fmt.Errorf("%w: Source %q declares asset %q, so bounds must hold exactly that one key — declare asset %q on the source to bound several assets (fields: source.asset, bounds)",
			ErrInvalidSpec, spec.Source.displayLabel(), spec.Source.Asset, AssetWildcard)
	}
	return spec, limits, nil
}

func (t *BalanceBounds) Validate(raw json.RawMessage) error {
	_, _, err := t.parse(raw)
	return err
}

func (t *BalanceBounds) Queries(raw json.RawMessage) ([]Source, error) {
	spec, _, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	return []Source{spec.Source}, nil
}

func (t *BalanceBounds) Evaluate(ctx context.Context, raw json.RawMessage, ledger engine.LedgerResolver, _ []string) ([]Outcome, error) {
	spec, limits, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	balances, _, err := spec.Source.read(ctx, ledger, engine.MaxAccountsScanned)
	if err != nil {
		return nil, err
	}
	outcomes := make([]Outcome, 0, len(limits))
	for _, asset := range sortedKeys(limits) {
		source := spec.Source.at(asset, balances)
		gap := limits[asset].excursion(source.Balance)
		evidence := map[string]any{
			"schemaVersion":   2,
			"operation":       "balance_bounds",
			"asset":           asset,
			"source":          source.evidence(),
			"effectiveBounds": limits[asset].evidence(),
			"excursion":       gap.String(),
		}
		switch gap.Sign() {
		case -1:
			evidence["breachedBound"] = "min"
		case 1:
			evidence["breachedBound"] = "max"
		}
		outcomes = append(outcomes, Outcome{Fingerprint: fingerprintFor("asset", asset), Passed: gap.Sign() == 0, Gap: gap.String(), Evidence: evidence})
	}
	return outcomes, nil
}

// bounds are parsed inclusive limits. A nil side is unbounded.
type bounds struct{ min, max *big.Int }

// parseBounds reads the limits at a field path of the spec. min equal to max
// is legal and means exact equality.
func parseBounds(b BalanceBound, field string) (bounds, error) {
	minimum, err := parseInteger(b.Min, field+".min")
	if err != nil {
		return bounds{}, err
	}
	maximum, err := parseInteger(b.Max, field+".max")
	if err != nil {
		return bounds{}, err
	}
	switch {
	case minimum == nil && maximum == nil:
		return bounds{}, fmt.Errorf("%w: %s must set at least one of min or max (fields: %s.min, %s.max)", ErrInvalidSpec, field, field, field)
	case minimum != nil && maximum != nil && minimum.Cmp(maximum) > 0:
		return bounds{}, fmt.Errorf("%w: %s.min (%s) must be less than or equal to max (%s) (field: %s.min)", ErrInvalidSpec, field, minimum, maximum, field)
	}
	return bounds{minimum, maximum}, nil
}

// excursion is how far outside the limits the value sits: negative below the
// floor, positive above the ceiling, zero inside.
func (b bounds) excursion(value *big.Int) *big.Int {
	switch {
	case b.min != nil && value.Cmp(b.min) < 0:
		return new(big.Int).Sub(value, b.min)
	case b.max != nil && value.Cmp(b.max) > 0:
		return new(big.Int).Sub(value, b.max)
	}
	return new(big.Int)
}

// evidence renders only the sides the spec declared: an unbounded side is an
// absent key, never a null or a sentinel.
func (b bounds) evidence() map[string]any {
	out := map[string]any{}
	if b.min != nil {
		out["min"] = b.min.String()
	}
	if b.max != nil {
		out["max"] = b.max.String()
	}
	return out
}

var integerPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// maxAmountDigits bounds an amount of a spec, and one read from metadata.
const maxAmountDigits = 78

// parseInteger parses an amount of a spec, a signed base-10 integer. An empty
// one is nil: the field is absent, which is not zero.
func parseInteger(value, field string) (*big.Int, error) {
	if value == "" {
		return nil, nil
	}
	if !integerPattern.MatchString(value) || len(strings.TrimPrefix(value, "-")) > maxAmountDigits {
		return nil, fmt.Errorf("%w: %s must be a signed base-10 integer string of at most %d digits (got %q)", ErrInvalidSpec, field, maxAmountDigits, value)
	}
	n, _ := new(big.Int).SetString(value, 10)
	return n, nil
}
