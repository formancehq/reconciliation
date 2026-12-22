package templates

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/formancehq/reconciliation/internal/models"
)

// A check is what the spec says, not how its JSON is written, nor the settings
// that change no verdict.
func TestCheckID(t *testing.T) {
	const kind = models.TemplateAccountDifferences
	id := func(spec string) string { return CheckID(kind, json.RawMessage(spec)) }
	ref := id(`{"accounts":{"id":"s","ledger":"l","asset":"EUR/2"},"limit":{"max":"100"},"alertPer":"account"}`)

	for name, spec := range map[string]string{
		"other key order and spaces": `{ "alertPer": "account", "limit": {"max": "100"}, "accounts": {"asset":"EUR/2","ledger":"l","id":"s"} }`,
		"maxAlerts":                  `{"accounts":{"id":"s","ledger":"l","asset":"EUR/2"},"limit":{"max":"100"},"alertPer":"account","maxAlerts":500}`,
		"contextKeys":                `{"accounts":{"id":"s","ledger":"l","asset":"EUR/2"},"limit":{"max":"100"},"alertPer":"account","contextKeys":["owner"]}`,
		"maxAccountsScanned":         `{"accounts":{"id":"s","ledger":"l","asset":"EUR/2"},"limit":{"max":"100"},"alertPer":"account","maxAccountsScanned":10}`,
	} {
		assert.Equal(t, ref, id(spec), name)
	}
	for name, spec := range map[string]string{
		"limit":  `{"accounts":{"id":"s","ledger":"l","asset":"EUR/2"},"limit":{"max":"101"},"alertPer":"account"}`,
		"ledger": `{"accounts":{"id":"s","ledger":"m","asset":"EUR/2"},"limit":{"max":"100"},"alertPer":"account"}`,
	} {
		assert.NotEqual(t, ref, id(spec), name)
	}
	assert.NotEqual(t, CheckID(models.TemplateBalanceBounds, json.RawMessage(`{}`)), CheckID(kind, json.RawMessage(`{}`)), "another template")
	// An integer above 2^53 is kept as written.
	assert.NotEqual(t, id(`{"n":9007199254740993}`), id(`{"n":9007199254740992}`))
}
