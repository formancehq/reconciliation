package alertlife_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/controlstatetest"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// perBatch bounds a batch to n of the alerts that failing opens: each changes
// ten fields, so it counts 14 entries.
func perBatch(n int) int { return 14 * n }

func failing(n int) []alertlife.Outcome {
	out := make([]alertlife.Outcome, n)
	for i := range out {
		out[i] = seen(fmt.Sprintf("fp-%04d", i), "-1", `{"balance":"-1"}`)
	}
	return out
}

func finds(outcomes ...alertlife.Outcome) alertlife.Evaluator {
	return func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) { return outcomes, nil }
}

// batchStore runs a hook right before the commit of each batch, counted from 1,
// and keeps what was committed.
type batchStore struct {
	*memstate.Store
	n      int
	before func(n int) error
	uows   []controlstate.UnitOfWork
}

func (b *batchStore) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	b.n++
	if b.before != nil {
		if err := b.before(b.n); err != nil {
			return controlstate.Receipt{}, err
		}
	}
	r, err := b.Store.Commit(ctx, uow)
	if err == nil {
		b.uows = append(b.uows, uow)
	}
	return r, err
}

// batched is a run of the fixture's rule that writes n alerts per batch.
func (f *fixture) batched(id string, n int) alertlife.Run {
	run := f.run()
	run.EvaluationID, run.BatchEntries = id, perBatch(n)
	return run
}

func (f *fixture) seq() controlstate.Entry {
	f.t.Helper()
	_, k := rulelife.Keys(f.rule)
	snap, err := f.s.Load(f.t.Context(), k)
	require.NoError(f.t, err)
	return snap.Get(k)
}

func (f *fixture) openAlerts() []string {
	f.t.Helper()
	found, err := f.s.List(f.t.Context(), rulelife.KindAlert, controlstate.Match{alertlife.FieldRule: {f.rule}, alertlife.FieldPeriod: {period}, alertlife.FieldStatus: {alertlife.StatusOpen}})
	require.NoError(f.t, err)
	out := make([]string, 0, len(found))
	for _, e := range found {
		out = append(out, e.Fields[alertlife.FieldFingerprint])
	}
	return out
}

// An evaluation larger than one batch writes its alerts first, and its capture
// with the last ones. The sequence says in between that it is running.
func TestALargeEvaluationWritesItsCaptureLast(t *testing.T) {
	f := newFixture(t)
	bs := &batchStore{Store: f.s}
	run := f.batched("eval-1", 4)
	run.Capture = map[string]string{alertlife.FieldReadEndedAt: "2026-11-30T10:05:07Z"}
	bs.before = func(n int) error {
		assert.Len(t, f.openAlerts(), 4*(n-1))
		if n > 1 {
			seq := f.seq().Fields
			assert.True(t, rulelife.Running(f.seq()))
			assert.Equal(t, "eval-1", seq[rulelife.FieldRunningEvaluation])
			assert.Equal(t, "2026-11-30T10:05:07Z", seq[rulelife.FieldRunningSince])
			assert.Equal(t, "10", seq[rulelife.FieldRunningAlerts])
			assert.Empty(t, seq["lastVerdict"], "no verdict before the capture")
			assert.Empty(t, capturesOf(t, f.s, f.rule))
		}
		return nil
	}
	sum, err := controlstatetest.Evaluate(t.Context(), bs, run, finds(failing(10)...), 3)
	require.NoError(t, err)
	assert.Equal(t, 10, sum.Opened)
	assert.Equal(t, 10, sum.Transitions)
	assert.Equal(t, 3, bs.n)
	assert.Len(t, f.openAlerts(), 10)

	recs := capturesOf(t, f.s, f.rule)
	require.Len(t, recs, 1)
	assert.Equal(t, sum.CaptureSeq, recs[0].Seq)
	assert.Equal(t, "10", recs[0].Fields["transitionCount"])
	seq := f.seq()
	assert.Equal(t, controlstate.Version(1+3), seq.Version, "one version per batch")
	assert.False(t, rulelife.Running(seq))
	assert.NotContains(t, seq.Fields, rulelife.FieldRunningEvaluation)
	assert.NotContains(t, seq.Fields, rulelife.FieldRunningAlerts)
	assert.Equal(t, "eval-1", seq.Fields["lastEvaluationID"])
}

// Whatever the size of its batches, an evaluation leaves the same alerts.
func TestTheCutChangesNoAlert(t *testing.T) {
	left := func(perBatch int) map[string]string {
		f := newFixture(t)
		evaluate := func(outcomes ...alertlife.Outcome) {
			run := f.run()
			run.BatchEntries = perBatch
			_, err := alertlife.Evaluate(t.Context(), f.s, run, finds(outcomes...), 3)
			require.NoError(t, err)
		}
		evaluate(failing(12)...)
		for i := range 3 {
			_, err := alertlife.Accept(t.Context(), f.s, f.action(fmt.Sprintf("fp-%04d", i)), alertlife.AcceptOptions{})
			require.NoError(t, err)
		}
		next := failing(9) // the last three are no longer reported
		next[0] = seen("fp-0000", "-2", `{"balance":"-2"}`)
		next[5] = pass("fp-0005")
		next[6] = seen("fp-0006", "-3", `{"balance":"-3"}`)
		evaluate(append(next, seen("new", "-1", `{"balance":"-1"}`))...)
		out := map[string]string{}
		for i := range 12 {
			e := f.alert(fmt.Sprintf("fp-%04d", i))
			fields := maps.Clone(e.Fields)
			delete(fields, alertlife.FieldID)
			delete(fields, alertlife.FieldRule)
			out[e.Fields[alertlife.FieldFingerprint]] = fmt.Sprint(e.Version, e.Balances, fields)
		}
		out["new"] = f.alert("new").Fields[alertlife.FieldStatus]
		return out
	}
	whole := left(0)
	for _, n := range []int{1, 20, 40, 100} {
		assert.Equal(t, whole, left(n), "%d entries per batch", n)
	}
}

// Batches stay under both budgets: their entries and their bytes. A single
// alert larger than the budget goes alone.
func TestABatchStaysUnderItsBudget(t *testing.T) {
	f := newFixture(t)
	st, err := alertlife.Load(t.Context(), f.s, alertlife.Run{RuleID: f.rule, Period: period})
	require.NoError(t, err)
	outcomes := failing(20)
	big := `{"rows":"` + strings.Repeat("x", 3000) + `"}`
	for i := range outcomes {
		outcomes[i].Extra = map[string]string{alertlife.FieldEvidence: big}
	}
	run := f.run()
	run.BatchBytes = 10 << 10
	plan, err := alertlife.Plan(run, st, outcomes, nil)
	require.NoError(t, err)
	require.Greater(t, len(plan.Batches), 1)
	written := 0
	for _, uow := range plan.Batches {
		size := 0
		for _, w := range uow.Put[1:] {
			size += controlstate.WriteBytes(w)
		}
		assert.LessOrEqual(t, size, run.BatchBytes)
		require.NoError(t, uow.Validate())
		written += len(uow.Put) - 1
	}
	assert.Equal(t, 20, written)
	assert.Len(t, plan.Transitions, 20)

	run.BatchBytes = 100
	plan, err = alertlife.Plan(run, st, outcomes, nil)
	require.NoError(t, err)
	assert.Len(t, plan.Batches, 20)
}

// Many alerts that close or fail again are written by the run that finds them,
// whatever their number: only the alerts to open have a limit.
func TestOnlyTheAlertsToOpenHaveALimit(t *testing.T) {
	f := newFixture(t)
	evaluate := func(limit int, outcomes ...alertlife.Outcome) controlstatetest.Summary {
		run := f.run()
		run.MaxAlerts = func(controlstate.Entry) int { return limit }
		sum, err := controlstatetest.Evaluate(t.Context(), f.s, run, finds(outcomes...), 3)
		require.NoError(t, err)
		return sum
	}
	sum := evaluate(0, failing(alertlife.DefaultMaxAlerts+1)...)
	require.ErrorContains(t, sum.Failure, alertlife.ErrTooManyAlerts.Error(), "200 unless the rule says otherwise")
	assert.Zero(t, sum.Opened)
	sum = evaluate(1000, failing(1000)...)
	require.NoError(t, sum.Failure)
	assert.Equal(t, 1000, sum.Opened)

	again := failing(1000)
	for i := range again {
		again[i].Amount = "-2"
	}
	sum = evaluate(1, again...)
	require.NoError(t, sum.Failure)
	assert.Equal(t, 1000, sum.Occurred)
	sum = evaluate(1)
	require.NoError(t, sum.Failure)
	assert.Equal(t, 1000, sum.Resolved)
	assert.Empty(t, f.openAlerts(), "none waits for a next run, which may be in another period")

	sum = evaluate(999, failing(1000)...)
	require.ErrorContains(t, sum.Failure, alertlife.ErrTooManyAlerts.Error(), "a reopening counts")
	assert.Empty(t, f.openAlerts())
}

// The rule each attempt loaded gives the limit.
func TestTheLimitComesFromTheRule(t *testing.T) {
	f := newFixture(t)
	run := f.run()
	run.MaxAlerts = func(rule controlstate.Entry) int {
		assert.Equal(t, "balance_bounds", rule.Fields["template"])
		return 1
	}
	sum, err := controlstatetest.Evaluate(t.Context(), f.s, run, finds(failing(2)...), 3)
	require.NoError(t, err)
	assert.ErrorContains(t, sum.Failure, alertlife.ErrTooManyAlerts.Error())
}

// Someone acts on an alert between two batches. The evaluation loads the state
// again and goes on with what it read: it neither reads the sources twice nor
// touches the alerts it wrote.
func TestAnActionBetweenTwoBatchesKeepsTheReading(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("fp-0009", "-1", `{"balance":"-1"}`))
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 2 {
			// fp-0000 was just opened; fp-0009 is in a later batch.
			for _, fp := range []string{"fp-0000", "fp-0009"} {
				_, err := alertlife.Ack(t.Context(), f.s, f.action(fp))
				require.NoError(t, err)
			}
			_, err := alertlife.Resolve(t.Context(), f.s, f.action("fp-0001"))
			require.NoError(t, err)
		}
		return nil
	}
	outcomes := failing(10)
	outcomes[9].Amount = "-2"
	reads := 0
	sum, err := controlstatetest.Evaluate(t.Context(), bs, f.batched("eval-1", 3), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		reads++
		return outcomes, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, reads, "one reading, one capture")
	assert.Equal(t, 9, sum.Opened, "each alert counts once")
	assert.Equal(t, 1, sum.Occurred)
	assert.Equal(t, 10, sum.Transitions)
	assert.Equal(t, alertlife.StatusAck, f.alert("fp-0000").Fields[alertlife.FieldStatus])
	assert.Equal(t, int64(1), occurrences(f.alert("fp-0000")))
	assert.Equal(t, alertlife.StatusResolved, f.alert("fp-0001").Fields[alertlife.FieldStatus], "the evaluation that opened it does not reopen it")
	last := f.alert("fp-0009")
	assert.Equal(t, alertlife.StatusAck, last.Fields[alertlife.FieldStatus], "the acknowledgement stays")
	assert.Equal(t, "-2", last.Fields[alertlife.FieldAmount])
	assert.False(t, rulelife.Running(f.seq()))
}

// The sweep of expired acceptances takes the sequence between two batches. It
// changes no result, so the evaluation goes on with its reading.
func TestAnExpiryBetweenTwoBatchesKeepsTheReading(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("old", "-1", `{"balance":"-1"}`))
	soon := f.clock.Add(24 * time.Hour)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("old"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 2 {
			reopened, err := alertlife.ExpireAcceptances(t.Context(), f.s, f.rule, soon, 3, alertlife.FieldEvidence)
			require.NoError(t, err)
			require.Equal(t, 1, reopened)
		}
		return nil
	}
	reads := 0
	_, err = alertlife.Evaluate(t.Context(), bs, f.batched("eval-1", 2), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		reads++
		return append(failing(6), seen("old", "-1", `{"balance":"-1"}`)), nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, reads)
	assert.Len(t, f.openAlerts(), 7)
	assert.False(t, rulelife.Running(f.seq()))
}

// The rule changes between two batches: what the evaluation read answers the
// former definition. It reads again, and its one capture tells that reading.
func TestARuleChangeBetweenTwoBatchesReadsAgain(t *testing.T) {
	f := newFixture(t)
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 3 {
			_, err := rulelife.Update(t.Context(), f.s, nil, f.rule, map[string]string{"template": "balance_equation"}, controlstate.Absent, "2026-11-30T10:06:00Z", 3, nil)
			require.NoError(t, err)
			assert.False(t, rulelife.Running(f.seq()), "a rule change removes the mark")
		}
		return nil
	}
	reads := 0
	sum, err := controlstatetest.Evaluate(t.Context(), bs, f.batched("eval-1", 2), func(_ context.Context, rule controlstate.Entry, active []string) ([]alertlife.Outcome, error) {
		reads++
		if reads == 1 {
			return failing(8), nil
		}
		assert.Equal(t, "balance_equation", rule.Fields["template"])
		assert.Len(t, active, 4, "the alerts of the two batches that landed")
		return failing(2), nil
	}, 5)
	require.NoError(t, err)
	assert.Equal(t, 2, reads)
	assert.Equal(t, 4, sum.Opened)
	assert.Equal(t, 2, sum.Resolved, "the new definition does not report them")
	assert.ElementsMatch(t, []string{"fp-0000", "fp-0001"}, f.openAlerts())
	recs := capturesOf(t, f.s, f.rule)
	require.Len(t, recs, 1)
	assert.Equal(t, "6", recs[0].Fields["transitionCount"], "every alert this evaluation moved")
}

// Turning the rule off stops an evaluation between two batches.
func TestARuleTurnedOffStopsALargeEvaluation(t *testing.T) {
	f := newFixture(t)
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 2 {
			_, err := rulelife.Update(t.Context(), f.s, nil, f.rule, map[string]string{"template": "balance_bounds", rulelife.FieldEnabled: "false"}, controlstate.Absent, "2026-11-30T10:06:00Z", 3, nil)
			require.NoError(t, err)
		}
		return nil
	}
	_, err := alertlife.Evaluate(t.Context(), bs, f.batched("eval-1", 2), finds(failing(6)...), 3)
	require.ErrorIs(t, err, rulelife.ErrDisabled)
	assert.False(t, rulelife.Running(f.seq()))
	assert.Empty(t, capturesOf(t, f.s, f.rule))
}

// Two large evaluations of a rule at once: the one that started to write last
// wins, and the other stops instead of replacing it in turn.
func TestTheLatestEvaluationReplacesTheOneThatWrites(t *testing.T) {
	f := newFixture(t)
	second := &batchStore{Store: f.s}
	first := &batchStore{Store: f.s}
	var secondSum controlstatetest.Summary
	done := make(chan error, 1)
	paused, resume := make(chan struct{}), make(chan struct{})
	second.before = func(n int) error {
		if n == 2 {
			close(paused)
			<-resume
		}
		return nil
	}
	first.before = func(n int) error {
		if n == 2 {
			run := f.batched("eval-2", 2)
			go func() {
				sum, err := controlstatetest.Evaluate(context.Background(), second, run, finds(failing(7)...), 3)
				secondSum = sum
				done <- err
			}()
			<-paused
		}
		return nil
	}
	run := f.batched("eval-1", 2)
	run.Tick = "2026-11-30T10:00:00Z"
	out, err := alertlife.EvaluateTick(t.Context(), first, run, finds(failing(6)...), 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickSuperseded, out)
	assert.Equal(t, "eval-2", f.seq().Fields[rulelife.FieldRunningEvaluation])
	close(resume)
	require.NoError(t, <-done)
	assert.Equal(t, 5, secondSum.Opened, "the first evaluation opened two")
	assert.Len(t, f.openAlerts(), 7)
	recs := capturesOf(t, f.s, f.rule)
	require.Len(t, recs, 1)
	assert.Equal(t, "eval-2", recs[0].Fields["evaluation"])
	assert.Empty(t, f.seq().Fields[alertlife.FieldTick], "the tick is still to run")
}

// Another evaluation lands whole between two batches: this one reads again and
// finishes.
func TestAnEvaluationThatLandsBetweenTwoBatches(t *testing.T) {
	f := newFixture(t)
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 2 {
			f.eval(failing(6)...)
		}
		return nil
	}
	reads := 0
	sum, err := controlstatetest.Evaluate(t.Context(), bs, f.batched("eval-1", 2), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		reads++
		return failing(6), nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, reads)
	assert.Equal(t, 2, sum.Opened, "the other one opened four")
	assert.Equal(t, 6, sum.Unchanged)
	assert.Len(t, capturesOf(t, f.s, f.rule), 2)
}

// The service stops between two batches. The alerts written stay, the sequence
// says so, no capture lands, and the next run of the tick finishes the work.
func TestAnEvaluationCutShortIsRunAgain(t *testing.T) {
	f := newFixture(t)
	bs := &batchStore{Store: f.s}
	stopped := errors.New("stopped")
	bs.before = func(n int) error {
		if n == 3 {
			return stopped
		}
		return nil
	}
	run := f.batched("eval-1", 2)
	run.Tick = "2026-11-30T10:00:00Z"
	_, err := alertlife.EvaluateTick(t.Context(), bs, run, finds(failing(6)...), 3)
	require.ErrorIs(t, err, stopped)
	assert.Len(t, f.openAlerts(), 4)
	assert.Equal(t, "eval-1", f.seq().Fields[rulelife.FieldRunningEvaluation])
	assert.Empty(t, capturesOf(t, f.s, f.rule))

	again := f.batched("eval-2", 2)
	again.Tick = run.Tick
	out, err := alertlife.EvaluateTick(t.Context(), f.s, again, finds(failing(6)...), 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickCommitted, out)
	assert.Len(t, f.openAlerts(), 6)
	assert.Equal(t, int64(1), occurrences(f.alert("fp-0000")), "an alert already open counts once")
	assert.False(t, rulelife.Running(f.seq()))
	recs := capturesOf(t, f.s, f.rule)
	require.Len(t, recs, 1)
	assert.Equal(t, "2", recs[0].Fields["transitionCount"], "what this run changed")
}

// The store refuses a batch for good after others landed: the failure is
// recorded with a capture that lists what was written, and the mark goes.
func TestABatchRefusedForGoodIsRecorded(t *testing.T) {
	f := newFixture(t)
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 3 {
			return fmt.Errorf("%w: too large", controlstate.ErrRejected)
		}
		return nil
	}
	sum, err := controlstatetest.Evaluate(t.Context(), bs, f.batched("eval-1", 2), finds(failing(6)...), 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.VerdictError, sum.Verdict)
	assert.Equal(t, 4, sum.Opened)
	assert.False(t, rulelife.Running(f.seq()))
	assert.Equal(t, alertlife.StatusOpen, f.metaAlert(alertlife.MetaEvaluationFailed).Fields[alertlife.FieldStatus])
	recs := capturesOf(t, f.s, f.rule)
	require.Len(t, recs, 1)
	assert.Equal(t, alertlife.StageCommit, recs[0].Fields[alertlife.FieldFailedStage])
	assert.Equal(t, "5", recs[0].Fields["transitionCount"], "four alerts and evaluation.failed")
}

// A person's resolution lands with the marker of its request, in the batch
// that holds the alert: whatever happens next, the alert is resolved once.
func TestACheckedResolutionLandsWithItsMarker(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("fp-0002b", "-1"))
	in := controlstate.NewClaimIntent("idem:1", nil)
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 3 {
			assert.Equal(t, alertlife.StatusResolved, f.alert("fp-0002b").Fields[alertlife.FieldStatus])
			f.eval(append(failing(3), pass("fp-0002b"))...) // takes the sequence
		}
		return nil
	}
	run := f.resolveRun()
	run.EvaluationID, run.BatchEntries = "eval-1", perBatch(2)
	closed, err := alertlife.ResolveChecked(controlstate.WithClaimIntent(t.Context(), in), controlstate.Claiming(bs), f.action("fp-0002b"), run, finds(append(failing(6), pass("fp-0002b"))...), 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.ResolutionManual, closed.Fields[alertlife.FieldResolution])
	assert.Equal(t, f.alert("fp-0002b"), closed)
	assert.NotZero(t, in.Committed())
	assert.Nil(t, bs.uows[0].Claim)
	assert.NotNil(t, bs.uows[1].Claim)
	assert.Len(t, capturesOf(t, f.s, f.rule), 3)
}

// A resolution refused because the gap is still there keeps no marker: the
// same request runs again.
func TestARefusedResolutionKeepsNoMarker(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	in := controlstate.NewClaimIntent("idem:1", nil)
	_, err := alertlife.ResolveChecked(controlstate.WithClaimIntent(t.Context(), in), controlstate.Claiming(f.s), f.action("a"), f.resolveRun(), finds(fail("a", "-1")), 3)
	require.ErrorIs(t, err, alertlife.ErrStillFailing)
	assert.Zero(t, in.Committed())
}

// The rule is turned off after the batch that resolved the alert: the person's
// resolution holds, and the answer says so.
func TestACheckedResolutionOutlivesItsEvaluation(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("aa", "-1"))
	bs := &batchStore{Store: f.s}
	bs.before = func(n int) error {
		if n == 2 {
			_, err := rulelife.Update(t.Context(), f.s, nil, f.rule, map[string]string{"template": "balance_bounds", rulelife.FieldEnabled: "false"}, controlstate.Absent, "2026-11-30T10:06:00Z", 3, nil)
			require.NoError(t, err)
		}
		return nil
	}
	run := f.resolveRun()
	run.BatchEntries = perBatch(2)
	closed, err := alertlife.ResolveChecked(t.Context(), bs, f.action("aa"), run, finds(append(failing(6), pass("aa"))...), 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.ResolutionManual, closed.Fields[alertlife.FieldResolution])
}

// An alert that someone resolved meanwhile is resolved, not missing, and the
// check does not run.
func TestACheckedResolutionOfAResolvedAlert(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	f.eval(pass("a"))
	_, err := alertlife.ResolveChecked(t.Context(), f.s, f.action("a"), f.resolveRun(), finds(pass("a")), 3)
	require.ErrorIs(t, err, alertlife.ErrInvalidTransition)
	assert.Len(t, capturesOf(t, f.s, f.rule), 2)
}

// Someone else closes the alert, or acts on it, while the check reads the
// sources: a request that sent the version it read learns that it moved.
func TestACheckedResolutionOfAnAlertThatMoves(t *testing.T) {
	for name, tc := range map[string]struct {
		ifMatch controlstate.Version
		move    func(f *fixture)
	}{
		"closed, no version sent": {controlstate.Absent, func(f *fixture) { f.eval(pass("a")) }},
		"closed":                  {1, func(f *fixture) { f.eval(pass("a")) }},
		"acknowledged":            {1, func(f *fixture) { _, _ = alertlife.Ack(t.Context(), f.s, f.action("a")) }},
		"accepted, no version sent": {controlstate.Absent, func(f *fixture) {
			expires := f.clock.Add(24 * time.Hour)
			_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &expires})
			require.NoError(t, err)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.eval(fail("a", "-1"))
			act := f.action("a")
			act.IfMatch = tc.ifMatch
			moved := false
			_, err := alertlife.ResolveChecked(t.Context(), f.s, act, f.resolveRun(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
				if !moved {
					moved = true
					tc.move(f)
				}
				return []alertlife.Outcome{pass("a")}, nil
			}, 3)
			require.ErrorIs(t, err, controlstate.ErrConflict)
			assert.NotEqual(t, alertlife.ResolutionManual, f.alert("a").Fields[alertlife.FieldResolution])
		})
	}
}

// The marker of a manual evaluation lands with its capture, which its replay
// reads: one cut short has none, so the same request runs again.
func TestTheMarkerOfAnEvaluationComesWithItsCapture(t *testing.T) {
	f := newFixture(t)
	bs := &batchStore{Store: f.s}
	stopped := errors.New("stopped")
	bs.before = func(n int) error {
		if n == 3 {
			return stopped
		}
		return nil
	}
	in := controlstate.NewClaimIntent("idem:1", nil)
	ctx := controlstate.WithClaimIntent(t.Context(), in)
	_, err := alertlife.Evaluate(ctx, controlstate.Claiming(bs), f.batched("eval-1", 2), finds(failing(6)...), 3)
	require.ErrorIs(t, err, stopped)
	_, found, err := f.s.LookupClaim(t.Context(), "idem:1")
	require.NoError(t, err)
	assert.False(t, found)

	bs.before = nil
	in = controlstate.NewClaimIntent("idem:1", nil)
	sum, err := controlstatetest.Evaluate(controlstate.WithClaimIntent(t.Context(), in), controlstate.Claiming(bs), f.batched("eval-2", 1), finds(failing(6)...), 3)
	require.NoError(t, err)
	held, found, err := f.s.LookupClaim(t.Context(), "idem:1")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Less(t, held.Seq, sum.CaptureSeq)
	assert.NotNil(t, bs.uows[len(bs.uows)-1].Claim)
	assert.Nil(t, bs.uows[len(bs.uows)-2].Claim)
}
