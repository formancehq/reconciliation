package service

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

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
