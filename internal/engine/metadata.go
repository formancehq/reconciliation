package engine

import (
	"fmt"
	"math/big"
	"strings"
)

// SumAccountMetadataInt sums the base-10 integer metadata field `key` across the
// given accounts (minor units, matching ledger amount conventions). A matched
// account missing the key, or holding a non-integer value, is an error — a
// synced balance that didn't populate is a real problem, surfaced rather than
// silently read as zero.
func SumAccountMetadataInt(accts []Account, key string) (*big.Int, error) {
	total := new(big.Int)
	for _, a := range accts {
		raw, present := a.Metadata[key]
		if !present {
			return nil, fmt.Errorf("account %q has no metadata[%s]", a.Address, key)
		}
		n, ok := new(big.Int).SetString(strings.TrimSpace(raw), 10)
		if !ok {
			return nil, fmt.Errorf("account %q metadata[%s]=%q is not a base-10 integer", a.Address, key, raw)
		}
		total.Add(total, n)
	}
	return total, nil
}
