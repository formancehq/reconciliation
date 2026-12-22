package service

import (
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// These tests restore, on PortService, what the prototype's service tests
// proved before 9d890450 removed them.

func (f *portFixture) openAlert() models.Alert {
	f.t.Helper()
	r := f.rule(true)
	f.evaluate(r.ID)
	return f.onlyAlert(r.ID)
}

// Every alert action binds the verified subject of the caller's token; the
// request names no actor.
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
	}

	acked, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{})
	require.NoError(t, err)
	require.NotNil(t, acked.Ack)
	requireToken(t, acked.Ack.By, acked.Ack.Actor)

	snoozed, err := f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{Until: f.clock.Add(time.Hour)})
	require.NoError(t, err)
	require.NotNil(t, snoozed.Snooze)
	requireToken(t, snoozed.Snooze.By, snoozed.Snooze.Actor)

	accepted, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "known gap", ExpiresAt: new(f.clock.Add(time.Hour))})
	require.NoError(t, err)
	require.NotNil(t, accepted.Resolution)
	requireToken(t, accepted.Resolution.By, accepted.Resolution.Actor)

	b := f.openAlert()
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	resolved, err := f.svc.ResolveAlert(ctx, b.ID, &ResolveAlertRequest{Note: "booked"})
	require.NoError(t, err)
	require.NotNil(t, resolved.Resolution)
	requireToken(t, resolved.Resolution.By, resolved.Resolution.Actor)

	_, err = f.svc.AckAlert(WithAuthEnforced(t.Context()), b.ID, &AckAlertRequest{})
	require.ErrorIs(t, err, ErrValidation, "an authenticated token without a subject cannot act")

	g := newPortFixture(t)
	anonymous, err := g.svc.AckAlert(t.Context(), g.openAlert().ID, &AckAlertRequest{})
	require.NoError(t, err, "with auth off the action is recorded as anonymous")
	require.NotNil(t, anonymous.Ack)
	assert.Equal(t, AnonymousActor, anonymous.Ack.By)
	assert.Equal(t, models.ActorSourceAnonymous, anonymous.Ack.Actor.Source)
}

func TestPortSnoozeAndUnsnooze(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	a := f.openAlert()

	_, err := f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{Until: f.clock.Add(-time.Minute)})
	require.ErrorIs(t, err, ErrValidation, "until must be in the future")
	_, err = f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{})
	require.ErrorIs(t, err, ErrValidation, "until is required")
	// "For ever", written in a time zone west of UTC, is the year 10000 in UTC:
	// RFC 3339 cannot write it, and the alert would never read back.
	_, err = f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{Until: time.Date(9999, 12, 31, 23, 59, 59, 0, time.FixedZone("", -5*3600))})
	require.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{Until: f.clock.Add(alertlife.MaxSnooze + time.Hour)})
	require.ErrorIs(t, err, ErrValidation)
	listed, err := f.svc.ListAlerts(ctx, store.Page[store.Expression]{})
	require.NoError(t, err, "a refused snooze leaves the list readable")
	require.Len(t, listed.Data, 1)
	_, err = f.svc.SnoozeAlert(ctx, a.ID, nil)
	require.ErrorIs(t, err, ErrValidation)

	until := f.clock.Add(time.Hour)
	snoozed, err := f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{Until: until, Note: "weekend"})
	require.NoError(t, err)
	require.NotNil(t, snoozed.Snooze)
	assert.True(t, until.Equal(snoozed.Snooze.Until))
	assert.Equal(t, "weekend", snoozed.Snooze.Note)
	assert.Equal(t, models.AlertOpen, snoozed.Status, "a snoozed alert stays open")

	unsnoozed, err := f.svc.UnsnoozeAlert(ctx, a.ID, &UnsnoozeAlertRequest{})
	require.NoError(t, err)
	assert.Nil(t, unsnoozed.Snooze)
	again, err := f.svc.UnsnoozeAlert(ctx, a.ID, &UnsnoozeAlertRequest{})
	require.NoError(t, err, "unsnoozing an alert that is not snoozed is a no-op")
	assert.Equal(t, unsnoozed.StateVersion, again.StateVersion, "and writes nothing")

	events, err := f.svc.ListAlertEvents(ctx, a.ID, store.Page[store.AlertEventsFilters]{})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(events.Data), 2)
	assert.Equal(t, models.AlertEventUnsnooze, events.Data[0].Type)
	assert.Equal(t, models.AlertEventSnooze, events.Data[1].Type)

	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	_, err = f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "booked"})
	require.NoError(t, err)
	_, err = f.svc.SnoozeAlert(ctx, a.ID, &SnoozeAlertRequest{Until: f.clock.Add(time.Hour)})
	require.ErrorIs(t, err, ErrInvalidTransition, "a resolved alert cannot be snoozed")
}

// A read that fails, or a kind the build does not know, is an ERROR
// evaluation: one capture, the error kept, and a meta-alert opened.
func TestPortEvaluationErrors(t *testing.T) {
	t.Run("the read fails", func(t *testing.T) {
		f := newPortFixture(t)
		r := f.rule(true)
		f.l.failErr = errors.New("ledger unavailable")
		ev := f.evaluate(r.ID)
		assert.Equal(t, "error", string(ev.Verdict))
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
		assert.Equal(t, "error", string(ev.Verdict))
		assert.Contains(t, ev.Error, "is not available in this build")
		assert.Equal(t, "evaluate", ev.FailedStage)
		requireOneCaptureAndAMetaAlert(t, f, r.ID, ev)
	})
}

func requireOneCaptureAndAMetaAlert(t *testing.T, f *portFixture, ruleID uuid.UUID, ev *models.Capture) {
	t.Helper()
	caps, err := f.svc.ListCaptures(t.Context(), ruleID, store.Page[store.CapturesFilters]{})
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
		"accept without a note": func() error { _, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{}); return err },
		"accept with a bad mode": func() error {
			_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "n", Mode: "most"})
			return err
		},
		"accept without expiry": func() error {
			_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "n"})
			return err
		},
		"accept with a bad limit": func() error {
			_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "n", ExpiresAt: new(f.clock.Add(time.Hour)), Limit: "1.5"})
			return err
		},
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

	caps, err := f.svc.ListCaptures(t.Context(), r.ID, store.Page[store.CapturesFilters]{})
	require.NoError(t, err)
	require.Len(t, caps.Data, 3)
	for i, want := range []struct {
		verdict  string
		passed   bool
		residual string
	}{{"fail", false, "30"}, {"pass", true, "0"}, {"fail", false, "50"}} {
		c := caps.Data[i]
		assert.Equal(t, want.verdict, string(c.Verdict), "capture %d", i)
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
	page, err := f.svc.ListAlerts(ctx, store.Page[store.Expression]{})
	require.NoError(t, err)
	require.Len(t, page.Data, 2)
	periods := map[string]models.Alert{}
	for _, a := range page.Data {
		assert.Equal(t, models.AlertOpen, a.Status)
		periods[a.PeriodID] = a
	}
	require.Contains(t, periods, "2026-12")
	require.Contains(t, periods, "2027-01")

	resolved, err := f.svc.ResolveAlert(ctx, periods["2026-12"].ID, &ResolveAlertRequest{Note: "closed by hand"})
	require.NoError(t, err, "the ledger still disagrees, yet a period's case resolves without a check")
	assert.Equal(t, models.AlertResolved, resolved.Status)

	accepted, err := f.svc.AcceptAlert(ctx, periods["2027-01"].ID, &AcceptAlertRequest{Note: "known"})
	require.NoError(t, err, "a periodic acceptance ends with its period: no expiry")
	assert.Nil(t, accepted.Resolution.ExpiresAt)
	expires := f.clock.Add(time.Hour)
	b := f.onlyAlertIn(r.ID, "2027-01")
	_, err = f.svc.AcceptAlert(ctx, b.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &expires})
	require.Error(t, err)
}

func (f *portFixture) onlyAlertIn(ruleID uuid.UUID, period string) models.Alert {
	f.t.Helper()
	for _, a := range f.everyAlert() {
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
	require.NoError(t, patchErr(f.svc.PatchRule(ctx, ids[0], store.RulePatch{Enabled: &off})))
	f.evaluate(ids[1])

	list, err := f.svc.ListRules(ctx, where(`{"$match":{"enabled":false}}`))
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	assert.Equal(t, ids[0], list.Data[0].ID)

	byID := func(id, more string) string { return `{"$and":[{"$match":{"id":"` + id + `"}}` + more + `]}` }
	list, err = f.svc.ListRules(ctx, where(byID(ids[1].String(), `,{"$match":{"enabled":true}}`)))
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	assert.Equal(t, ids[1], list.Data[0].ID)
	assert.False(t, list.HasMore)
	for name, q := range map[string]string{
		"a rule the other condition leaves out": byID(ids[0].String(), `,{"$match":{"enabled":true}}`),
		"an unknown ID":                         byID(uuid.NewString(), ""),
		"not a UUID":                            byID("x", ""),
	} {
		list, err = f.svc.ListRules(ctx, where(q))
		require.NoError(t, err, name)
		assert.Empty(t, list.Data, name)
	}

	for _, key := range []string{"owner", "name", "lastVerdict"} {
		_, err = f.svc.ListRules(ctx, where(`{"$match":{"`+key+`":"x"}}`))
		require.ErrorIs(t, err, store.ErrInvalidQuery, "an unknown key")
	}
	_, err = f.svc.ListRules(ctx, where(`{"$or":[{"$match":{"enabled":true}}]}`))
	require.ErrorIs(t, err, store.ErrInvalidQuery, "only $match and $and")

	// The cursor carries the filter: the second page of the two enabled rules
	// is the last one.
	enabled := where(`{"$match":{"enabled":true}}`)
	enabled.PageSize = 1
	page, err := f.svc.ListRules(ctx, enabled)
	require.NoError(t, err)
	require.True(t, page.HasMore)
	page, err = f.svc.ListRules(ctx, follow[store.Page[store.Expression]](t, page.Next))
	require.NoError(t, err)
	require.Len(t, page.Data, 1)
	assert.NotEqual(t, ids[0], page.Data[0].ID)
	assert.False(t, page.HasMore)

	first, err := f.svc.ListRules(ctx, store.Page[store.Expression]{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, first.Data, 2)
	assert.True(t, first.HasMore)
	assert.Empty(t, first.Previous)
	require.NotEmpty(t, first.Next)
	var q store.Page[store.Expression]
	require.NoError(t, bunpaginate.UnmarshalCursor(first.Next, &q))
	second, err := f.svc.ListRules(ctx, q)
	require.NoError(t, err)
	require.Len(t, second.Data, 1)
	assert.False(t, second.HasMore)
	assert.Empty(t, second.Previous, "the store pages forward only")
	var listed []uuid.UUID
	for _, r := range append(first.Data, second.Data...) {
		listed = append(listed, r.ID)
	}
	assert.Equal(t, []uuid.UUID{ids[2], ids[1], ids[0]}, listed, "every rule once, newest first")
}

// A page of rules costs two reads on the store, whatever the number of rules:
// the rules, then their sequences and counts.
func TestPortRulesPageOnTheStore(t *testing.T) {
	f := newPortFixture(t)
	for range 5 {
		f.rule(true)
	}
	c := &countingReads{Store: f.cs}
	page, err := f.serviceOn(c).ListRules(t.Context(), store.Page[store.Expression]{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, page.Data, 2)
	assert.True(t, page.HasMore)
	assert.Equal(t, []int32{0, 1, 1}, []int32{c.lists.Load(), c.pages.Load(), c.loads.Load()}, "whole lists, pages, loads")
}

// A snooze survives what keeps the alert open (an occurrence, an
// acknowledgement) and is cleared by every transition that closes it, so a
// closed alert shows no snooze and a reopened one is not muted.
func TestPortClosingAnAlertClearsItsSnooze(t *testing.T) {
	snoozed := func(t *testing.T) (*portFixture, models.Alert) {
		f := newPortFixture(t)
		a := f.openAlert()
		_, err := f.svc.SnoozeAlert(t.Context(), a.ID, &SnoozeAlertRequest{Until: f.clock.Add(time.Hour), Note: "weekend"})
		require.NoError(t, err)
		return f, a
	}
	fix := func(f *portFixture) { f.l.balances["control"]["USD/2"] = big.NewInt(100) }
	for name, close := range map[string]func(t *testing.T, f *portFixture, a models.Alert){
		"a checked resolution": func(t *testing.T, f *portFixture, a models.Alert) {
			fix(f)
			_, err := f.svc.ResolveAlert(t.Context(), a.ID, &ResolveAlertRequest{Note: "booked"})
			require.NoError(t, err)
		},
		"a resolution without a check (rule off)": func(t *testing.T, f *portFixture, a models.Alert) {
			off := false
			require.NoError(t, patchErr(f.svc.PatchRule(t.Context(), a.RuleID, store.RulePatch{Enabled: &off})))
			_, err := f.svc.ResolveAlert(t.Context(), a.ID, &ResolveAlertRequest{Note: "closed"})
			require.NoError(t, err)
		},
		"an evaluation that passes": func(t *testing.T, f *portFixture, a models.Alert) {
			fix(f)
			f.evaluate(a.RuleID)
		},
		"an acceptance": func(t *testing.T, f *portFixture, a models.Alert) {
			_, err := f.svc.AcceptAlert(t.Context(), a.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: new(f.clock.Add(time.Hour))})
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
			_, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{})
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

	_, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{})
	require.NoError(t, err)
	require.Equal(t, models.AlertCounts{Acknowledged: 1}, f.counts(a.RuleID))

	_, err = f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "known gap", ExpiresAt: new(f.clock.Add(time.Hour))})
	require.NoError(t, err)
	require.Equal(t, models.AlertCounts{Accepted: 1}, f.counts(a.RuleID), "an accepted alert is still live: it reopens when the gap moves or the acceptance expires")
}

// The timeline tells a person's checked resolution from one the evaluation
// made by itself, though both land with a capture.
func TestPortTimelineNamesWhoResolved(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	a := f.openAlert()
	failing := new(big.Int).Set(f.l.balances["control"]["USD/2"])
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	_, err := f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "booked"})
	require.NoError(t, err, "a person's checked resolution")

	f.l.balances["control"]["USD/2"] = failing
	f.evaluate(a.RuleID) // reopens
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	f.evaluate(a.RuleID) // the gap is gone: the evaluation resolves it

	acts, err := f.svc.ListRuleActivities(ctx, a.RuleID, store.Page[store.RuleActivitiesFilters]{})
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
	caps, err := f.svc.ListCaptures(t.Context(), r.ID, store.Page[store.CapturesFilters]{})
	require.NoError(t, err)
	require.Len(t, caps.Data, 1)
	assert.Equal(t, ev.StartedAt, caps.Data[0].StartedAt)
	assert.Equal(t, ev.CapturedAt, caps.Data[0].CapturedAt)
}

// The alert of an account_differences rule cannot be accepted, whatever the
// rule's period; its evaluation.failed alert, which is about the rule, can.
func TestPortAccountDifferencesAcceptance(t *testing.T) {
	f := newPortFixture(t)
	create := func(period models.PeriodType) *models.Rule {
		t.Helper()
		rule, err := f.svc.CreateRule(t.Context(), &CreateRuleRequest{
			Name: "batches", TemplateKind: models.TemplateAccountDifferences, PeriodType: period,
			TemplateSpec: json.RawMessage(`{"accounts":{"id":"batches","ledger":"books","query":{"$match":{"address":"batch:*"}},"asset":"EUR/2"},"limit":{"max":"0"}}`),
		})
		require.NoError(t, err)
		return rule
	}

	// The fixture's ledger fails this read, so the run opens the meta-alert.
	failed := f.evaluate(create(models.PeriodTypeDaily).ID)
	assert.Equal(t, models.Verdict("error"), failed.Verdict)
	assert.Equal(t, "read", failed.FailedStage)
	_, err := f.svc.AcceptAlert(t.Context(), f.onlyAlert(failed.RuleID).ID, &AcceptAlertRequest{Note: "ledger down"})
	require.NoError(t, err)

	f.l.holdings = []engine.Holding{{Address: "batch:a", Input: big.NewInt(1), Output: new(big.Int)}}
	for _, period := range []models.PeriodType{models.PeriodTypeContinuous, models.PeriodTypeDaily} {
		rule := create(period)
		f.evaluate(rule.ID)
		_, err := f.svc.AcceptAlert(t.Context(), f.onlyAlert(rule.ID).ID, &AcceptAlertRequest{Note: "known"})
		require.ErrorIs(t, err, ErrInvalidTransition, period)
		require.ErrorContains(t, err, "no stored list of accounts", period)
	}
}

// One alert per account: each account above its limit has an alert of its own,
// with its account named, and each one is worked alone. The capture keeps the
// summary, never the alerts' evidence.
func TestPortAccountDifferencesPerAccount(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	rule, err := f.svc.CreateRule(ctx, &CreateRuleRequest{
		Name: "batches", TemplateKind: models.TemplateAccountDifferences,
		TemplateSpec: json.RawMessage(`{"accounts":{"id":"batches","ledger":"books","query":{"$match":{"address":"batch:*"}},"asset":"EUR/2"},"limit":{"min":"-500","max":"500"},"alertPer":"account"}`),
	})
	require.NoError(t, err)
	h := func(address string, in, out int64) engine.Holding {
		return engine.Holding{Address: address, Input: big.NewInt(in), Output: big.NewInt(out)}
	}
	f.l.holdings = []engine.Holding{h("batch:more", 3000, 0), h("batch:less", 0, 3000), h("batch:drained", 1000, 0), h("batch:untagged", 1000, 0), h("batch:ok", 100, 0)}

	ev := f.evaluate(rule.ID)
	assert.Equal(t, models.VerdictFail, ev.Verdict)
	var alerts []models.Alert
	for _, a := range f.everyAlert() {
		if a.RuleID == rule.ID {
			alerts = append(alerts, a)
		}
	}
	require.Len(t, alerts, 4, "one alert per account above its limit")
	byAccount := map[string]models.Alert{}
	for _, a := range alerts {
		var evidence map[string]any
		require.NoError(t, json.Unmarshal(a.Evidence, &evidence))
		byAccount[evidence["account"].(string)] = a
	}
	require.Contains(t, byAccount, "batch:more")
	assert.Equal(t, "ledger:books|asset:EUR/2|account:batch:more", byAccount["batch:more"].Fingerprint)

	caps, err := f.svc.ListCaptures(ctx, rule.ID, store.Page[store.CapturesFilters]{})
	require.NoError(t, err)
	var stored []map[string]any
	require.NoError(t, json.Unmarshal(caps.Data[0].Evidence, &stored))
	require.Len(t, stored, 1, "the capture keeps the summary only")
	assert.Equal(t, "accounts:batches|asset:EUR/2", stored[0]["fingerprint"])

	// An acceptance covers that account's own balance, with no file.
	expires := f.clock.Add(24 * time.Hour)
	_, err = f.svc.AcceptAlert(ctx, byAccount["batch:more"].ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &expires})
	require.NoError(t, err)

	// The same balances again: nothing moves, no occurrence.
	again := f.evaluate(rule.ID)
	assert.Equal(t, 4, again.OccurrencesUnchanged)
	assert.Zero(t, again.TransitionCount)

	// batch:less is written off and drops out of the read with batch:drained,
	// an account the Ledger does not return; batch:untagged leaves
	// the query with its funds.
	f.l.holdings = []engine.Holding{h("batch:more", 3000, 0), h("batch:less", 3000, 3000), h("batch:ok", 100, 0)}
	f.l.cells = map[string]engine.Holding{"batch:untagged": h("batch:untagged", 1000, 0)}
	f.evaluate(rule.ID)
	status := func(account string) (models.AlertStatus, models.ResolutionKind) {
		a, err := f.svc.GetAlert(ctx, byAccount[account].ID)
		require.NoError(t, err)
		var kind models.ResolutionKind
		if a.Resolution != nil {
			kind = a.Resolution.Kind
		}
		return a.Status, kind
	}
	for account, want := range map[string]models.ResolutionKind{
		"batch:less": models.ResolutionAuto, "batch:drained": models.ResolutionAuto, "batch:untagged": models.ResolutionNotReported,
	} {
		st, kind := status(account)
		assert.Equal(t, models.AlertResolved, st, account)
		assert.Equal(t, want, kind, account)
	}
	_, kind := status("batch:more")
	assert.Equal(t, models.ResolutionAcceptedByBusiness, kind, "still accepted")
}
