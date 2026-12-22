package templates

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// bookLedger is a data ledger for one alert per account. selected is what the
// rule's query returns; cells is every account that still holds a cell of the
// asset, read by its exact address.
type bookLedger struct {
	selected []engine.Holding
	cells    map[string]engine.Holding
	exact    [][]string // the addresses of each exact read
	failRead error
}

func (l *bookLedger) AggregateBalance(context.Context, string, json.RawMessage) (map[string]*big.Int, error) {
	return nil, errors.New("not used")
}

func (l *bookLedger) ListAccounts(context.Context, string, json.RawMessage, int) ([]engine.Account, error) {
	return nil, errors.New("not used")
}

func (l *bookLedger) ListHoldings(_ context.Context, _ string, query json.RawMessage, _ string, limit int) (engine.Holdings, error) {
	if string(query) == batchQuery {
		return engine.Holdings{Accounts: l.selected}, nil
	}
	if l.failRead != nil {
		return engine.Holdings{}, l.failRead
	}
	var q struct {
		Or []struct {
			Match struct {
				Address string `json:"address"`
			} `json:"$match"`
		} `json:"$or"`
	}
	if err := json.Unmarshal(query, &q); err != nil {
		return engine.Holdings{}, err
	}
	var read []string
	var out []engine.Holding
	for _, m := range q.Or {
		read = append(read, m.Match.Address)
		if h, ok := l.cells[m.Match.Address]; ok {
			out = append(out, h)
		}
	}
	l.exact = append(l.exact, read)
	if len(out) > limit {
		return engine.Holdings{}, errors.New("over the budget")
	}
	return engine.Holdings{Accounts: out}, nil
}

func perAccount(limit AccountLimit) AccountDifferencesSpec {
	spec := batches(limit)
	spec.AlertPer = AlertPerAccount
	return spec
}

func evaluatePerAccount(t *testing.T, spec AccountDifferencesSpec, l *bookLedger, active ...string) ([]Outcome, error) {
	t.Helper()
	ev, raw := NewAccountDifferences(), mustJSON(t, spec)
	require.NoError(t, ev.Validate(raw))
	eng, resolvers := newTestEngine(t, l)
	return ev.Evaluate(t.Context(), raw, eng, resolvers, engine.EvalInput{Active: active})
}

func byFingerprint(out []Outcome) map[string]Outcome {
	m := map[string]Outcome{}
	for _, o := range out {
		m[o.Fingerprint] = o
	}
	return m
}

const accountFP = "ledger:books|asset:EUR/2|account:"

// One outcome per account above its limit, each with the account named, and
// a summary that opens no alert.
func TestAccountDifferences_PerAccount(t *testing.T) {
	t.Parallel()
	spec := perAccount(AccountLimit{Min: "-500", Max: "500"})
	spec.ContextKeys = []string{"network"}
	out, err := evaluatePerAccount(t, spec, &bookLedger{selected: []engine.Holding{
		holding("batch:more", 1_000_000, 997_500, map[string]string{"network": "visa"}),
		holding("batch:less", 1_000_000, 1_002_500, nil),
		holding("batch:within", 1_000, 900, nil),
		holding("batch:zero", 1_000, 1_000, nil),
	}})
	require.NoError(t, err)
	require.Len(t, out, 3, "the summary and the two accounts above their limit")

	summary := out[0]
	require.True(t, summary.Summary)
	require.Equal(t, "accounts:batches|asset:EUR/2", summary.Fingerprint)
	require.False(t, summary.Passed)
	require.Equal(t, 2, summary.Evidence["accountsAbove"])
	require.Equal(t, AlertPerAccount, summary.Evidence["alertPer"])
	evidence, err := json.Marshal(summary.Evidence)
	require.NoError(t, err)
	require.NotContains(t, string(evidence), "batch:", "the capture names no account: the file of the run will")

	got := byFingerprint(out[1:])
	more := got[accountFP+"batch:more"]
	require.False(t, more.Passed)
	require.False(t, more.Summary)
	require.Equal(t, "batch:more", more.Evidence["account"])
	require.Equal(t, "2500", more.Evidence["balance"])
	require.Equal(t, "2500", GapAmount(more.Evidence), "an acceptance compares the account's own balance")
	require.Equal(t, "over_limit", more.Evidence["reason"])
	require.Equal(t, "books", more.Evidence["ledger"])
	require.Equal(t, map[string]ContextValue{"network": {Value: ptr("visa")}}, more.Evidence["context"])
	require.Equal(t, "-2500", got[accountFP+"batch:less"].Evidence["balance"])
}

func ptr(s string) *string { return &s }

// The evidence of an account's alert: why it is above its limit, the amount
// reported and the limit applied with basis points, and its context values.
func TestAccountDifferences_AccountEvidenceRows(t *testing.T) {
	t.Parallel()
	bps := int64(10)
	spec := perAccount(AccountLimit{Bps: &bps, Of: "reportedAmount"})
	spec.ContextKeys = []string{"network", "note", "empty"}
	long := strings.Repeat("é", 65) // 130 bytes
	out, err := evaluatePerAccount(t, spec, &bookLedger{selected: []engine.Holding{
		holding("batch:a", 10, 0, map[string]string{"reportedAmount": "1999", "network": "visa", "empty": ""}),
		holding("batch:b", 0, 70, map[string]string{"note": long, "network": "cb"}),
		holding("batch:c", 10, 0, map[string]string{"reportedAmount": "-5"}),
		holding("batch:d", 1, 0, map[string]string{"reportedAmount": "1000"}),
	}})
	require.NoError(t, err)
	got := byFingerprint(out[1:])
	require.Len(t, got, 3, "batch:d is within its limit")
	rows := map[string]any{}
	for _, address := range []string{"batch:a", "batch:b", "batch:c"} {
		ev := maps.Clone(got[accountFP+address].Evidence)
		for _, k := range []string{"schemaVersion", "operation", "ledger", "asset", "limit"} {
			delete(ev, k)
		}
		rows[address] = ev
	}
	b, err := json.Marshal(rows)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"batch:b": {"account":"batch:b","balance":"-70","state":"above","reason":"reported_amount_unreadable",
		 "context":{"network":{"value":"cb"},"note":{"value":"`+strings.Repeat("é", 64)+`","cut":true},"empty":{"missing":true}}},
		"batch:a": {"account":"batch:a","balance":"10","state":"above","reason":"over_limit","reported":"1999","limitApplied":"1",
		 "context":{"network":{"value":"visa"},"note":{"missing":true},"empty":{"value":""}}},
		"batch:c": {"account":"batch:c","balance":"10","state":"above","reason":"over_limit","reported":"-5","limitApplied":"0",
		 "context":{"network":{"missing":true},"note":{"missing":true},"empty":{"missing":true}}}
	}`, string(b))
}

// The evidence of one account stays under 1 KiB: context values are cut
// shorter until it fits.
func TestAccountDifferences_AccountEvidenceFits(t *testing.T) {
	t.Parallel()
	spec := perAccount(AccountLimit{Max: "0"})
	spec.ContextKeys = []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	meta := map[string]string{}
	for _, k := range spec.ContextKeys {
		meta[k] = strings.Repeat("x", 500)
	}
	out, err := evaluatePerAccount(t, spec, &bookLedger{selected: []engine.Holding{holding("batch:a", 10, 0, meta)}})
	require.NoError(t, err)
	b, err := json.Marshal(out[1].Evidence)
	require.NoError(t, err)
	require.LessOrEqual(t, len(b), maxAccountEvidenceBytes)
	require.True(t, out[1].Evidence["context"].(map[string]ContextValue)["a"].Cut)
}

// The alert of an account back within its limit, or at zero and still read,
// resolves: the account is reported as passing because its alert is active.
func TestAccountDifferences_ActiveAlertsBackWithin(t *testing.T) {
	t.Parallel()
	l := &bookLedger{selected: []engine.Holding{
		holding("batch:within", 1_000, 900, nil),
		holding("batch:normal-zero", 1_000, 1_000, nil),
		holding("batch:quiet", 1_000, 900, nil),
	}}
	out, err := evaluatePerAccount(t, perAccount(AccountLimit{Min: "-500", Max: "500"}), l,
		accountFP+"batch:normal-zero", accountFP+"batch:within")
	require.NoError(t, err)
	got := byFingerprint(out)
	require.True(t, got[accountFP+"batch:within"].Passed)
	require.True(t, got[accountFP+"batch:normal-zero"].Passed)
	require.NotContains(t, got, accountFP+"batch:quiet", "an account with no alert gives no outcome")
	require.Empty(t, l.exact, "every active alert was read: no exact read")
}

// An active alert whose account the query no longer returns: its exact
// address is read. At zero or gone, the alert resolves as auto; still holding
// funds, it gives no outcome, and resolves as not_reported.
func TestAccountDifferences_ActiveAlertsNoLongerSelected(t *testing.T) {
	t.Parallel()
	l := &bookLedger{cells: map[string]engine.Holding{
		"batch:normal":   holding("batch:normal", 1_000, 1_000, nil),
		"batch:untagged": holding("batch:untagged", 1_000, 0, nil),
	}}
	out, err := evaluatePerAccount(t, perAccount(AccountLimit{Max: "0"}), l,
		accountFP+"batch:drained", accountFP+"batch:normal", accountFP+"batch:untagged",
		"ledger:other|asset:EUR/2|account:batch:x", "accounts:batches|asset:EUR/2")
	require.NoError(t, err)
	got := byFingerprint(out)
	drained := got[accountFP+"batch:drained"]
	require.True(t, drained.Passed, "an account the Ledger does not know holds nothing: auto")
	require.Equal(t, false, drained.Evidence["found"])
	require.Equal(t, "0", drained.Evidence["balance"])
	require.True(t, got[accountFP+"batch:normal"].Passed, "at zero: auto")
	require.NotContains(t, got, accountFP+"batch:untagged", "funds still there: not_reported")
	require.NotContains(t, got, "ledger:other|asset:EUR/2|account:batch:x", "another ledger is not read")
	require.Equal(t, [][]string{{"batch:drained", "batch:normal", "batch:untagged"}}, l.exact, "one exact read, sorted")

	l.failRead = errors.New("ledger down")
	_, err = evaluatePerAccount(t, perAccount(AccountLimit{Max: "0"}), l, accountFP+"batch:drained")
	require.ErrorContains(t, err, "ledger down", "a failed read fails the evaluation: nothing moves")
}

// Exact reads go by chunks of recheckChunk addresses.
func TestAccountDifferences_RecheckInChunks(t *testing.T) {
	t.Parallel()
	l := &bookLedger{}
	var active []string
	for i := range 2*recheckChunk + 1 {
		active = append(active, accountFP+"batch:"+strings.Repeat("a", 1+i%7)+string(rune('a'+i%26))+strings.Repeat("z", i/26))
	}
	out, err := evaluatePerAccount(t, perAccount(AccountLimit{Max: "0"}), l, active...)
	require.NoError(t, err)
	require.Len(t, l.exact, 3)
	require.Len(t, out, 1+len(active))
}

func TestAccountDifferences_AlertPerValidation(t *testing.T) {
	t.Parallel()
	spec := batches(AccountLimit{Max: "0"})
	spec.AlertPer = "merchant"
	require.ErrorContains(t, NewAccountDifferences().Validate(mustJSON(t, spec)), "alertPer must be")
	spec.AlertPer = AlertPerRule
	require.NoError(t, NewAccountDifferences().Validate(mustJSON(t, spec)))
	require.True(t, AccountAlert(accountFP+"batch:a"))
	require.False(t, AccountAlert("accounts:batches|asset:EUR/2"))
}

func TestAccountDifferences_MaxAlerts(t *testing.T) {
	t.Parallel()
	spec := perAccount(AccountLimit{Max: "0"})
	limitOf := func() int { return MaxAlerts(models.TemplateAccountDifferences, mustJSON(t, spec)) }
	require.Zero(t, limitOf(), "not set")
	for n, ok := range map[int]bool{0: false, 1: true, MaxAlertsPerEvaluation: true, MaxAlertsPerEvaluation + 1: false} {
		spec.MaxAlerts = &n
		err := NewAccountDifferences().Validate(mustJSON(t, spec))
		if ok {
			require.NoError(t, err)
			require.Equal(t, n, limitOf())
		} else {
			require.ErrorContains(t, err, "(field: maxAlerts)")
		}
	}
	require.Zero(t, MaxAlerts(models.TemplateBalanceBounds, mustJSON(t, spec)))
}
