package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
)

// What a person types is bounded at the API, with a 400 that names the
// limit, so an alert always fits the Ledger's metadata limits.
func TestPortBoundsWhatPeopleType(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	alert := f.onlyAlert(r.ID)
	long := strings.Repeat("n", MaxNoteBytes+1)

	_, err := f.svc.AckAlert(t.Context(), alert.ID, &AckAlertRequest{Note: long})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.AcceptAlert(t.Context(), alert.ID, &AcceptAlertRequest{Note: long})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.ResolveAlert(t.Context(), alert.ID, &ResolveAlertRequest{Note: long})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.SnoozeAlert(t.Context(), alert.ID, &SnoozeAlertRequest{Note: long, Until: f.now().Add(3600e9)})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.AckAlert(WithSubject(t.Context(), strings.Repeat("b", MaxActorBytes+1)), alert.ID, &AckAlertRequest{})
	assert.ErrorIs(t, err, ErrValidation)

	refs := make(TransactionRefs, MaxTransactionRefs+1)
	for i := range refs {
		refs[i] = TransactionRef{Ledger: "main", Reference: "r"}
	}
	_, err = f.svc.ResolveAlert(t.Context(), alert.ID, &ResolveAlertRequest{Note: "fixed", TransactionRefs: refs})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = ParseTransactionRefs(TransactionRefs{{Ledger: "main", Reference: strings.Repeat("r", MaxRefBytes+1)}})
	assert.ErrorIs(t, err, ErrValidation)

	// Within the bounds, the action lands.
	_, err = f.svc.AckAlert(t.Context(), alert.ID, &AckAlertRequest{Note: strings.Repeat("n", MaxNoteBytes)})
	require.NoError(t, err)
}

// An alert that carries the longest text of every action, on evidence at its
// budget, stays well under what the Ledger takes: 16 KiB per value, 64 KiB per
// account. Past them, every batch the alert is part of would fail: its rule's
// evaluations, then its deletion sweep.
func TestTheLargestAlertFitsTheLedger(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	alert := f.onlyAlert(r.ID)
	ctx := WithSubject(t.Context(), strings.Repeat("s", MaxActorBytes))
	note := strings.Repeat("n", MaxNoteBytes)
	until := f.now().Add(3600e9)
	_, err := f.svc.AckAlert(ctx, alert.ID, &AckAlertRequest{Note: note})
	require.NoError(t, err)
	_, err = f.svc.SnoozeAlert(ctx, alert.ID, &SnoozeAlertRequest{Note: note, Until: until})
	require.NoError(t, err)
	refs := make(TransactionRefs, MaxTransactionRefs)
	for i := range refs {
		refs[i] = TransactionRef{Ledger: strings.Repeat("l", MaxRefBytes), Reference: strings.Repeat("r", MaxRefBytes)}
	}

	// What an alert may hold besides the text of the actions so far: the
	// evidence twice, the labels, and the references and note of a resolution.
	total := 2*alertlife.OutcomeEvidenceBytes + MaxLabelsBytes + len(encodeJSON(refs)) + 2*(MaxNoteBytes+MaxActorBytes)
	entries, err := f.cs.List(t.Context(), rulelife.KindAlert, controlstate.Match{"id": {alert.ID.String()}})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	for k, v := range entries[0].Fields {
		assert.Less(t, len(v), 16<<10, k)
		total += len(k) + len(v)
	}
	assert.Less(t, total, 32<<10)
}

func TestRuleLabelsAreBounded(t *testing.T) {
	req := func(labels map[string]string) *CreateRuleRequest {
		return &CreateRuleRequest{Name: "r", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: []byte(`{}`), Labels: labels}
	}
	many := map[string]string{}
	for i := range MaxLabels + 1 {
		many[strings.Repeat("k", i+1)] = "v"
	}
	assert.ErrorContains(t, req(many).Validate(), "at most")
	assert.ErrorContains(t, req(map[string]string{"k": strings.Repeat("v", MaxLabelsBytes)}).Validate(), "bytes encoded")
	assert.NoError(t, req(map[string]string{"team": "treasury"}).Validate())

	next := &models.Rule{Name: "r", Severity: models.SeverityHigh, Labels: many}
	assert.ErrorContains(t, validatePatch(next), "at most")
}
