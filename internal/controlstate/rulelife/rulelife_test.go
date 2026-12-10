package rulelife_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/controlstatetest"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

const at = "2026-12-03T10:00:00Z"

func newRule(t *testing.T, s *memstate.Store) string {
	t.Helper()
	id := uuid.NewString()
	_, err := rulelife.Create(t.Context(), s, id, map[string]string{"template": "balance_bounds"}, uuid.NewString(), nil)
	require.NoError(t, err)
	return id
}

func load(t *testing.T, s controlstate.ControlState, k controlstate.Key) controlstate.Entry {
	t.Helper()
	snap, err := s.Load(t.Context(), k)
	require.NoError(t, err)
	return snap.Get(k)
}

// putAlert creates an alert of rule holding one unit of status.
func putAlert(t *testing.T, s controlstate.ControlState, rule, id, status, asset string) controlstate.Key {
	t.Helper()
	k := controlstate.Key{Kind: rulelife.KindAlert, ID: id}
	_, err := s.Commit(t.Context(), controlstate.UnitOfWork{
		IdempotencyKey: "put:" + id,
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
		Put: []controlstate.Write{{Key: k, Fields: map[string]string{
			rulelife.FieldRule: rule, rulelife.FieldStatus: status, "snoozedUntil": at,
		}, Move: map[string]int64{asset: 1}}},
	})
	require.NoError(t, err)
	return k
}

func TestCreateIsActiveAndEvaluable(t *testing.T) {
	s := memstate.New()
	id := newRule(t, s)
	ruleKey, seqKey := rulelife.Keys(id)
	assert.Equal(t, rulelife.StateActive, load(t, s, ruleKey).Fields[rulelife.FieldState])
	assert.NoError(t, rulelife.Evaluable(load(t, s, seqKey)))
	assert.ErrorIs(t, rulelife.Evaluable(controlstate.Entry{Key: seqKey}), rulelife.ErrNotFound, "an unknown rule")
}

func TestDeleteStopsEvaluationsAndIsFinal(t *testing.T) {
	s := memstate.New()
	id := newRule(t, s)
	ruleKey, seqKey := rulelife.Keys(id)
	_, err := rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, at, 3)
	require.NoError(t, err)
	rule := load(t, s, ruleKey)
	assert.True(t, rulelife.Deleted(rule))
	assert.True(t, rulelife.Disabled(rule), "a deleted rule is off too")
	assert.Equal(t, at, rule.Fields[rulelife.FieldDeletedAt])
	assert.ErrorIs(t, rulelife.Evaluable(load(t, s, seqKey)), rulelife.ErrNotFound)

	_, err = rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, at, 3)
	assert.ErrorIs(t, err, rulelife.ErrNotFound)
	_, err = controlstatetest.SetEnabled(t.Context(), s, id, true, controlstate.Absent, at)
	assert.ErrorIs(t, err, rulelife.ErrNotFound, "a deleted rule cannot be turned back on")
}

func TestChangesCheckIfMatch(t *testing.T) {
	s := memstate.New()
	id := newRule(t, s)
	ruleKey, _ := rulelife.Keys(id)
	v := load(t, s, ruleKey).Version
	_, err := rulelife.Update(t.Context(), s, nil, id, map[string]string{"name": "x"}, v+1, at, 3, nil)
	require.ErrorIs(t, err, controlstate.ErrConflict)
	_, err = rulelife.Delete(t.Context(), s, nil, id, v+1, at, 3)
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.False(t, rulelife.Deleted(load(t, s, ruleKey)), "nothing written")

	_, err = rulelife.Update(t.Context(), s, nil, id, map[string]string{"name": "x"}, v, at, 3, nil)
	require.NoError(t, err)
	assert.Equal(t, "x", load(t, s, ruleKey).Fields["name"])
}

func TestTurningARuleOnOrOff(t *testing.T) {
	s := memstate.New()
	id := newRule(t, s)
	_, seqKey := rulelife.Keys(id)
	vs, err := controlstatetest.SetEnabled(t.Context(), s, id, true, controlstate.Absent, at)
	require.NoError(t, err)
	assert.Nil(t, vs, "the flag it already has writes nothing")

	_, err = controlstatetest.SetEnabled(t.Context(), s, id, false, controlstate.Absent, at)
	require.NoError(t, err)
	assert.ErrorIs(t, rulelife.Evaluable(load(t, s, seqKey)), rulelife.ErrDisabled)
	_, err = controlstatetest.SetEnabled(t.Context(), s, id, true, controlstate.Absent, at)
	require.NoError(t, err)
	assert.NoError(t, rulelife.Evaluable(load(t, s, seqKey)))
}

// seqRacer commits a sequence step, as an evaluation does, right before the
// next commit.
type seqRacer struct {
	*memstate.Store
	once sync.Once
	seq  controlstate.Key
	t    *testing.T
}

func (r *seqRacer) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	r.once.Do(func() {
		e := load(r.t, r.Store, r.seq)
		f := map[string]string{}
		for k, v := range e.Fields {
			f[k] = v
		}
		f["last"] = "capture"
		_, err := r.Store.Commit(ctx, controlstate.UnitOfWork{
			IdempotencyKey: "capture:" + r.seq.ID,
			Expect:         []controlstate.Precondition{controlstate.Expect(e)},
			Put:            []controlstate.Write{{Key: r.seq, Fields: f}},
		})
		require.NoError(r.t, err)
	})
	return r.Store.Commit(ctx, uow)
}

// A sequence that moved alone, because an evaluation committed in between,
// is re-read and the change retried: the If-Match on the rule still holds.
func TestAChangeRetriesWhenOnlyTheSequenceMoved(t *testing.T) {
	s := memstate.New()
	id := newRule(t, s)
	ruleKey, seqKey := rulelife.Keys(id)
	v := load(t, s, ruleKey).Version
	_, err := rulelife.Delete(t.Context(), &seqRacer{Store: s, seq: seqKey, t: t}, nil, id, v, at, 3)
	require.NoError(t, err)
	assert.True(t, rulelife.Deleted(load(t, s, ruleKey)))
	assert.True(t, rulelife.Deleted(load(t, s, seqKey)))
}

func TestCloseAlertsNeedsADeletedRule(t *testing.T) {
	s := memstate.New()
	id := newRule(t, s)
	_, err := rulelife.CloseAlerts(t.Context(), s, id, at, 3)
	assert.ErrorIs(t, err, controlstate.ErrInvalid)
}

// The deletion sweep resolves open and acknowledged alerts, gives back their
// units and clears their snooze. Accepted alerts and other rules' alerts stay.
func TestCloseAlertsResolvesOpenAndAcknowledgedOnly(t *testing.T) {
	s := memstate.New()
	id, other := newRule(t, s), newRule(t, s)
	open := putAlert(t, s, id, "a1", rulelife.StatusOpen, rulelife.AssetOpen)
	ack := putAlert(t, s, id, "a2", rulelife.StatusAck, rulelife.AssetAck)
	accepted := putAlert(t, s, id, "a3", "accepted", "ACCEPTED")
	foreign := putAlert(t, s, other, "b1", "open", rulelife.AssetOpen)
	_, err := rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, at, 3)
	require.NoError(t, err)

	n, err := rulelife.CloseAlerts(t.Context(), s, id, at, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	for _, k := range []controlstate.Key{open, ack} {
		e := load(t, s, k)
		assert.Equal(t, rulelife.StatusResolved, e.Fields[rulelife.FieldStatus])
		assert.Equal(t, rulelife.ResolutionRuleDeleted, e.Fields["resolution"])
		assert.Empty(t, e.Fields["snoozedUntil"])
		assert.Zero(t, e.Balances[rulelife.AssetOpen]+e.Balances[rulelife.AssetAck])
		rs, _, err := s.Records(t.Context(), k, controlstate.RecordQuery{Kind: "activity", Match: map[string]string{rulelife.FieldNotable: "true"}}, "", 5)
		require.NoError(t, err)
		require.Len(t, rs, 1, "the closing is a change of the alert")
		assert.Equal(t, "alert.resolved", rs[0].Fields["action"])
	}
	assert.Equal(t, "accepted", load(t, s, accepted).Fields[rulelife.FieldStatus])
	assert.Equal(t, "open", load(t, s, foreign).Fields[rulelife.FieldStatus])

	n, err = rulelife.CloseAlerts(t.Context(), s, id, at, 3)
	require.NoError(t, err)
	assert.Zero(t, n, "a second sweep finds nothing")
}

// Sweep walks every page once, even when each page's callback moves the
// entries it read, and the deletion sweep closes alerts past one batch.
func TestSweepCrossesPages(t *testing.T) {
	s := memstate.New()
	id := newRule(t, s)
	total := 2*rulelife.BatchSize + 7
	for i := range total {
		putAlert(t, s, id, fmt.Sprintf("a%04d", i), "open", rulelife.AssetOpen)
	}
	var pages []int
	seen := map[string]bool{}
	err := rulelife.Sweep(t.Context(), s, rulelife.KindAlert, map[string]string{rulelife.FieldRule: id}, func(page []controlstate.Entry) error {
		pages = append(pages, len(page))
		for _, e := range page {
			assert.False(t, seen[e.Key.ID], "read twice: %s", e.Key.ID)
			seen[e.Key.ID] = true
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []int{rulelife.BatchSize, rulelife.BatchSize, 7}, pages)
	assert.Len(t, seen, total)

	_, err = rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, at, 3)
	require.NoError(t, err)
	n, err := rulelife.CloseAlerts(t.Context(), s, id, at, 3)
	require.NoError(t, err)
	assert.Equal(t, total, n)
	left := 0
	require.NoError(t, rulelife.Sweep(t.Context(), s, rulelife.KindAlert, map[string]string{rulelife.FieldRule: id, rulelife.FieldStatus: "open"}, func(page []controlstate.Entry) error {
		left += len(page)
		return nil
	}))
	assert.Zero(t, left)
}

// listSpy records every alert a list returns.
type listSpy struct {
	*memstate.Store
	seen []controlstate.Entry
}

func (s *listSpy) ListPage(ctx context.Context, kind string, match map[string]string, cursor string, limit int) ([]controlstate.Entry, string, error) {
	page, next, err := s.Store.ListPage(ctx, kind, match, cursor, limit)
	s.seen = append(s.seen, page...)
	return page, next, err
}

// TestCloseAlertsReadsOnlyActiveAlerts: the sweep filters on status in the
// list, so a rule's resolved and accepted alerts, which only accumulate, are
// never read.
func TestCloseAlertsReadsOnlyActiveAlerts(t *testing.T) {
	spy := &listSpy{Store: memstate.New()}
	id := newRule(t, spy.Store)
	for i := range 3 * rulelife.BatchSize {
		putAlert(t, spy.Store, id, fmt.Sprintf("r%d", i), rulelife.StatusResolved, "RESOLVED")
	}
	putAlert(t, spy.Store, id, "x1", "accepted", "ACCEPTED")
	open := putAlert(t, spy.Store, id, "o1", rulelife.StatusOpen, rulelife.AssetOpen)
	ack := putAlert(t, spy.Store, id, "k1", rulelife.StatusAck, rulelife.AssetAck)
	_, err := rulelife.Delete(t.Context(), spy.Store, nil, id, controlstate.Absent, at, 3)
	require.NoError(t, err)

	n, err := rulelife.CloseAlerts(t.Context(), spy, id, at, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	keys := make([]controlstate.Key, 0, len(spy.seen))
	for _, e := range spy.seen {
		keys = append(keys, e.Key)
	}
	assert.ElementsMatch(t, []controlstate.Key{open, ack}, keys, "only the active alerts are read")

	spy.seen = nil
	n, err = rulelife.CloseAlerts(t.Context(), spy, id, at, 3)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Empty(t, spy.seen, "a finished sweep reads no alert again")
}
