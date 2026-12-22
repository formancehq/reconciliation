package alertlife_test

import (
	"context"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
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
// lands, the second gets a conflict (409), never a reused idempotency key.
func TestConcurrentAcksConflictInsteadOfReusingTheKey(t *testing.T) {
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
	assert.NotErrorIs(t, err, controlstate.ErrKeyReused)
	assert.Equal(t, alertlife.StatusAck, f.alert("a").Fields[alertlife.FieldStatus])
}

// Two on-demand evaluations read the same sequence version: the second one
// re-reads and re-plans after the first lands, instead of failing on a
// reused idempotency key.
func TestConcurrentEvaluationsReplanInsteadOfReusingTheKey(t *testing.T) {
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
	sum, err := alertlife.Evaluate(t.Context(), rs, run, func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{fail("a", "-1")}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 0, sum.Opened, "the first evaluation opened it; the re-plan counts an occurrence")
	assert.Equal(t, int64(2), occurrences(f.alert("a")))
}

// The expiry sweep loses its write to a concurrent evaluation that resolves
// the accepted alert: it re-reads instead of failing, and does not reopen an
// alert that is no longer accepted.
func TestExpireAcceptancesRetriesAfterAConcurrentChange(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	soon := f.clock.Add(10 * time.Minute)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)

	rs := &racingStore{Store: f.s}
	rs.before = func() { f.eval(pass("a")) }
	n, err := alertlife.ExpireAcceptances(t.Context(), rs, f.rule, f.clock.Add(time.Hour), 3)
	require.NoError(t, err)
	assert.Zero(t, n, "the re-read finds no accepted alert left")
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Empty(t, a.Balances["OPEN"]+a.Balances["ACCEPTED"], "no status unit: resolved once, not reopened")
}

// A rule deleted while the expiry sweep runs: the sweep read the rule before
// its deletion, and reopens the alert after the deletion closed the others.
// It reads the rule again once it is done, and closes what it reopened: no
// alert of a deleted rule stays open.
func TestExpiryLeavesNoOpenAlertOnADeletedRule(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	soon := f.clock.Add(10 * time.Minute)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)

	at := f.clock.Add(time.Hour)
	stamp := at.UTC().Format(time.RFC3339Nano)
	rs := &racingStore{Store: f.s}
	rs.before = func() {
		_, err := rulelife.Delete(t.Context(), f.s, nil, f.rule, controlstate.Absent, stamp, 3)
		require.NoError(t, err)
		_, err = rulelife.CloseAlerts(t.Context(), f.s, f.rule, stamp, 3)
		require.NoError(t, err)
	}
	n, err := alertlife.ExpireAcceptances(t.Context(), rs, f.rule, at, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, rulelife.ResolutionRuleDeleted, a.Fields[alertlife.FieldResolution])
	assert.Zero(t, a.Balances[alertlife.AssetOpen])
	assert.Zero(t, a.Balances[alertlife.AssetAccepted])

	n, err = alertlife.ExpireAcceptances(t.Context(), f.s, f.rule, at, 3)
	require.NoError(t, err)
	assert.Zero(t, n, "a deleted rule is never swept")
}

// lostAnswerStore commits, then reports the store unavailable once: the
// commit landed, and its caller does not know.
type lostAnswerStore struct {
	racingStore
	lost bool
}

func (l *lostAnswerStore) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	v, err := l.racingStore.Commit(ctx, uow)
	if err == nil && !l.lost {
		l.lost = true
		return controlstate.Receipt{}, controlstate.ErrUnavailable
	}
	return v, err
}

// A reopening whose answer was lost may have landed, so the sweep checks the
// rule after a failed commit too.
func TestExpiryClosesAReopeningWhoseAnswerWasLost(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	soon := f.clock.Add(10 * time.Minute)
	_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &soon})
	require.NoError(t, err)

	at := f.clock.Add(time.Hour)
	ls := &lostAnswerStore{racingStore: racingStore{Store: f.s}}
	ls.before = func() {
		_, err := rulelife.Delete(t.Context(), f.s, nil, f.rule, controlstate.Absent, at.UTC().Format(time.RFC3339Nano), 3)
		require.NoError(t, err)
	}
	_, err = alertlife.ExpireAcceptances(t.Context(), ls, f.rule, at, 3)
	require.ErrorIs(t, err, controlstate.ErrUnavailable)
	assert.Equal(t, alertlife.StatusResolved, f.alert("a").Fields[alertlife.FieldStatus])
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
	sum, err := alertlife.Evaluate(t.Context(), rs, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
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
	sum, err := alertlife.Evaluate(t.Context(), rs, f.run(), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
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
