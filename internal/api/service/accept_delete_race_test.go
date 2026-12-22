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

func (d *deleteBeforeAccept) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	for _, w := range uow.Put {
		if w.Fields[alertlife.FieldStatus] == alertlife.StatusAccepted {
			d.once.Do(d.delete)
		}
	}
	return d.Store.Commit(ctx, uow)
}

// An acceptance that crosses the deletion of its rule lands, and ends as one
// given just before the deletion: the deletion leaves accepted alerts as they
// are. The same request a moment later answers 409
// (TestAcceptingAnAlertOfADeletedRuleIsAnInvalidTransition).
func TestAnAcceptanceThatCrossesItsRuleDeletionStaysAccepted(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)

	racing := &deleteBeforeAccept{Store: f.cs, delete: func() {
		_, err := rulelife.Delete(ctx, f.cs, nil, r.ID.String(), controlstate.Absent, f.now().Format(time.RFC3339), 3, nil)
		require.NoError(t, err)
	}}
	res := engine.Resolvers{Ledger: f.l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	accepting := NewPortService(racing, eng, templates.DefaultRegistry(), res, WithPortClock(f.now), WithTransactionChecker(f))

	until := f.clock.Add(time.Hour)
	_, err = accepting.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &until})
	require.NoError(t, err)

	// The DELETE goes on with its sweep.
	require.NoError(t, f.svc.DeleteRule(ctx, r.ID))
	e, _, err := f.svc.loadAlert(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, alertlife.StatusAccepted, e.Fields[alertlife.FieldStatus])
}
