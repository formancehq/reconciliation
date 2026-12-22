package service

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// changedAfterRead changes the rule once, right after the service first read
// it: before the evaluation loads the rule's sequence.
type changedAfterRead struct {
	*memstate.Store
	change func()
}

func (c *changedAfterRead) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	snap, err := c.Store.Load(ctx, keys...)
	if change := c.change; change != nil && keys[0].Kind == rulelife.KindRule {
		c.change = nil
		change()
	}
	return snap, err
}

// A rule changed while its evaluation runs is judged on its new definition:
// the capture and the alerts that land after the change never come from the
// old one.
func TestPortAnEvaluationUsesTheRuleItCommitsAfter(t *testing.T) {
	runs := map[string]func(*PortService, uuid.UUID, time.Time) (*models.Capture, error){
		"run now": func(s *PortService, id uuid.UUID, _ time.Time) (*models.Capture, error) {
			return s.EvaluateRule(context.Background(), id, EvaluateRuleRequest{})
		},
		"scheduled": func(s *PortService, id uuid.UUID, at time.Time) (*models.Capture, error) {
			_, err := s.EvaluateScheduled(context.Background(), id, at)
			return nil, err
		},
	}
	stores := map[string]func(*memstate.Store, func()) controlstate.Store{
		"before the commit": func(cs *memstate.Store, change func()) controlstate.Store {
			return &racingCS{Store: cs, before: change}
		},
		"before the sequence loads": func(cs *memstate.Store, change func()) controlstate.Store {
			return &changedAfterRead{Store: cs, change: change}
		},
	}
	for when, wrap := range stores {
		for name, run := range runs {
			t.Run(name+", changed "+when, func(t *testing.T) {
				f := newPortFixture(t)
				r := f.rule(true)
				var changed *models.Rule
				svc := f.serviceOn(wrap(f.cs, func() {
					// The new definition compares a balance with itself: no gap.
					var err error
					changed, err = f.svc.PatchRule(t.Context(), r.ID, store.RulePatch{
						TemplateSpec: paritySpec(t, "control", "control", `{"$match":{"address":"a"}}`, nil),
					})
					require.NoError(t, err)
				}))
				answer, err := run(svc, r.ID, f.now())
				require.NoError(t, err)

				captures, err := f.svc.ListCaptures(t.Context(), r.ID, store.Page[store.CapturesFilters]{PageSize: 10})
				require.NoError(t, err)
				require.Len(t, captures.Data, 1)
				assert.Equal(t, changed.Revision, captures.Data[0].RuleRevision)
				assert.Equal(t, models.Verdict("pass"), captures.Data[0].Verdict)
				assert.Empty(t, f.everyAlert(), "the new definition finds no gap")
				if answer != nil {
					assert.Equal(t, changed.Revision, answer.RuleRevision, "the answer names the same revision")
				}
			})
		}
	}
}

// The evaluation that checks a resolution follows the rule too: a change that
// closes the gap while it runs lets the resolution through.
func TestPortACheckedResolutionUsesTheRuleItCommitsAfter(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	f.l.balances["other"] = map[string]*big.Int{"USD/2": big.NewInt(7)}
	svc := f.serviceOn(&changedAfterRead{Store: f.cs, change: func() {
		_, err := f.svc.PatchRule(t.Context(), r.ID, store.RulePatch{
			TemplateSpec: paritySpec(t, "other", "other", `{"$match":{"address":"a"}}`, nil),
		})
		require.NoError(t, err)
	}})
	got, err := svc.ResolveAlert(t.Context(), a.ID, &ResolveAlertRequest{Note: "tolerance changed"})
	require.NoError(t, err)
	assert.Equal(t, models.AlertResolved, got.Status)
}
