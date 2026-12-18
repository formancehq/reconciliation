package alertlife_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
)

// refusingStore refuses for good every unit of work that writes a data alert
// of the period, as the Ledger refuses a plan past its metadata limits.
type refusingStore struct {
	*memstate.Store
	refused int
}

func (r *refusingStore) refuses(uow controlstate.UnitOfWork) bool {
	for _, w := range uow.Put {
		if w.Key.Kind == rulelife.KindAlert && strings.Contains(w.Key.ID, ":"+period+":") {
			return true
		}
	}
	return len(uow.Bumps) > 0
}

func (r *refusingStore) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	if r.refuses(uow) {
		r.refused++
		return nil, fmt.Errorf("%w: metadata value is 16385 bytes, the ledger allows 16384", controlstate.ErrInvalid)
	}
	return r.Store.Commit(ctx, uow)
}

func (r *refusingStore) CommitReceipt(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if r.refuses(uow) {
		r.refused++
		return controlstate.Receipt{}, fmt.Errorf("%w: metadata value is 16385 bytes, the ledger allows 16384", controlstate.ErrRejected)
	}
	return r.Store.CommitReceipt(ctx, uow)
}

func capturesOf(t *testing.T, s *memstate.Store, rule string) []controlstate.Recorded {
	t.Helper()
	_, seq := rulelife.Keys(rule)
	recs, _, err := s.Records(t.Context(), seq, controlstate.RecordQuery{Kind: "capture"}, "", 0)
	require.NoError(t, err)
	return recs
}

// Outcomes the planner cannot use used to fail the plan, which recorded
// nothing: the scheduler then ran the same tick on every interval. They are
// now an evaluation failure: a capture with the error, and evaluation.failed.
func TestUnusableOutcomesAreRecordedAsAFailure(t *testing.T) {
	for name, outcomes := range map[string][]alertlife.Outcome{
		"fingerprint reported twice": {fail("a", "-1"), pass("a")},
		"amount not an integer":      {fail("a", "1.5")},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			sum := f.eval(outcomes...)
			assert.Equal(t, "error", sum.Verdict)
			require.Error(t, sum.Failure)
			assert.False(t, f.alert("a").Exists(), "no data alert moves")

			meta := f.metaAlert(alertlife.MetaEvaluationFailed)
			assert.Equal(t, alertlife.StatusOpen, meta.Fields[alertlife.FieldStatus])
			assert.Equal(t, alertlife.StageEvaluate, meta.Fields[alertlife.FieldFailedStage])

			recs := capturesOf(t, f.s, f.rule)
			require.Len(t, recs, 1)
			assert.Equal(t, "error", recs[0].Fields["verdict"])
			assert.Equal(t, alertlife.StageEvaluate, recs[0].Fields[alertlife.FieldFailedStage])
		})
	}
}

// A plan the store refuses for good is recorded as a failure at the commit
// stage, so the evaluation leaves a capture and evaluation.failed.
func TestARefusedPlanIsRecordedAsAFailure(t *testing.T) {
	f := newFixture(t)
	rs := &refusingStore{Store: f.s}
	sum, err := alertlife.Evaluate(t.Context(), rs, f.run(), func(context.Context, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, rs.refused, "the data plan is tried once")
	assert.Equal(t, "error", sum.Verdict)
	require.ErrorIs(t, sum.Failure, controlstate.ErrRejected)
	assert.False(t, f.alert("a").Exists())

	meta := f.metaAlert(alertlife.MetaEvaluationFailed)
	assert.Equal(t, alertlife.StatusOpen, meta.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.StageCommit, meta.Fields[alertlife.FieldFailedStage])
	recs := capturesOf(t, f.s, f.rule)
	require.Len(t, recs, 1)
	assert.Equal(t, alertlife.StageCommit, recs[0].Fields[alertlife.FieldFailedStage])
	assert.Contains(t, recs[0].Fields["error"], "16384")
}

// A checked resolution is not recorded as a failure: the person gets the
// refusal, and nothing is written.
func TestARefusedCheckedResolutionWritesNothing(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	rs := &refusingStore{Store: f.s}
	_, err := alertlife.ResolveCheckedRun(t.Context(), rs, f.action("a"), func(context.Context, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{pass("a")}, nil
	}, 3, alertlife.Run{})
	require.ErrorIs(t, err, controlstate.ErrRejected)
	assert.Len(t, capturesOf(t, f.s, f.rule), 1, "only the first evaluation's capture")
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}

// On the scheduled path, the refusal is recorded under the tick, so the
// scheduler moves on instead of running the same tick on every interval.
func TestARefusedTickIsRecordedOnce(t *testing.T) {
	f := newFixture(t)
	rs := &refusingStore{Store: f.s}
	run := f.run()
	run.Trigger, run.Tick = "scheduled", "2026-11-30T10:05:00Z"
	_, seq := rulelife.Keys(f.rule)
	eval := func(context.Context, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}

	got, err := tick.Commit(t.Context(), rs, seq, run.Tick, "replica-a", alertlife.TickPlan(rs, run, eval), 3, alertlife.TickFallback(rs, run))
	require.NoError(t, err)
	assert.Equal(t, tick.Committed, got)
	snap, err := f.s.Load(t.Context(), seq)
	require.NoError(t, err)
	assert.Equal(t, run.Tick, snap.Get(seq).Fields[tick.Field], "the tick is captured")
	assert.Equal(t, alertlife.StageCommit, f.metaAlert(alertlife.MetaEvaluationFailed).Fields[alertlife.FieldFailedStage])

	got, err = tick.Commit(t.Context(), rs, seq, run.Tick, "replica-a", alertlife.TickPlan(rs, run, eval), 3, alertlife.TickFallback(rs, run))
	require.NoError(t, err)
	assert.Equal(t, tick.AlreadyDone, got, "the next interval does not run it again")

	// Without a fallback the refusal is returned, as before.
	run.Tick = "2026-11-30T10:10:00Z"
	_, err = tick.Commit(t.Context(), rs, seq, run.Tick, "replica-a", alertlife.TickPlan(rs, run, eval), 3)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
}

func (f *fixture) metaAlert(fp string) controlstate.Entry {
	f.t.Helper()
	k := alertlife.AlertKey(f.rule, alertlife.MetaPeriod, fp)
	snap, err := f.s.Load(f.t.Context(), k)
	require.NoError(f.t, err)
	return snap.Get(k)
}
