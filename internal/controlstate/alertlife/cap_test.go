package alertlife_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
)

// evalWith runs an evaluation with small bounds.
func (f *fixture) evalWith(maxTransitions, maxOccurrences int, outcomes ...alertlife.Outcome) alertlife.Summary {
	f.t.Helper()
	run := f.run()
	run.MaxTransitions, run.MaxOccurrences = maxTransitions, maxOccurrences
	sum, err := alertlife.Evaluate(f.t.Context(), f.s, run, func(context.Context) ([]alertlife.Outcome, error) {
		return outcomes, nil
	}, 3)
	require.NoError(f.t, err)
	return sum
}

func failing(n int) []alertlife.Outcome {
	out := make([]alertlife.Outcome, n)
	for i := range out {
		out[i] = fail(fmt.Sprintf("fp-%02d", i), "-1")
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
		require.Equal(t, alertlife.StatusOpen, f.alert(fmt.Sprintf("fp-%02d", i)).Fields[alertlife.FieldStatus])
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

	// More alert writes than the cap still cap the plan, all or nothing.
	sum = f.evalWith(3, 3, failing(1)...)
	assert.True(t, sum.Capped, "four not_reported resolutions exceed the cap of 3")
	assert.Equal(t, alertlife.StatusOpen, f.alert("fp-04").Fields[alertlife.FieldStatus])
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
		assert.Equal(t, int64(2), occ(fmt.Sprintf("fp-%02d", i)), "fp-%02d: the open, then one of two runs", i)
	}
}
