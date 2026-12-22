package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/go-libs/v5/pkg/query"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// gaugeState is memstate with the gauge capability of the Ledger adapter:
// a rule's gauge counts the status units its alerts hold. With it the
// service takes the path production takes (ledgerstate.Store.Gauges); bare
// memstate makes the service fall back to listing alerts.
type gaugeState struct{ *memstate.Store }

func (g gaugeState) Gauges(ctx context.Context, keys ...controlstate.Key) (map[controlstate.Key]map[string]int64, error) {
	out := map[controlstate.Key]map[string]int64{}
	for _, k := range keys {
		alerts, err := g.List(ctx, rulelife.KindAlert, map[string]string{alertlife.FieldRule: k.ID})
		if err != nil {
			return nil, err
		}
		counts := map[string]int64{}
		for _, a := range alerts {
			for _, asset := range []string{alertlife.AssetOpen, alertlife.AssetAck, alertlife.AssetAccepted} {
				counts[asset] += a.Balances[asset]
			}
		}
		out[k] = counts
	}
	return out, nil
}

// The counts and the recovery read the rules' gauges in production: on the
// gauge path they give what listing the alerts gives.
func TestPortGaugePath(t *testing.T) {
	f := newPortFixture(t)
	gs := gaugeState{f.cs}
	f.svc.cs = gs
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

	ids := []uuid.UUID{open.ID, acked.ID, accepted.ID}
	viaGauges, err := f.svc.AlertCountsByRule(ctx, ids)
	require.NoError(t, err)
	f.svc.cs = f.cs // the listing fallback
	viaList, err := f.svc.AlertCountsByRule(ctx, ids)
	require.NoError(t, err)
	assert.Equal(t, viaList, viaGauges)
	assert.Equal(t, models.AlertCounts{Open: 1}, viaGauges[open.ID])
	assert.Equal(t, models.AlertCounts{Acknowledged: 1}, viaGauges[acked.ID])
	assert.Equal(t, models.AlertCounts{Accepted: 1}, viaGauges[accepted.ID])

	// The scheduler sweeps only the rule whose gauge counts an acceptance.
	f.svc.cs = gs
	active, err := f.svc.ActiveRules(ctx)
	require.NoError(t, err)
	sweep := map[uuid.UUID]bool{}
	for _, r := range active {
		sweep[r.ID] = r.MayExpire
	}
	assert.Equal(t, map[uuid.UUID]bool{open.ID: false, acked.ID: false, accepted.ID: true}, sweep)

	// The gauge follows the acceptance once it expires.
	f.advance(2 * time.Hour)
	n, err := f.svc.ExpireAcceptances(ctx, accepted.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	counts, err := f.svc.AlertCountsByRule(ctx, []uuid.UUID{accepted.ID})
	require.NoError(t, err)
	assert.Equal(t, models.AlertCounts{Open: 1}, counts[accepted.ID])
}

// An acceptance on a periodic rule has no expiresAt, so the scheduler never
// sweeps that rule, whatever its gauge counts: such acceptances pile up over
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

	for name, cs := range map[string]controlstate.Store{"gauges": gaugeState{f.cs}, "listing": f.cs} {
		f.svc.cs = cs
		rules, err := f.svc.ActiveRules(ctx)
		require.NoError(t, err, name)
		require.Len(t, rules, 1, name)
		assert.False(t, rules[0].MayExpire, name)
	}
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
		opts := store.NewPaginatedQueryOptions(store.AlertsFilters{})
		if q != "" {
			opts = withQuery(t, q)
		}
		page, err := f.svc.ListAlerts(ctx, store.NewGetAlertsQuery(opts))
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

	_, err = f.svc.ListAlerts(ctx, store.NewGetAlertsQuery(withQuery(t, `{"$match":{"status":"SNOOZED"}}`)))
	require.ErrorIs(t, err, store.ErrInvalidQuery)
	_, err = f.svc.ListAlerts(ctx, store.NewGetAlertsQuery(withQuery(t, `{"$match":{"accepted":"yes"}}`)))
	require.ErrorIs(t, err, store.ErrInvalidQuery)
}

func withQuery(t *testing.T, q string) store.PaginatedQueryOptions[store.AlertsFilters] {
	t.Helper()
	qb, err := query.ParseJSON(q)
	require.NoError(t, err)
	return store.NewPaginatedQueryOptions(store.AlertsFilters{}).WithQueryBuilder(qb)
}
