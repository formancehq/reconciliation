package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limitCS refuses every unit of work that opens a data alert, as the Ledger
// refuses one past its metadata limits.
type limitCS struct{ *memstate.Store }

func (l limitCS) refuses(uow controlstate.UnitOfWork) bool {
	for _, w := range uow.Put {
		if w.Key.Kind == rulelife.KindAlert && !strings.Contains(w.Key.ID, ":"+alertlife.MetaPeriod+":") {
			return true
		}
	}
	return false
}

func (l limitCS) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	if l.refuses(uow) {
		return nil, fmt.Errorf("%w: metadata value too large", controlstate.ErrInvalid)
	}
	return l.Store.Commit(ctx, uow)
}

func (l limitCS) CommitReceipt(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if l.refuses(uow) {
		return controlstate.Receipt{}, fmt.Errorf("%w: metadata value too large", controlstate.ErrInvalid)
	}
	return l.Store.CommitReceipt(ctx, uow)
}

// An evaluation whose plan the store refuses answers with an ERROR capture
// at the commit stage, not with a 500 that records nothing.
func TestPortARefusedEvaluationIsRecorded(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.svc.cs = limitCS{f.cs}

	c, err := f.svc.EvaluateRule(t.Context(), r.ID, EvaluateRuleRequest{})
	require.NoError(t, err)
	assert.Equal(t, models.EvaluationError, c.Result)
	assert.Equal(t, alertlife.StageCommit, c.FailedStage)
	assert.Contains(t, c.Error, "metadata value too large")
	assert.NotZero(t, c.TransactionID, "the capture is committed")

	// The scheduled path records it under the tick too.
	out, err := f.svc.EvaluateScheduled(t.Context(), r.ID, f.now())
	require.NoError(t, err)
	assert.Equal(t, "committed", out.String())
}
