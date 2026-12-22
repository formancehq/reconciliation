package service

import (
	"context"
	"encoding/json"
	"math/big"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// hangingLedger never answers: a read ends when its context does.
type hangingLedger struct{ *orchestrationLedger }

func (hangingLedger) AggregateBalance(ctx context.Context, _ string, _ json.RawMessage) (map[string]*big.Int, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A source that never answers ends the evaluation after EvaluationTimeout,
// as a failed read: the tick is captured and evaluation.failed opens, so the
// rule neither hangs nor stops in silence.
func TestPortAnEvaluationThatHangsIsRecordedAsAFailedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPortFixture(t)
		ctx := t.Context()
		r := f.rule(true)
		res := engine.Resolvers{Ledger: hangingLedger{f.l}}
		eng, err := engine.New(res, engine.DefaultLimits)
		require.NoError(t, err)
		svc := NewPortService(f.cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now))

		at, began := f.now(), time.Now()
		out, err := svc.EvaluateScheduled(ctx, r.ID, at)
		require.NoError(t, err)
		assert.Equal(t, tick.Committed, out)
		assert.Equal(t, EvaluationTimeout, time.Since(began))

		caps, err := svc.ListCaptures(ctx, r.ID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
		require.NoError(t, err)
		require.Len(t, caps.Data, 1)
		assert.Equal(t, models.VerdictError, caps.Data[0].Verdict)
		assert.Equal(t, alertlife.StageRead, caps.Data[0].FailedStage)
		assert.Contains(t, caps.Data[0].Error, "did not finish within 5m0s")
		assert.Equal(t, alertlife.MetaEvaluationFailed, f.onlyAlert(r.ID).Fingerprint)

		out, err = svc.EvaluateScheduled(ctx, r.ID, at)
		require.NoError(t, err)
		assert.Equal(t, tick.AlreadyDone, out, "the next wake does not read again for the same tick")
	})
}
