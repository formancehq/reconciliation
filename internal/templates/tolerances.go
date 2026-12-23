package templates

import (
	"fmt"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
)

// Tolerances holds per-asset tolerances keyed by asset code, each a
// non-negative integer string in minor units of that asset, like every other
// amount: {"USD/2": "5"} tolerates 5 cents. An asset without an entry is
// checked exactly. There is no default and no wildcard key: one number cannot
// mean the same amount on assets of different precision or value.
type Tolerances map[string]string

// maxToleranceEntries bounds the map, as it bounds balance_bounds' bounds.
const maxToleranceEntries = 256

// parseTolerances validates tolerances against the asset the sources declare
// (one asset code, or AssetWildcard) and returns them as exact integers. With
// a fixed asset, an entry for any other asset is refused: it would never
// apply, and a mistyped key would silently leave the asset checked exactly.
func parseTolerances(tolerances Tolerances, declaredAsset string) (map[string]*big.Int, error) {
	if len(tolerances) > maxToleranceEntries {
		return nil, fmt.Errorf("%w: tolerances must have at most %d entries", ErrInvalidSpec, maxToleranceEntries)
	}
	out := make(map[string]*big.Int, len(tolerances))
	for _, asset := range sortedKeys(tolerances) { // sorted: the same spec reports the same error
		field := fmt.Sprintf("tolerances[%q]", asset)
		if asset == AssetWildcard {
			return nil, fmt.Errorf("%w: %s: a tolerance is denominated, so its key is an asset code such as USD/2, never %s", ErrInvalidSpec, field, AssetWildcard)
		}
		if !engine.ValidAssetCode(asset) {
			return nil, fmt.Errorf("%w: %s: key must be a valid asset code such as USD/2", ErrInvalidSpec, field)
		}
		if declaredAsset != AssetWildcard && asset != declaredAsset {
			return nil, fmt.Errorf("%w: %s: the sources declare %s, so a tolerance on another asset never applies", ErrInvalidSpec, field, declaredAsset)
		}
		n, err := parseInteger(tolerances[asset], field)
		if err != nil || n == nil || n.Sign() < 0 {
			return nil, fmt.Errorf("%w: %s must be a non-negative base-10 integer string of at most %d digits", ErrInvalidSpec, field, maxAmountDigits)
		}
		out[asset] = n
	}
	return out, nil
}

// toleranceFor returns the tolerance of asset in minor units: its entry, or 0
// when it has none, so the asset is checked exactly.
func toleranceFor(tolerances map[string]*big.Int, asset string) *big.Int {
	if t, ok := tolerances[asset]; ok {
		return t
	}
	return new(big.Int)
}
