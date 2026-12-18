package alertlife_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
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
		_, err := alertlife.Evaluate(t.Context(), f.s, run, func(context.Context, []string) ([]alertlife.Outcome, error) {
			return []alertlife.Outcome{fail("a", "-1")}, nil
		}, 3)
		require.NoError(t, err)
	}
	run := f.run()
	run.EvaluationID = "eval-second"
	sum, err := alertlife.Evaluate(t.Context(), rs, run, func(context.Context, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 0, sum.Opened, "the first evaluation opened it; the re-plan counts an occurrence")
	assert.Equal(t, int64(2), f.alert("a").Balances[alertlife.AssetOcc])
}

// The expiry sweep loses its write to a concurrent evaluation that resolves
// the accepted alert: it re-reads instead of failing, and does not reopen an
// alert that is no longer accepted.
func TestExpireAcceptancesRetriesAfterAConcurrentChange(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	soon := f.clock.Add(10 * time.Minute)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)

	rs := &racingStore{Store: f.s}
	rs.before = func() { f.eval(pass("a")) }
	n, err := alertlife.ExpireAcceptances(t.Context(), rs, f.rule, f.clock.Add(time.Hour), 3)
	require.NoError(t, err)
	assert.Zero(t, n, "the re-read finds no accepted alert left")
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Empty(t, a.Balances["OPEN"]+a.Balances["ACCEPTED"], "no status unit: resolved once, not reopened")
}

// A rule deleted while the expiry sweep runs: its deletion closes the
// alert, and the sweep's commit, which expects the rule's version, loses.
// The re-read finds the rule deleted and reopens nothing behind it.
func TestExpiryNeverReopensAnAlertOfADeletedRule(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	soon := f.clock.Add(10 * time.Minute)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)

	at := f.clock.Add(time.Hour)
	stamp := at.UTC().Format(time.RFC3339Nano)
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		_, err := rulelife.Delete(t.Context(), f.s, nil, f.rule, controlstate.Absent, stamp, 3)
		require.NoError(t, err)
		_, err = rulelife.CloseAlerts(t.Context(), f.s, f.rule, stamp, 3)
		require.NoError(t, err)
	}
	n, err := alertlife.ExpireAcceptances(t.Context(), rs, f.rule, at, 3)
	require.NoError(t, err)
	assert.Zero(t, n)
	a := f.alert("a")
	assert.NotEqual(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus], "not reopened behind the deletion")
	assert.Zero(t, a.Balances[alertlife.AssetOpen])

	n, err = alertlife.ExpireAcceptances(t.Context(), f.s, f.rule, at, 3)
	require.NoError(t, err)
	assert.Zero(t, n, "a deleted rule is never swept")
}

// An acceptance that read the rule before its deletion conflicts when the
// deletion lands first, and an acceptance on a deleted rule is refused: the
// deletion sweep leaves accepted alerts, and no scheduler would expire one.
func TestAnAcceptanceDoesNotLandAfterItsRuleIsDeleted(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	soon := f.clock.Add(time.Hour)
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		_, err := rulelife.Delete(t.Context(), f.s, nil, f.rule, controlstate.Absent, f.clock.Format(time.RFC3339), 3)
		require.NoError(t, err)
	}
	_, err := alertlife.Accept(t.Context(), rs, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])

	_, err = alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.ErrorIs(t, err, alertlife.ErrRuleDeleted)
	require.ErrorIs(t, err, alertlife.ErrInvalidTransition)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}

// The evaluation reads its active alerts before the sources, and the alerts of
// its failures after. Another evaluation opens the same alert right before
// this one commits: this one re-plans on the conflict and records the
// failure on the alert that is now open, instead of opening it twice.
func TestAnAlertOpenedMeanwhileIsNotOpenedTwice(t *testing.T) {
	f := newFixture(t)
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		_, err := alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context, []string) ([]alertlife.Outcome, error) {
			return []alertlife.Outcome{seen("a", "-1", `{"balance":"-1"}`)}, nil
		}, 3)
		require.NoError(t, err)
	}
	reads := 0
	sum, err := alertlife.Evaluate(t.Context(), rs, f.run(), func(context.Context, []string) ([]alertlife.Outcome, error) {
		reads++
		return []alertlife.Outcome{seen("a", "-2", `{"balance":"-2"}`)}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, reads, "the conflict made it read again")
	assert.Zero(t, sum.Opened)
	assert.Equal(t, 1, sum.Occurred)
	assert.Equal(t, map[string]int64{"OPEN": 1, "OCC": 2}, f.alert("a").Balances)
}

// An unchanged failure writes nothing, so it holds nothing: an acceptance
// written meanwhile lands, and the evaluation does not undo it.
func TestAnAcceptanceWrittenDuringAnUnchangedEvaluationLands(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-1", `{"balance":"-1"}`))
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		expires := f.clock.Add(time.Hour)
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &expires})
		require.NoError(t, err)
	}
	sum, err := alertlife.Evaluate(t.Context(), rs, f.run(), func(context.Context, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{seen("a", "-1", `{"balance":"-1"}`)}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Unchanged)
	assert.Equal(t, alertlife.StatusAccepted, f.alert("a").Fields[alertlife.FieldStatus])
}
