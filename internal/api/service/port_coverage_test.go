package service

import (
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/formancehq/go-libs/bun/bunpaginate"
	"github.com/formancehq/go-libs/query"
	"github.com/formancehq/reconciliation/internal/contractversion"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests restore, on PortService, what the prototype's service tests
// proved before 9d890450 removed them.

func (f *portFixture) openAlert() models.Alert {
	f.t.Helper()
	r := f.rule(true)
	f.evaluate(r.ID)
	return f.onlyAlert(r.ID)
}

// Every alert action binds the verified subject of the caller's token, and
// keeps the self-declared name only as a note.
func TestPortAlertActionsBindTheActor(t *testing.T) {
	f := newPortFixture(t)
	ctx := WithSubject(t.Context(), "auth0|alice")
	a := f.openAlert()

	requireToken := func(t *testing.T, by string, actor *models.Actor) {
		t.Helper()
		assert.Equal(t, "auth0|alice", by)
		require.NotNil(t, actor)
		assert.Equal(t, models.ActorSourceToken, actor.Source)
		assert.Equal(t, "auth0|alice", actor.Subject)
		assert.Equal(t, "mallory", actor.Declared)
	}

	acked, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{By: "mallory"})
	require.NoError(t, err)
	require.NotNil(t, acked.Ack)
	requireToken(t, acked.Ack.By, acked.Ack.Actor)

	snoozed, err := f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{By: "mallory", Until: f.clock.Add(time.Hour)})
	require.NoError(t, err)
	require.NotNil(t, snoozed.Snooze)
	requireToken(t, snoozed.Snooze.By, snoozed.Snooze.Actor)

	accepted, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{By: "mallory", Note: "known gap", ExpiresAt: new(f.clock.Add(time.Hour))})
	require.NoError(t, err)
	require.NotNil(t, accepted.Resolution)
	requireToken(t, accepted.Resolution.By, accepted.Resolution.Actor)

	b := f.openAlert()
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	resolved, err := f.svc.ResolveAlert(ctx, b.ID, &ResolveAlertRequest{By: "mallory", Note: "booked"})
	require.NoError(t, err)
	require.NotNil(t, resolved.Resolution)
	requireToken(t, resolved.Resolution.By, resolved.Resolution.Actor)

	_, err = f.svc.AckAlert(t.Context(), b.ID, &AckAlertRequest{})
	require.Error(t, err, "no subject and no name: the action has no author")
}

func TestPortSnoozeAndUnsnooze(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	a := f.openAlert()

	_, err := f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{By: "ops", Until: f.clock.Add(-time.Minute)})
	require.ErrorIs(t, err, ErrValidation, "until must be in the future")
	_, err = f.svc.SnoozeAlert(ctx, a.ID, nil)
	require.ErrorIs(t, err, ErrValidation)

	until := f.clock.Add(time.Hour)
	snoozed, err := f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{By: "ops", Until: until, Note: "weekend"})
	require.NoError(t, err)
	require.NotNil(t, snoozed.Snooze)
	assert.True(t, until.Equal(snoozed.Snooze.Until))
	assert.Equal(t, "weekend", snoozed.Snooze.Note)
	assert.Equal(t, models.AlertOpen, snoozed.Status, "a snoozed alert stays open")

	unsnoozed, err := f.svc.UnsnoozeAlert(ctx, a.ID, &UnsnoozeAlertRequest{By: "ops"})
	require.NoError(t, err)
	assert.Nil(t, unsnoozed.Snooze)
	again, err := f.svc.UnsnoozeAlert(ctx, a.ID, &UnsnoozeAlertRequest{By: "ops"})
	require.NoError(t, err, "unsnoozing an alert that is not snoozed is a no-op")
	assert.Equal(t, unsnoozed.StateVersion, again.StateVersion, "and writes nothing")

	events, err := f.svc.ListAlertEvents(ctx, a.ID, store.NewGetAlertEventsQuery(store.NewPaginatedQueryOptions(store.AlertEventsFilters{})))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(events.Data), 2)
	assert.Equal(t, models.AlertEventUnsnooze, events.Data[0].Type)
	assert.Equal(t, models.AlertEventSnooze, events.Data[1].Type)

	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	_, err = f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{By: "ops", Note: "booked"})
	require.NoError(t, err)
	_, err = f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{By: "ops", Until: f.clock.Add(time.Hour)})
	require.ErrorIs(t, err, ErrInvalidTransition, "a resolved alert cannot be snoozed")
}

// A record of another contract version is not found on any route.
func TestPortHidesRecordsOfAnotherContract(t *testing.T) {
	f := newPortFixture(t)
	v2 := contractversion.WithContext(t.Context(), models.ContractVersionV2)
	v1 := contractversion.WithContext(t.Context(), models.ContractVersionV1)
	r := f.rule(true)
	_, err := f.svc.EvaluateRule(v2, r.ID, EvaluateRuleRequest{})
	require.NoError(t, err)
	a := f.onlyAlert(r.ID)

	_, err = f.svc.GetRule(v2, r.ID)
	require.NoError(t, err, "visible under its own contract")

	name := "x"
	notFound := map[string]error{}
	_, notFound["GetRule"] = f.svc.GetRule(v1, r.ID)
	notFound["PatchRule"] = f.svc.PatchRule(v1, r.ID, store.RulePatch{Name: &name})
	_, notFound["EvaluateRule"] = f.svc.EvaluateRule(v1, r.ID, EvaluateRuleRequest{})
	_, notFound["ListCaptures"] = f.svc.ListCaptures(v1, r.ID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
	_, notFound["ListRuleActivities"] = f.svc.ListRuleActivities(v1, r.ID, store.NewGetRuleActivitiesQuery(store.NewPaginatedQueryOptions(store.RuleActivitiesFilters{})))
	_, notFound["GetAlert"] = f.svc.GetAlert(v1, a.ID)
	_, notFound["AckAlert"] = f.svc.AckAlert(v1, a.ID, &AckAlertRequest{By: "ops"})
	_, notFound["ResolveAlert"] = f.svc.ResolveAlert(v1, a.ID, &ResolveAlertRequest{By: "ops", Note: "n"})
	_, notFound["ListAlertEvents"] = f.svc.ListAlertEvents(v1, a.ID, store.NewGetAlertEventsQuery(store.NewPaginatedQueryOptions(store.AlertEventsFilters{})))
	notFound["DeleteRule"] = f.svc.DeleteRule(v1, r.ID)
	for op, err := range notFound {
		require.ErrorIs(t, err, store.ErrNotFound, op)
	}

	rules, err := f.svc.ListRules(v1, store.NewGetRulesQuery(store.NewPaginatedQueryOptions(store.RulesFilters{})))
	require.NoError(t, err)
	assert.Empty(t, rules.Data)
	alerts, err := f.svc.ListAlerts(v1, store.NewGetAlertsQuery(store.NewPaginatedQueryOptions(store.AlertsFilters{})))
	require.NoError(t, err)
	assert.Empty(t, alerts.Data)

	_, err = f.svc.GetRule(v2, r.ID)
	require.NoError(t, err, "the refused calls changed nothing")
}

// A read that fails, or a kind the build does not know, is an ERROR
// evaluation: one capture, the error kept, and a meta-alert opened.
func TestPortEvaluationErrors(t *testing.T) {
	t.Run("the read fails", func(t *testing.T) {
		f := newPortFixture(t)
		r := f.rule(true)
		f.l.failErr = errors.New("ledger unavailable")
		ev := f.evaluate(r.ID)
		assert.Equal(t, models.EvaluationError, ev.Result)
		assert.Contains(t, ev.Error, "ledger unavailable")
		var evidence map[string]string
		require.NoError(t, json.Unmarshal(ev.Evidence, &evidence))
		assert.Equal(t, ev.Error, evidence["error"])
		assert.NotZero(t, ev.TransactionID)
		assert.Equal(t, "read", ev.FailedStage)
		requireOneCaptureAndAMetaAlert(t, f, r.ID, ev)
	})
	t.Run("the template kind is unknown", func(t *testing.T) {
		f := newPortFixture(t)
		r := f.rule(true)
		f.svc.templates = templates.NewRegistry() // a build without the catalogue
		ev := f.evaluate(r.ID)
		assert.Equal(t, models.EvaluationError, ev.Result)
		assert.Contains(t, ev.Error, "is not available in this build")
		assert.Equal(t, "evaluate", ev.FailedStage)
		requireOneCaptureAndAMetaAlert(t, f, r.ID, ev)
	})
}

func requireOneCaptureAndAMetaAlert(t *testing.T, f *portFixture, ruleID uuid.UUID, ev *models.Capture) {
	t.Helper()
	caps, err := f.svc.ListCaptures(t.Context(), ruleID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
	require.NoError(t, err)
	require.Len(t, caps.Data, 1)
	assert.Equal(t, ev.EvaluationID, caps.Data[0].EvaluationID)
	assert.Equal(t, ev.FailedStage, caps.Data[0].FailedStage, "the capture records the failing stage")
	a := f.onlyAlert(ruleID)
	assert.Equal(t, models.AlertOpen, a.Status)
	assert.NotEqual(t, "asset:USD/2", a.Fingerprint, "the meta-alert, not a data break")
}

func TestPortAlertActionValidation(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	a := f.openAlert()
	for name, call := range map[string]func() error{
		"accept without a body": func() error { _, err := f.svc.AcceptAlert(ctx, a.ID, nil); return err },
		"accept without a note": func() error { _, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{By: "cfo"}); return err },
		"accept with a bad mode": func() error {
			_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{By: "cfo", Note: "n", Mode: "most"})
			return err
		},
		"accept without expiry": func() error {
			_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{By: "cfo", Note: "n"})
			return err
		},
		"accept with a bad limit": func() error {
			_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{By: "cfo", Note: "n", ExpiresAt: new(f.clock.Add(time.Hour)), Limit: "1.5"})
			return err
		},
		"resolve without a note":  func() error { _, err := f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{By: "ops"}); return err },
		"resolve without a body":  func() error { _, err := f.svc.ResolveAlert(ctx, a.ID, nil); return err },
		"ack without a body":      func() error { _, err := f.svc.AckAlert(ctx, a.ID, nil); return err },
		"unsnooze without a body": func() error { _, err := f.svc.UnsnoozeAlert(ctx, a.ID, nil); return err },
	} {
		require.ErrorIs(t, call(), ErrValidation, name)
	}
	assert.Equal(t, models.AlertOpen, f.onlyAlert(a.RuleID).Status, "nothing was written")
}

// Each capture keeps every fingerprint of its run, passes included, with the
// residuals that run read.
func TestPortCapturesKeepTheirRunsEvidence(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	f.evaluate(r.ID)
	f.l.balances["control"]["USD/2"] = big.NewInt(70)
	f.evaluate(r.ID)

	caps, err := f.svc.ListCaptures(t.Context(), r.ID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
	require.NoError(t, err)
	require.Len(t, caps.Data, 3)
	for i, want := range []struct {
		verdict  string
		passed   bool
		residual string
	}{{"fail", false, "30"}, {"pass", true, "0"}, {"fail", false, "50"}} {
		c := caps.Data[i]
		assert.Equal(t, want.verdict, c.Verdict, "capture %d", i)
		outs := decodeRetainedOutcomes(t, c.Evidence)
		require.Len(t, outs, 1, "capture %d", i)
		assert.Equal(t, "asset:USD/2", outs[0].Fingerprint)
		assert.Equal(t, want.passed, outs[0].Passed, "capture %d", i)
		assert.Equal(t, want.residual, outs[0].Evidence.Residual, "capture %d: its own run's residual", i)
	}
}

// A periodic rule opens a fresh case per period and is resolved without a
// re-check: the period's verdict is its own.
func TestPortPeriodicRuleOpensACasePerPeriod(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	on := true
	r, err := f.svc.CreateRule(ctx, &CreateRuleRequest{
		Name: "monthly", TemplateKind: models.TemplateBalanceEquation, Enabled: &on, PeriodType: models.PeriodTypeMonthly,
		TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"a"}}`, nil), Severity: models.SeverityHigh,
	})
	require.NoError(t, err)

	f.evaluate(r.ID)
	f.advance(31 * 24 * time.Hour)
	f.evaluate(r.ID)
	page, err := f.svc.ListAlerts(ctx, store.NewGetAlertsQuery(store.NewPaginatedQueryOptions(store.AlertsFilters{})))
	require.NoError(t, err)
	require.Len(t, page.Data, 2)
	periods := map[string]models.Alert{}
	for _, a := range page.Data {
		assert.Equal(t, models.AlertOpen, a.Status)
		periods[a.PeriodID] = a
	}
	require.Contains(t, periods, "2026-12")
	require.Contains(t, periods, "2027-01")

	resolved, err := f.svc.ResolveAlert(ctx, periods["2026-12"].ID, &ResolveAlertRequest{By: "ops", Note: "closed by hand"})
	require.NoError(t, err, "the ledger still disagrees, yet a period's case resolves without a check")
	assert.Equal(t, models.AlertResolved, resolved.Status)

	accepted, err := f.svc.AcceptAlert(ctx, periods["2027-01"].ID, &AcceptAlertRequest{By: "cfo", Note: "known"})
	require.NoError(t, err, "a periodic acceptance ends with its period: no expiry")
	assert.Nil(t, accepted.Resolution.ExpiresAt)
	expires := f.clock.Add(time.Hour)
	b := f.onlyAlertIn(r.ID, "2027-01")
	_, err = f.svc.AcceptAlert(ctx, b.ID, &AcceptAlertRequest{By: "cfo", Note: "known", ExpiresAt: &expires})
	require.Error(t, err)
}

func (f *portFixture) onlyAlertIn(ruleID uuid.UUID, period string) models.Alert {
	f.t.Helper()
	page, err := f.svc.ListAlerts(f.t.Context(), store.NewGetAlertsQuery(store.NewPaginatedQueryOptions(store.AlertsFilters{})))
	require.NoError(f.t, err)
	for _, a := range page.Data {
		if a.RuleID == ruleID && a.PeriodID == period {
			return a
		}
	}
	f.t.Fatalf("no alert in %s", period)
	return models.Alert{}
}

func TestPortListFiltersAndPages(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	var ids []uuid.UUID
	for range 3 {
		ids = append(ids, f.rule(true).ID)
	}
	off := false
	require.NoError(t, f.svc.PatchRule(ctx, ids[0], store.RulePatch{Enabled: &off}))
	f.evaluate(ids[1])

	rulesWhere := func(qb query.Builder, size uint64) store.GetRulesQuery {
		opts := store.NewPaginatedQueryOptions(store.RulesFilters{}).WithQueryBuilder(qb)
		if size > 0 {
			opts = opts.WithPageSize(size)
		}
		return store.NewGetRulesQuery(opts)
	}
	list, err := f.svc.ListRules(ctx, rulesWhere(query.Match("enabled", false), 0))
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	assert.Equal(t, ids[0], list.Data[0].ID)

	list, err = f.svc.ListRules(ctx, rulesWhere(query.And(query.Match("enabled", true), query.Match("lastVerdict", "fail")), 0))
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	assert.Equal(t, ids[1], list.Data[0].ID)

	_, err = f.svc.ListRules(ctx, rulesWhere(query.Match("owner", "x"), 0))
	require.ErrorIs(t, err, store.ErrInvalidQuery, "an unknown key")
	_, err = f.svc.ListRules(ctx, rulesWhere(query.Or(query.Match("enabled", true)), 0))
	require.ErrorIs(t, err, store.ErrInvalidQuery, "only $match and $and")

	first, err := f.svc.ListRules(ctx, rulesWhere(nil, 2))
	require.NoError(t, err)
	require.Len(t, first.Data, 2)
	assert.True(t, first.HasMore)
	assert.Empty(t, first.Previous)
	require.NotEmpty(t, first.Next)
	var q store.GetRulesQuery
	require.NoError(t, bunpaginate.UnmarshalCursor(first.Next, &q))
	second, err := f.svc.ListRules(ctx, q)
	require.NoError(t, err)
	require.Len(t, second.Data, 1)
	assert.False(t, second.HasMore)
	assert.NotEmpty(t, second.Previous)
	seen := map[uuid.UUID]bool{}
	for _, r := range append(first.Data, second.Data...) {
		seen[r.ID] = true
	}
	assert.Len(t, seen, 3, "the pages cover every rule once")
}

// A snooze survives what keeps the alert open (an occurrence, an
// acknowledgement) and is cleared by every transition that closes it, so a
// closed alert shows no snooze and a reopened one is not muted.
func TestPortClosingAnAlertClearsItsSnooze(t *testing.T) {
	snoozed := func(t *testing.T) (*portFixture, models.Alert) {
		f := newPortFixture(t)
		a := f.openAlert()
		_, err := f.svc.SnoozeAlert(t.Context(), a.ID, &SnoozeAlertRequest{By: "ops", Until: f.clock.Add(time.Hour), Note: "weekend"})
		require.NoError(t, err)
		return f, a
	}
	fix := func(f *portFixture) { f.l.balances["control"]["USD/2"] = big.NewInt(100) }
	for name, close := range map[string]func(t *testing.T, f *portFixture, a models.Alert){
		"a checked resolution": func(t *testing.T, f *portFixture, a models.Alert) {
			fix(f)
			_, err := f.svc.ResolveAlert(t.Context(), a.ID, &ResolveAlertRequest{By: "ops", Note: "booked"})
			require.NoError(t, err)
		},
		"a resolution without a check (rule off)": func(t *testing.T, f *portFixture, a models.Alert) {
			off := false
			require.NoError(t, f.svc.PatchRule(t.Context(), a.RuleID, store.RulePatch{Enabled: &off}))
			_, err := f.svc.ResolveAlert(t.Context(), a.ID, &ResolveAlertRequest{By: "ops", Note: "closed"})
			require.NoError(t, err)
		},
		"an evaluation that passes": func(t *testing.T, f *portFixture, a models.Alert) {
			fix(f)
			f.evaluate(a.RuleID)
		},
		"an acceptance": func(t *testing.T, f *portFixture, a models.Alert) {
			_, err := f.svc.AcceptAlert(t.Context(), a.ID, &AcceptAlertRequest{By: "cfo", Note: "known", ExpiresAt: new(f.clock.Add(time.Hour))})
			require.NoError(t, err)
		},
		"a rule deletion": func(t *testing.T, f *portFixture, a models.Alert) {
			require.NoError(t, f.svc.DeleteRule(t.Context(), a.RuleID))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := snoozed(t)
			ctx := t.Context()
			f.evaluate(a.RuleID)
			_, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{By: "ops"})
			require.NoError(t, err)
			got, err := f.svc.GetAlert(ctx, a.ID)
			require.NoError(t, err)
			require.NotNil(t, got.Snooze, "an occurrence and an acknowledgement keep the snooze")

			close(t, f, a)
			got, err = f.svc.GetAlert(ctx, a.ID)
			require.NoError(t, err)
			assert.Equal(t, models.AlertResolved, got.Status)
			assert.Nil(t, got.Snooze, "closing the alert clears its snooze")
		})
	}

	t.Run("a reopened alert is not muted", func(t *testing.T) {
		f, a := snoozed(t)
		fix(f)
		f.evaluate(a.RuleID)
		f.l.balances["control"]["USD/2"] = big.NewInt(50)
		f.evaluate(a.RuleID)
		got, err := f.svc.GetAlert(t.Context(), a.ID)
		require.NoError(t, err)
		assert.Equal(t, models.AlertOpen, got.Status)
		assert.Nil(t, got.Snooze, "inside the old window, yet unmuted")
	})
}

func TestPortAlertCountsIncludeAcceptedAlerts(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	a := f.openAlert()

	_, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{By: "ops"})
	require.NoError(t, err)
	counts, err := f.svc.AlertCountsByRule(ctx, []uuid.UUID{a.RuleID})
	require.NoError(t, err)
	require.Equal(t, models.AlertCounts{Acknowledged: 1}, counts[a.RuleID])

	_, err = f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{By: "cfo", Note: "known gap", ExpiresAt: new(f.clock.Add(time.Hour))})
	require.NoError(t, err)
	counts, err = f.svc.AlertCountsByRule(ctx, []uuid.UUID{a.RuleID})
	require.NoError(t, err)
	require.Equal(t, models.AlertCounts{Accepted: 1}, counts[a.RuleID], "an accepted alert is still live: it reopens when the gap moves or the acceptance expires")
}

// The timeline tells a person's checked resolution from one the evaluation
// made by itself, though both land with a capture.
func TestPortTimelineNamesWhoResolved(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	a := f.openAlert()
	failing := new(big.Int).Set(f.l.balances["control"]["USD/2"])
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	_, err := f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{By: "ops", Note: "booked"})
	require.NoError(t, err, "a person's checked resolution")

	f.l.balances["control"]["USD/2"] = failing
	f.evaluate(a.RuleID) // reopens
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	f.evaluate(a.RuleID) // the gap is gone: the evaluation resolves it

	acts, err := f.svc.ListRuleActivities(ctx, a.RuleID, store.NewGetRuleActivitiesQuery(store.NewPaginatedQueryOptions(store.RuleActivitiesFilters{})))
	require.NoError(t, err)
	var kinds []string
	for _, act := range acts.Data {
		if act.Kind == "alert.resolved" || act.Kind == "alert.auto_resolved" {
			kinds = append(kinds, act.Kind)
		}
	}
	assert.ElementsMatch(t, []string{"alert.resolved", "alert.auto_resolved"}, kinds)
}

// A capture records when its read started and ended, so the console shows a
// real duration, not 0 ms; the evaluate response says the same.
func TestPortCaptureRecordsItsReadTimes(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	ev := f.evaluate(r.ID)
	require.True(t, ev.CapturedAt.After(ev.StartedAt), "the read took time on the fixture's clock")
	caps, err := f.svc.ListCaptures(t.Context(), r.ID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
	require.NoError(t, err)
	require.Len(t, caps.Data, 1)
	assert.Equal(t, ev.StartedAt, caps.Data[0].StartedAt)
	assert.Equal(t, ev.CapturedAt, caps.Data[0].CapturedAt)
}
