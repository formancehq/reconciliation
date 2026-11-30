package templates

import (
	"encoding/json"
	"math/big"
)

// gapKeys are the evidence keys that hold a template's signed gap, in minor
// units: the residual of a balance equation, the excursion outside a balance
// bound, and the spread between consensus sources.
var gapKeys = []string{"residual", "excursion", "spread"}

// GapAmount returns the signed gap an outcome reports, as an integer string
// in minor units, or "" when its template reports none (exchange rate and
// coverage ratio bounds). The acceptance window of an alert compares it.
func GapAmount(evidence map[string]any) string {
	for _, k := range gapKeys {
		if s, ok := evidence[k].(string); ok {
			if _, ok := new(big.Int).SetString(s, 10); ok {
				return s
			}
		}
	}
	return ""
}

// GapAmountJSON reads the gap of an outcome's evidence stored as JSON.
func GapAmountJSON(raw json.RawMessage) string {
	var evidence map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &evidence) != nil {
		return ""
	}
	return GapAmount(evidence)
}
