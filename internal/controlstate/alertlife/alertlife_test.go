package alertlife_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/controlstatetest"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

const period = "2026-11"

var t0 = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

type fixture struct {
	t     *testing.T
	s     *memstate.Store
	rule  string
	clock time.Time
	reads int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, s: memstate.New(), rule: uuid.NewString(), clock: t0}
	_, err := rulelife.Create(t.Context(), f.s, f.rule, map[string]string{"template": "balance_bounds"}, nil)
	require.NoError(t, err)
	return f
}

func (f *fixture) run() alertlife.Run {
	f.clock = f.clock.Add(5 * time.Minute)
	return alertlife.Run{RuleID: f.rule, Period: period, At: f.clock, Trigger: "manual"}
}

// eval runs an on-demand evaluation that finds outcomes.
func (f *fixture) eval(outcomes ...alertlife.Outcome) controlstatetest.Summary {
	f.t.Helper()
	sum, err := controlstatetest.Evaluate(f.t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		f.reads++
		return outcomes, nil
	}, 3)
	require.NoError(f.t, err)
	require.NotZero(f.t, sum.CaptureSeq, "the receipt names the capture")
	assert.Equal(f.t, period, sum.Period)
	assert.Equal(f.t, f.clock, sum.At)
	sum.CaptureSeq, sum.Period, sum.At = 0, "", time.Time{} // positions are checked by the contract suite
	return sum
}

func (f *fixture) alert(fp string) controlstate.Entry {
	f.t.Helper()
	k := alertlife.AlertKey(f.rule, period, fp)
	snap, err := f.s.Load(f.t.Context(), k)
	require.NoError(f.t, err)
	return snap.Get(k)
}

func (f *fixture) action(fp string) alertlife.Action {
	f.clock = f.clock.Add(time.Minute)
	return alertlife.Action{Key: alertlife.AlertKey(f.rule, period, fp), Actor: "ops@acme", Note: "checked", At: f.clock}
}

func fail(fp, amount string) alertlife.Outcome {
	return alertlife.Outcome{Fingerprint: fp, Amount: amount}
}
func pass(fp string) alertlife.Outcome { return alertlife.Outcome{Fingerprint: fp, Passed: true} }

func TestOpenOccurAndAutoResolve(t *testing.T) {
	f := newFixture(t)
	sum := f.eval(fail("usd", "-50"), pass("eur"))
	assert.Equal(t, controlstatetest.Summary{Verdict: "fail", Opened: 1, Transitions: 1, Notable: true}, sum)
	a := f.alert("usd")
	assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, map[string]int64{"OPEN": 1}, a.Balances)
	assert.Equal(t, int64(1), occurrences(a))
	assert.False(t, f.alert("eur").Exists(), "a pass opens nothing")

	sum = f.eval(fail("usd", "-70"))
	assert.Equal(t, 1, sum.Occurred)
	a = f.alert("usd")
	assert.Equal(t, controlstate.Version(2), a.Version, "an occurrence takes a version")
	assert.Equal(t, int64(2), occurrences(a))
	assert.Equal(t, "-70", a.Fields[alertlife.FieldAmount])

	sum = f.eval(pass("usd"))
	assert.Equal(t, controlstatetest.Summary{Verdict: "pass", Resolved: 1, Transitions: 1, Notable: true}, sum)
	a = f.alert("usd")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ResolutionAuto, a.Fields[alertlife.FieldResolution])
	assert.Empty(t, a.Balances, "the unit went back, occurrences stay")
	assert.Equal(t, int64(2), occurrences(a))
}

func TestAFingerprintNoLongerReportedResolves(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"), fail("b", "-2"))
	sum := f.eval(fail("a", "-1"))
	assert.Equal(t, 1, sum.Resolved)
	assert.Equal(t, alertlife.StatusResolved, f.alert("b").Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ResolutionNotReported, f.alert("b").Fields[alertlife.FieldResolution], "not a pass: the gap left the result")
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}

func TestOtherPeriodsNeverMove(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	next := f.run()
	next.Period = "2026-12"
	_, err := alertlife.Evaluate(t.Context(), f.s, next, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) { return nil, nil }, 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus], "November's alert is not resolved by December's run")
}

func TestAResolvedAlertReopensOnTheNextFailure(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	_, err := alertlife.Resolve(t.Context(), f.s, f.action("a"))
	require.NoError(t, err)
	sum := f.eval(fail("a", "-1"))
	assert.Equal(t, 1, sum.Reopened)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ReasonFailedAgain, a.Fields[alertlife.FieldReopenReason])
	assert.Empty(t, a.Fields[alertlife.FieldResolution], "the previous resolution goes")
	assert.Equal(t, map[string]int64{"OPEN": 1}, a.Balances)
	assert.Equal(t, int64(2), occurrences(a))
}

// The third race the 2026-10-07 review reproduced: an accepted alert must not
// reopen on the next failing run that reports the same amount.
func TestAcceptanceWindow(t *testing.T) {
	expires := func(f *fixture, d time.Duration) *time.Time { e := f.clock.Add(d); return &e }

	t.Run("same amount stays accepted", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: expires(f, 24*time.Hour)})
		require.NoError(t, err)
		sum := f.eval(fail("a", "-50"))
		assert.Equal(t, 1, sum.Kept)
		a := f.alert("a")
		assert.Equal(t, alertlife.StatusAccepted, a.Fields[alertlife.FieldStatus])
		assert.Equal(t, map[string]int64{"ACCEPTED": 1}, a.Balances)
		assert.Equal(t, int64(2), occurrences(a))
	})
	t.Run("another amount reopens", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: expires(f, 24*time.Hour)})
		require.NoError(t, err)
		f.eval(fail("a", "-80"))
		a := f.alert("a")
		assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
		assert.Equal(t, alertlife.ReasonAmountChanged, a.Fields[alertlife.FieldReopenReason])
		assert.Equal(t, map[string]int64{"OPEN": 1}, a.Balances, "the ACCEPTED unit went back")
		assert.Equal(t, int64(2), occurrences(a))
	})
	t.Run("the opposite sign reopens", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: expires(f, 24*time.Hour)})
		require.NoError(t, err)
		f.eval(fail("a", "50"))
		assert.Equal(t, alertlife.ReasonAmountChanged, f.alert("a").Fields[alertlife.FieldReopenReason])
	})
	t.Run("expiry reopens", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: expires(f, 2*time.Minute)})
		require.NoError(t, err)
		f.eval(fail("a", "-50")) // five minutes later
		assert.Equal(t, alertlife.ReasonAcceptanceExpiry, f.alert("a").Fields[alertlife.FieldReopenReason])
	})
	t.Run("the amount accepted is the latest one", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		f.eval(fail("a", "-60"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: expires(f, 24*time.Hour)})
		require.NoError(t, err)
		assert.Equal(t, "-60", f.alert("a").Fields[alertlife.FieldAcceptedAmount])
		assert.Equal(t, 1, f.eval(fail("a", "-60")).Kept)
	})
	t.Run("a pass resolves an accepted alert", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: expires(f, 24*time.Hour)})
		require.NoError(t, err)
		f.eval(pass("a"))
		a := f.alert("a")
		assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
		assert.Zero(t, a.Balances["ACCEPTED"])
	})
}

func TestActionsFollowTheLifecycle(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))

	_, err := alertlife.Ack(t.Context(), f.s, f.action("a"))
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"ACK": 1}, f.alert("a").Balances)
	assert.Equal(t, int64(1), occurrences(f.alert("a")))
	_, err = alertlife.Ack(t.Context(), f.s, f.action("a"))
	require.ErrorIs(t, err, alertlife.ErrInvalidTransition, "already acknowledged")

	f.eval(fail("a", "-1"))
	assert.Equal(t, alertlife.StatusAck, f.alert("a").Fields[alertlife.FieldStatus], "an occurrence keeps the acknowledgement")

	_, err = alertlife.Resolve(t.Context(), f.s, f.action("a"))
	require.NoError(t, err)
	for name, act := range map[string]func() error{
		"ack":     func() error { _, err := alertlife.Ack(t.Context(), f.s, f.action("a")); return err },
		"resolve": func() error { _, err := alertlife.Resolve(t.Context(), f.s, f.action("a")); return err },
		"accept": func() error {
			_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: false, ExpiresAt: nil})
			return err
		},
	} {
		require.ErrorIs(t, act(), alertlife.ErrInvalidTransition, name+" on a resolved alert")
	}
	_, err = alertlife.Ack(t.Context(), f.s, f.action("missing"))
	require.ErrorIs(t, err, alertlife.ErrNotFound)
}

func TestIfMatch(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	read := f.alert("a")

	act := f.action("a")
	act.IfMatch = read.Version
	_, err := alertlife.Ack(t.Context(), f.s, act)
	require.NoError(t, err)

	act = f.action("a")
	act.IfMatch = read.Version
	_, err = alertlife.Resolve(t.Context(), f.s, act)
	require.ErrorIs(t, err, controlstate.ErrConflict, "the acknowledgement changed the version")
}

func TestAcceptValidatesExpiresAt(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	tooFar := f.clock.Add(alertlife.MaxAcceptance + time.Hour)
	past := f.clock.Add(-time.Hour)
	soon := f.clock.Add(time.Hour)
	for name, tc := range map[string]struct {
		continuous bool
		expires    *time.Time
	}{
		"continuous without expiresAt": {true, nil},
		"continuous beyond 90 days":    {true, &tooFar},
		"continuous in the past":       {true, &past},
		"periodic with expiresAt":      {false, &soon},
	} {
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: tc.continuous, ExpiresAt: tc.expires})
		require.ErrorIs(t, err, alertlife.ErrBadRequest, name)
		require.NotErrorIs(t, err, controlstate.ErrInvalid, name)
	}
	noNote := f.action("a")
	noNote.Note = ""
	_, err := alertlife.Accept(t.Context(), f.s, noNote, alertlife.AcceptOptions{Continuous: false, ExpiresAt: nil})
	require.ErrorIs(t, err, alertlife.ErrBadRequest)
	_, err = alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: false, ExpiresAt: nil})
	require.NoError(t, err, "a periodic acceptance ends with the period")
}

// Race: an acknowledgement lands while an evaluation reads the sources. The
// occurrence expects the alert's version, which the ack took, so the evaluation
// plans again, on what it read: both land and the alert stays acknowledged.
func TestAckDuringAnEvaluationKeepsBoth(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	f.reads = 0
	first := true
	_, err := alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		f.reads++
		if first {
			first = false
			_, ackErr := alertlife.Ack(t.Context(), f.s, f.action("a"))
			require.NoError(t, ackErr)
		}
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, f.reads, "the action on the alert does not make it read again")
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusAck, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, map[string]int64{"ACK": 1}, a.Balances)
	assert.Equal(t, int64(2), occurrences(a))
}

// Race: a person resolves an alert, without the check, while an evaluation
// that still finds it failing reads the sources. The
// occurrence expects the version it read, so the commit conflicts and the
// re-plan reopens the alert now.
func TestResolveDuringAFailingEvaluationReopens(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	first := true
	sum, err := controlstatetest.Evaluate(t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		if first {
			first = false
			_, resErr := alertlife.Resolve(t.Context(), f.s, f.action("a"))
			require.NoError(t, resErr)
		}
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Reopened)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ReasonFailedAgain, a.Fields[alertlife.FieldReopenReason])
	assert.Equal(t, map[string]int64{"OPEN": 1}, a.Balances)
	assert.Equal(t, int64(2), occurrences(a))
}

// An occurrence carries its own event ID, and the capture lists it under the
// ID its activity has.
func TestOccurrenceCarriesAnEventID(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	f.eval(fail("a", "-1"))
	page, _, err := f.s.Records(t.Context(), f.alert("a").Key, controlstate.RecordQuery{Kind: "activity"}, "", 1)
	require.NoError(t, err)
	event := page[0].Fields["event"]
	_, err = uuid.Parse(event)
	require.NoError(t, err)
	last := captures(t, f)[1]
	assert.Contains(t, last["transitions"], `"action":"alert.occurred"`)
	assert.Contains(t, last["transitions"], event)
}

// An occurrence also records an activity with its event ID, on the alert, so
// the event feed finds every occurrence, beyond the capture's bounded list.
func TestOccurrenceRecordsItsEvent(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	f.eval(fail("a", "-2"))
	a := f.alert("a")
	page, _, err := f.s.Records(t.Context(), a.Key, controlstate.RecordQuery{Kind: "activity"}, "", 10)
	require.NoError(t, err)
	require.Len(t, page, 2, "opened, then occurred")
	got := page[0].Fields
	assert.Equal(t, "alert.occurred", got["action"])
	assert.NotEmpty(t, got["event"])
	assert.Equal(t, alertlife.StatusOpen, got["fromStatus"])
	assert.Equal(t, alertlife.StatusOpen, got["toStatus"])
	assert.Equal(t, "1", got["fromVersion"])
	assert.Equal(t, controlstate.Version(2), a.Version)
	assert.Equal(t, "-2", got["amount"])
	assert.Equal(t, "alert.opened", page[1].Fields["action"])
}

// Race: a person accepts an alert while an evaluation that passes reads the
// sources. The auto-resolution planned on the open alert conflicts; the
// evaluation loads again and resolves the accepted alert, on what it read.
func TestAcceptDuringAPassingEvaluationReplans(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	f.reads = 0
	first := true
	sum, err := controlstatetest.Evaluate(t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		f.reads++
		if first {
			first = false
			exp := f.clock.Add(time.Hour)
			_, accErr := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &exp})
			require.NoError(t, accErr)
		}
		return []alertlife.Outcome{pass("a")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, f.reads, "the action on the alert does not make it read again")
	assert.Equal(t, 1, sum.Resolved)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Empty(t, a.Balances["ACCEPTED"]+a.Balances["OPEN"])
}

func TestEvaluationFailedMetaAlert(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	run := f.run()
	sum, err := controlstatetest.Evaluate(t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		return nil, errors.New("ledger unavailable")
	}, 3)
	require.NoError(t, err, "a failed read is the evaluation's verdict, not an error of Evaluate")
	assert.Equal(t, "error", sum.Verdict)
	assert.Zero(t, sum.Opened+sum.Occurred, "the summary counts data alerts, not evaluation.failed")
	meta := alertlife.MetaKey(f.rule)
	snap, err := f.s.Load(t.Context(), meta)
	require.NoError(t, err)
	assert.Equal(t, alertlife.StatusOpen, snap.Get(meta).Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus], "no data alert moves on an error")
	assert.Equal(t, int64(1), occurrences(f.alert("a")))

	_, seq := rulelife.Keys(f.rule)
	rs, _, err := f.s.Records(t.Context(), seq, controlstate.RecordQuery{}, "", 1)
	require.NoError(t, err)
	last := rs[0]
	assert.Equal(t, "capture", last.Kind)
	assert.Equal(t, "ledger unavailable", last.Fields["error"], "the capture records the error")

	f.eval(fail("a", "-1"))
	snap, err = f.s.Load(t.Context(), meta)
	require.NoError(t, err)
	assert.Equal(t, alertlife.StatusResolved, snap.Get(meta).Fields[alertlife.FieldStatus], "the next successful run resolves it")
}

// More alerts to open than the rule allows: the evaluation fails and says so,
// opens none, and keeps what it found. The next one that fits clears it.
func TestTooManyAlertsFailTheEvaluation(t *testing.T) {
	f := newFixture(t)
	run := f.run()
	run.MaxAlerts = func(controlstate.Entry) int { return 2 }
	three := []alertlife.Outcome{fail("a", "-1"), fail("b", "-1"), fail("c", "-1")}
	for i := range three {
		three[i].Extra = map[string]string{alertlife.FieldEvidence: `{"residual":"-1"}`}
	}
	sum, err := controlstatetest.Evaluate(t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) { return three, nil }, 3)
	require.NoError(t, err)
	require.ErrorContains(t, sum.Failure, alertlife.ErrTooManyAlerts.Error())
	assert.Equal(t, alertlife.VerdictError, sum.Verdict)
	assert.Zero(t, sum.Opened+sum.Occurred, "the summary counts data alerts, not evaluation.failed")
	assert.False(t, f.alert("a").Exists(), "no data alert moves")

	const message = "too many alerts to open: 3, the maximum is 2 per evaluation"
	meta := f.metaAlert(alertlife.MetaEvaluationFailed)
	assert.Equal(t, message, meta.Fields[alertlife.FieldError])
	assert.Equal(t, alertlife.StageCommit, meta.Fields[alertlife.FieldFailedStage])
	_, seq := rulelife.Keys(f.rule)
	recs, _, err := f.s.Records(t.Context(), seq, controlstate.RecordQuery{}, "", 1)
	require.NoError(t, err)
	assert.Equal(t, message, recs[0].Fields[alertlife.FieldError])
	assert.Contains(t, recs[0].Fields[alertlife.FieldEvidence], `"fingerprint":"c"`, "the capture keeps what was found")

	f.eval(fail("a", "-1"))
	assert.Equal(t, alertlife.StatusResolved, f.metaAlert(alertlife.MetaEvaluationFailed).Fields[alertlife.FieldStatus])
}

func TestARuleThatIsOffOrDeletedIsNotEvaluated(t *testing.T) {
	f := newFixture(t)
	_, err := controlstatetest.SetEnabled(t.Context(), f.s, f.rule, false, controlstate.Absent, f.clock.Format(time.RFC3339))
	require.NoError(t, err)
	_, err = alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		t.Fatal("the sources of a rule that is off are not read")
		return nil, nil
	}, 3)
	require.ErrorIs(t, err, rulelife.ErrDisabled)

	_, err = rulelife.Delete(t.Context(), f.s, nil, f.rule, controlstate.Absent, f.clock.Format(time.RFC3339), 3, nil)
	require.NoError(t, err)
	_, err = alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) { return nil, nil }, 3)
	require.ErrorIs(t, err, rulelife.ErrNotFound)
}

// A scheduled run: one capture for the tick, the
// tick recorded on the sequence, and the rule's state and flag kept.
func TestEvaluateTickCommitsTheScheduledCapture(t *testing.T) {
	f := newFixture(t)
	_, seq := rulelife.Keys(f.rule)
	run := f.run()
	run.Trigger, run.Tick = "scheduled", "2026-11-30T10:05:00Z"
	eval := func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}

	got, err := alertlife.EvaluateTick(t.Context(), f.s, run, eval, 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickCommitted, got)
	got, err = alertlife.EvaluateTick(t.Context(), f.s, run, eval, 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickAlreadyDone, got)

	snap, err := f.s.Load(t.Context(), seq)
	require.NoError(t, err)
	e := snap.Get(seq)
	assert.Equal(t, run.Tick, e.Fields[alertlife.FieldTick])
	assert.Equal(t, rulelife.StateActive, e.Fields[rulelife.FieldState], "the capture keeps the rule's state")
	assert.Equal(t, "true", e.Fields[rulelife.FieldEnabled])
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}

func TestPlanIsPure(t *testing.T) {
	rule := uuid.NewString()
	_, seqKey := rulelife.Keys(rule)
	seq := controlstate.Entry{Key: seqKey, Version: 4, Fields: map[string]string{rulelife.FieldState: rulelife.StateActive, rulelife.FieldEnabled: "true"}}
	n := 0
	run := alertlife.Run{RuleID: rule, Period: period, At: t0, NewEventID: func() string { n++; return fmt.Sprint("ev-", n) }}

	plan, err := alertlife.Plan(run, alertlife.State{Seq: seq}, []alertlife.Outcome{fail("a", "-1")}, nil)
	require.NoError(t, err)
	require.Len(t, plan.Batches, 1)
	uow := plan.Batches[0]
	assert.False(t, uow.Partial)
	assert.Equal(t, "alert.opened", plan.Transitions[0].Action)
	assert.NoError(t, uow.Validate())
	assert.Equal(t, seqKey, uow.Put[0].Key, "the capture claims the sequence")
	assert.Equal(t, seq.Version, uow.Put[0].Version)
	assert.Equal(t, "ev-1", uow.Put[1].Record.Fields["event"], "each transition carries its event ID")

	// Outcomes the planner cannot use are planned as an evaluation failure.
	plan, err = alertlife.Plan(run, alertlife.State{Seq: seq}, []alertlife.Outcome{fail("a", "-1"), pass("a")}, nil)
	require.NoError(t, err)
	assert.Equal(t, "error", plan.Capture["verdict"], "a fingerprint reported twice")
	plan, err = alertlife.Plan(run, alertlife.State{Seq: seq}, []alertlife.Outcome{fail("a", "1.5")}, nil)
	require.NoError(t, err)
	assert.Equal(t, "error", plan.Capture["verdict"], "amounts are integers in minor units")
	run.Period = alertlife.MetaPeriod
	_, err = alertlife.Plan(run, alertlife.State{Seq: seq}, nil, nil)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
}

func (f *fixture) checkedResolve(outcomes []alertlife.Outcome, evalErr error) (controlstate.Entry, error) {
	f.t.Helper()
	return alertlife.ResolveChecked(f.t.Context(), f.s, f.action("a"), f.resolveRun(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		f.reads++
		return outcomes, evalErr
	}, 3)
}

// resolveRun is the evaluation that checks a person's resolution.
func (f *fixture) resolveRun() alertlife.Run {
	run := f.run()
	run.Trigger = "resolve"
	return run
}

func captures(t *testing.T, f *fixture) []map[string]string {
	t.Helper()
	_, seq := rulelife.Keys(f.rule)
	rs, _, err := f.s.Records(t.Context(), seq, controlstate.RecordQuery{Kind: "capture"}, "", 1000)
	require.NoError(t, err)
	var out []map[string]string
	for _, r := range slices.Backward(rs) {
		out = append(out, r.Fields)
	}
	return out
}

// RFC 0022, decision of 2026-10-12: a resolution on a continuous rule runs an
// evaluation first, and is refused while the gap is still there.
func TestResolveCheckedRefusesAStillFailingAlert(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	before := f.alert("a")
	n := len(captures(t, f))

	_, err := f.checkedResolve([]alertlife.Outcome{fail("a", "-2")}, nil)
	require.ErrorIs(t, err, alertlife.ErrStillFailing)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, before.Version+1, a.Version, "the evaluation counts like any other")
	assert.Equal(t, "-2", a.Fields[alertlife.FieldAmount])
	cs := captures(t, f)
	require.Len(t, cs, n+1)
	assert.Equal(t, "resolve", cs[n]["trigger"], "the capture says why the resolution was refused")
}

func TestResolveCheckedResolvesByHandWithTheEvidence(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"), fail("b", "-1"))
	closed, err := f.checkedResolve([]alertlife.Outcome{pass("a"), fail("b", "-1")}, nil)
	require.NoError(t, err)
	a := f.alert("a")
	assert.Equal(t, a, closed, "the answer is the alert as the store keeps it")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ResolutionManual, a.Fields[alertlife.FieldResolution], "resolved by the person, not auto")
	assert.Equal(t, "ops@acme", a.Fields["resolvedBy"])
	assert.Equal(t, "checked", a.Fields["note"])
	cs := captures(t, f)
	assert.Equal(t, "resolve", cs[len(cs)-1]["trigger"], "the capture that checked it lands with the resolution")
	assert.Equal(t, alertlife.StatusOpen, f.alert("b").Fields[alertlife.FieldStatus], "the same run keeps the other alerts up to date")
}

func TestResolveCheckedNeedsAConclusiveEvaluation(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	_, err := f.checkedResolve(nil, errors.New("ledger unavailable"))
	require.ErrorIs(t, err, alertlife.ErrNotChecked)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
	cs := captures(t, f)
	assert.Equal(t, "ledger unavailable", cs[len(cs)-1]["error"], "the capture says why")

	act := f.action("a")
	act.IfMatch = f.alert("a").Version + 1
	_, err = alertlife.ResolveChecked(t.Context(), f.s, act, f.resolveRun(), finds(), 3)
	require.ErrorIs(t, err, controlstate.ErrConflict)
}

func TestResolveCheckedOnARuleThatIsOffSkipsTheCheck(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	_, err := controlstatetest.SetEnabled(t.Context(), f.s, f.rule, false, controlstate.Absent, f.clock.Format(time.RFC3339))
	require.NoError(t, err)
	f.reads = 0
	_, err = f.checkedResolve(nil, nil)
	require.NoError(t, err)
	assert.Zero(t, f.reads, "a rule that is off is not evaluated")
	assert.Equal(t, alertlife.ResolutionManual, f.alert("a").Fields[alertlife.FieldResolution])
}

func TestAcceptUpTo(t *testing.T) {
	accept := func(f *fixture, upTo bool) {
		t.Helper()
		exp := f.clock.Add(24 * time.Hour)
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &exp, UpTo: upTo})
		require.NoError(t, err)
	}
	for _, tc := range []struct {
		name   string
		upTo   bool
		amount string
		kept   bool
	}{
		{"exact: a smaller gap reopens", false, "-30", false},
		{"up to: a smaller gap stays accepted", true, "-30", true},
		{"up to: the same gap stays accepted", true, "-50", true},
		{"up to: a larger gap reopens", true, "-80", false},
		{"up to: the other side reopens", true, "30", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.eval(fail("a", "-50"))
			accept(f, tc.upTo)
			sum := f.eval(fail("a", tc.amount))
			if tc.kept {
				assert.Equal(t, 1, sum.Kept)
				assert.Equal(t, alertlife.StatusAccepted, f.alert("a").Fields[alertlife.FieldStatus])
				return
			}
			assert.Equal(t, 1, sum.Reopened)
			assert.Equal(t, alertlife.ReasonAmountChanged, f.alert("a").Fields[alertlife.FieldReopenReason])
		})
	}
}

// An acceptance must end at expiresAt even when no evaluation runs any more.
func TestExpireAcceptances(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"), fail("b", "-1"))
	soon, later := f.clock.Add(10*time.Minute), f.clock.Add(48*time.Hour)
	actA, actB := f.action("a"), f.action("b")
	_, err := alertlife.Accept(t.Context(), f.s, actA, alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)
	_, err = alertlife.Accept(t.Context(), f.s, actB, alertlife.AcceptOptions{Continuous: true, ExpiresAt: &later})
	require.NoError(t, err)

	now := f.clock.Add(time.Hour)
	assert.True(t, alertlife.AcceptanceExpired(f.alert("a"), now), "shown as expired before the sweep")
	assert.False(t, alertlife.AcceptanceExpired(f.alert("b"), now))

	n, err := alertlife.ExpireAcceptances(t.Context(), f.s, f.rule, now, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ReasonAcceptanceExpiry, a.Fields[alertlife.FieldReopenReason])
	assert.Equal(t, map[string]int64{"OPEN": 1}, a.Balances)
	assert.Equal(t, int64(1), occurrences(a))
	assert.Equal(t, alertlife.StatusAccepted, f.alert("b").Fields[alertlife.FieldStatus])

	n, err = alertlife.ExpireAcceptances(t.Context(), f.s, f.rule, now, 3)
	require.NoError(t, err)
	assert.Zero(t, n, "a second sweep finds nothing")
}

// An up-to acceptance can carry its own ceiling: an explicit limit or a
// margin on the amount accepted. Both become one integer at acceptance time.
func TestAcceptCeiling(t *testing.T) {
	accept := func(t *testing.T, f *fixture, opts alertlife.AcceptOptions) error {
		t.Helper()
		exp := f.clock.Add(24 * time.Hour)
		opts.Continuous, opts.ExpiresAt = true, &exp
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), opts)
		return err
	}
	for _, tc := range []struct {
		name    string
		gap     string
		opts    alertlife.AcceptOptions
		ceiling string
		next    string
		kept    bool
	}{
		{"limit: a larger gap within it stays accepted", "-50", alertlife.AcceptOptions{Limit: "-100"}, "-100", "-80", true},
		{"limit: beyond it reopens", "-50", alertlife.AcceptOptions{Limit: "-100"}, "-100", "-120", false},
		{"limit: the other side reopens", "-50", alertlife.AcceptOptions{Limit: "-100"}, "-100", "10", false},
		{"margin: 10 % on -50 gives -55", "-50", alertlife.AcceptOptions{MarginBps: 1000}, "-55", "-55", true},
		{"margin: beyond it reopens", "-50", alertlife.AcceptOptions{MarginBps: 1000}, "-55", "-56", false},
		{"margin: rounded towards the gap", "-5005", alertlife.AcceptOptions{MarginBps: 1000}, "-5505", "-5506", false},
		{"margin on a positive gap", "200", alertlife.AcceptOptions{MarginBps: 2500}, "250", "250", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.eval(fail("a", tc.gap))
			require.NoError(t, accept(t, f, tc.opts))
			a := f.alert("a")
			assert.Equal(t, alertlife.AcceptUpTo, a.Fields[alertlife.FieldAcceptMode], "a limit or a margin implies up to")
			assert.Equal(t, tc.ceiling, a.Fields[alertlife.FieldAcceptLimit])
			sum := f.eval(fail("a", tc.next))
			if tc.kept {
				assert.Equal(t, 1, sum.Kept)
			} else {
				assert.Equal(t, 1, sum.Reopened)
			}
		})
	}
	t.Run("the margin is kept beside the ceiling", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		require.NoError(t, accept(t, f, alertlife.AcceptOptions{MarginBps: 1000}))
		assert.Equal(t, "1000", f.alert("a").Fields[alertlife.FieldAcceptMarginBps])
	})
	for name, tc := range map[string]struct {
		gap  string
		opts alertlife.AcceptOptions
	}{
		"limit and margin":        {"-50", alertlife.AcceptOptions{Limit: "-100", MarginBps: 1000}},
		"limit on the other side": {"-50", alertlife.AcceptOptions{Limit: "100"}},
		"limit below the gap":     {"-50", alertlife.AcceptOptions{Limit: "-40"}},
		"limit not an integer":    {"-50", alertlife.AcceptOptions{Limit: "-100.5"}},
		"margin above 100 %":      {"-50", alertlife.AcceptOptions{MarginBps: 10_001}},
		"negative margin":         {"-50", alertlife.AcceptOptions{MarginBps: -10}},
		"no amount to accept":     {"", alertlife.AcceptOptions{MarginBps: 1000}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.eval(fail("a", tc.gap))
			require.ErrorIs(t, accept(t, f, tc.opts), alertlife.ErrBadRequest)
			assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus], "nothing written")
		})
	}
	// The gap of an exchange_rate_bounds alert is in basis points, not minor
	// units: the refusal names the gap's unit, whatever the template.
	t.Run("a malformed limit is refused in the gap's unit", func(t *testing.T) {
		_, err := alertlife.AcceptOptions{Limit: "-100.5"}.Ceiling("-50")
		require.ErrorIs(t, err, alertlife.ErrBadRequest)
		assert.Contains(t, err.Error(), `limit "-100.5" is not an integer in the gap's unit`)
		assert.NotContains(t, err.Error(), "minor units")
	})
}

// Race on a scheduled tick: an acknowledgement lands while the tick reads the
// sources. The tick re-plans and commits once.
func TestAckDuringAScheduledTick(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	run := f.run()
	run.Tick = "2026-11-30T10:15:00Z"
	first := true
	out, err := alertlife.EvaluateTick(t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		if first {
			first = false
			_, ackErr := alertlife.Ack(t.Context(), f.s, f.action("a"))
			require.NoError(t, ackErr)
		}
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickCommitted, out)
	assert.Equal(t, map[string]int64{"ACK": 1}, f.alert("a").Balances)
	assert.Equal(t, int64(2), occurrences(f.alert("a")))
}

// Evidence above its byte budget is replaced, deterministically, by a summary
// that says so and carries the digest of the full evidence; the alert, the
// capture and the commit stay within the ledger's 16 KiB per value.
func TestOversizedEvidenceIsTruncatedDeterministically(t *testing.T) {
	big := map[string]any{"residual": "-50", "asset": "USD/2", "rows": strings.Repeat("x", 40_000)}
	raw, err := json.Marshal(big)
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	outcome := func(fp string) alertlife.Outcome {
		return alertlife.Outcome{Fingerprint: fp, Amount: "-50", Extra: map[string]string{alertlife.FieldEvidence: string(raw)}}
	}
	f := newFixture(t)
	f.eval(outcome("a"), outcome("b"), outcome("c"), outcome("d"), outcome("e"))

	a := f.alert("a")
	ev := a.Fields[alertlife.FieldEvidence]
	assert.LessOrEqual(t, len(ev), alertlife.OutcomeEvidenceBytes)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(ev), &got))
	assert.Equal(t, true, got["evidenceTruncated"])
	assert.Equal(t, "sha256:"+hex.EncodeToString(sum[:]), got["evidenceDigest"])
	assert.Equal(t, "-50", got["residual"], "scalar fields survive")
	assert.Equal(t, "-50", a.Fields[alertlife.FieldAmount], "the amount comes from the full evidence, before truncation")

	assert.LessOrEqual(t, len(captures(t, f)[0][alertlife.FieldEvidence]), alertlife.CaptureFieldBytes, "the capture's evidence fits one ledger metadata value")

	again := alertlife.TruncateEvidence(string(raw), alertlife.OutcomeEvidenceBytes)
	assert.Equal(t, ev, again, "the same evidence truncates to the same bytes")
	small := `{"residual":"1"}`
	assert.Equal(t, small, alertlife.TruncateEvidence(small, alertlife.OutcomeEvidenceBytes), "evidence within budget is untouched")
}

// An acceptance that expires reopens the alert with the fields of its episode,
// as the planner's own reopen does: severity, labels and evidence, the latest
// occurrence's when it wrote them.
func TestExpiredAcceptanceKeepsTheEpisodeFields(t *testing.T) {
	f := newFixture(t)
	withExtra := func(evidence string) alertlife.Outcome {
		o := fail("a", "-1")
		o.Extra = map[string]string{"severity": "high", alertlife.FieldEvidence: evidence, "labels": `{"team":"ops"}`}
		return o
	}
	f.eval(withExtra(`{"residual":"-1","n":1}`))
	f.eval(withExtra(`{"residual":"-1","n":2}`)) // an occurrence
	soon := f.clock.Add(10 * time.Minute)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)

	n, err := alertlife.ExpireAcceptances(t.Context(), f.s, f.rule, f.clock.Add(time.Hour), 3, "severity", alertlife.FieldEvidence, "labels")
	require.NoError(t, err)
	require.Equal(t, 1, n)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, "high", a.Fields["severity"])
	assert.Equal(t, `{"team":"ops"}`, a.Fields["labels"])
	assert.Equal(t, `{"residual":"-1","n":2}`, a.Fields[alertlife.FieldEvidence], "the latest occurrence's evidence")
	assert.Empty(t, a.Fields["acceptedBy"], "the acceptance goes")
}

// A reopened alert was last seen when it opened again: the occurrences of its
// previous episode no longer count, nor does their time.
func TestAReopenForgetsTheLastOccurrence(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-100"))
	f.eval(fail("a", "-200"))
	require.NotEmpty(t, f.alert("a").Fields[alertlife.FieldLastSeenAt])
	f.eval(pass("a"))
	f.eval(fail("a", "-100"))
	assert.NotContains(t, f.alert("a").Fields, alertlife.FieldLastSeenAt)
	assert.Equal(t, "-100", f.alert("a").Fields[alertlife.FieldAmount])
}

// A capture whose listed transitions pass CaptureFieldBytes keeps fewer of
// them: transitionsListed says how many, transitionCount still counts all,
// and the same plan keeps the same number.
func TestOversizedCaptureListsFewerTransitions(t *testing.T) {
	fp := func(i int) string { return fmt.Sprintf("asset:%s:%03d", strings.Repeat("x", 300), i) }
	var outcomes []alertlife.Outcome
	for i := range 45 {
		outcomes = append(outcomes, fail(fp(i), "-1"))
	}
	run := func() map[string]string {
		f := newFixture(t)
		f.eval(outcomes...)
		return captures(t, f)[0]
	}
	c := run()
	assert.LessOrEqual(t, len(c["transitions"]), alertlife.CaptureFieldBytes)
	assert.Equal(t, "45", c["transitionCount"])
	listed, err := strconv.Atoi(c["transitionsListed"])
	require.NoError(t, err)
	assert.Less(t, listed, 45)
	assert.Positive(t, listed)
	assert.Equal(t, c["transitionsListed"], run()["transitionsListed"], "the same plan keeps the same number (event IDs differ by design)")
}

// TestNotableCaptures: a capture is notable when its verdict changes or it
// moves an alert other than by a new occurrence; a rule change always is.
// The rule's timeline hides the rest by default.
func TestNotableCaptures(t *testing.T) {
	f := newFixture(t)
	_, seq := rulelife.Keys(f.rule)
	lastNotable := func() string {
		t.Helper()
		rs, _, err := f.s.Records(t.Context(), seq, controlstate.RecordQuery{Kind: "capture"}, "", 1)
		require.NoError(t, err)
		require.Len(t, rs, 1)
		return rs[0].Fields[rulelife.FieldNotable]
	}
	f.eval(pass("a"))
	assert.Equal(t, "true", lastNotable(), "the first capture")
	f.eval(pass("a"))
	assert.Empty(t, lastNotable(), "a pass after a pass")
	f.eval(fail("a", "-1"))
	assert.Equal(t, "true", lastNotable(), "the verdict turns to fail")
	f.eval(fail("a", "-1"))
	assert.Empty(t, lastNotable(), "a new occurrence of an open alert")
	f.eval(fail("a", "-1"), fail("b", "-1"))
	assert.Equal(t, "true", lastNotable(), "same verdict, but an alert opens")

	notable, _, err := f.s.Records(t.Context(), seq, controlstate.RecordQuery{Match: map[string]string{rulelife.FieldNotable: "true"}}, "", 10)
	require.NoError(t, err)
	kinds := make([]string, 0, len(notable))
	for _, r := range notable {
		kinds = append(kinds, r.Kind)
	}
	assert.Equal(t, []string{"capture", "capture", "capture", "activity"}, kinds, "three captures and the rule's creation")
}

// Every alert transition is a change; an occurrence is not. The alert's
// changes view reads notable=true, so it keeps the transitions and hides the
// occurrences, whichever writer recorded them: an evaluation, an action or
// the acceptance sweep.
func TestAlertTransitionsAreNotable(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	f.eval(fail("a", "-2"))
	_, err := alertlife.Ack(t.Context(), f.s, f.action("a"))
	require.NoError(t, err)
	f.eval(fail("a", "-3"))
	soon := f.clock.Add(10 * time.Minute)
	_, err = alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)
	_, err = alertlife.ExpireAcceptances(t.Context(), f.s, f.rule, f.clock.Add(time.Hour), 3)
	require.NoError(t, err)
	f.eval(pass("a"))

	a := f.alert("a")
	all, _, err := f.s.Records(t.Context(), a.Key, controlstate.RecordQuery{Kind: "activity"}, "", 50)
	require.NoError(t, err)
	var actions, changes []string
	for i := len(all) - 1; i >= 0; i-- {
		action := all[i].Fields["action"]
		actions = append(actions, action)
		assert.Equal(t, action != "alert.occurred", all[i].Fields[rulelife.FieldNotable] == "true", action)
		if action != "alert.occurred" {
			changes = append(changes, action)
		}
	}
	assert.Equal(t, []string{"alert.opened", "alert.occurred", "alert.acknowledged", "alert.occurred",
		"alert.accepted", "alert.reopened", "alert.resolved"}, actions)

	notable, _, err := f.s.Records(t.Context(), a.Key, controlstate.RecordQuery{Kind: "activity", Match: map[string]string{rulelife.FieldNotable: "true"}}, "", 50)
	require.NoError(t, err)
	got := make([]string, 0, len(notable))
	for i := len(notable) - 1; i >= 0; i-- {
		got = append(got, notable[i].Fields["action"])
	}
	assert.Equal(t, changes, got, "the changes view keeps the transitions only")
}

// occurrences reads the count of an alert.
func occurrences(e controlstate.Entry) int64 {
	n, _ := strconv.ParseInt(e.Fields[alertlife.FieldOccurrences], 10, 64)
	return n
}

func TestTickOutcomeNames(t *testing.T) {
	for o, want := range map[alertlife.TickOutcome]string{
		alertlife.TickCommitted: "committed", alertlife.TickAlreadyDone: "already done",
		alertlife.TickRuleDeleted: "rule deleted", alertlife.TickRuleDisabled: "rule disabled", alertlife.TickOutcome(42): "TickOutcome(42)",
	} {
		assert.Equal(t, want, o.String())
	}
}

// A scheduled evaluation without its tick could be captured twice.
func TestEvaluateTickRefusesARunWithoutATick(t *testing.T) {
	f := newFixture(t)
	_, err := alertlife.EvaluateTick(t.Context(), f.s, f.run(), nil, 3)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
}

// A sequence that moves during every read of the sources exhausts the tick,
// and leaves no capture of it.
func TestEvaluateTickGivesUpOnASequenceThatKeepsMoving(t *testing.T) {
	f := newFixture(t)
	run := f.run()
	run.Tick = "2026-11-30T10:15:00Z"
	others := 0
	_, err := alertlife.EvaluateTick(t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		f.eval()
		others++
		return nil, nil
	}, 3)
	require.ErrorIs(t, err, alertlife.ErrExhausted)
	assert.Len(t, capturesOf(t, f.s, f.rule), others)
}
