package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/store"
)

// An alert of a deleted rule, before the deletion sweep resolves it, can be
// read and acknowledged; accepting it answers 409, never 404: the alert
// exists, and an acceptance on a rule no scheduler visits would never expire.
func TestAcceptingAnAlertOfADeletedRuleIsAnInvalidTransition(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	// The deletion, without its sweep.
	_, err := rulelife.Delete(ctx, f.cs, nil, r.ID.String(), controlstate.Absent, f.now().Format(time.RFC3339), 3, nil)
	require.NoError(t, err)

	_, err = f.svc.GetAlert(ctx, a.ID)
	require.NoError(t, err, "the alert is still there")
	until := f.clock.Add(time.Hour)
	_, err = f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &until})
	require.ErrorIs(t, err, ErrInvalidTransition)
	require.NotErrorIs(t, err, store.ErrNotFound)
}
