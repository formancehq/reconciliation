package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// overlapStore holds every Load, once armed, until a Records call has
// started: a service that checks the rule before it reads the page never
// gets past the check, and its context ends it.
type overlapStore struct {
	*memstate.Store
	armed   atomic.Bool
	started chan struct{}
	once    sync.Once
}

func (s *overlapStore) Records(ctx context.Context, subject controlstate.Key, q controlstate.RecordQuery, cursor string, limit int) ([]controlstate.Recorded, string, error) {
	s.once.Do(func() { close(s.started) })
	return s.Store.Records(ctx, subject, q, cursor, limit)
}

func (s *overlapStore) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	if s.armed.Load() {
		select {
		case <-s.started:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.Store.Load(ctx, keys...)
}

// TestHistoryPagesReadTheRuleAndTheRecordsAtOnce: a captures or timeline page
// checks the rule and reads its records in one Ledger round trip, and an
// unknown rule still answers not found.
func TestHistoryPagesReadTheRuleAndTheRecordsAtOnce(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)

	pages := map[string]func(*PortService, context.Context, uuid.UUID) error{
		"captures": func(svc *PortService, ctx context.Context, id uuid.UUID) error {
			_, err := svc.ListCaptures(ctx, id, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
			return err
		},
		"timeline": func(svc *PortService, ctx context.Context, id uuid.UUID) error {
			_, err := svc.ListRuleActivities(ctx, id, store.NewGetRuleActivitiesQuery(store.NewPaginatedQueryOptions(store.RuleActivitiesFilters{})))
			return err
		},
	}
	for name, page := range pages {
		t.Run(name, func(t *testing.T) {
			cs := &overlapStore{Store: f.cs, started: make(chan struct{})}
			res := engine.Resolvers{Ledger: f.l}
			eng, err := engine.New(res, engine.DefaultLimits)
			require.NoError(t, err)
			svc := NewPortService(cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now))
			cs.armed.Store(true)

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			require.NoError(t, page(svc, ctx, r.ID), "the rule check waits for the records read: they overlap")

			require.ErrorIs(t, page(svc, ctx, uuid.New()), store.ErrNotFound, "an unknown rule is still not found")
		})
	}
}
