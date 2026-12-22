package tick_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
)

// A plan that does not record the tick on the sequence could capture the same
// tick twice, so Commit refuses it before writing.
func TestCommit_RefusesAPlanWithoutTheTick(t *testing.T) {
	s := memstate.New()
	seq := controlstate.Key{Kind: "eval", ID: uuid.NewString()}
	_, err := s.Commit(t.Context(), controlstate.UnitOfWork{
		IdempotencyKey: uuid.NewString(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(seq)},
		Put:            []controlstate.Write{{Key: seq, Fields: map[string]string{"last": "created"}}},
	})
	require.NoError(t, err)

	noTick := func(_ context.Context, e controlstate.Entry) (controlstate.UnitOfWork, error) {
		return controlstate.UnitOfWork{
			Expect: []controlstate.Precondition{controlstate.Expect(e)},
			Put:    []controlstate.Write{{Key: e.Key, Fields: map[string]string{"last": "capture"}}},
		}, nil
	}
	_, err = tick.Commit(t.Context(), s, seq, "2026-11-27T15:15:00Z", "replica-a", noTick, 3)
	require.ErrorIs(t, err, controlstate.ErrInvalid)

	_, err = tick.Commit(t.Context(), s, seq, "", "replica-a", noTick, 3)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
}

// newSequence writes a rule sequence the ticks can claim.
func newSequence(t *testing.T, s *memstate.Store) controlstate.Key {
	t.Helper()
	seq := controlstate.Key{Kind: "eval", ID: uuid.NewString()}
	_, err := s.Commit(t.Context(), controlstate.UnitOfWork{
		IdempotencyKey: uuid.NewString(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(seq)},
		Put:            []controlstate.Write{{Key: seq, Fields: map[string]string{"last": "created"}}},
	})
	require.NoError(t, err)
	return seq
}

const at = "2026-11-27T15:15:00Z"

// capture is a plan that claims the sequence as loaded and records the tick.
func capture(_ context.Context, e controlstate.Entry) (controlstate.UnitOfWork, error) {
	return controlstate.UnitOfWork{
		IdempotencyKey: "capture",
		Expect:         []controlstate.Precondition{controlstate.Expect(e)},
		Put:            []controlstate.Write{{Key: e.Key, Fields: map[string]string{tick.Field: at}}},
	}, nil
}

func TestOutcomeNames(t *testing.T) {
	for o, want := range map[tick.Outcome]string{
		tick.Committed: "committed", tick.AlreadyDone: "already done",
		tick.RuleDeleted: "rule deleted", tick.RuleDisabled: "rule disabled", tick.Outcome(42): "Outcome(42)",
	} {
		require.Equal(t, want, o.String())
	}
}

// A tick commits once; the same tick again finds it done.
func TestCommit_CommitsATickOnce(t *testing.T) {
	s := memstate.New()
	seq := newSequence(t, s)
	got, err := tick.Commit(t.Context(), s, seq, at, "replica-a", capture, 3)
	require.NoError(t, err)
	require.Equal(t, tick.Committed, got)
	got, err = tick.Commit(t.Context(), s, seq, at, "replica-b", capture, 3)
	require.NoError(t, err)
	require.Equal(t, tick.AlreadyDone, got)
}

// A plan that cannot be built, or that claims another version, stops the
// tick: nothing is written.
func TestCommit_StopsOnABadPlan(t *testing.T) {
	s := memstate.New()
	seq := newSequence(t, s)
	boom := errors.New("sources unreadable")
	_, err := tick.Commit(t.Context(), s, seq, at, "replica-a", func(context.Context, controlstate.Entry) (controlstate.UnitOfWork, error) {
		return controlstate.UnitOfWork{}, boom
	}, 3)
	require.ErrorIs(t, err, boom)

	stale := func(ctx context.Context, e controlstate.Entry) (controlstate.UnitOfWork, error) {
		e.Version--
		return capture(ctx, e)
	}
	_, err = tick.Commit(t.Context(), s, seq, at, "replica-a", stale, 3)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
	require.ErrorContains(t, err, "the plan expects")
}

// rejecting refuses the first commit for good.
type rejecting struct {
	*memstate.Store
	commits int
}

func (r *rejecting) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	r.commits++
	if uow.IdempotencyKey != "" && r.commits == 1 {
		return controlstate.Receipt{}, controlstate.ErrRejected
	}
	return r.Store.Commit(ctx, uow)
}

// A plan the store refuses for good is replaced by the fallback's, once; a
// fallback that fails, or plans badly, stops the tick.
func TestCommit_FallsBackOnceWhenTheStoreRefusesThePlan(t *testing.T) {
	s := &rejecting{Store: memstate.New()}
	seq := newSequence(t, s.Store)
	var reason error
	fallback := func(ctx context.Context, e controlstate.Entry, failure error) (controlstate.UnitOfWork, error) {
		reason = failure
		return capture(ctx, e)
	}
	got, err := tick.Commit(t.Context(), s, seq, at, "replica-a", capture, 3, fallback)
	require.NoError(t, err)
	require.Equal(t, tick.Committed, got)
	require.ErrorIs(t, reason, controlstate.ErrRejected, "the fallback learns why")

	s1 := &rejecting{Store: memstate.New()}
	_, err = tick.Commit(t.Context(), s1, newSequence(t, s1.Store), at, "replica-a", capture, 3)
	require.ErrorIs(t, err, controlstate.ErrRejected, "without a fallback the refusal is returned")

	boom := errors.New("no failure capture")
	s2 := &rejecting{Store: memstate.New()}
	_, err = tick.Commit(t.Context(), s2, newSequence(t, s2.Store), at, "replica-a", capture, 3,
		func(context.Context, controlstate.Entry, error) (controlstate.UnitOfWork, error) {
			return controlstate.UnitOfWork{}, boom
		})
	require.ErrorIs(t, err, boom)

	s3 := &rejecting{Store: memstate.New()}
	_, err = tick.Commit(t.Context(), s3, newSequence(t, s3.Store), at, "replica-a", capture, 3,
		func(_ context.Context, e controlstate.Entry, _ error) (controlstate.UnitOfWork, error) {
			return controlstate.UnitOfWork{Expect: []controlstate.Precondition{controlstate.Expect(e)}, Put: []controlstate.Write{{Key: e.Key}}}, nil
		})
	require.ErrorIs(t, err, controlstate.ErrInvalid, "the fallback's plan is checked too")
}

// moving lets another writer take the sequence before every commit.
type moving struct {
	*memstate.Store
	seq controlstate.Key
}

func (m *moving) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	snap, err := m.Load(ctx, m.seq)
	if err != nil {
		return controlstate.Receipt{}, err
	}
	if _, err := m.Store.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: uuid.NewString(),
		Expect:         []controlstate.Precondition{controlstate.Expect(snap.Get(m.seq))},
		Put:            []controlstate.Write{{Key: m.seq, Fields: map[string]string{"last": "rule.updated"}}},
	}); err != nil {
		return controlstate.Receipt{}, err
	}
	return m.Store.Commit(ctx, uow)
}

// A sequence that moves before every attempt exhausts the tick; a store that
// cannot be read fails it.
func TestCommit_GivesUpOnASequenceThatKeepsMoving(t *testing.T) {
	s := memstate.New()
	seq := newSequence(t, s)
	_, err := tick.Commit(t.Context(), &moving{Store: s, seq: seq}, seq, at, "replica-a", capture, 3)
	require.ErrorIs(t, err, tick.ErrExhausted)

	_, err = tick.Commit(t.Context(), unreadable{s}, seq, at, "replica-a", capture, 3)
	require.ErrorContains(t, err, "ledger unreachable")
}

type unreadable struct{ *memstate.Store }

func (unreadable) Load(context.Context, ...controlstate.Key) (controlstate.Snapshot, error) {
	return nil, errors.New("ledger unreachable")
}
