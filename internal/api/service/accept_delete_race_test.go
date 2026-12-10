package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// deleteBeforeAccept is the store of a request that accepts an alert: right
// before its acceptance commits, another request commits the rule's
// deletion; its sweep has not reached the alert yet. Both read the rule while
// it still stood.
type deleteBeforeAccept struct {
	*memstate.Store
	once   sync.Once
	delete func()
}

func (d *deleteBeforeAccept) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	for _, w := range uow.Put {
		if w.Fields[alertlife.FieldStatus] == alertlife.StatusAccepted {
			d.once.Do(d.delete)
		}
	}
	return d.Store.Commit(ctx, uow)
}

// An acceptance that read the rule before its deletion must not land after
// it. The deletion sweep leaves accepted alerts and no scheduler visits a
// deleted rule, so the alert would stay accepted for good, past its
// expiresAt, while the same request a moment later answers 409.
func TestAnAcceptanceDoesNotLandAfterItsRuleIsDeleted(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)

	racing := &deleteBeforeAccept{Store: f.cs, delete: func() {
		_, err := rulelife.Delete(ctx, f.cs, nil, r.ID.String(), controlstate.Absent, f.now().Format(time.RFC3339), 3)
		require.NoError(t, err)
	}}
	res := engine.Resolvers{Ledger: f.l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	accepting := NewPortService(racing, eng, templates.DefaultRegistry(), res, WithPortClock(f.now), WithTransactionChecker(f))

	until := f.clock.Add(time.Hour)
	_, err = accepting.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &until})
	require.ErrorIs(t, err, ErrInvalidTransition, "the rule was deleted before the acceptance landed")
	require.NotErrorIs(t, err, store.ErrNotFound)

	// The DELETE goes on with its sweep.
	require.NoError(t, f.svc.DeleteRule(ctx, r.ID))
	e, _, err := f.svc.loadAlert(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, alertlife.StatusResolved, e.Fields[alertlife.FieldStatus], "accepted, the alert of a deleted rule would stay so for good")
	require.Equal(t, rulelife.ResolutionRuleDeleted, e.Fields[alertlife.FieldResolution])
}
