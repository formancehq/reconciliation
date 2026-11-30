package alertlife_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	_, err := rulelife.Create(t.Context(), f.s, f.rule, map[string]string{"template": "balance_bounds"}, uuid.NewString())
	require.NoError(t, err)
	return f
}

func (f *fixture) run() alertlife.Run {
	f.clock = f.clock.Add(5 * time.Minute)
	return alertlife.Run{RuleID: f.rule, Period: period, At: f.clock, Trigger: "manual"}
}

// eval runs an on-demand evaluation that finds outcomes.
func (f *fixture) eval(outcomes ...alertlife.Outcome) alertlife.Summary {
	f.t.Helper()
	sum, err := alertlife.Evaluate(f.t.Context(), f.s, f.run(), func(context.Context) ([]alertlife.Outcome, error) {
		f.reads++
		return outcomes, nil
	}, 3)
	require.NoError(f.t, err)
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
	assert.Equal(t, alertlife.Summary{Verdict: "fail", Opened: 1}, sum)
	a := f.alert("usd")
	assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, map[string]int64{"OPEN": 1, "OCC": 1}, a.Balances)
	assert.False(t, f.alert("eur").Exists(), "a pass opens nothing")

	sum = f.eval(fail("usd", "-70"))
	assert.Equal(t, 1, sum.Occurred)
	a = f.alert("usd")
	assert.Equal(t, controlstate.Version(1), a.Version, "an occurrence keeps the version")
	assert.Equal(t, int64(2), a.Balances["OCC"])
	assert.Equal(t, "-70", a.Live[alertlife.LiveLastAmount])

	sum = f.eval(pass("usd"))
	assert.Equal(t, alertlife.Summary{Verdict: "pass", Resolved: 1}, sum)
	a = f.alert("usd")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ResolutionAuto, a.Fields[alertlife.FieldResolution])
	assert.Equal(t, map[string]int64{"OCC": 2}, a.Balances, "the unit went back, occurrences stay")
}

func TestAFingerprintNoLongerReportedResolves(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"), fail("b", "-2"))
	sum := f.eval(fail("a", "-1"))
	assert.Equal(t, 1, sum.Resolved)
	assert.Equal(t, alertlife.StatusResolved, f.alert("b").Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}

func TestOtherPeriodsNeverMove(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	next := f.run()
	next.Period = "2026-12"
	_, err := alertlife.Evaluate(t.Context(), f.s, next, func(context.Context) ([]alertlife.Outcome, error) { return nil, nil }, 3)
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
	assert.Equal(t, map[string]int64{"OPEN": 1, "OCC": 2}, a.Balances)
}

// The third race the 2026-10-07 review reproduced: an accepted alert must not
// reopen on the next failing run that reports the same amount.
func TestAcceptanceWindow(t *testing.T) {
	expires := func(f *fixture, d time.Duration) *time.Time { e := f.clock.Add(d); return &e }

	t.Run("same amount stays accepted", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), true, expires(f, 24*time.Hour))
		require.NoError(t, err)
		sum := f.eval(fail("a", "-50"))
		assert.Equal(t, 1, sum.Kept)
		a := f.alert("a")
		assert.Equal(t, alertlife.StatusAccepted, a.Fields[alertlife.FieldStatus])
		assert.Equal(t, map[string]int64{"ACCEPTED": 1, "OCC": 2}, a.Balances)
	})
	t.Run("another amount reopens", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), true, expires(f, 24*time.Hour))
		require.NoError(t, err)
		f.eval(fail("a", "-80"))
		a := f.alert("a")
		assert.Equal(t, alertlife.StatusOpen, a.Fields[alertlife.FieldStatus])
		assert.Equal(t, alertlife.ReasonAmountChanged, a.Fields[alertlife.FieldReopenReason])
		assert.Equal(t, map[string]int64{"OPEN": 1, "OCC": 2}, a.Balances, "the ACCEPTED unit went back")
	})
	t.Run("the opposite sign reopens", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), true, expires(f, 24*time.Hour))
		require.NoError(t, err)
		f.eval(fail("a", "50"))
		assert.Equal(t, alertlife.ReasonAmountChanged, f.alert("a").Fields[alertlife.FieldReopenReason])
	})
	t.Run("expiry reopens", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), true, expires(f, 2*time.Minute))
		require.NoError(t, err)
		f.eval(fail("a", "-50")) // five minutes later
		assert.Equal(t, alertlife.ReasonAcceptanceExpiry, f.alert("a").Fields[alertlife.FieldReopenReason])
	})
	t.Run("the amount accepted is the latest one", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		f.eval(fail("a", "-60"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), true, expires(f, 24*time.Hour))
		require.NoError(t, err)
		assert.Equal(t, "-60", f.alert("a").Fields[alertlife.FieldAcceptedAmount])
		assert.Equal(t, 1, f.eval(fail("a", "-60")).Kept)
	})
	t.Run("a pass resolves an accepted alert", func(t *testing.T) {
		f := newFixture(t)
		f.eval(fail("a", "-50"))
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), true, expires(f, 24*time.Hour))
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
	assert.Equal(t, map[string]int64{"ACK": 1, "OCC": 1}, f.alert("a").Balances)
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
			_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), false, nil)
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
	f.eval(fail("a", "-1")) // an occurrence: same version

	act := f.action("a")
	act.IfMatch = read.Version
	_, err := alertlife.Ack(t.Context(), f.s, act)
	require.NoError(t, err, "an occurrence does not make the action conflict")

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
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), tc.continuous, tc.expires)
		require.ErrorIs(t, err, controlstate.ErrInvalid, name)
	}
	noNote := f.action("a")
	noNote.Note = ""
	_, err := alertlife.Accept(t.Context(), f.s, noNote, false, nil)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
	_, err = alertlife.Accept(t.Context(), f.s, f.action("a"), false, nil)
	require.NoError(t, err, "a periodic acceptance ends with the period")
}

// Race: an acknowledgement lands while an evaluation reads the sources. The
// evaluation's occurrence is a bump, so both land and the alert stays
// acknowledged.
func TestAckDuringAnEvaluationKeepsBoth(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	_, err := alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context) ([]alertlife.Outcome, error) {
		f.reads++
		_, ackErr := alertlife.Ack(t.Context(), f.s, f.action("a"))
		require.NoError(t, ackErr)
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusAck, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, map[string]int64{"ACK": 1, "OCC": 2}, a.Balances)
}

// Race: a person accepts an alert while an evaluation that passes reads the
// sources. The auto-resolution planned on the open alert conflicts; the
// evaluation loads again, reads again and resolves the accepted alert.
func TestAcceptDuringAPassingEvaluationReplans(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	f.reads = 0
	first := true
	sum, err := alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context) ([]alertlife.Outcome, error) {
		f.reads++
		if first {
			first = false
			exp := f.clock.Add(time.Hour)
			_, accErr := alertlife.Accept(t.Context(), f.s, f.action("a"), true, &exp)
			require.NoError(t, accErr)
		}
		return []alertlife.Outcome{pass("a")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, f.reads, "the conflict made the evaluation read again")
	assert.Equal(t, 1, sum.Resolved)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Empty(t, a.Balances["ACCEPTED"]+a.Balances["OPEN"])
}

func TestEvaluationFailedMetaAlert(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	run := f.run()
	sum, err := alertlife.Evaluate(t.Context(), f.s, run, func(context.Context) ([]alertlife.Outcome, error) {
		return nil, errors.New("ledger unavailable")
	}, 3)
	require.NoError(t, err, "a failed read is the evaluation's verdict, not an error of Evaluate")
	assert.Equal(t, "error", sum.Verdict)
	meta := alertlife.MetaKeys(f.rule)[0]
	snap, err := f.s.Load(t.Context(), meta)
	require.NoError(t, err)
	assert.Equal(t, alertlife.StatusOpen, snap.Get(meta).Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus], "no data alert moves on an error")
	assert.Equal(t, int64(1), f.alert("a").Balances["OCC"])

	_, seq := rulelife.Keys(f.rule)
	rs, err := f.s.Records(t.Context(), seq)
	require.NoError(t, err)
	last := rs[len(rs)-1]
	assert.Equal(t, "capture", last.Kind)
	assert.Equal(t, "ledger unavailable", last.Fields["error"], "the capture records the error")

	f.eval(fail("a", "-1"))
	snap, err = f.s.Load(t.Context(), meta)
	require.NoError(t, err)
	assert.Equal(t, alertlife.StatusResolved, snap.Get(meta).Fields[alertlife.FieldStatus], "the next successful run resolves it")
}

func TestTooManyTransitionsOpenAlertCap(t *testing.T) {
	f := newFixture(t)
	run := f.run()
	run.MaxTransitions = 2
	three := []alertlife.Outcome{fail("a", "-1"), fail("b", "-1"), fail("c", "-1")}
	sum, err := alertlife.Evaluate(t.Context(), f.s, run, func(context.Context) ([]alertlife.Outcome, error) { return three, nil }, 3)
	require.NoError(t, err)
	assert.True(t, sum.Capped)
	assert.False(t, f.alert("a").Exists(), "no data alert moves when the plan is too large")
	capKey := alertlife.MetaKeys(f.rule)[1]
	snap, err := f.s.Load(t.Context(), capKey)
	require.NoError(t, err)
	assert.Equal(t, "3", snap.Get(capKey).Fields[alertlife.FieldAmount], "the meta-alert says how many transitions were planned")

	f.eval(fail("a", "-1"))
	snap, err = f.s.Load(t.Context(), capKey)
	require.NoError(t, err)
	assert.Equal(t, alertlife.StatusResolved, snap.Get(capKey).Fields[alertlife.FieldStatus])
}

func TestARuleThatIsOffOrDeletedIsNotEvaluated(t *testing.T) {
	f := newFixture(t)
	_, err := rulelife.SetEnabled(t.Context(), f.s, f.rule, false, controlstate.Absent, f.clock.Format(time.RFC3339), 3)
	require.NoError(t, err)
	_, err = alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context) ([]alertlife.Outcome, error) {
		t.Fatal("the sources of a rule that is off are not read")
		return nil, nil
	}, 3)
	require.ErrorIs(t, err, rulelife.ErrDisabled)

	_, err = rulelife.Delete(t.Context(), f.s, f.rule, controlstate.Absent, f.clock.Format(time.RFC3339), 3)
	require.NoError(t, err)
	_, err = alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context) ([]alertlife.Outcome, error) { return nil, nil }, 3)
	require.ErrorIs(t, err, rulelife.ErrNotFound)
}

// A scheduled run goes through tick.Commit: one capture for the tick, the
// tick recorded on the sequence, and the rule's state and flag kept.
func TestTickPlanCommitsTheScheduledCapture(t *testing.T) {
	f := newFixture(t)
	_, seq := rulelife.Keys(f.rule)
	run := f.run()
	run.Trigger, run.Tick = "scheduled", "2026-11-30T10:05:00Z"
	eval := func(context.Context) ([]alertlife.Outcome, error) { return []alertlife.Outcome{fail("a", "-1")}, nil }

	got, err := tick.Commit(t.Context(), f.s, seq, run.Tick, "replica-a", alertlife.TickPlan(f.s, run, eval), 3)
	require.NoError(t, err)
	assert.Equal(t, tick.Committed, got)
	got, err = tick.Commit(t.Context(), f.s, seq, run.Tick, "replica-b", alertlife.TickPlan(f.s, run, eval), 3)
	require.NoError(t, err)
	assert.Equal(t, tick.AlreadyDone, got)

	snap, err := f.s.Load(t.Context(), seq)
	require.NoError(t, err)
	e := snap.Get(seq)
	assert.Equal(t, run.Tick, e.Fields[tick.Field])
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

	uow, sum, err := alertlife.Plan(run, alertlife.State{Seq: seq}, []alertlife.Outcome{fail("a", "-1")}, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Opened)
	assert.NoError(t, uow.Validate())
	assert.Equal(t, controlstate.Expect(seq), uow.Expect[0], "the capture claims the sequence")
	assert.Equal(t, "ev-1", uow.Records[1].Fields["event"], "each transition carries its event ID")

	_, _, err = alertlife.Plan(run, alertlife.State{Seq: seq}, []alertlife.Outcome{fail("a", "-1"), pass("a")}, nil)
	require.ErrorIs(t, err, controlstate.ErrInvalid, "a fingerprint reported twice")
	_, _, err = alertlife.Plan(run, alertlife.State{Seq: seq}, []alertlife.Outcome{fail("a", "1.5")}, nil)
	require.ErrorIs(t, err, controlstate.ErrInvalid, "amounts are integers in minor units")
	run.Period = alertlife.MetaPeriod
	_, _, err = alertlife.Plan(run, alertlife.State{Seq: seq}, nil, nil)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
}
