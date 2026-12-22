package alertlife_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
)

// seen fails fp with an evidence of its own.
func seen(fp, amount, evidence string) alertlife.Outcome {
	o := fail(fp, amount)
	o.Extra = map[string]string{alertlife.FieldEvidence: evidence}
	return o
}

// A failure that reports what the last occurrence did records nothing: no
// occurrence, so no event. Any change of evidence or amount records one.
func TestAnUnchangedFailureRecordsNothing(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-50", `{"balance":"-50"}`))

	sum := f.eval(seen("a", "-50", `{"balance":"-50"}`))
	assert.Equal(t, 1, sum.Unchanged)
	assert.Zero(t, sum.Occurred)
	assert.Zero(t, sum.Transitions, "no occurrence, so no event")
	assert.Equal(t, int64(1), f.alert("a").Balances[alertlife.AssetOcc])
	assert.Equal(t, "1", captures(t, f)[1]["occurrencesUnchanged"])

	sum = f.eval(seen("a", "-50", `{"balance":"-50","network":"visa"}`))
	assert.Equal(t, 1, sum.Occurred, "the evidence moved")
	sum = f.eval(seen("a", "-60", `{"balance":"-50","network":"visa"}`))
	assert.Equal(t, 1, sum.Occurred, "the amount moved")
	sum = f.eval(seen("a", "-60", `{"balance":"-50","network":"visa"}`))
	assert.Equal(t, 1, sum.Unchanged, "compared with the last occurrence, not the opening")
	assert.Equal(t, int64(3), f.alert("a").Balances[alertlife.AssetOcc])

	// A failure with no evidence cannot be compared: it records an occurrence.
	f.eval(fail("b", "-1"))
	assert.Equal(t, 1, f.eval(fail("b", "-1")).Occurred)
}

// An alert with many large fields keeps a summary of its evidence. The same
// failure again is still recognized, and records nothing.
func TestAnUnchangedFailureOnSummarizedEvidence(t *testing.T) {
	f := newFixture(t)
	big := func(n int) alertlife.Outcome {
		o := seen("a", "-50", fmt.Sprintf(`{"n":%d,"rows":%q}`, n, strings.Repeat("x", 3000)))
		o.Extra["a"], o.Extra["b"], o.Extra["c"] = strings.Repeat("a", 4000), strings.Repeat("b", 4000), strings.Repeat("c", 4000)
		return o
	}
	f.eval(big(1))
	require.Contains(t, f.alert("a").Fields[alertlife.FieldEvidence], "evidenceDigest")
	assert.Equal(t, 1, f.eval(big(1)).Unchanged)
	assert.Equal(t, 1, f.eval(big(2)).Occurred, "the digest tells two summaries apart")
	assert.Equal(t, 1, f.eval(big(2)).Unchanged)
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
	assert.Equal(t, 1, sum.Kept)
	assert.Equal(t, 1, sum.Unchanged)
	assert.Equal(t, alertlife.StatusAccepted, f.alert("a").Fields[alertlife.FieldStatus])
	assert.Equal(t, int64(1), f.alert("a").Balances[alertlife.AssetOcc])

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
	sum, err := alertlife.Evaluate(t.Context(), f.s, f.run(), func(_ context.Context, _ controlstate.Entry, a []string) ([]alertlife.Outcome, error) {
		active = a
		return []alertlife.Outcome{fail("a", "-2"), fail("c", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, []string{"b", "c"}, active, "sorted, resolved ones left out")
	assert.Equal(t, 1, sum.Reopened, "a was resolved: it reopens, it does not open twice")
	assert.Zero(t, sum.Opened)
	assert.Equal(t, 1, sum.Resolved, "b")
	assert.Equal(t, alertlife.ReasonFailedAgain, f.alert("a").Fields[alertlife.FieldReopenReason])
	assert.Equal(t, int64(2), f.alert("a").Balances[alertlife.AssetOcc])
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
