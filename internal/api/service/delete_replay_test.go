package service

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/store"
)

// oneLoadStore lets one Load through once armed, then fails every other Load
// as a Ledger that stopped answering does.
type oneLoadStore struct {
	*memstate.Store
	armed atomic.Bool
	loads atomic.Int32
}

func (s *oneLoadStore) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	if s.armed.Load() && s.loads.Add(1) > 1 {
		return nil, controlstate.ErrUnavailable
	}
	return s.Store.Load(ctx, keys...)
}

// A DELETE replayed on a rule already deleted, to finish its sweep, never
// answers 404 because a read failed: the client would stop retrying, and the
// sweep would wait for the next startup (AGENTS.md, invariant 2).
func TestReplayedDeleteNeverTurnsAFailedReadIntoNotFound(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	cs := &oneLoadStore{Store: f.cs}
	svc := f.serviceOn(cs)

	r := f.rule(true)
	require.NoError(t, svc.DeleteRule(ctx, r.ID))

	cs.armed.Store(true)
	err := svc.DeleteRule(ctx, r.ID)
	require.NotErrorIs(t, err, store.ErrNotFound, "a deleted rule is found deleted, whatever a later read does")

	cs.armed.Store(false)
	require.ErrorIs(t, svc.DeleteRule(ctx, uuid.New()), store.ErrNotFound, "a rule never created is not found")
}
