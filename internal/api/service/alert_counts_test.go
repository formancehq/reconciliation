package service

import (
	"slices"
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
	page, err := f.svc.ListRules(f.t.Context(), store.Page[store.RulesFilters]{})
	require.NoError(f.t, err)
	i := slices.IndexFunc(page.Data, func(r models.Rule) bool { return r.ID == ruleID })
	require.GreaterOrEqual(f.t, i, 0)
	require.NotNil(f.t, page.Data[i].Alerts)
	return *page.Data[i].Alerts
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

	list := func(q store.AlertsFilters) []uuid.UUID {
		t.Helper()
		page, err := f.svc.ListAlerts(ctx, store.Page[store.AlertsFilters]{Filters: q})
		require.NoError(t, err)
		var rules []uuid.UUID
		for _, al := range page.Data {
			rules = append(rules, al.RuleID)
		}
		return rules
	}
	for _, tc := range []struct {
		filters store.AlertsFilters
		want    []uuid.UUID
		why     string
	}{
		{store.AlertsFilters{}, []uuid.UUID{a.ID, b.ID}, "the active view by default"},
		{store.AlertsFilters{Status: "OPEN"}, []uuid.UUID{a.ID}, ""},
		{store.AlertsFilters{Status: "ACKNOWLEDGED"}, []uuid.UUID{b.ID}, ""},
		{store.AlertsFilters{Status: "RESOLVED"}, []uuid.UUID{c.ID, d.ID}, "an accepted alert is listed as resolved"},
		{store.AlertsFilters{Accepted: "true"}, []uuid.UUID{c.ID}, "the acceptances that hold"},
		{store.AlertsFilters{Accepted: "true", Status: "RESOLVED"}, []uuid.UUID{c.ID}, ""},
		{store.AlertsFilters{Accepted: "true", Status: "OPEN"}, nil, "an accepted alert is never open"},
		{store.AlertsFilters{Accepted: "false", Status: "RESOLVED"}, []uuid.UUID{d.ID}, "resolved, acceptances left out"},
		{store.AlertsFilters{Accepted: "false"}, []uuid.UUID{a.ID, b.ID}, "without status, the active view"},
		{store.AlertsFilters{RuleID: b.ID.String()}, []uuid.UUID{b.ID}, ""},
		{store.AlertsFilters{PeriodID: "continuous"}, []uuid.UUID{a.ID, b.ID}, ""},
		{store.AlertsFilters{PeriodID: "continuous", Status: "RESOLVED"}, []uuid.UUID{c.ID, d.ID}, ""},
		{store.AlertsFilters{Fingerprint: "asset:USD/2"}, []uuid.UUID{a.ID, b.ID}, ""},
		{store.AlertsFilters{Fingerprint: "asset:EUR/2"}, nil, ""},
		{store.AlertsFilters{Severity: "high"}, []uuid.UUID{a.ID, b.ID}, ""},
		{store.AlertsFilters{Severity: "low"}, nil, ""},
	} {
		assert.ElementsMatch(t, tc.want, list(tc.filters), "%+v %s", tc.filters, tc.why)
	}

	for _, unknown := range []store.AlertsFilters{{Status: "SNOOZED"}, {Accepted: "yes"}, {Severity: "urgent"}} {
		_, err = f.svc.ListAlerts(ctx, store.Page[store.AlertsFilters]{Filters: unknown})
		require.ErrorIs(t, err, store.ErrInvalidQuery)
	}
}
