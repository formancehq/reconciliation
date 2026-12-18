package templates

import "math/big"

// gapKeys are the evidence keys that hold a template's signed gap: in minor
// units, the residual of a balance equation, the excursion outside a balance
// bound or a coverage ratio bound (on the numerator), and the spread between
// consensus sources; in basis points, the excursion of an exchange rate
// outside its band. An acceptance compares gaps of one rule, so of one unit.
// A residual and a spread are whole, the tolerated part included; an
// excursion counts only what lies beyond the bound or the band. With one alert
// per account, account_differences reports the balance of the account.
var gapKeys = []string{"residual", "excursion", "spread", "excursionBps", "balance"}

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
