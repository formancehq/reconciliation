package alertlife_test

import (
	"context"
	"fmt"
	"strconv"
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
// later run, as they do past MaxOccurrences, instead of the whole batch being
// refused on every run.
func TestOccurrencesPastTheByteBudgetWait(t *testing.T) {
	f := newFixture(t)
	f.eval(failingWithEvidence(40, 100)...)

	const budget = 112 << 10 // about 56 KiB for the data alerts
	uow, sum := f.plan(budget, failingWithEvidence(40, 2000)...)
	assert.False(t, sum.Capped, "occurrences never cap the plan")
	assert.Equal(t, 40, sum.Occurred)
	assert.Positive(t, sum.Skipped, "past the budget, occurrences wait")
	assert.Less(t, sum.Skipped, 40, "the budget still records some")
	assert.Len(t, uow.Put, 1+40-sum.Skipped, "the sequence, then the occurrences")
	assert.LessOrEqual(t, uow.Bytes(), budget)
	assert.Equal(t, fmt.Sprint(sum.Skipped), uow.Put[0].Record.Fields["occurrencesSkipped"])

	// The skipped alerts are counted in turn by the next runs.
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

// Alert writes past the byte budget cap the plan, all or nothing, as they do
// past MaxTransitions: the capture and alert.cap still commit.
func TestWritesPastTheByteBudgetCap(t *testing.T) {
	f := newFixture(t)
	const budget = 96 << 10
	uow, sum := f.plan(budget, failingWithEvidence(40, 3000)...)
	assert.True(t, sum.Capped)
	assert.Zero(t, sum.Opened)
	assert.LessOrEqual(t, uow.Bytes(), budget)
	var capAlert *controlstate.Write
	for i, w := range uow.Put {
		if w.Key == alertlife.AlertKey(f.rule, alertlife.MetaPeriod, alertlife.MetaCap) {
			capAlert = &uow.Put[i]
		}
	}
	require.NotNil(t, capAlert, "alert.cap opens")
	planned, err := strconv.Atoi(capAlert.Fields[alertlife.CapPlannedBytes])
	require.NoError(t, err)
	limit, err := strconv.Atoi(capAlert.Fields[alertlife.CapMaxBytes])
	require.NoError(t, err)
	assert.Greater(t, planned, limit, "the alert shows the bound that was passed")
	assert.Less(t, limit, budget, "less what the capture and the meta-alerts keep")

	// Under the default budget the same plan fits.
	uow, sum = f.plan(0, failingWithEvidence(40, 3000)...)
	assert.False(t, sum.Capped)
	assert.Equal(t, 40, sum.Opened)
	assert.LessOrEqual(t, uow.Bytes(), controlstate.MaxUnitBytes)
}
