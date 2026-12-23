package alertlife_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/controlstatetest"
)

// seen fails fp with an evidence of its own.
func seen(fp, amount, evidence string) alertlife.Outcome {
	o := fail(fp, amount)
	o.Extra = map[string]string{alertlife.FieldEvidence: evidence}
	return o
}

// A failure that finds the gap the alert holds records nothing on it: no
// occurrence, so no event, even when the balances behind the gap moved. The
// capture keeps what each run found.
func TestAnUnchangedFailureRecordsNothing(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-50", `{"left":"100","right":"150"}`))

	sum := f.eval(seen("a", "-50", `{"left":"1100","right":"1150"}`))
	assert.Equal(t, 1, sum.Unchanged)
	assert.Zero(t, sum.Occurred)
	assert.Zero(t, sum.Transitions, "no occurrence, so no event")
	assert.Equal(t, int64(1), occurrences(f.alert("a")))
	last := captures(t, f)[1]
	assert.Equal(t, "1", last["occurrencesUnchanged"])
	assert.Contains(t, last[alertlife.FieldEvidence], `"left":"1100"`, "the capture has the balances of its run")

	sum = f.eval(seen("a", "-60", `{"left":"1100","right":"1160"}`))
	assert.Equal(t, 1, sum.Occurred, "the gap moved")
	sum = f.eval(seen("a", "-60", `{"left":"1200","right":"1260"}`))
	assert.Equal(t, 1, sum.Unchanged, "compared with the last occurrence, not the opening")
	assert.Equal(t, int64(2), occurrences(f.alert("a")))

	other := seen("a", "-60", `{"left":"1200","right":"1260"}`)
	other.Extra[alertlife.FieldCheck] = "another rule"
	assert.Equal(t, 1, f.eval(other).Occurred, "the rule checks something else")
}

// A failure without a gap says what it found in its place: a repeat is a
// change when that changed, whatever its evidence.
func TestAFailureWithoutAGapComparesItsFinding(t *testing.T) {
	f := newFixture(t)
	found := func(finding, evidence string) alertlife.Outcome {
		o := seen("a", "", evidence)
		o.Extra[alertlife.FieldFinding] = finding
		return o
	}
	f.eval(found("2 accounts above", `{"accountsRead":10}`))
	assert.Equal(t, 1, f.eval(found("2 accounts above", `{"accountsRead":11}`)).Unchanged)
	assert.Equal(t, 1, f.eval(found("3 accounts above", `{"accountsRead":11}`)).Occurred)
	assert.Equal(t, 1, f.eval(seen("a", "-5", `{}`)).Occurred, "a gap in place of a finding")
	assert.NotContains(t, f.alert("a").Fields, alertlife.FieldFinding, "the finding of a former failure is gone")
	assert.Equal(t, 1, f.eval(seen("a", "-5", `{}`)).Unchanged)
}

// The same failure to evaluate, run after run, is one alert that opened once.
// Every run still leaves its capture, with the error.
func TestTheSameEvaluationFailureRecordsNothing(t *testing.T) {
	f := newFixture(t)
	down := func(reason, stage string) controlstatetest.Summary {
		sum, err := controlstatetest.Evaluate(t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
			return nil, &alertlife.StageError{Stage: stage, Err: errors.New(reason)}
		}, 3)
		require.NoError(t, err)
		return sum
	}
	meta := func() controlstate.Entry { return f.metaAlert(alertlife.MetaEvaluationFailed) }

	down("the ledger is unavailable", alertlife.StageRead)
	opened := meta().Version
	for range 3 {
		sum := down("the ledger is unavailable", alertlife.StageRead)
		assert.Zero(t, sum.Transitions)
		assert.Equal(t, 1, sum.Unchanged)
	}
	assert.Equal(t, opened, meta().Version)
	assert.Equal(t, int64(1), occurrences(meta()))
	runs := captures(t, f)
	require.Len(t, runs, 4, "every run has its capture")
	assert.Equal(t, "the ledger is unavailable", runs[3][alertlife.FieldError])

	assert.Equal(t, 1, down("the query is refused", alertlife.StageRead).Transitions, "another error")
	assert.Equal(t, 1, down("the query is refused", alertlife.StageEvaluate).Transitions, "another stage")
	assert.Equal(t, int64(3), occurrences(meta()))
}

// An acknowledged and an accepted alert follow the same rule; the acceptance
// window still holds.
func TestAnUnchangedFailureOnAnAcceptedAlert(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-50", `{"balance":"-50"}`))
	expires := f.clock.Add(24 * time.Hour)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &expires})
	require.NoError(t, err)

	sum := f.eval(seen("a", "-50", `{"balance":"-50"}`))
	assert.Equal(t, 1, sum.Unchanged)
	assert.Equal(t, alertlife.StatusAccepted, f.alert("a").Fields[alertlife.FieldStatus])
	assert.Equal(t, int64(1), occurrences(f.alert("a")))

	sum = f.eval(seen("a", "-70", `{"balance":"-70"}`))
	assert.Equal(t, 1, sum.Reopened, "a larger gap still ends the acceptance")
}

// An evaluation reads only the active alerts, and gives their fingerprints to
// the template. A resolved alert that fails again is read then, and reopens.
func TestAnEvaluationReadsTheActiveAlertsOnly(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"), fail("b", "-1"), fail("c", "-1"))
	f.eval(fail("b", "-1"), fail("c", "-1")) // a resolves

	var active []string
	sum, err := controlstatetest.Evaluate(t.Context(), f.s, f.run(), func(_ context.Context, _ controlstate.Entry, a []string) ([]alertlife.Outcome, error) {
		active = a
		return []alertlife.Outcome{fail("a", "-2"), fail("c", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, []string{"b", "c"}, active, "sorted, resolved ones left out")
	assert.Equal(t, 1, sum.Reopened, "a was resolved: it reopens, it does not open twice")
	assert.Zero(t, sum.Opened)
	assert.Equal(t, 1, sum.Resolved, "b")
	assert.Equal(t, alertlife.ReasonFailedAgain, f.alert("a").Fields[alertlife.FieldReopenReason])
	assert.Equal(t, int64(2), occurrences(f.alert("a")))
}

// A run may give the capture an evidence of its own, of a fixed size, in place
// of the evidence of every outcome.
func TestARunGivesTheCaptureItsEvidence(t *testing.T) {
	f := newFixture(t)
	run := f.run()
	run.Capture = map[string]string{alertlife.FieldEvidence: `{"accountsAbove":2}`}
	_, err := alertlife.Evaluate(t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{seen("a", "-1", `{"account":"x"}`), seen("b", "-1", `{"account":"y"}`)}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, `{"accountsAbove":2}`, captures(t, f)[0][alertlife.FieldEvidence])
}
