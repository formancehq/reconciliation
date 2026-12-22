package alertlife_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// evalWith runs an evaluation with small bounds.
func (f *fixture) evalWith(maxTransitions, maxOccurrences int, outcomes ...alertlife.Outcome) alertlife.Summary {
	f.t.Helper()
	run := f.run()
	run.MaxTransitions, run.MaxOccurrences = maxTransitions, maxOccurrences
	sum, err := alertlife.Evaluate(f.t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		return outcomes, nil
	}, 3)
	require.NoError(f.t, err)
	return sum
}

func failing(n int) []alertlife.Outcome {
	out := make([]alertlife.Outcome, n)
	for i := range out {
		out[i] = fail(fmt.Sprintf("fp-%04d", i), "-1")
	}
	return out
}

// A period with more open alerts than the cap used to stay capped for good:
// every run counted an occurrence per alert, so nothing opened or resolved in
// it again. Occurrences no longer count towards the cap.
func TestABusyPeriodIsNotFrozenByTheCap(t *testing.T) {
	f := newFixture(t)
	// Five alerts open in two runs that each fit the cap of 3.
	f.evalWith(3, 3, failing(3)...)
	f.evalWith(3, 3, failing(5)...)
	for i := range 5 {
		require.Equal(t, alertlife.StatusOpen, f.alert(fmt.Sprintf("fp-%04d", i)).Fields[alertlife.FieldStatus])
	}

	// All five fail again, and one new failure: one write, five occurrences.
	sum := f.evalWith(3, 3, append(failing(5), fail("new", "-2"))...)
	assert.False(t, sum.Capped, "occurrences do not count towards the cap")
	assert.Equal(t, 1, sum.Opened)
	assert.Equal(t, 5, sum.Occurred)
	assert.Equal(t, 2, sum.Skipped, "past MaxOccurrences, occurrences wait")
	assert.Equal(t, alertlife.StatusOpen, f.alert("new").Fields[alertlife.FieldStatus])

	// A pass still resolves.
	sum = f.evalWith(3, 3, append(failing(5), pass("new"))...)
	assert.False(t, sum.Capped)
	assert.Equal(t, 1, sum.Resolved)
	assert.Equal(t, alertlife.StatusResolved, f.alert("new").Fields[alertlife.FieldStatus])

	// Resolutions past the cap wait for the next run instead of capping it.
	sum = f.evalWith(3, 3, failing(1)...)
	assert.False(t, sum.Capped, "resolutions never cap the plan")
	assert.Equal(t, 3, sum.Resolved)
	assert.Equal(t, 1, sum.Deferred)
	assert.Equal(t, alertlife.StatusOpen, f.alert("fp-0004").Fields[alertlife.FieldStatus], "the last one waits")
	sum = f.evalWith(3, 3, failing(1)...)
	assert.Equal(t, 1, sum.Resolved)
	assert.Zero(t, sum.Deferred)
	assert.Equal(t, alertlife.StatusResolved, f.alert("fp-0004").Fields[alertlife.FieldStatus])
}

// Opens and reopens past the cap still cap the plan, all or nothing, and the
// resolutions of that run wait too.
func TestOpensPastTheCapMoveNothing(t *testing.T) {
	f := newFixture(t)
	f.evalWith(3, 3, failing(2)...)
	sum := f.evalWith(3, 3, fail("a", "-1"), fail("b", "-1"), fail("c", "-1"), fail("d", "-1"))
	assert.True(t, sum.Capped)
	assert.Zero(t, sum.Opened)
	assert.Zero(t, sum.Resolved)
	assert.False(t, f.alert("a").Exists())
	assert.Equal(t, alertlife.StatusOpen, f.alert("fp-0000").Fields[alertlife.FieldStatus])
}

// A thousand resolutions drain over the runs that follow: the rule is never
// blocked, whatever the backlog.
func TestALargeBacklogDrainsOverSeveralRuns(t *testing.T) {
	f := newFixture(t)
	for n := 150; n < 1150; n += 150 {
		f.evalWith(200, 0, failing(min(n, 1000))...)
	}
	require.Len(t, f.openAlerts(), 1000)
	runs := 0
	for len(f.openAlerts()) > 0 {
		sum := f.evalWith(200, 200)
		require.False(t, sum.Capped)
		require.LessOrEqual(t, sum.Resolved, 200)
		runs++
		require.Less(t, runs, 10)
	}
	assert.Equal(t, 5, runs)
}

func (f *fixture) openAlerts() []string {
	f.t.Helper()
	found, err := f.s.List(f.t.Context(), rulelife.KindAlert, map[string]string{alertlife.FieldRule: f.rule, alertlife.FieldPeriod: period, alertlife.FieldStatus: alertlife.StatusOpen})
	require.NoError(f.t, err)
	out := make([]string, 0, len(found))
	for _, e := range found {
		out = append(out, e.Fields[alertlife.FieldFingerprint])
	}
	return out
}

// The occurrences past the bound go to the alerts seen longest ago, so each
// alert is counted in turn.
func TestSkippedOccurrencesRotate(t *testing.T) {
	f := newFixture(t)
	f.evalWith(10, 10, failing(4)...)
	occ := func(fp string) int64 { return f.alert(fp).Balances[alertlife.AssetOcc] }
	for range 2 {
		f.evalWith(10, 2, failing(4)...)
	}
	for i := range 4 {
		assert.Equal(t, int64(2), occ(fmt.Sprintf("fp-%04d", i)), "fp-%04d: the open, then one of two runs", i)
	}
}
