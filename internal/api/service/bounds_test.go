package service

import (
	"strings"
	"testing"

	"github.com/formancehq/reconciliation/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a person types is bounded at the API, with a 400 that names the
// limit, so an alert always fits its control-ledger value.
func TestPortBoundsWhatPeopleType(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	alert := f.onlyAlert(r.ID)
	long := strings.Repeat("n", MaxNoteBytes+1)

	_, err := f.svc.AckAlert(t.Context(), alert.ID, &AckAlertRequest{By: "ops", Note: long})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.AcceptAlert(t.Context(), alert.ID, &AcceptAlertRequest{By: "ops", Note: long})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.ResolveAlert(t.Context(), alert.ID, &ResolveAlertRequest{By: "ops", Note: long})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.SnoozeAlert(t.Context(), alert.ID, &SnoozeAlertRequest{By: "ops", Note: long, Until: f.now().Add(3600e9)})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.AckAlert(t.Context(), alert.ID, &AckAlertRequest{By: strings.Repeat("b", MaxActorBytes+1)})
	assert.ErrorIs(t, err, ErrValidation)

	refs := make(TransactionRefs, MaxTransactionRefs+1)
	for i := range refs {
		refs[i] = TransactionRef{Ledger: "main", Reference: "r"}
	}
	_, err = f.svc.ResolveAlert(t.Context(), alert.ID, &ResolveAlertRequest{By: "ops", Note: "fixed", TransactionRefs: refs})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = ParseTransactionRefs(TransactionRefs{{Ledger: "main", Reference: strings.Repeat("r", MaxRefBytes+1)}})
	assert.ErrorIs(t, err, ErrValidation)

	// Within the bounds, the action lands.
	_, err = f.svc.AckAlert(t.Context(), alert.ID, &AckAlertRequest{By: "ops", Note: strings.Repeat("n", MaxNoteBytes)})
	require.NoError(t, err)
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
