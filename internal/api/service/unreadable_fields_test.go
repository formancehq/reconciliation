package service

import (
	"maps"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/store"
)

// A stored value that does not read back is an error, never a zero
// (AGENTS.md, invariant 2): a date read as year 1 or a count read as 0 shows
// a wrong value, or skips a check, without a word.
func TestAStoredValueThatDoesNotReadBackIsAnError(t *testing.T) {
	t.Parallel()
	const stamp, bad = "2026-12-01T10:00:00Z", "yesterday"
	id, ruleID, evaluation := uuid.New(), uuid.New(), uuid.NewString()
	with := func(f map[string]string, k, v string) map[string]string {
		out := maps.Clone(f)
		out[k] = v
		return out
	}

	rule := map[string]string{ruleCreatedAt: stamp, ruleUpdatedAt: stamp}
	seq := map[string]string{"lastCaptureAt": stamp}
	ruleRead := func(rf, sf map[string]string) error {
		_, err := ruleOf(ruleID, controlstate.Entry{Fields: rf}, controlstate.Entry{Fields: sf})
		return err
	}
	alert := map[string]string{alertlife.FieldID: id.String(), alertlife.FieldRule: ruleID.String(),
		alertlife.FieldStatus: alertlife.StatusAck, alertlife.FieldOpenedAt: stamp, "ackBy": "ops", "ackAt": stamp}
	alertRead := func(f map[string]string) error {
		_, err := alertOf(controlstate.Entry{Key: controlstate.Key{Kind: "alert", ID: "a"}, Fields: f})
		return err
	}
	capture := map[string]string{"at": stamp, "transitionCount": "2", "evaluation": evaluation}
	captureRead := func(f map[string]string) error {
		_, err := captureOf(ruleID, controlstate.Recorded{Record: controlstate.Record{Kind: "capture", Fields: f}})
		return err
	}
	activityRead := func(kind string, f map[string]string) error {
		_, err := activitiesOf(ruleID, controlstate.Recorded{Record: controlstate.Record{Kind: kind, Fields: f}})
		return err
	}
	event := map[string]string{"action": "alert.acknowledged", "at": stamp, "event": uuid.NewString(), "evaluation": evaluation}
	eventRead := func(f map[string]string) error {
		_, err := alertEventOf(id, controlstate.Recorded{Record: controlstate.Record{Kind: "activity", Fields: f}})
		return err
	}

	require.NoError(t, ruleRead(rule, seq))
	require.NoError(t, alertRead(alert))
	require.NoError(t, captureRead(capture))
	require.NoError(t, activityRead("capture", capture))
	require.NoError(t, activityRead("activity", map[string]string{"at": stamp, "action": "rule.updated"}))
	require.NoError(t, eventRead(event))

	for name, err := range map[string]error{
		"rule createdAt":         ruleRead(with(rule, ruleCreatedAt, bad), seq),
		"rule updatedAt":         ruleRead(with(rule, ruleUpdatedAt, bad), seq),
		"rule lastCaptureAt":     ruleRead(rule, with(seq, "lastCaptureAt", bad)),
		"alert id":               alertRead(with(alert, alertlife.FieldID, bad)),
		"alert without an id":    alertRead(with(alert, alertlife.FieldID, "")),
		"alert status":           alertRead(with(alert, alertlife.FieldStatus, bad)),
		"alert openedAt":         alertRead(with(alert, alertlife.FieldOpenedAt, bad)),
		"alert ackAt":            alertRead(with(alert, "ackAt", bad)),
		"alert rule":             alertRead(with(alert, alertlife.FieldRule, bad)),
		"alert lastSeenAt":       alertRead(with(alert, alertlife.FieldLastSeenAt, bad)),
		"alert evaluation":       alertRead(with(alert, alertEvaluation, bad)),
		"alert occurrences":      alertRead(with(alert, alertlife.FieldOccurrences, "two")),
		"capture at":             captureRead(with(capture, "at", bad)),
		"capture transitions":    captureRead(with(capture, "transitionCount", "two")),
		"capture evaluation":     captureRead(with(capture, "evaluation", bad)),
		"capture rule version":   captureRead(with(capture, "ruleVersion", bad)),
		"timeline at":            activityRead("activity", map[string]string{"at": bad, "action": "rule.updated"}),
		"timeline rule version":  activityRead("activity", map[string]string{"at": stamp, "action": "rule.updated", "ruleVersion": bad}),
		"timeline transitions":   activityRead("capture", with(capture, "transitions", "[not json")),
		"timeline snapshot":      activityRead("activity", map[string]string{"at": stamp, "action": "rule.created", "snapshot": "{not json"}),
		"alert event at":         eventRead(with(event, "at", bad)),
		"alert event id":         eventRead(with(event, "event", bad)),
		"alert event status":     eventRead(with(event, "toStatus", bad)),
		"alert event evaluation": eventRead(with(event, "evaluation", bad)),
	} {
		require.Error(t, err, name)
	}
}

// corrupt rewrites one field of a stored entry, as a write from outside the
// service could.
func (f *portFixture) corrupt(key controlstate.Key, field, value string) {
	f.t.Helper()
	snap, err := f.cs.Load(f.t.Context(), key)
	require.NoError(f.t, err)
	e := snap.Get(key)
	require.True(f.t, e.Exists(), "%s", key)
	fields := maps.Clone(e.Fields)
	fields[field] = value
	_, err = f.cs.Commit(f.t.Context(), controlstate.UnitOfWork{Put: []controlstate.Write{{Key: key, Version: e.Version, Old: e.Fields, Fields: fields}}})
	require.NoError(f.t, err)
}

// An alert whose API id does not read back fails the list that finds it: left
// out, it would read as nothing to report.
func TestAnAlertWithAnUnreadableIDFailsTheList(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	found, err := f.cs.List(t.Context(), rulelife.KindAlert, controlstate.Match{alertlife.FieldRule: {r.ID.String()}})
	require.NoError(t, err)
	require.Len(t, found, 1)
	f.corrupt(found[0].Key, alertlife.FieldID, "")

	_, err = f.svc.ListAlerts(t.Context(), store.Page[store.AlertsFilters]{})
	require.ErrorContains(t, err, found[0].Key.ID)
}

// An alert whose opening date does not read back cannot be resolved with
// transaction references: the check that a reference is not older than the
// alert would be skipped.
func TestAResolutionNeverSkipsTheOpeningCheckOnAnUnreadableDate(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	found, err := f.cs.List(t.Context(), rulelife.KindAlert, controlstate.Match{alertlife.FieldID: {a.ID.String()}})
	require.NoError(t, err)
	require.Len(t, found, 1)
	// A booking committed an hour before the alert opened, and the rule
	// passing again: only the opening check stands in the way.
	early := uint64(1)
	f.txs["control#1"] = CheckedTransaction{ID: early, InsertedAt: a.FirstSeenAt.Add(-time.Hour)}
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	f.corrupt(found[0].Key, alertlife.FieldOpenedAt, "yesterday")
	f.corrupt(found[0].Key, alertlife.FieldFirstSeenAt, "yesterday")

	_, err = f.svc.ResolveAlert(t.Context(), a.ID, &ResolveAlertRequest{Note: "booked",
		TransactionRefs: TransactionRefs{{Ledger: "control", TransactionID: &early}}})
	require.Error(t, err)
	snap, err := f.cs.Load(t.Context(), found[0].Key)
	require.NoError(t, err)
	require.NotEqual(t, alertlife.StatusResolved, snap.Get(found[0].Key).Fields[alertlife.FieldStatus], "nothing was written")
}

// A rule whose creation date, last tick or cron does not read back is
// reported, not scheduled from year 1, and stops no other rule.
func TestARuleWithAnUnreadableStartIsReportedNotScheduled(t *testing.T) {
	for name, corrupt := range map[string]func(f *portFixture, ruleKey, seqKey controlstate.Key){
		"creation date": func(f *portFixture, ruleKey, _ controlstate.Key) { f.corrupt(ruleKey, ruleCreatedAt, "yesterday") },
		"last tick": func(f *portFixture, _, seqKey controlstate.Key) {
			f.corrupt(seqKey, alertlife.FieldTick, "yesterday")
		},
		"cron": func(f *portFixture, ruleKey, _ controlstate.Key) {
			f.corrupt(ruleKey, ruleSchedule, `{"kind":"cron","expr":"every day"}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPortFixture(t)
			r, other := f.rule(true), f.rule(true)
			f.evaluate(r.ID)
			ruleKey, seqKey := rulelife.Keys(r.ID.String())
			corrupt(f, ruleKey, seqKey)

			rules, err := f.svc.ActiveRules(t.Context())
			require.NoError(t, err)
			require.Len(t, rules, 2)
			for _, listed := range rules {
				require.Equal(t, listed.ID == r.ID, listed.Err != nil, "%v", listed.Err)
				require.Contains(t, []uuid.UUID{r.ID, other.ID}, listed.ID)
			}
		})
	}
}
