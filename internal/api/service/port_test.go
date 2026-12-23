package service

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

type portFixture struct {
	t     *testing.T
	svc   *PortService
	cs    *memstate.Store
	l     *orchestrationLedger
	mu    sync.Mutex
	clock time.Time
	txs   map[string]CheckedTransaction
}

func newPortFixture(t *testing.T) *portFixture {
	t.Helper()
	f := &portFixture{
		t:     t,
		cs:    memstate.New(),
		clock: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		txs:   map[string]CheckedTransaction{},
		l: &orchestrationLedger{balances: map[string]map[string]*big.Int{
			"sub": {"USD/2": big.NewInt(100)}, "control": {"USD/2": big.NewInt(50)},
		}},
	}
	f.svc = NewPortService(f.cs, templates.DefaultRegistry(), f.l, WithPortClock(f.now), WithTransactionChecker(f))
	return f
}

// serviceOn is a service of the fixture's ledger and clock on another store.
func (f *portFixture) serviceOn(cs controlstate.Store, opts ...PortOption) *PortService {
	f.t.Helper()
	return NewPortService(cs, templates.DefaultRegistry(), f.l, append([]PortOption{WithPortClock(f.now)}, opts...)...)
}

func (f *portFixture) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock = f.clock.Add(time.Second)
	return f.clock
}

func (f *portFixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock = f.clock.Add(d)
}

// Transaction implements TransactionChecker on the fixture's transactions.
func (f *portFixture) Transaction(_ context.Context, ref TransactionRef) (CheckedTransaction, error) {
	tx, ok := f.txs[ref.String()]
	if !ok {
		return CheckedTransaction{}, ledger.ErrTransactionNotFound
	}
	return tx, nil
}

func (f *portFixture) rule(enabled bool) *models.Rule {
	f.t.Helper()
	r, err := f.svc.CreateRule(f.t.Context(), &CreateRuleRequest{
		Name: "parity", TemplateKind: models.TemplateBalanceEquation, Enabled: &enabled,
		TemplateSpec: paritySpec(f.t, "sub", "control", `{"$match":{"address":"a"}}`, nil), Severity: models.SeverityHigh,
	})
	require.NoError(f.t, err)
	return r
}

func (f *portFixture) evaluate(id uuid.UUID) *models.Capture {
	f.t.Helper()
	ev, err := f.svc.EvaluateRule(f.t.Context(), id)
	require.NoError(f.t, err)
	return ev
}

// accept accepts the rule's only alert as it is, for an hour on a continuous
// rule.
func (f *portFixture) accept(r *models.Rule) {
	f.t.Helper()
	req := &AcceptAlertRequest{Note: "known"}
	if isContinuous(r.PeriodType) {
		until := f.clock.Add(time.Hour)
		req.ExpiresAt = &until
	}
	_, err := f.svc.AcceptAlert(f.t.Context(), f.onlyAlert(r.ID).ID, req)
	require.NoError(f.t, err)
}

// evaluateMoved moves the subledger by one minor unit, so the gap changes and
// the next failure records an occurrence, then evaluates the rule.
func (f *portFixture) evaluateMoved(id uuid.UUID) *models.Capture {
	f.t.Helper()
	sub := f.l.balances["sub"]["USD/2"]
	f.l.balances["sub"]["USD/2"] = new(big.Int).Add(sub, big.NewInt(1))
	return f.evaluate(id)
}

// everyAlert lists the alerts of every status, page by page: the list
// defaults to the active view.
func (f *portFixture) everyAlert() []models.Alert {
	f.t.Helper()
	var out []models.Alert
	for _, st := range []string{"OPEN", "ACKNOWLEDGED", "ACCEPTED", "RESOLVED"} {
		q := store.Page[store.AlertsFilters]{Filters: store.AlertsFilters{Status: st}}
		for {
			page, err := f.svc.ListAlerts(f.t.Context(), q)
			require.NoError(f.t, err)
			out = append(out, page.Data...)
			if page.Next == "" {
				break
			}
			q = store.Page[store.AlertsFilters]{}
			require.NoError(f.t, bunpaginate.UnmarshalCursor(page.Next, &q))
		}
	}
	return out
}

func (f *portFixture) onlyAlert(ruleID uuid.UUID) models.Alert {
	f.t.Helper()
	var out []models.Alert
	for _, a := range f.everyAlert() {
		if a.RuleID == ruleID {
			out = append(out, a)
		}
	}
	require.Len(f.t, out, 1)
	return out[0]
}

func ifMatchCtx(ctx context.Context, v uint64) context.Context {
	return WithIfMatch(ctx, `"`+strconv.FormatUint(v, 10)+`"`)
}

func TestPortRuleLifecycle(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	assert.Equal(t, uint64(1), r.StateVersion)

	got, err := f.svc.GetRule(ctx, r.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LastEvaluatedAt, "never evaluated")

	name := "renamed"
	_, err = f.svc.PatchRule(ifMatchCtx(ctx, 7), r.ID, store.RulePatch{Name: &name})
	require.ErrorIs(t, err, ErrConflict, "a stale If-Match is refused in the write")
	require.NoError(t, patchErr(f.svc.PatchRule(ifMatchCtx(ctx, 1), r.ID, store.RulePatch{Name: &name})))
	got, err = f.svc.GetRule(ctx, r.ID)
	require.NoError(t, err)
	assert.Equal(t, "renamed", got.Name)
	assert.Equal(t, uint64(2), got.StateVersion)
	require.NoError(t, patchErr(f.svc.PatchRule(ctx, r.ID, store.RulePatch{Name: &name})), "an edit that changes nothing")
	got, _ = f.svc.GetRule(ctx, r.ID)
	assert.Equal(t, uint64(2), got.StateVersion, "writes nothing")

	off := false
	require.NoError(t, patchErr(f.svc.PatchRule(ctx, r.ID, store.RulePatch{Enabled: &off})))
	_, err = f.svc.EvaluateRule(ctx, r.ID)
	require.ErrorIs(t, err, ErrRuleDisabled)

	acts, err := f.svc.ListRuleActivities(ctx, r.ID, store.Page[store.RuleActivitiesFilters]{})
	require.NoError(t, err)
	require.Len(t, acts.Data, 3)
	assert.Equal(t, "rule.updated", acts.Data[0].Kind)
	assert.Equal(t, "rule.created", acts.Data[2].Kind)
	assert.Contains(t, string(acts.Data[2].Payload), `"snapshot"`)

	list, err := f.svc.ListRules(ctx, store.Page[store.RulesFilters]{})
	require.NoError(t, err)
	require.Len(t, list.Data, 1)

	require.NoError(t, f.svc.DeleteRule(ctx, r.ID))
	_, err = f.svc.GetRule(ctx, r.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	list, err = f.svc.ListRules(ctx, store.Page[store.RulesFilters]{})
	require.NoError(t, err)
	assert.Empty(t, list.Data, "a deleted rule leaves the list")

	acts, err = f.svc.ListRuleActivities(ctx, r.ID, store.Page[store.RuleActivitiesFilters]{})
	require.NoError(t, err)
	var versions []uint64
	for _, a := range acts.Data {
		versions = append(versions, a.RuleVersion)
	}
	assert.Equal(t, []uint64{4, 3, 2, 1}, versions, "each change names the version it made")
}

func TestPortEvaluationAndAlertLifecycle(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)

	ev := f.evaluate(r.ID)
	assert.Equal(t, "fail", string(ev.Verdict))
	a := f.onlyAlert(r.ID)
	assert.Equal(t, models.AlertOpen, a.Status)
	assert.Equal(t, "asset:USD/2", a.Fingerprint)
	assert.Equal(t, models.SeverityHigh, a.Severity)
	assert.Equal(t, int64(1), a.OccurrenceCount)
	assert.Equal(t, ev.EvaluationID, a.LastEvaluationID)
	assert.Contains(t, string(a.Evidence), `"residual":"50"`)
	version := a.StateVersion

	assert.Equal(t, models.AlertCounts{Open: 1}, f.counts(r.ID))

	same := f.evaluate(r.ID)
	assert.Equal(t, int64(1), f.onlyAlert(r.ID).OccurrenceCount, "the same gap again records nothing")
	assert.Equal(t, version, f.onlyAlert(r.ID).StateVersion, "nor takes a version")
	assert.Equal(t, "1", fmt.Sprint(same.OccurrencesUnchanged))
	ev2 := f.evaluateMoved(r.ID)
	a = f.onlyAlert(r.ID)
	assert.Equal(t, int64(2), a.OccurrenceCount)
	assert.Equal(t, version+1, a.StateVersion, "an occurrence takes a version")
	assert.Equal(t, ev2.EvaluationID, a.LastEvaluationID, "the alert follows the latest run")

	// The rules list names the last run, so a client links it to its alerts
	// without reading a capture per rule.
	rules, err := f.svc.ListRules(ctx, store.Page[store.RulesFilters]{})
	require.NoError(t, err)
	require.Len(t, rules.Data, 1)
	assert.Equal(t, "fail", string(rules.Data[0].LastVerdict))
	assert.Equal(t, a.LastEvaluationID, rules.Data[0].LastEvaluationID, "the rule and its alert name the same run")

	_, err = f.svc.AckAlert(ifMatchCtx(ctx, version), a.ID, &AckAlertRequest{})
	require.ErrorIs(t, err, ErrConflict, "the gap moved since this version")
	acked, err := f.svc.AckAlert(ifMatchCtx(ctx, a.StateVersion), a.ID, &AckAlertRequest{Note: "looking"})
	require.NoError(t, err)
	assert.Equal(t, models.AlertAcknowledged, acked.Status)
	require.NotNil(t, acked.Ack)
	assert.Equal(t, "looking", acked.Ack.Note)
	_, err = f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{})
	require.ErrorIs(t, err, ErrInvalidTransition)

	_, err = f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "fixed?"})
	require.ErrorIs(t, err, ErrAlertStillFailing, "a continuous rule checks the resolution")

	f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])
	resolved, err := f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "booked the fix"})
	require.NoError(t, err)
	assert.Equal(t, models.AlertResolved, resolved.Status)
	require.NotNil(t, resolved.Resolution)
	assert.Equal(t, models.ResolutionFixedByBooking, resolved.Resolution.Kind)

	caps, err := f.svc.ListCaptures(ctx, r.ID, store.Page[store.CapturesFilters]{})
	require.NoError(t, err)
	require.Len(t, caps.Data, 5, "each resolution comes with the capture that checked it")
	assert.Equal(t, "resolve", caps.Data[0].Trigger)
	assert.Equal(t, "pass", string(caps.Data[0].Verdict))
	assert.Equal(t, "resolve", caps.Data[1].Trigger, "the refused one")
	assert.Equal(t, "fail", string(caps.Data[1].Verdict))
	assert.Equal(t, 1, caps.Data[3].OccurrencesUnchanged, "the stored capture keeps the count")
	assert.Equal(t, ev, &caps.Data[4], "the evaluation answers its capture without a read")
	assert.Equal(t, r.StateVersion, caps.Data[4].RuleVersion)

	events, err := f.svc.ListAlertEvents(ctx, a.ID, store.Page[store.AlertEventsFilters]{})
	require.NoError(t, err)
	require.Len(t, events.Data, 4, "resolve, ack, the occurrence, the open")
	assert.Equal(t, models.AlertEventResolve, events.Data[0].Type)
	assert.Equal(t, models.AlertEventAck, events.Data[1].Type)
	assert.Equal(t, models.AlertEventFail, events.Data[2].Type, "a repeat failure, as in v2.5.0")
	require.NotNil(t, events.Data[2].PrevStatus)
	assert.Equal(t, models.AlertOpen, *events.Data[2].PrevStatus)
	assert.Equal(t, models.AlertEventFail, events.Data[3].Type)
	assert.Nil(t, events.Data[3].PrevStatus)

	changes, err := f.svc.ListAlertEvents(ctx, a.ID, store.Page[store.AlertEventsFilters]{Filters: store.AlertEventsFilters{Changes: true}})
	require.NoError(t, err)
	require.Len(t, changes.Data, 3, "the changes view hides the occurrence")
	assert.Equal(t, models.AlertEventResolve, changes.Data[0].Type)
	assert.Equal(t, models.AlertEventAck, changes.Data[1].Type)
	assert.Equal(t, models.AlertEventFail, changes.Data[2].Type)
	assert.Nil(t, changes.Data[2].PrevStatus, "the opening")

	acts, err := f.svc.ListRuleActivities(ctx, r.ID, store.Page[store.RuleActivitiesFilters]{})
	require.NoError(t, err)
	var opened bool
	for _, act := range acts.Data {
		if act.Kind == "alert.opened" {
			opened = true
			assert.Equal(t, ev.EvaluationID.String(), act.CorrelationID, "grouped under its evaluation")
			assert.Contains(t, string(act.Payload), a.ID.String())
		}
	}
	assert.True(t, opened)

	assert.Equal(t, models.AlertCounts{}, f.counts(r.ID))
}

func TestPortAcceptanceAndExpiry(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)

	expires := f.clock.Add(time.Hour)
	_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &expires, Limit: "55"})
	require.NoError(t, err)
	a = f.onlyAlert(r.ID)
	require.NotNil(t, a.Resolution)
	assert.Equal(t, models.ResolutionAcceptedByBusiness, a.Resolution.Kind)
	assert.Equal(t, "50", a.Resolution.AcceptedAmount)
	assert.Equal(t, "55", a.Resolution.AcceptLimit)
	assert.Contains(t, string(a.Resolution.EvidenceSnapshot), `"residual":"50"`)

	f.l.balances["control"]["USD/2"] = big.NewInt(47) // the gap grows within the limit
	f.evaluate(r.ID)
	assert.Equal(t, models.AlertAccepted, f.onlyAlert(r.ID).Status)

	f.advance(2 * time.Hour)
	assert.Equal(t, models.AlertAccepted, f.onlyAlert(r.ID).Status, "nothing moves the alert before the next run")
	f.evaluate(r.ID)
	a = f.onlyAlert(r.ID)
	assert.Equal(t, models.AlertOpen, a.Status, "the first run past expiresAt reopens it")
	assert.Equal(t, a.ID, f.onlyAlert(r.ID).ID, "the reopened alert keeps its API id")
}

func TestPortScheduledTickCommitsOnce(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	at := time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC)

	out, err := f.svc.EvaluateScheduled(ctx, r.ID, at)
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickCommitted, out)
	out, err = f.svc.EvaluateScheduled(ctx, r.ID, at)
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickAlreadyDone, out, "a second replica of the same tick writes nothing")
	caps, err := f.svc.ListCaptures(ctx, r.ID, store.Page[store.CapturesFilters]{})
	require.NoError(t, err)
	require.Len(t, caps.Data, 1)
	assert.Equal(t, TriggerScheduled, caps.Data[0].Trigger)

	listed := func() int {
		t.Helper()
		rules, err := f.svc.ActiveRules(ctx)
		require.NoError(t, err)
		return len(rules)
	}
	assert.Equal(t, 1, listed())
	_, err = f.svc.PatchRule(ctx, r.ID, store.RulePatch{Enabled: new(false)})
	require.NoError(t, err)
	assert.Zero(t, listed(), "a rule that is off is not scheduled")

	require.NoError(t, f.svc.DeleteRule(ctx, r.ID))
	out, err = f.svc.EvaluateScheduled(ctx, r.ID, at.Add(15*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, alertlife.TickRuleDeleted, out)
	assert.Zero(t, listed())
}

func TestPortDeleteClosesAlerts(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	require.NoError(t, f.svc.DeleteRule(ctx, r.ID))
	got, err := f.svc.GetAlert(ctx, a.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AlertResolved, got.Status)
	assert.Equal(t, models.ResolutionKind("rule_deleted"), got.Resolution.Kind)

	caps, err := f.svc.ListCaptures(ctx, r.ID, store.Page[store.CapturesFilters]{})
	require.NoError(t, err, "a deleted rule keeps its captures, so its alerts keep their evidence")
	assert.Len(t, caps.Data, 1)
	_, err = f.svc.GetRule(ctx, r.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "the rule itself is gone")
}

func TestPortResolveChecksTransactionRefs(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])
	id := uint64(42)
	f.txs["control#42"] = CheckedTransaction{ID: 42, InsertedAt: a.FirstSeenAt.Add(time.Minute)}
	f.txs["control@fix-1"] = CheckedTransaction{ID: 43, InsertedAt: a.FirstSeenAt.Add(time.Minute), Reverted: true}
	f.txs["control#7"] = CheckedTransaction{ID: 7, InsertedAt: a.FirstSeenAt.Add(-time.Hour)}
	f.txs["other#42"] = CheckedTransaction{ID: 42, InsertedAt: a.FirstSeenAt.Add(time.Minute)}

	resolve := func(refs string) error {
		var req ResolveAlertRequest
		require.NoError(t, json.Unmarshal([]byte(`{"note":"booked","transactionRefs":`+refs+`}`), &req))
		_, err := f.svc.ResolveAlert(ctx, a.ID, &req)
		return err
	}
	for name, refs := range map[string]string{
		"a plain string":     `["tx_abc"]`,
		"no ledger":          `[{"transactionID":42}]`,
		"both id and ref":    `[{"ledger":"control","transactionID":42,"reference":"x"}]`,
		"neither id nor ref": `[{"ledger":"control"}]`,
	} {
		require.ErrorIs(t, resolve(refs), ErrValidation, name)
	}
	for name, refs := range map[string]string{
		"missing":      `[{"ledger":"control","transactionID":9}]`,
		"reverted":     `[{"ledger":"control","reference":"fix-1"}]`,
		"before alert": `[{"ledger":"control","transactionID":7}]`,
		"other ledger": `[{"ledger":"other","transactionID":42}]`,
		"one bad of 2": `[{"ledger":"control","transactionID":42},{"ledger":"control","transactionID":9}]`,
	} {
		require.ErrorIs(t, resolve(refs), ErrTransactionRefMismatch, name)
	}
	assert.Equal(t, models.AlertOpen, f.onlyAlert(r.ID).Status, "nothing was written")

	ok := TransactionRefs{{Ledger: "control", TransactionID: &id}}
	resolved, err := f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "booked", TransactionRefs: ok})
	require.NoError(t, err)
	assert.Equal(t, []string{"control#42"}, resolved.Resolution.TransactionRefs)
}

// A reopen clears the resolution from the alert. Its record keeps what the
// person gave, whichever way the resolution was written: with the evaluation
// that checks it on a continuous rule, alone on a periodic one.
func TestAReopenKeepsWhatTheResolutionCited(t *testing.T) {
	for _, period := range []models.PeriodType{models.PeriodTypeContinuous, models.PeriodTypeMonthly} {
		t.Run(string(period), func(t *testing.T) {
			f := newPortFixture(t)
			ctx := WithSubject(t.Context(), "ops@acme")
			enabled := true
			r, err := f.svc.CreateRule(ctx, &CreateRuleRequest{
				Name: "parity", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"a"}}`, nil), Enabled: &enabled, PeriodType: period,
			})
			require.NoError(t, err)
			f.evaluate(r.ID)
			a := f.onlyAlert(r.ID)
			gap := f.l.balances["control"]["USD/2"]
			f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])
			id := uint64(42)
			f.txs["control#42"] = CheckedTransaction{ID: 42, InsertedAt: a.FirstSeenAt.Add(time.Minute)}
			_, err = f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "booked", TransactionRefs: TransactionRefs{{Ledger: "control", TransactionID: &id}}})
			require.NoError(t, err)

			f.l.balances["control"]["USD/2"] = gap
			f.evaluate(r.ID)
			reopened := f.onlyAlert(r.ID)
			require.Equal(t, models.AlertOpen, reopened.Status)
			require.Nil(t, reopened.Resolution)

			events, err := f.svc.ListAlertEvents(ctx, a.ID, store.Page[store.AlertEventsFilters]{})
			require.NoError(t, err)
			i := slices.IndexFunc(events.Data, func(e models.AlertEvent) bool { return e.Type == models.AlertEventResolve })
			require.GreaterOrEqual(t, i, 0)
			var resolution map[string]string
			require.NoError(t, json.Unmarshal(events.Data[i].Payload, &resolution))
			assert.Equal(t, "booked", resolution["note"])
			assert.JSONEq(t, `["control#42"]`, resolution["transactionRefs"])
			assert.JSONEq(t, `{"subject":"ops@acme","source":"token"}`, resolution["resolveActor"])
		})
	}
}

// An acceptance and a snooze leave the alert when it moves on. Their events
// keep the terms the person gave, as the alert showed them.
func TestTheEventsKeepTheTermsOfAnAcceptanceAndOfASnooze(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	until, expires := f.clock.Add(30*time.Minute), f.clock.Add(time.Hour)
	_, err := f.svc.SnoozeAlert(t.Context(), a.ID, &SnoozeAlertRequest{Until: until, Note: "bank holiday"})
	require.NoError(t, err)
	_, err = f.svc.AckAlert(t.Context(), a.ID, &AckAlertRequest{})
	require.NoError(t, err)
	_, err = f.svc.AcceptAlert(t.Context(), a.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &expires, Limit: "55"})
	require.NoError(t, err)
	f.advance(2 * time.Hour)
	f.evaluate(r.ID)
	reopened := f.onlyAlert(r.ID)
	require.Equal(t, models.AlertOpen, reopened.Status)
	require.Nil(t, reopened.Resolution)
	require.Nil(t, reopened.Snooze)

	f.accept(r) // the exact gap: no limit to keep
	events, err := f.svc.ListAlertEvents(t.Context(), a.ID, store.Page[store.AlertEventsFilters]{})
	require.NoError(t, err)
	terms := func(e models.AlertEvent) map[string]string {
		var payload map[string]string
		require.NoError(t, json.Unmarshal(e.Payload, &payload))
		maps.DeleteFunc(payload, func(k, _ string) bool {
			return !slices.Contains([]string{"acceptedAmount", "acceptLimit", "expiresAt", "snoozedUntil"}, k)
		})
		return payload
	}
	require.Len(t, events.Data, 6)
	accepted := f.onlyAlert(r.ID).Resolution
	assert.Equal(t, map[string]string{"acceptedAmount": "50", "expiresAt": accepted.ExpiresAt.Format(time.RFC3339Nano)}, terms(events.Data[0]))
	assert.Equal(t, map[string]string{"acceptedAmount": "50", "acceptLimit": "55", "expiresAt": expires.Format(time.RFC3339Nano)}, terms(events.Data[2]))
	assert.Equal(t, map[string]string{"snoozedUntil": until.Format(time.RFC3339Nano)}, terms(events.Data[4]))
	for _, i := range []int{1, 3, 5} {
		assert.Empty(t, terms(events.Data[i]), "%s gives no term", events.Data[i].Type)
	}
}

// A run that closes an accepted alert decided on its own: its resolution does
// not show the note of the acceptance, which stays in the history.
func TestARunThatClosesAnAcceptedAlertShowsNoNote(t *testing.T) {
	for name, tc := range map[string]struct {
		balances map[string]*big.Int // of both sides, when the run closes the alert
		kind     models.ResolutionKind
	}{
		"the check passes":             {map[string]*big.Int{"USD/2": big.NewInt(100)}, models.ResolutionAuto},
		"the run no longer reports it": {map[string]*big.Int{"EUR/2": big.NewInt(100)}, models.ResolutionNotReported},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPortFixture(t)
			r := f.rule(true)
			f.evaluate(r.ID)
			a := f.onlyAlert(r.ID)
			f.accept(r)
			require.Equal(t, "known", f.onlyAlert(r.ID).Resolution.Note)

			f.l.balances["sub"], f.l.balances["control"] = tc.balances, tc.balances
			f.evaluate(r.ID)
			closed, err := f.svc.GetAlert(t.Context(), a.ID)
			require.NoError(t, err)
			require.Equal(t, models.AlertResolved, closed.Status)
			assert.Equal(t, &models.Resolution{Kind: tc.kind, By: "system", At: closed.Resolution.At}, closed.Resolution)

			events, err := f.svc.ListAlertEvents(t.Context(), a.ID, store.Page[store.AlertEventsFilters]{})
			require.NoError(t, err)
			assert.NotContains(t, string(events.Data[0].Payload), "known")
			assert.Contains(t, string(events.Data[1].Payload), `"note":"known"`)
		})
	}
}

// An acceptance holds for what the rule checked when the gap was found. Once
// the rule checks something else, the next failure reopens the alert, whatever
// its gap. An edit that leaves the check alone leaves the acceptance alone.
func TestAnAcceptanceEndsWhenTheRuleChecksSomethingElse(t *testing.T) {
	const query = `{"$match":{"address":"a"}}`
	ref := func(s string) *string { return &s }
	severity, on := models.SeverityLow, true
	for name, tc := range map[string]struct {
		patch store.RulePatch
		ends  bool
	}{
		"other accounts, same gap": {store.RulePatch{TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"b"}}`, nil)}, true},
		"another tolerance":        {store.RulePatch{TemplateSpec: paritySpec(t, "sub", "control", query, map[string]int64{"USD/2": 10})}, true},
		"name, severity, labels and schedule": {store.RulePatch{
			Name: ref("renamed"), Severity: &severity, Labels: &map[string]string{"team": "ops"}, Enabled: &on,
			Schedule: &models.Schedule{Kind: models.ScheduleCron, Expr: "0 9 * * *"},
		}, false},
	} {
		for _, period := range []models.PeriodType{models.PeriodTypeContinuous, models.PeriodTypeMonthly} {
			t.Run(name+", "+string(period), func(t *testing.T) {
				f := newPortFixture(t)
				r, err := f.svc.CreateRule(t.Context(), &CreateRuleRequest{
					Name: "parity", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: paritySpec(t, "sub", "control", query, nil), Enabled: &on, PeriodType: period,
				})
				require.NoError(t, err)
				f.evaluate(r.ID)
				f.accept(r)
				_, err = f.svc.PatchRule(t.Context(), r.ID, tc.patch)
				require.NoError(t, err)
				a := f.onlyAlert(r.ID)
				require.Equal(t, models.AlertAccepted, a.Status, "an edit alone moves no alert")

				f.evaluate(r.ID)
				a = f.onlyAlert(r.ID)
				if !tc.ends {
					require.Equal(t, models.AlertAccepted, a.Status)
					require.Equal(t, models.ResolutionAcceptedByBusiness, a.Resolution.Kind)
					return
				}
				require.Equal(t, models.AlertOpen, a.Status)
				require.Nil(t, a.Resolution)
				events, err := f.svc.ListAlertEvents(t.Context(), a.ID, store.Page[store.AlertEventsFilters]{})
				require.NoError(t, err)
				assert.True(t, events.Data[0].IsReopen)
				assert.Contains(t, string(events.Data[0].Payload), `"reason":"rule_changed"`)
			})
		}
	}
}

// The check an acceptance holds for is the one that found the gap accepted.
func TestAnAcceptanceCoversTheCheckThatFoundTheGap(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	status := func() models.AlertStatus {
		t.Helper()
		f.evaluate(r.ID)
		return f.onlyAlert(r.ID).Status
	}
	edit := func(address string) {
		t.Helper()
		_, err := f.svc.PatchRule(t.Context(), r.ID, store.RulePatch{TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"`+address+`"}}`, nil)})
		require.NoError(t, err)
	}
	require.Equal(t, models.AlertOpen, status())

	edit("b")
	f.accept(r)
	require.Equal(t, models.AlertOpen, status(), "the gap accepted is the one of the accounts checked before")

	f.accept(r)
	require.Equal(t, models.AlertAccepted, status())

	f.advance(2 * time.Hour)
	require.Equal(t, models.AlertOpen, status(), "the acceptance ended")
	f.accept(r)
	require.Equal(t, models.AlertAccepted, status())

	edit("c")
	require.Equal(t, models.AlertOpen, status())
	edit("d")
	require.Equal(t, models.AlertOpen, status(), "the same gap, found by another check")
	f.accept(r)
	require.Equal(t, models.AlertAccepted, status())
}

// Recover finishes the deletion a crash cut short, and nothing else: an
// expired acceptance waits for the rule's next run.
func TestPortRecoverFinishesCutDeletions(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	deleted, accepted := f.rule(true), f.rule(true)
	f.evaluate(deleted.ID)
	f.evaluate(accepted.ID)
	a := f.onlyAlert(accepted.ID)
	expires := f.clock.Add(time.Hour)
	_, err := f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &expires})
	require.NoError(t, err)

	// A crash between the deletion and its sweep: the rule is deleted, its
	// alert is still open.
	_, err = rulelife.Delete(ctx, f.cs, nil, deleted.ID.String(), 0, stamp(f.now()), 3, nil)
	require.NoError(t, err)
	assert.Equal(t, models.AlertOpen, f.onlyAlert(deleted.ID).Status)
	f.advance(2 * time.Hour)

	rec, err := f.svc.Recover(ctx)
	require.NoError(t, err)
	assert.Equal(t, Recovery{DeletedRules: 1, AlertsClosed: 1}, rec)
	assert.Equal(t, models.AlertResolved, f.onlyAlert(deleted.ID).Status)
	assert.Equal(t, models.AlertAccepted, f.onlyAlert(accepted.ID).Status)

	rec, err = f.svc.Recover(ctx)
	require.NoError(t, err)
	assert.Equal(t, Recovery{}, rec, "a second start finds nothing left")
}

// Errors of a lost race reach the client as 409, not 500; a missing body is
// a validation error.
func TestPortErrMapsLostRacesToConflict(t *testing.T) {
	for _, err := range []error{
		controlstate.ErrConflict,
		alertlife.ErrExhausted, rulelife.ErrExhausted,
	} {
		assert.ErrorIs(t, portErr(fmt.Errorf("wrapped: %w", err)), ErrConflict, "%v", err)
	}
	f := newPortFixture(t)
	_, err := f.svc.AckAlert(t.Context(), uuid.New(), nil)
	assert.ErrorIs(t, err, ErrValidation)
}

// racingCS runs a concurrent write once, right before the next commit.
type racingCS struct {
	*memstate.Store
	once   sync.Once
	before func()
}

func (r *racingCS) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	r.once.Do(r.before)
	return r.Store.Commit(ctx, uow)
}

// A PATCH without If-Match is built on the rule as read: a change committed
// meanwhile answers 409 instead of being overwritten.
func TestPortPatchWithoutIfMatchDoesNotLoseAConcurrentChange(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	rc := &racingCS{Store: f.cs, before: func() {
		name := "renamed meanwhile"
		require.NoError(t, patchErr(f.svc.PatchRule(ctx, r.ID, store.RulePatch{Name: &name})))
	}}
	racing := f.serviceOn(rc)
	sev := models.SeverityLow
	_, err := racing.PatchRule(ctx, r.ID, store.RulePatch{Severity: &sev})
	require.ErrorIs(t, err, ErrConflict)
	got, err := f.svc.GetRule(ctx, r.ID)
	require.NoError(t, err)
	assert.Equal(t, "renamed meanwhile", got.Name, "the concurrent change stays")
	assert.Equal(t, models.SeverityHigh, got.Severity)
}

// The note is optional when a run checks the resolution. Without the check,
// here on a rule that is turned off, the person says why: a note or the
// transactions that fixed the gap (owner decision 2026-12-23).
func TestPortResolveWithoutTheCheckNeedsAReason(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])

	resolved, err := f.svc.ResolveAlert(t.Context(), a.ID, &ResolveAlertRequest{})
	require.NoError(t, err, "checked run")
	assert.Equal(t, models.AlertResolved, resolved.Status)
	assert.Empty(t, resolved.Resolution.Note)

	g := newPortFixture(t)
	off := g.rule(true)
	g.evaluate(off.ID)
	alert := g.onlyAlert(off.ID)
	disabled := false
	require.NoError(t, patchErr(g.svc.PatchRule(t.Context(), off.ID, store.RulePatch{Enabled: &disabled})))
	_, err = g.svc.ResolveAlert(t.Context(), alert.ID, &ResolveAlertRequest{})
	require.ErrorIs(t, err, ErrValidation)
	assert.ErrorContains(t, err, "needs a note or a transaction reference")
	assert.Equal(t, models.AlertOpen, g.onlyAlert(off.ID).Status, "nothing written")

	resolved, err = g.svc.ResolveAlert(t.Context(), alert.ID, &ResolveAlertRequest{Note: "rule replaced"})
	require.NoError(t, err)
	assert.Equal(t, models.AlertResolved, resolved.Status)
	_, err = g.svc.ResolveAlert(t.Context(), alert.ID, &ResolveAlertRequest{})
	require.ErrorIs(t, err, ErrInvalidTransition, "a closed alert says so first")
}

// TestPortRuleTimelineFilters: the timeline hides routine evaluations in the
// changes view, keeps one category, one verdict, or a time window, and an
// evaluation counts its alert transitions.
func TestPortRuleTimelineFilters(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID) // fails, opens an alert: notable
	f.evaluate(r.ID) // fails again, one more occurrence: routine
	mid := time.Now()
	f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])
	f.evaluate(r.ID) // passes, resolves the alert: notable
	f.evaluate(r.ID) // passes again: routine

	list := func(filters store.RuleActivitiesFilters) []models.RuleActivity {
		t.Helper()
		acts, err := f.svc.ListRuleActivities(ctx, r.ID, store.Page[store.RuleActivitiesFilters]{Filters: filters})
		require.NoError(t, err)
		return acts.Data
	}
	kinds := func(acts []models.RuleActivity) []string {
		out := make([]string, 0, len(acts))
		for _, a := range acts {
			out = append(out, a.Kind)
		}
		return out
	}
	verdicts := func(acts []models.RuleActivity) []string {
		var out []string
		for _, a := range acts {
			if a.Kind == "evaluation.completed" {
				var c models.Capture
				require.NoError(t, json.Unmarshal(a.Payload, &c))
				out = append(out, string(c.Verdict))
			}
		}
		return out
	}

	all := list(store.RuleActivitiesFilters{})
	assert.Equal(t, []string{"pass", "pass", "fail", "fail"}, verdicts(all))

	changes := list(store.RuleActivitiesFilters{Changes: true})
	assert.Equal(t, []string{"pass", "fail"}, verdicts(changes), "the repeats are hidden")
	assert.Equal(t, "rule.created", changes[len(changes)-1].Kind, "a rule change always shows")
	assert.Contains(t, kinds(changes), "alert.opened")

	assert.Equal(t, []string{"rule.created"}, kinds(list(store.RuleActivitiesFilters{Category: "rule"})))
	assert.Equal(t, []string{"fail", "fail"}, verdicts(list(store.RuleActivitiesFilters{Verdict: "fail"})))
	assert.NotContains(t, kinds(list(store.RuleActivitiesFilters{Category: "evaluation"})), "rule.created")

	assert.Equal(t, []string{"pass", "pass"}, verdicts(list(store.RuleActivitiesFilters{StartTime: mid})))
	before := list(store.RuleActivitiesFilters{EndTime: mid})
	assert.Equal(t, []string{"fail", "fail"}, verdicts(before))
	assert.Equal(t, "rule.created", before[len(before)-1].Kind)

	opened := list(store.RuleActivitiesFilters{Verdict: "fail", Changes: true})
	require.Equal(t, "evaluation.completed", opened[0].Kind)
	var c models.Capture
	require.NoError(t, json.Unmarshal(opened[0].Payload, &c))
	assert.Equal(t, 1, c.TransitionCount, "the evaluation counts the alert it opened")

	// The contract requires transitionCount: an evaluation that moved no alert says 0.
	quiet := 0
	for _, a := range list(store.RuleActivitiesFilters{Category: "evaluation"}) {
		if a.Kind != "evaluation.completed" {
			continue
		}
		var payload map[string]any
		require.NoError(t, json.Unmarshal(a.Payload, &payload))
		require.Contains(t, payload, "transitionCount")
		if payload["transitionCount"] == float64(0) {
			quiet++
		}
	}
	assert.Positive(t, quiet, "one of the evaluations moved no alert")
}

// Every run proves what it found at its time, also when nothing changed: its
// capture has the balances of the moment. The alert moves with the gap only, so
// a person who read it can act on it between two runs.
func TestEveryRunLeavesItsCaptureAndTheAlertMovesWithTheGapOnly(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	read := f.onlyAlert(r.ID)
	for range 3 {
		for _, l := range []string{"sub", "control"} {
			f.l.balances[l]["USD/2"] = new(big.Int).Add(f.l.balances[l]["USD/2"], big.NewInt(1000))
		}
		f.evaluate(r.ID)
	}
	assert.Equal(t, read, f.onlyAlert(r.ID), "the gap is still 50")

	captures, err := f.svc.ListCaptures(t.Context(), r.ID, store.Page[store.CapturesFilters]{})
	require.NoError(t, err)
	require.Len(t, captures.Data, 4)
	for i, balance := range []string{"3100", "2100", "1100", "100"} {
		c := captures.Data[i]
		assert.Equal(t, models.VerdictFail, c.Verdict)
		assert.Contains(t, string(c.Evidence), `"balance":"`+balance+`"`)
		assert.Contains(t, string(c.Evidence), `"residual":"50"`)
	}
	assert.True(t, captures.Data[0].CapturedAt.After(captures.Data[1].CapturedAt))

	until := f.clock.Add(time.Hour)
	_, err = f.svc.AcceptAlert(ifMatchCtx(t.Context(), read.StateVersion), read.ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &until})
	require.NoError(t, err)
}

// An alert that reopens keeps when it was first seen, and says since when the
// gap is back.
func TestAReopenedAlertSaysSinceWhen(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	opened := f.onlyAlert(r.ID)
	assert.Equal(t, opened.FirstSeenAt, opened.OpenedAt)
	f.evaluateMoved(r.ID)
	assert.Equal(t, opened.OpenedAt, f.onlyAlert(r.ID).OpenedAt, "a gap that moves is the same episode")

	balance := f.l.balances["control"]["USD/2"]
	f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])
	f.evaluate(r.ID)
	f.advance(90 * 24 * time.Hour)
	f.l.balances["control"]["USD/2"] = balance
	f.evaluate(r.ID)

	a := f.onlyAlert(r.ID)
	assert.Equal(t, models.AlertOpen, a.Status)
	assert.Equal(t, opened.FirstSeenAt, a.FirstSeenAt)
	assert.GreaterOrEqual(t, a.OpenedAt.Sub(a.FirstSeenAt), 90*24*time.Hour)
}
