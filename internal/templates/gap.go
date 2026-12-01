package templates

import (
	"encoding/json"
	"math/big"
)

// gapKeys are the evidence keys that hold a template's signed gap: in minor
// units, the residual of a balance equation, the excursion outside a balance
// bound or a coverage ratio bound (on the numerator), and the spread between
// consensus sources; in basis points, the excursion of an exchange rate
// outside its band. An acceptance compares gaps of one rule, so of one unit.
var gapKeys = []string{"residual", "excursion", "spread", "excursionBps"}

// GapAmount returns the signed gap an outcome reports, as an integer string
// (see gapKeys), or "" when its outcome has none, such as a ratio with a
// zero denominator. The acceptance window of an alert compares it.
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
