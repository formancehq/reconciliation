package alertlife_test

import (
	"context"
	"maps"
	"sync"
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
	"github.com/formancehq/reconciliation/internal/models"
)

// racingStore runs a concurrent write once, right before the next commit:
// both writers have loaded the same versions, and the other one lands first.
type racingStore struct {
	*memstate.Store
	once   sync.Once
	before func()
}

func (r *racingStore) race() {
	if r.before != nil {
		r.once.Do(r.before)
	}
}

func (r *racingStore) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	r.race()
	return r.Store.Commit(ctx, uow)
}

// Two people acknowledge the same alert at the same version: the first one
// lands, the second gets a conflict (409).
func TestConcurrentAcksConflict(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	rs := &racingStore{Store: f.s}
	first := f.action("a")
	rs.before = func() {
		_, err := alertlife.Ack(t.Context(), f.s, first)
		require.NoError(t, err)
	}
	second := f.action("a")
	second.Actor = "other@acme"
	_, err := alertlife.Ack(t.Context(), rs, second)
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.Equal(t, alertlife.StatusAck, f.alert("a").Fields[alertlife.FieldStatus])
}

// An evaluation overtaken by another reads its sources again: what it writes
// carries the time of that reading, and its period, so an alert is never
// resolved before it opened.
func TestANewReadingHasItsOwnTime(t *testing.T) {
	f := newFixture(t)
	r := uuid.NewString()
	_, err := rulelife.Create(t.Context(), f.s, r, map[string]string{rulelife.FieldPeriodType: string(models.PeriodTypeDaily)}, nil)
	require.NoError(t, err)
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	started, overtaken, again := at("2026-11-30T23:58:00Z"), at("2026-12-01T00:01:00Z"), at("2026-12-01T00:02:00Z")
	rs := &racingStore{Store: f.s, before: func() {
		_, err := alertlife.Evaluate(t.Context(), f.s, alertlife.Run{RuleID: r, At: overtaken, Trigger: "manual"}, finds(fail("a", "-1")), 1)
		require.NoError(t, err)
	}}
	sum, err := controlstatetest.Evaluate(t.Context(), rs, alertlife.Run{
		RuleID: r, At: started, Trigger: "manual", Now: func() time.Time { return again },
	}, finds(pass("a")), 3)
	require.NoError(t, err)
	assert.Equal(t, again, sum.At)
	assert.Equal(t, "2026-12-01", sum.Period)
	assert.Equal(t, 1, sum.Resolved)

	k := alertlife.AlertKey(r, "2026-12-01", "a")
	snap, err := f.s.Load(t.Context(), k)
	require.NoError(t, err)
	a := snap.Get(k).Fields
	assert.Equal(t, overtaken.Format(time.RFC3339Nano), a[alertlife.FieldOpenedAt])
	assert.Equal(t, again.Format(time.RFC3339Nano), a[alertlife.FieldResolvedAt])
	var ats []string
	for _, c := range capturesOf(t, f.s, r) {
		ats = append(ats, c.Fields["at"])
	}
	assert.ElementsMatch(t, []string{overtaken.Format(time.RFC3339Nano), again.Format(time.RFC3339Nano)}, ats)
}

// Two on-demand evaluations read the same sequence version: the second one
// re-reads and re-plans after the first lands.
func TestConcurrentEvaluationsReplan(t *testing.T) {
	f := newFixture(t)
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		run := f.run()
		run.EvaluationID = "eval-first"
		_, err := alertlife.Evaluate(t.Context(), f.s, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
			return []alertlife.Outcome{fail("a", "-1")}, nil
		}, 3)
		require.NoError(t, err)
	}
	run := f.run()
	run.EvaluationID = "eval-second"
	sum, err := controlstatetest.Evaluate(t.Context(), rs, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 0, sum.Opened, "the first evaluation opened it; the re-plan counts an occurrence")
	assert.Equal(t, int64(2), occurrences(f.alert("a")))
}

// The evaluation reads its active alerts before the sources, and the alerts of
// its failures after. Another evaluation opens the same alert right before
// this one commits: this one re-plans on the conflict and records the
// failure on the alert that is now open, instead of opening it twice.
func TestAnAlertOpenedMeanwhileIsNotOpenedTwice(t *testing.T) {
	f := newFixture(t)
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		_, err := alertlife.Evaluate(t.Context(), f.s, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
			return []alertlife.Outcome{seen("a", "-1", `{"balance":"-1"}`)}, nil
		}, 3)
		require.NoError(t, err)
	}
	reads := 0
	sum, err := controlstatetest.Evaluate(t.Context(), rs, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		reads++
		return []alertlife.Outcome{seen("a", "-2", `{"balance":"-2"}`)}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, reads, "the conflict made it read again")
	assert.Zero(t, sum.Opened)
	assert.Equal(t, 1, sum.Occurred)
	assert.Equal(t, map[string]int64{"OPEN": 1}, f.alert("a").Balances)
	assert.Equal(t, int64(2), occurrences(f.alert("a")))
}

// An unchanged failure writes nothing, so it holds nothing: an acceptance
// written meanwhile lands, and the evaluation does not undo it.
func TestAnAcceptanceWrittenDuringAnUnchangedEvaluationLands(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-1", `{"balance":"-1"}`))
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		expires := f.clock.Add(time.Hour)
		_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &expires})
		require.NoError(t, err)
	}
	sum, err := controlstatetest.Evaluate(t.Context(), rs, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{seen("a", "-1", `{"balance":"-1"}`)}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Unchanged)
	assert.Equal(t, alertlife.StatusAccepted, f.alert("a").Fields[alertlife.FieldStatus])
}

// A person accepts the gap they read. An occurrence that moved it takes a new
// version, so the acceptance conflicts instead of covering an amount the
// person never saw. The other actions follow the same rule.
func TestAnActionOnAGapThatMovedConflicts(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-100", `{"balance":"-100"}`))
	read := f.alert("a").Version
	f.eval(seen("a", "-100", `{"balance":"-100"}`))
	assert.Equal(t, read, f.alert("a").Version, "an unchanged failure keeps the version")
	f.eval(seen("a", "-5000000", `{"balance":"-5000000"}`))
	assert.Equal(t, read+1, f.alert("a").Version)

	expires := f.clock.Add(time.Hour)
	accept := func(version controlstate.Version) error {
		a := f.action("a")
		a.IfMatch = version
		_, err := alertlife.Accept(t.Context(), f.s, a, alertlife.AcceptOptions{Continuous: true, ExpiresAt: &expires})
		return err
	}
	require.ErrorIs(t, accept(read), controlstate.ErrConflict)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
	require.NoError(t, accept(read+1))
	assert.Equal(t, "-5000000", f.alert("a").Fields[alertlife.FieldAcceptedAmount])
}

// The gap moves between the read and the commit of an action sent without a
// version: the action conflicts instead of applying to the new gap.
func TestAnActionLosesToAnOccurrenceThatLandsFirst(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-100", `{"balance":"-100"}`))
	rs := &racingStore{Store: f.s}
	rs.before = func() { f.eval(seen("a", "-200", `{"balance":"-200"}`)) }
	expires := f.clock.Add(time.Hour)
	_, err := alertlife.Accept(t.Context(), rs, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &expires})
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}

// An occurrence keeps what a person wrote on the alert, and the severity and
// labels it opened with; it replaces the evidence, the amount and
// the time, and counts.
func TestAnOccurrenceKeepsWhatItDoesNotReplace(t *testing.T) {
	f := newFixture(t)
	with := func(amount, evidence, severity string) alertlife.Outcome {
		o := seen("a", amount, evidence)
		o.Extra["severity"], o.Extra["labels"] = severity, `{"s":"`+severity+`"}`
		return o
	}
	f.eval(with("-100", `{"n":1}`, "high"))
	_, err := alertlife.Ack(t.Context(), f.s, f.action("a"))
	require.NoError(t, err)
	before := f.alert("a")
	f.eval(with("-200", `{"n":2}`, "low"))

	want := maps.Clone(before.Fields)
	want[alertlife.FieldAmount], want[alertlife.FieldEvidence] = "-200", `{"n":2}`
	want[alertlife.FieldOccurrences] = "2"
	want[alertlife.FieldLastSeenAt] = f.alert("a").Fields[alertlife.FieldLastSeenAt]
	assert.NotEmpty(t, want[alertlife.FieldLastSeenAt])
	assert.Equal(t, want, f.alert("a").Fields)
	assert.Equal(t, map[string]int64{"ACK": 1}, f.alert("a").Balances)
}
