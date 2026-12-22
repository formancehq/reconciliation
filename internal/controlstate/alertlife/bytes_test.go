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
)

// failingWithEvidence fails n fingerprints, each with about size bytes of
// evidence.
func failingWithEvidence(n, size int) []alertlife.Outcome {
	out := failing(n)
	ev := `{"residual":"-1","rows":"` + strings.Repeat("x", size) + `"}`
	for i := range out {
		out[i].Extra = map[string]string{alertlife.FieldEvidence: ev}
	}
	return out
}

// plan plans an evaluation of the fixture's rule with a byte budget, without
// committing it.
func (f *fixture) plan(maxBytes int, outcomes ...alertlife.Outcome) (controlstate.UnitOfWork, alertlife.Summary) {
	f.t.Helper()
	run := f.run()
	run.MaxBytes = maxBytes
	st, err := alertlife.Load(f.t.Context(), f.s, alertlife.Run{RuleID: f.rule, Period: period})
	require.NoError(f.t, err)
	uow, sum, err := alertlife.Plan(run, st, outcomes, nil)
	require.NoError(f.t, err)
	return uow, sum
}

// An evaluation commits as one batch, and the Ledger refuses a batch above
// its metadata limit per command. Occurrences past the byte budget wait for a
// later run, as they do past MaxWrites, instead of the whole batch being
// refused on every run.
func TestOccurrencesPastTheByteBudgetWait(t *testing.T) {
	f := newFixture(t)
	f.eval(failingWithEvidence(40, 100)...)

	const budget = 112 << 10 // about 56 KiB for the data alerts
	uow, sum := f.plan(budget, failingWithEvidence(40, 2000)...)
	require.NoError(t, sum.Failure, "occurrences never fail the evaluation")
	assert.Equal(t, 40, sum.Occurred)
	assert.Positive(t, sum.Deferred, "past the budget, occurrences wait")
	assert.Less(t, sum.Deferred, 40, "the budget still records some")
	assert.Len(t, uow.Put, 1+40-sum.Deferred, "the sequence, then the occurrences")
	assert.LessOrEqual(t, uow.Bytes(), budget)
	assert.Equal(t, fmt.Sprint(sum.Deferred), uow.Put[0].Record.Fields["changesDeferred"])

	// The deferred alerts are counted in turn by the next runs.
	run := f.run()
	run.MaxBytes = budget
	for k := range 3 {
		// The evidence moves on every run: an unchanged one records nothing.
		_, err := alertlife.Evaluate(t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
			return failingWithEvidence(40, 2001+k), nil
		}, 3)
		require.NoError(t, err)
		run = f.run()
		run.MaxBytes = budget
	}
	for i := range 40 {
		assert.GreaterOrEqual(t, occurrences(f.alert(fmt.Sprintf("fp-%04d", i))), int64(2), "fp-%04d was counted", i)
	}
}

// Opens past the byte budget fail the evaluation, all or nothing, as they do
// past MaxWrites: the capture and evaluation.failed still commit.
func TestOpensPastTheByteBudgetFail(t *testing.T) {
	f := newFixture(t)
	const budget = 96 << 10
	uow, sum := f.plan(budget, failingWithEvidence(40, 3000)...)
	require.ErrorIs(t, sum.Failure, alertlife.ErrTooManyAlerts)
	assert.Zero(t, sum.Opened)
	assert.LessOrEqual(t, uow.Bytes(), budget)
	require.Len(t, uow.Put, 2, "the sequence with its capture, then evaluation.failed")
	assert.Equal(t, alertlife.MetaKey(f.rule), uow.Put[1].Key)
	assert.Regexp(t, `^too many alerts to open: 40 of them take \d+ KiB, the maximum is 40 KiB per evaluation$`, uow.Put[1].Fields[alertlife.FieldError])

	// Under the default budget the same plan fits.
	uow, sum = f.plan(0, failingWithEvidence(40, 3000)...)
	require.NoError(t, sum.Failure)
	assert.Equal(t, 40, sum.Opened)
	assert.LessOrEqual(t, uow.Bytes(), controlstate.MaxUnitBytes)
}
