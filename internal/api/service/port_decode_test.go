package service

import (
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/go-libs/v5/pkg/query"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

func storedAlert(status string, fields map[string]string) controlstate.Entry {
	f := map[string]string{
		alertlife.FieldID: uuid.NewString(), alertlife.FieldRule: uuid.NewString(),
		alertlife.FieldStatus: status, alertlife.FieldFingerprint: "asset:USD/2",
	}
	for k, v := range fields {
		f[k] = v
	}
	return controlstate.Entry{Key: controlstate.Key{Kind: rulelife.KindAlert, ID: "a"}, Version: 1, Fields: f}
}

// A stored field that does not read back is an error, never a zero or a
// dropped value (precision rule): the alert would otherwise show an accepted
// margin of 0, no labels or no transaction references, as if that were true.
func TestAlertOfRefusesAnUnreadableField(t *testing.T) {
	t.Parallel()

	cases := map[string]controlstate.Entry{
		"margin":    storedAlert(alertlife.StatusAccepted, map[string]string{alertlife.FieldAcceptMarginBps: "ten"}),
		"labels":    storedAlert(alertlife.StatusOpen, map[string]string{alertLabels: `{"team":`}),
		"refs":      storedAlert(alertlife.StatusResolved, map[string]string{alertlife.FieldResolution: alertlife.ResolutionManual, alertTxRefs: `["l:1"`}),
		"ack actor": storedAlert(alertlife.StatusAck, map[string]string{"ackBy": "ana", alertActor: `{"source":`}),
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := alertOf(e)
			require.Error(t, err)
		})
	}
}

// Absent fields stay absent: an accepted alert without a margin reads 0, and
// one with labels and references reads them back.
func TestAlertOfReadsWhatIsStored(t *testing.T) {
	t.Parallel()

	a, err := alertOf(storedAlert(alertlife.StatusAccepted, nil))
	require.NoError(t, err)
	assert.Zero(t, a.Resolution.AcceptMarginBps)

	a, err = alertOf(storedAlert(alertlife.StatusAccepted, map[string]string{alertlife.FieldAcceptMarginBps: "25", alertLabels: `{"team":"ops"}`}))
	require.NoError(t, err)
	assert.Equal(t, int64(25), a.Resolution.AcceptMarginBps)
	assert.Equal(t, map[string]string{"team": "ops"}, a.Labels)

	a, err = alertOf(storedAlert(alertlife.StatusResolved, map[string]string{alertlife.FieldResolution: alertlife.ResolutionManual, alertTxRefs: `["l:1"]`}))
	require.NoError(t, err)
	assert.Len(t, a.Resolution.TransactionRefs, 1)
}

// Two equality filters on one key with different values match nothing: the
// list is empty, not filtered on the last value.
func TestContradictoryFiltersMatchNothing(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)
	ctx := t.Context()

	alerts, err := f.svc.ListAlerts(ctx, store.NewGetAlertsQuery(withQuery(t, `{"$and":[{"$match":{"status":"RESOLVED"}},{"$match":{"status":"OPEN"}}]}`)))
	require.NoError(t, err)
	assert.Empty(t, alerts.Data)
	assert.Empty(t, alerts.Next)

	alerts, err = f.svc.ListAlerts(ctx, store.NewGetAlertsQuery(withQuery(t, `{"$and":[{"$match":{"status":"OPEN"}},{"$match":{"status":"OPEN"}}]}`)))
	require.NoError(t, err)
	assert.Len(t, alerts.Data, 1, "the same value twice is one filter")

	rules, err := f.svc.ListRules(ctx, store.NewGetRulesQuery(store.NewPaginatedQueryOptions(store.RulesFilters{}).
		WithQueryBuilder(query.And(query.Match("enabled", false), query.Match("enabled", true)))))
	require.NoError(t, err)
	assert.Empty(t, rules.Data)

	_, err = f.svc.ListAlerts(ctx, store.NewGetAlertsQuery(withQuery(t, `{"$and":[{"$match":{"owner":"a"}},{"$match":{"owner":"b"}}]}`)))
	require.ErrorIs(t, err, store.ErrInvalidQuery, "an unknown key is refused even when the filter matches nothing")
}

// An accepted evaluation.failed whose acceptance expires reopens without an
// evaluation: its error is carried on. The capture keeps what was found.
func TestAnExpiredAcceptanceKeepsTheError(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	for i := range 201 {
		asset := fmt.Sprintf("C%c%c/2", 'A'+i/26, 'A'+i%26)
		f.l.balances["sub"][asset], f.l.balances["control"][asset] = big.NewInt(2), big.NewInt(1)
	}
	r := f.rule(true)
	c := f.evaluate(r.ID)
	require.Contains(t, string(c.Evidence), `"fingerprint"`, "the capture returned keeps what was found")
	caps, err := f.svc.ListCaptures(ctx, r.ID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
	require.NoError(t, err)
	require.Contains(t, string(caps.Data[0].Evidence), `"evidenceDigest"`, "the one recorded keeps a digest: 202 outcomes are past its budget")
	a := f.onlyAlert(r.ID)
	want := "too many alerts to open: 202, the maximum is 200 per evaluation"
	require.Equal(t, want, a.Error)

	_, err = f.svc.AcceptAlert(ctx, a.ID, &AcceptAlertRequest{Note: "onboarding", ExpiresAt: new(f.clock.Add(time.Hour))})
	require.NoError(t, err)
	f.advance(2 * time.Hour)
	n, err := f.svc.ExpireAcceptances(ctx, r.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	a = f.onlyAlert(r.ID)
	require.Equal(t, models.AlertOpen, a.Status)
	require.Equal(t, want, a.Error)
}
