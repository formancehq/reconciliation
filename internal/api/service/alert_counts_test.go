package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// The counts, the scheduler's sweep and an expiry read each rule's counts.
func TestPortAlertCounts(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()

	open := f.rule(true)
	f.evaluate(open.ID)
	acked := f.rule(true)
	f.evaluate(acked.ID)
	_, err := f.svc.AckAlert(ctx, f.onlyAlert(acked.ID).ID, &AckAlertRequest{})
	require.NoError(t, err)
	accepted := f.rule(true)
	f.evaluate(accepted.ID)
	until := f.clock.Add(time.Hour)
	_, err = f.svc.AcceptAlert(ctx, f.onlyAlert(accepted.ID).ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &until})
	require.NoError(t, err)

	assert.Equal(t, models.AlertCounts{Open: 1}, f.counts(open.ID))
	assert.Equal(t, models.AlertCounts{Acknowledged: 1}, f.counts(acked.ID))
	assert.Equal(t, models.AlertCounts{Accepted: 1}, f.counts(accepted.ID))

	// The scheduler sweeps only the rule that counts an acceptance.
	active, err := f.svc.ActiveRules(ctx)
	require.NoError(t, err)
	sweep := map[uuid.UUID]bool{}
	for _, r := range active {
		sweep[r.ID] = r.MayExpire
	}
	assert.Equal(t, map[uuid.UUID]bool{open.ID: false, acked.ID: false, accepted.ID: true}, sweep)

	// The counts follow the acceptance once it expires.
	f.advance(2 * time.Hour)
	n, err := f.svc.ExpireAcceptances(ctx, accepted.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, models.AlertCounts{Open: 1}, f.counts(accepted.ID))
}

// counts is the rule's live alert tally, as the rules list serves it.
func (f *portFixture) counts(ruleID uuid.UUID) models.AlertCounts {
	f.t.Helper()
	page, err := f.svc.ListRules(f.t.Context(), where(`{"$match":{"id":"`+ruleID.String()+`"}}`))
	require.NoError(f.t, err)
	require.Len(f.t, page.Data, 1)
	require.NotNil(f.t, page.Data[0].Alerts)
	return *page.Data[0].Alerts
}

// An acceptance on a periodic rule has no expiresAt, so the scheduler never
// sweeps that rule, whatever it counts: such acceptances pile up over
// the periods, and every wake used to read them all.
func TestPortAPeriodicRuleIsNeverSwept(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r, err := f.svc.CreateRule(ctx, &CreateRuleRequest{
		Name: "daily", TemplateKind: models.TemplateBalanceEquation, PeriodType: models.PeriodTypeDaily,
		TemplateSpec: paritySpec(t, "sub", "control", `{"$match":{"address":"a"}}`, nil), Severity: models.SeverityHigh,
	})
	require.NoError(t, err)
	f.evaluate(r.ID)
	_, err = f.svc.AcceptAlert(ctx, f.onlyAlert(r.ID).ID, &AcceptAlertRequest{Note: "known"})
	require.NoError(t, err)

	rules, err := f.svc.ActiveRules(ctx)
	require.NoError(t, err)
	require.Len(t, rules, 1)
	assert.False(t, rules[0].MayExpire)
}

// The alert list filters by status (RESOLVED includes accepted alerts),
// rule, period and fingerprint, on the service, not only behind a mock.
func TestPortListAlertsFilters(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	a := f.rule(true)
	f.evaluate(a.ID) // open
	b := f.rule(true)
	f.evaluate(b.ID)
	_, err := f.svc.AckAlert(ctx, f.onlyAlert(b.ID).ID, &AckAlertRequest{})
	require.NoError(t, err)
	c := f.rule(true)
	f.evaluate(c.ID)
	until := f.clock.Add(time.Hour)
	_, err = f.svc.AcceptAlert(ctx, f.onlyAlert(c.ID).ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &until})
	require.NoError(t, err)
	d := f.rule(true)
	f.evaluate(d.ID)
	require.NoError(t, f.svc.DeleteRule(ctx, d.ID)) // resolves its alert, not accepted

	list := func(q string) []uuid.UUID {
		t.Helper()
		page, err := f.svc.ListAlerts(ctx, where(q))
		require.NoError(t, err)
		var rules []uuid.UUID
		for _, al := range page.Data {
			rules = append(rules, al.RuleID)
		}
		return rules
	}
	assert.ElementsMatch(t, []uuid.UUID{a.ID}, list(`{"$match":{"status":"OPEN"}}`))
	assert.ElementsMatch(t, []uuid.UUID{b.ID}, list(`{"$match":{"status":"ACKNOWLEDGED"}}`))
	assert.ElementsMatch(t, []uuid.UUID{c.ID, d.ID}, list(`{"$match":{"status":"RESOLVED"}}`), "an accepted alert is listed as resolved")
	assert.ElementsMatch(t, []uuid.UUID{c.ID}, list(`{"$match":{"accepted":true}}`), "the acceptances that hold, whatever the status key")
	assert.ElementsMatch(t, []uuid.UUID{c.ID}, list(`{"$and":[{"$match":{"accepted":"true"}},{"$match":{"status":"RESOLVED"}}]}`))
	assert.ElementsMatch(t, []uuid.UUID{d.ID}, list(`{"$and":[{"$match":{"accepted":false}},{"$match":{"status":"RESOLVED"}}]}`), "resolved, acceptances left out")
	assert.ElementsMatch(t, []uuid.UUID{a.ID, b.ID}, list(`{"$match":{"accepted":false}}`), "without status, the active view")
	assert.Empty(t, list(`{"$and":[{"$match":{"accepted":true}},{"$match":{"status":"OPEN"}}]}`), "an accepted alert is never open")
	assert.ElementsMatch(t, []uuid.UUID{c.ID}, list(`{"$and":[{"$match":{"accepted":true}},{"$match":{"ruleID":"`+c.ID.String()+`"}}]}`))
	assert.ElementsMatch(t, []uuid.UUID{b.ID}, list(`{"$match":{"ruleID":"`+b.ID.String()+`"}}`))
	assert.ElementsMatch(t, []uuid.UUID{a.ID, b.ID}, list(""), "the active view by default: open, then acknowledged")
	assert.ElementsMatch(t, []uuid.UUID{a.ID, b.ID}, list(`{"$match":{"periodID":"continuous"}}`))
	assert.ElementsMatch(t, []uuid.UUID{a.ID, b.ID}, list(`{"$match":{"fingerprint":"asset:USD/2"}}`))
	assert.ElementsMatch(t, []uuid.UUID{c.ID, d.ID}, list(`{"$and":[{"$match":{"status":"RESOLVED"}},{"$match":{"periodID":"continuous"}}]}`))
	assert.ElementsMatch(t, []uuid.UUID{a.ID, b.ID}, list(`{"$match":{"severity":"high"}}`), "severity is filtered by the list")
	assert.Empty(t, list(`{"$match":{"severity":"low"}}`))
	assert.Empty(t, list(`{"$match":{"fingerprint":"asset:EUR/2"}}`))

	_, err = f.svc.ListAlerts(ctx, where(`{"$match":{"status":"SNOOZED"}}`))
	require.ErrorIs(t, err, store.ErrInvalidQuery)
	_, err = f.svc.ListAlerts(ctx, where(`{"$match":{"accepted":"yes"}}`))
	require.ErrorIs(t, err, store.ErrInvalidQuery)
}

func where(q string) store.Page[store.Expression] {
	return store.Page[store.Expression]{Filters: store.Expression(q)}
}
