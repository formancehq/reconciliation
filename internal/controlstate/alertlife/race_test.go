package alertlife_test

import (
	"context"
	"sync"
	"testing"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// racingStore runs a concurrent write once, right before the next commit:
// both writers have loaded the same versions, and the other one lands first.
type racingStore struct {
	*memstate.Store
	once   sync.Once
	before func()
}

func (r *racingStore) race() {
	if r.before != nil {
		r.once.Do(r.before)
	}
}

func (r *racingStore) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	r.race()
	return r.Store.Commit(ctx, uow)
}

func (r *racingStore) CommitReceipt(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	r.race()
	return r.Store.CommitReceipt(ctx, uow)
}

// Two people acknowledge the same alert at the same version: the first one
// lands, the second gets a conflict (409), never a reused idempotency key.
func TestConcurrentAcksConflictInsteadOfReusingTheKey(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	rs := &racingStore{Store: f.s}
	first := f.action("a")
	rs.before = func() {
		_, err := alertlife.Ack(t.Context(), f.s, first)
		require.NoError(t, err)
	}
	second := f.action("a")
	second.Actor = "other@acme"
	_, err := alertlife.Ack(t.Context(), rs, second)
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.NotErrorIs(t, err, controlstate.ErrKeyReused)
	assert.Equal(t, alertlife.StatusAck, f.alert("a").Fields[alertlife.FieldStatus])
}

// Two on-demand evaluations read the same sequence version: the second one
// re-reads and re-plans after the first lands, instead of failing on a
// reused idempotency key.
func TestConcurrentEvaluationsReplanInsteadOfReusingTheKey(t *testing.T) {
	f := newFixture(t)
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		run := f.run()
		run.EvaluationID = "eval-first"
		_, err := alertlife.Evaluate(t.Context(), f.s, run, func(context.Context) ([]alertlife.Outcome, error) {
			return []alertlife.Outcome{fail("a", "-1")}, nil
		}, 3)
		require.NoError(t, err)
	}
	run := f.run()
	run.EvaluationID = "eval-second"
	sum, err := alertlife.Evaluate(t.Context(), rs, run, func(context.Context) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 0, sum.Opened, "the first evaluation opened it; the re-plan counts an occurrence")
	assert.Equal(t, int64(2), f.alert("a").Balances[alertlife.AssetOcc])
}
