package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// The timeline names who created, changed, ran and deleted a rule. A scheduled
// evaluation names nobody.
func TestTheTimelineNamesWhoActed(t *testing.T) {
	f := newPortFixture(t)
	as := func(who string) context.Context { return WithSubject(t.Context(), who) }

	rule, err := f.svc.CreateRule(as("alice"), &CreateRuleRequest{
		Name: "parity", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: paritySpec(t, "sub", "control", `"q"`, nil),
	})
	require.NoError(t, err)
	name := "renamed"
	_, err = f.svc.PatchRule(as("bob"), rule.ID, store.RulePatch{Name: &name})
	require.NoError(t, err)
	capture, err := f.svc.EvaluateRule(as("carol"), rule.ID, EvaluateRuleRequest{})
	require.NoError(t, err)
	require.NotNil(t, capture.Actor)
	assert.Equal(t, "carol", capture.Actor.Subject, "the answer of the evaluation")
	_, err = f.svc.EvaluateScheduled(t.Context(), rule.ID, f.now())
	require.NoError(t, err)
	require.NoError(t, f.svc.DeleteRule(as("dave"), rule.ID))

	page, err := f.svc.ListRuleActivities(t.Context(), rule.ID, store.Page[store.RuleActivitiesFilters]{})
	require.NoError(t, err)
	got := map[string]string{}
	for _, a := range page.Data {
		if a.Category == "alert" {
			continue
		}
		var payload struct {
			Trigger string        `json:"trigger"`
			Actor   *models.Actor `json:"actor"`
		}
		require.NoError(t, json.Unmarshal(a.Payload, &payload))
		who := ""
		if payload.Actor != nil {
			who = string(payload.Actor.Source) + " " + payload.Actor.Subject
		}
		got[strings.TrimSpace(a.Kind+" "+payload.Trigger)] = who
	}
	assert.Equal(t, map[string]string{
		"rule.created": "token alice", "rule.updated": "token bob", "rule.deleted": "token dave",
		"evaluation.completed manual": "token carol", "evaluation.completed scheduled": "",
	}, got)
}

// With authentication on, a token that names nobody changes and runs nothing.
func TestARuleActionNeedsASubject(t *testing.T) {
	f := newPortFixture(t)
	rule := f.rule(true)
	ctx := WithAuthEnforced(t.Context())
	name := "renamed"

	_, err := f.svc.CreateRule(ctx, &CreateRuleRequest{
		Name: "parity", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: paritySpec(t, "sub", "control", `"q"`, nil),
	})
	require.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.PatchRule(ctx, rule.ID, store.RulePatch{Name: &name})
	require.ErrorIs(t, err, ErrValidation)
	_, err = f.svc.EvaluateRule(ctx, rule.ID, EvaluateRuleRequest{})
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorIs(t, f.svc.DeleteRule(ctx, rule.ID), ErrValidation)
}

// The address of a Ledger that does not answer stays in the logs: not in the
// capture, the alert, their records or a preview.
func TestATransportErrorNamesNoAddress(t *testing.T) {
	f := newPortFixture(t)
	rule := f.rule(true)
	f.l.failErr = status.Error(codes.Unavailable, `connection error: desc = "transport: Error while dialing: dial tcp 10.4.7.12:8888"`)

	capture := f.evaluate(rule.ID)
	assert.Equal(t, models.VerdictError, capture.Verdict)
	assert.Contains(t, capture.Error, "the Ledger is unavailable")
	alert := f.onlyAlert(rule.ID)
	assert.Contains(t, alert.Error, "the Ledger is unavailable")
	preview, err := f.svc.PreviewRule(t.Context(), &PreviewRuleRequest{
		TemplateKind: models.TemplateBalanceEquation, TemplateSpec: paritySpec(t, "sub", "control", `"q"`, nil),
	})
	require.NoError(t, err)
	assert.Contains(t, preview.Error, "the Ledger is unavailable")

	_, seqKey := rulelife.Keys(rule.ID.String())
	records, _, err := f.cs.Records(t.Context(), seqKey, controlstate.RecordQuery{}, "", 100)
	require.NoError(t, err)
	for _, v := range []any{capture, alert, preview, records} {
		assert.NotContains(t, encodeJSON(v), "10.4.7.12")
	}
}

// A preview has the time of an evaluation, no more.
func TestAPreviewThatHangsEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPortFixture(t)
		res := engine.Resolvers{Ledger: hangingLedger{f.l}}
		eng, err := engine.New(res, engine.DefaultLimits)
		require.NoError(t, err)
		svc := NewPortService(f.cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now))

		began := time.Now()
		preview, err := svc.PreviewRule(t.Context(), &PreviewRuleRequest{
			TemplateKind: models.TemplateBalanceEquation, TemplateSpec: paritySpec(t, "sub", "control", `"q"`, nil),
		})
		require.NoError(t, err)
		assert.Equal(t, EvaluationTimeout, time.Since(began))
		assert.Equal(t, models.EvaluationError, preview.Result)
		assert.Contains(t, preview.Error, "did not finish within 5m0s")
	})
}

func TestAListFilterHasABoundedDepth(t *testing.T) {
	nested := func(n int) store.Expression {
		return store.Expression(strings.Repeat(`{"$and":[`, n) + `{"$match":{"status":"OPEN"}}` + strings.Repeat(`]}`, n))
	}
	conds, _, err := matchConditions(nested(maxFilterDepth))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"status": "OPEN"}, conds)
	_, _, err = matchConditions(nested(maxFilterDepth + 1))
	require.ErrorIs(t, err, store.ErrInvalidQuery)

	began := time.Now()
	_, _, err = matchConditions(nested(5000))
	require.ErrorIs(t, err, store.ErrInvalidQuery)
	assert.Less(t, time.Since(began), time.Second)
}

// A rule shows the evaluation that is writing its alerts, or was cut short,
// until its capture or a change of the rule.
func TestARuleShowsTheEvaluationThatWrites(t *testing.T) {
	f := newPortFixture(t)
	rule := f.rule(true)
	mark := func() (uuid.UUID, time.Time) {
		t.Helper()
		_, seqKey := rulelife.Keys(rule.ID.String())
		snap, err := f.cs.Load(t.Context(), seqKey)
		require.NoError(t, err)
		seq, id, since := snap.Get(seqKey), uuid.New(), f.now()
		fields := map[string]string{}
		for k, v := range seq.Fields {
			fields[k] = v
		}
		rulelife.SetRunning(fields, id.String(), stamp(since), 750)
		_, err = f.cs.Commit(t.Context(), controlstate.UnitOfWork{Put: []controlstate.Write{seq.Write(fields)}})
		require.NoError(t, err)
		return id, since
	}
	running := func() *models.RunningEvaluation {
		t.Helper()
		r, err := f.svc.GetRule(t.Context(), rule.ID)
		require.NoError(t, err)
		return r.Running
	}

	require.Nil(t, running())
	id, since := mark()
	assert.Equal(t, &models.RunningEvaluation{EvaluationID: id, Since: since, AlertCount: 750}, running())
	f.evaluate(rule.ID)
	assert.Nil(t, running(), "a capture ends it")

	mark()
	name := "renamed"
	patched, err := f.svc.PatchRule(t.Context(), rule.ID, store.RulePatch{Name: &name})
	require.NoError(t, err)
	assert.Nil(t, patched.Running, "a rule change ends it")
	assert.Nil(t, running())
}

// maxAlerts of the rule decides how many alerts one evaluation opens.
func TestTheRuleSetsHowManyAlertsOpen(t *testing.T) {
	f := newPortFixture(t)
	spec := func(more string) json.RawMessage {
		return json.RawMessage(`{"accounts":{"id":"batches","ledger":"books","query":{"$match":{"address":"batch:*"}},"asset":"EUR/2"},"limit":{"max":"0"},"alertPer":"account"` + more + `}`)
	}
	rule, err := f.svc.CreateRule(t.Context(), &CreateRuleRequest{
		Name: "batches", TemplateKind: models.TemplateAccountDifferences, TemplateSpec: spec(""),
	})
	require.NoError(t, err)
	f.l.holdings = holdingsAbove(alertlife.DefaultMaxAlerts + 50)

	capture := f.evaluate(rule.ID)
	assert.Equal(t, models.VerdictError, capture.Verdict)
	assert.Contains(t, capture.Error, "too many alerts to open: 250, the maximum is 200 per evaluation")

	_, err = f.svc.PatchRule(t.Context(), rule.ID, store.RulePatch{TemplateSpec: spec(`,"maxAlerts":250`)})
	require.NoError(t, err)
	capture = f.evaluate(rule.ID)
	assert.Equal(t, models.VerdictFail, capture.Verdict)
	assert.Equal(t, 251, capture.TransitionCount, "250 alerts, and evaluation.failed resolves")
}
