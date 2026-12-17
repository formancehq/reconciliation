package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

type fixedLedgers map[string]int64

func (l fixedLedgers) AggregateBalance(_ context.Context, ledger string, _ json.RawMessage) (map[string]*big.Int, error) {
	return map[string]*big.Int{"USD/2": big.NewInt(l[ledger])}, nil
}

func (fixedLedgers) ListHoldings(context.Context, string, json.RawMessage, string, int) (engine.Holdings, error) {
	return engine.Holdings{}, errors.New("not used")
}

func (fixedLedgers) ListAccounts(context.Context, string, json.RawMessage, int) ([]engine.Account, error) {
	return nil, errors.New("not used")
}

// A cron rule created through the service is listed by ActiveRules with its
// schedule and evaluated by a tick: the whole path, on the real service.
func TestTickOnTheService(t *testing.T) {
	t.Parallel()
	res := engine.Resolvers{Ledger: fixedLedgers{"sub": 100, "control": 50}}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := service.NewPortService(memstate.New(), eng, templates.DefaultRegistry(), res)
	ctx := t.Context()

	spec := json.RawMessage(`{"sources":[{"id":"sub","ledger":"sub","query":{"$match":{"address":"a"}},"asset":"USD/2"},
		{"id":"control","ledger":"control","query":{"$match":{"address":"a"}},"asset":"USD/2"}],
		"terms":[{"source":"sub","coefficient":1},{"source":"control","coefficient":-1}]}`)
	rule, err := svc.CreateRule(ctx, &service.CreateRuleRequest{
		Name: "every minute", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: spec,
		Schedule: &models.Schedule{Kind: models.ScheduleCron, Expr: "* * * * *"},
	})
	require.NoError(t, err)

	s := New(svc, time.Minute, testLogger())
	now := time.Now().UTC().Add(2 * time.Minute)
	s.tick(ctx, now.Add(-time.Minute), now)
	s.inFlight.Wait()
	s.tick(ctx, now.Add(-time.Minute), now) // the same tick again: one capture
	s.inFlight.Wait()

	caps, err := svc.ListCaptures(ctx, rule.ID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
	require.NoError(t, err)
	require.Len(t, caps.Data, 1, "the schedule persisted and the tick committed once")
	require.Equal(t, service.TriggerScheduled, caps.Data[0].Trigger)
	require.Equal(t, "fail", string(caps.Data[0].Verdict))
}
