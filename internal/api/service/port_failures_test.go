package service

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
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
	assert.Equal(t, "error", string(c.Verdict))
	assert.Equal(t, alertlife.StageCommit, c.FailedStage)
	assert.Contains(t, c.Error, "metadata value too large")
	assert.NotZero(t, c.TransactionID, "the capture is committed")

	// The scheduled path records it under the tick too.
	out, err := f.svc.EvaluateScheduled(t.Context(), r.ID, f.now())
	require.NoError(t, err)
	assert.Equal(t, "committed", out.String())
}

// failRuleCS fails every alert listing of one rule, as a rule whose sweep
// keeps conflicting would.
type failRuleCS struct {
	*memstate.Store
	rule string
}

func (f failRuleCS) ListPage(ctx context.Context, kind string, match map[string]string, cursor string, limit int) ([]controlstate.Entry, string, error) {
	if kind == rulelife.KindAlert && match[alertlife.FieldRule] == f.rule {
		return nil, "", errors.New("listing refused")
	}
	return f.Store.ListPage(ctx, kind, match, cursor, limit)
}

// A rule whose recovery fails does not stop the walk: the rules after it
// are still swept, and the failure is counted and returned.
func TestPortRecoverGoesOnPastAFailingRule(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	// A failing rule between two others, whatever the listing order.
	before, broken, after := f.rule(true), f.rule(true), f.rule(true)
	for _, r := range []uuid.UUID{before.ID, broken.ID, after.ID} {
		f.evaluate(r)
		_, err := rulelife.Delete(ctx, f.cs, nil, r.String(), 0, stamp(f.now()), 3)
		require.NoError(t, err)
	}
	f.svc.cs = failRuleCS{Store: f.cs, rule: broken.ID.String()}

	rec, err := f.svc.Recover(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), broken.ID.String())
	assert.Equal(t, Recovery{DeletedRules: 2, AlertsClosed: 2, Failed: 1}, rec)
	assert.Equal(t, models.AlertResolved, f.onlyAlert(before.ID).Status)
	assert.Equal(t, models.AlertResolved, f.onlyAlert(after.ID).Status)
}

// A reopened alert is fixed by a transaction of its current episode: one
// committed before it reopened was already there and did not fix it.
func TestPortTransactionRefsBelongToTheCurrentEpisode(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	first := f.onlyAlert(r.ID)

	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	f.evaluate(r.ID)
	require.Equal(t, models.AlertResolved, f.onlyAlert(r.ID).Status)
	f.advance(time.Hour)
	f.l.balances["control"]["USD/2"] = big.NewInt(50)
	f.evaluate(r.ID)
	reopened := f.onlyAlert(r.ID)
	require.Equal(t, models.AlertOpen, reopened.Status)
	require.True(t, reopened.LastSeenAt.After(first.FirstSeenAt.Add(30*time.Minute)))

	early, late := uint64(1), uint64(2)
	f.txs["control#1"] = CheckedTransaction{ID: early, InsertedAt: first.FirstSeenAt.Add(time.Minute)}
	f.txs["control#2"] = CheckedTransaction{ID: late, InsertedAt: reopened.LastSeenAt.Add(time.Minute)}
	f.l.balances["control"]["USD/2"] = big.NewInt(100)

	_, err := f.svc.ResolveAlert(ctx, first.ID, &ResolveAlertRequest{Note: "booked",
		TransactionRefs: TransactionRefs{{Ledger: "control", TransactionID: &early}}})
	require.ErrorIs(t, err, ErrTransactionRefMismatch, "committed between the first failure and the reopen")

	_, err = f.svc.ResolveAlert(ctx, first.ID, &ResolveAlertRequest{Note: "booked",
		TransactionRefs: TransactionRefs{{Ledger: "control", TransactionID: &late}}})
	require.NoError(t, err)
}

// An edit that changes nothing writes nothing, but a stale If-Match still
// answers 409.
func TestPortNoOpPatchChecksIfMatch(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	same := store.RulePatch{Name: &r.Name}
	require.NoError(t, patchErr(f.svc.PatchRule(ifMatchCtx(t.Context(), r.StateVersion), r.ID, same)))
	require.NoError(t, patchErr(f.svc.PatchRule(t.Context(), r.ID, same)), "no If-Match")
	_, err := f.svc.PatchRule(ifMatchCtx(t.Context(), r.StateVersion+1), r.ID, same)
	require.ErrorIs(t, err, ErrConflict)
}
