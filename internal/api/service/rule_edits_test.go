package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// knownLedgers is a ledger resolver that knows some ledgers only: a query on
// another one is refused as the Ledger refuses it, and accounts carry
// metadata, for an account_metadata source.
type knownLedgers struct {
	orchestrationLedger
	accounts map[string][]engine.Account // ledger → accounts
}

func (k *knownLedgers) ValidateQuery(_ context.Context, name string, _ json.RawMessage) error {
	if _, ok := k.balances[name]; ok {
		return nil
	}
	if _, ok := k.accounts[name]; ok {
		return nil
	}
	return fmt.Errorf("%w: %s", ledger.ErrLedgerNotFound, name)
}

func (k *knownLedgers) ValidateHoldingsQuery(ctx context.Context, name string, query json.RawMessage, _ string) error {
	return k.ValidateQuery(ctx, name, query)
}

func (k *knownLedgers) ListHoldings(context.Context, string, json.RawMessage, string, int) (engine.Holdings, error) {
	return engine.Holdings{}, errors.New("not used")
}

func (k *knownLedgers) ListAccounts(_ context.Context, name string, _ json.RawMessage, _ int) ([]engine.Account, error) {
	return k.accounts[name], nil
}

func newKnownLedgersFixture(t *testing.T, l *knownLedgers) *portFixture {
	t.Helper()
	f := newPortFixture(t)
	res := engine.Resolvers{Ledger: l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	f.svc = NewPortService(f.cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now), WithTransactionChecker(f))
	return f
}

func boundsSpec(t *testing.T, ledgerName, maxAmount string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(templates.BalanceBoundsSpec{
		Source: templates.V2NamedSource{ID: "books", Ledger: ledgerName, Query: json.RawMessage(`{"$match":{"address":"a"}}`), Asset: "USD/2"},
		Bounds: map[string]templates.BalanceBound{"USD/2": {Max: maxAmount}},
	})
	require.NoError(t, err)
	return b
}

// TestPatchRuleChangesItsDefinition: a PATCH of the spec, the template, the
// schedule or the labels changes the rule and its revision, and the next
// evaluation reads the new definition. A new spec is validated as a new rule
// is, its ledgers included: a spec the rule could not be created with is
// refused, and nothing is written.
func TestPatchRuleChangesItsDefinition(t *testing.T) {
	t.Parallel()
	f := newKnownLedgersFixture(t, &knownLedgers{orchestrationLedger: orchestrationLedger{balances: map[string]map[string]*big.Int{
		"sub": {"USD/2": big.NewInt(100)}, "control": {"USD/2": big.NewInt(50)},
	}}})
	ctx := t.Context()
	r := f.rule(true)
	assert.Equal(t, models.VerdictFail, f.evaluate(r.ID).Verdict, "100 against 50")

	// The spec: a tolerance that covers the gap.
	patched, err := f.svc.PatchRule(ctx, r.ID, store.RulePatch{TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"a"}}`, map[string]int64{"USD/2": 50})})
	require.NoError(t, err)
	assert.NotEqual(t, r.Revision, patched.Revision)
	assert.JSONEq(t, string(paritySpec(t, "sub", "control", `{"$match":{"address":"a"}}`, map[string]int64{"USD/2": 50})), string(patched.TemplateSpec))
	assert.Equal(t, models.VerdictPass, f.evaluate(r.ID).Verdict, "the evaluation reads the new spec")

	// The template and its spec together.
	kind := models.TemplateBalanceBounds
	patched, err = f.svc.PatchRule(ctx, r.ID, store.RulePatch{TemplateKind: &kind, TemplateSpec: boundsSpec(t, "sub", "99")})
	require.NoError(t, err)
	assert.Equal(t, models.TemplateBalanceBounds, patched.TemplateKind)
	ev := f.evaluate(r.ID)
	assert.Equal(t, models.VerdictFail, ev.Verdict, "100 above a maximum of 99")
	assert.Equal(t, string(models.TemplateBalanceBounds), ev.TemplateKind)

	// The schedule and the labels.
	schedule := &models.Schedule{Kind: models.ScheduleCron, Expr: "0 6 * * *", TZ: "Europe/Paris"}
	labels := map[string]string{"team": "treasury"}
	patched, err = f.svc.PatchRule(ctx, r.ID, store.RulePatch{Schedule: schedule, Labels: &labels})
	require.NoError(t, err)
	assert.Equal(t, schedule, patched.Schedule)
	assert.Equal(t, labels, patched.Labels)
	read, err := f.svc.GetRule(ctx, r.ID)
	require.NoError(t, err)
	assert.Equal(t, schedule, read.Schedule, "the rule reads back as written")
	assert.Equal(t, labels, read.Labels)

	// Refused, and nothing written.
	for name, patch := range map[string]store.RulePatch{
		"a spec on a ledger that does not exist":   {TemplateSpec: boundsSpec(t, "nowhere", "99")},
		"a template whose spec is of another kind": {TemplateKind: new(models.TemplateBalanceEquation)},
		"a spec the template refuses":              {TemplateSpec: json.RawMessage(`{"source":{"id":"books"}}`)},
		"a schedule that never fires":              {Schedule: &models.Schedule{Kind: models.ScheduleCron, Expr: "0 0 30 2 *"}},
	} {
		_, err := f.svc.PatchRule(ctx, r.ID, patch)
		require.ErrorIs(t, err, templates.ErrInvalidSpec, name)
		after, err := f.svc.GetRule(ctx, r.ID)
		require.NoError(t, err)
		assert.Equal(t, read.Revision, after.Revision, "%s: nothing written", name)
		assert.Equal(t, read.StateVersion, after.StateVersion, "%s: nothing written", name)
	}
}

// TestRuleLabelsReachItsAlerts: a rule's labels are copied on the alerts it
// raises, its evaluation-failure alert included. An alert keeps the labels
// and severity of the episode it opened with (api.md, "Alerts").
func TestRuleLabelsReachItsAlerts(t *testing.T) {
	t.Parallel()
	f := newPortFixture(t)
	ctx := t.Context()
	labels := map[string]string{"team": "treasury", "region": "eu"}
	enabled := true
	r, err := f.svc.CreateRule(ctx, &CreateRuleRequest{
		Name: "parity", TemplateKind: models.TemplateBalanceEquation, Enabled: &enabled, Labels: labels,
		TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"a"}}`, nil), Severity: models.SeverityHigh,
	})
	require.NoError(t, err)
	f.evaluate(r.ID)
	assert.Equal(t, labels, f.onlyAlert(r.ID).Labels, "a failure's alert")

	// An alert keeps the severity and labels of the episode it opened with:
	// a rule edit reaches it when it next opens, not while it stays open.
	relabelled := map[string]string{"team": "payments"}
	critical := models.SeverityCritical
	_, err = f.svc.PatchRule(ctx, r.ID, store.RulePatch{Labels: &relabelled, Severity: &critical})
	require.NoError(t, err)
	f.evaluate(r.ID)
	open := f.onlyAlert(r.ID)
	assert.Equal(t, labels, open.Labels, "an open alert keeps its episode's labels")
	assert.Equal(t, models.SeverityHigh, open.Severity, "and its episode's severity")
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	f.evaluate(r.ID)
	require.Equal(t, models.AlertResolved, f.onlyAlert(r.ID).Status, "a passing run resolves it")
	f.l.balances["control"]["USD/2"] = big.NewInt(50)
	f.evaluate(r.ID)
	reopened := f.onlyAlert(r.ID)
	require.Equal(t, models.AlertOpen, reopened.Status)
	assert.Equal(t, relabelled, reopened.Labels, "the next episode takes the rule's labels")
	assert.Equal(t, models.SeverityCritical, reopened.Severity, "and its severity")

	other, err := f.svc.CreateRule(ctx, &CreateRuleRequest{
		Name: "broken read", TemplateKind: models.TemplateBalanceEquation, Enabled: &enabled, Labels: labels,
		TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"b"}}`, nil), Severity: models.SeverityLow,
	})
	require.NoError(t, err)
	f.l.failErr = errors.New("ledger down")
	ev, err := f.svc.EvaluateRule(ctx, other.ID, EvaluateRuleRequest{})
	require.NoError(t, err)
	require.Equal(t, models.VerdictError, ev.Verdict)
	assert.Equal(t, labels, f.onlyAlert(other.ID).Labels, "the evaluation-failure alert")
}

// TestAnAccountMetadataSourceThroughTheService: a source that sums an
// account metadata value (an external balance synced into the ledger) is
// read through the service's resolver, and its amount reaches the verdict and
// the alert.
func TestAnAccountMetadataSourceThroughTheService(t *testing.T) {
	t.Parallel()
	l := &knownLedgers{
		orchestrationLedger: orchestrationLedger{balances: map[string]map[string]*big.Int{"sub": {"USD/2": big.NewInt(100)}}},
		accounts: map[string][]engine.Account{"psp": {
			{Address: "psp:eu", Ledger: "psp", Metadata: map[string]string{"pspBalance": "60"}},
			{Address: "psp:us", Ledger: "psp", Metadata: map[string]string{"pspBalance": "40"}},
		}},
	}
	f := newKnownLedgersFixture(t, l)
	spec, err := json.Marshal(templates.BalanceEquationSpec{
		Sources: []templates.V2NamedSource{
			{ID: "books", Ledger: "sub", Query: json.RawMessage(`{"$match":{"address":"a"}}`), Asset: "USD/2"},
			{ID: "psp", Kind: templates.SourceAccountMetadata, Ledger: "psp", Query: json.RawMessage(`{"$match":{"address":"psp:"}}`), MetadataKey: "pspBalance", Asset: "USD/2"},
		},
		Terms: []templates.BalanceEquationTerm{{Source: "books", Coefficient: 1}, {Source: "psp", Coefficient: -1}},
	})
	require.NoError(t, err)
	enabled := true
	r, err := f.svc.CreateRule(t.Context(), &CreateRuleRequest{
		Name: "psp sync", TemplateKind: models.TemplateBalanceEquation, Enabled: &enabled, TemplateSpec: spec, Severity: models.SeverityHigh,
	})
	require.NoError(t, err)
	assert.Equal(t, models.VerdictPass, f.evaluate(r.ID).Verdict, "100 on the books, 60 + 40 at the PSP")

	l.accounts["psp"][1].Metadata["pspBalance"] = "10"
	assert.Equal(t, models.VerdictFail, f.evaluate(r.ID).Verdict)
	alert := f.onlyAlert(r.ID)
	var evidence map[string]any
	require.NoError(t, json.Unmarshal(alert.Evidence, &evidence))
	assert.Equal(t, "30", templates.GapAmount(evidence), "100 on the books, 70 at the PSP")
}
