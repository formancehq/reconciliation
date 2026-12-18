//go:build it

package service

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// TestIntegration_EventRelayOnTheControlLedger runs an alert's life on the
// reconciliation chart (STRICT) of a live Ledger, then drains the relay: the
// four events come out of the ledger's record feed in commit order, each
// under the event ID stored with its transition, and the cursor, kept in the
// control ledger, stops a second relay from publishing them again.
func TestIntegration_EventRelayOnTheControlLedger(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := ledger.NewClient(evalItAddr(), nil)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	name := "recon-it-relay-" + uuid.NewString()[:8]
	defer func() { _ = ledgertest.DeleteLedger(context.Background(), client, name) }()
	st := ledgerstate.New(client, name, ledgerstate.Recon{})
	require.NoError(t, st.Claim(ctx))
	require.NoError(t, st.Provision(ctx))

	l := &orchestrationLedger{balances: map[string]map[string]*big.Int{
		"sub": {"USD/2": big.NewInt(100)}, "control": {"USD/2": big.NewInt(50)},
	}}
	res := engine.Resolvers{Ledger: l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := NewPortService(st, eng, templates.DefaultRegistry(), res)

	enabled := true
	r, err := svc.CreateRule(ctx, &CreateRuleRequest{
		Name: "parity", TemplateKind: models.TemplateBalanceEquation, Enabled: &enabled,
		TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"a"}}`, nil), Severity: models.SeverityHigh,
	})
	require.NoError(t, err)
	// The control balance moves before each repeat: an unchanged failure
	// records no occurrence and sends no event.
	for _, control := range []int64{50, 40} {
		l.balances["control"]["USD/2"] = big.NewInt(control)
		_, err = svc.EvaluateRule(ctx, r.ID, EvaluateRuleRequest{})
		require.NoError(t, err)
	}
	l.balances["control"]["USD/2"] = big.NewInt(30)
	evs, err := svc.EvaluateRule(ctx, r.ID, EvaluateRuleRequest{})
	require.NoError(t, err)
	require.Equal(t, "fail", string(evs.Verdict))
	alerts, err := svc.ListAlerts(ctx, store.NewGetAlertsQuery(store.NewPaginatedQueryOptions(store.AlertsFilters{})))
	require.NoError(t, err)
	require.Len(t, alerts.Data, 1)
	a := alerts.Data[0]
	_, err = svc.AckAlert(ctx, a.ID, &AckAlertRequest{})
	require.NoError(t, err)
	l.balances["control"]["USD/2"] = big.NewInt(100)
	_, err = svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "booked"})
	require.NoError(t, err)

	broker := &fakeBroker{}
	n, err := NewEventRelay(st, broker, svc).Drain(ctx)
	require.NoError(t, err)
	assert.Equal(t, 5, n, "opened, two occurrences, acknowledged, resolved")
	got := broker.published(t)
	require.Len(t, got, 5)
	var types []string
	for _, ev := range got {
		types = append(types, ev.Type)
		assert.Equal(t, ev.Payload.Event.ID, ev.ID)
		assert.Equal(t, a.ID.String(), ev.Payload.Alert.ID)
	}
	assert.Equal(t, []string{
		EventTypeAlertOpened, EventTypeAlertUpdated, EventTypeAlertUpdated,
		EventTypeAlertAcknowledged, EventTypeAlertResolved,
	}, types)

	n, err = NewEventRelay(st, broker, nil).Drain(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "the cursor in the control ledger holds for a new relay")
}
