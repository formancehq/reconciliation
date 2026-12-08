package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/models"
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

// countingStore counts the record pages read.
type countingStore struct {
	*memstate.Store
	reads atomic.Int32
}

func (s *countingStore) Records(ctx context.Context, subject controlstate.Key, q controlstate.RecordQuery, cursor string, limit int) ([]controlstate.Recorded, string, error) {
	s.reads.Add(1)
	return s.Store.Records(ctx, subject, q, cursor, limit)
}

// TestReplayedEvaluationReadsOneRecord: the replay of an evaluation reads the
// capture right after its claim marker, one record however long the rule's
// history, and still finds it without the marker or past a wrong one.
func TestReplayedEvaluationReadsOneRecord(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	f.evaluate(r.ID)

	in := controlstate.NewClaimIntent("eval-1", map[string]string{"operation": "evaluate"})
	first, err := f.svc.EvaluateRule(controlstate.WithClaimIntent(t.Context(), in), r.ID, EvaluateRuleRequest{})
	require.NoError(t, err)
	marker := in.Committed()
	require.NotZero(t, marker, "the evaluation committed its claim marker")
	for range 150 { // more than one page of captures after it
		f.evaluate(r.ID)
	}

	cs := &countingStore{Store: f.cs}
	res := engine.Resolvers{Ledger: f.l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := NewPortService(cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now))
	want := first.EvaluationID

	got, err := svc.GetCapture(t.Context(), r.ID, want, marker)
	require.NoError(t, err)
	require.Equal(t, first.TransactionID, got.TransactionID)
	require.EqualValues(t, 1, cs.reads.Load(), "one record read past the marker")

	cs.reads.Store(0)
	got, err = svc.GetCapture(t.Context(), r.ID, want, 0)
	require.NoError(t, err)
	require.Equal(t, first.TransactionID, got.TransactionID)
	require.Greater(t, cs.reads.Load(), int32(1), "without the marker the replay walks the pages")

	got, err = svc.GetCapture(t.Context(), r.ID, want, 1)
	require.NoError(t, err, "a marker that names another capture falls back to the walk")
	require.Equal(t, first.TransactionID, got.TransactionID)

	_, err = svc.GetCapture(t.Context(), uuid.New(), want, marker)
	require.ErrorIs(t, err, store.ErrNotFound)
}

// gaugeStore gives memstate the gauges a ledger keeps, summed from the
// alerts, and counts the alert pages read.
type gaugeStore struct {
	*memstate.Store
	alertPages atomic.Int32
}

func (s *gaugeStore) Gauges(ctx context.Context, keys ...controlstate.Key) (map[controlstate.Key]map[string]int64, error) {
	out := map[controlstate.Key]map[string]int64{}
	for _, k := range keys {
		alerts, err := s.List(ctx, rulelife.KindAlert, map[string]string{alertlife.FieldRule: k.ID})
		if err != nil {
			return nil, err
		}
		c := map[string]int64{}
		for _, a := range alerts {
			for asset, n := range a.Balances {
				c[asset] += n
			}
		}
		out[k] = c
	}
	return out, nil
}

func (s *gaugeStore) ListPage(ctx context.Context, kind string, match map[string]string, cursor string, limit int) ([]controlstate.Entry, string, error) {
	if kind == rulelife.KindAlert {
		s.alertPages.Add(1)
	}
	return s.Store.ListPage(ctx, kind, match, cursor, limit)
}

// TestRepeatedDeleteReadsNoAlert: a DELETE sweeps the rule's open alerts; a
// DELETE repeated after the sweep reads the rule's gauge, finds no active
// alert, and lists none.
func TestRepeatedDeleteReadsNoAlert(t *testing.T) {
	f := newPortFixture(t)
	cs := &gaugeStore{Store: f.cs}
	res := engine.Resolvers{Ledger: f.l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := NewPortService(cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now))

	r := f.rule(true)
	f.evaluate(r.ID)
	require.Equal(t, models.AlertOpen, f.onlyAlert(r.ID).Status)

	require.NoError(t, svc.DeleteRule(t.Context(), r.ID))
	require.Equal(t, models.AlertResolved, f.onlyAlert(r.ID).Status, "the first DELETE sweeps")
	require.Positive(t, cs.alertPages.Load())

	cs.alertPages.Store(0)
	require.NoError(t, svc.DeleteRule(t.Context(), r.ID), "a repeated DELETE still answers 204")
	require.Zero(t, cs.alertPages.Load(), "the gauge shows no active alert: no alert is listed")
}

// TestCaptureSaysWhetherTheRunIsNotable: the evaluation's response and its
// capture read back agree on notable, the filter of the changes view: the
// first failure opens an alert, the repeat only records an occurrence.
func TestCaptureSaysWhetherTheRunIsNotable(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)

	first := f.evaluate(r.ID)
	require.Equal(t, "fail", first.Verdict)
	require.True(t, first.Notable, "the first failure opens an alert")
	repeat := f.evaluate(r.ID)
	require.False(t, repeat.Notable, "a repeat failure only records an occurrence")

	page, err := f.svc.ListCaptures(t.Context(), r.ID, store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{})))
	require.NoError(t, err)
	require.Len(t, page.Data, 2)
	require.Equal(t, repeat.TransactionID, page.Data[0].TransactionID)
	require.False(t, page.Data[0].Notable)
	require.True(t, page.Data[1].Notable)
}

// loadCounter counts the Loads and Commits of a store, with the gauges of
// gaugeStore.
type loadCounter struct {
	gaugeStore
	loads, commits atomic.Int32
}

func (s *loadCounter) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	s.loads.Add(1)
	return s.Store.Load(ctx, keys...)
}

func (s *loadCounter) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	s.commits.Add(1)
	return s.Store.Commit(ctx, uow)
}

// TestRuleWritesReadTheRuleOnce: a PATCH reads the rule once and commits once,
// and answers the rule a GET then reads; a DELETE reads it once, commits, and
// reads the gauge.
func TestRuleWritesReadTheRuleOnce(t *testing.T) {
	f := newPortFixture(t)
	cs := &loadCounter{gaugeStore: gaugeStore{Store: f.cs}}
	res := engine.Resolvers{Ledger: f.l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := NewPortService(cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now))
	r := f.rule(true)
	f.evaluate(r.ID)

	name := "renamed"
	got, err := svc.PatchRule(t.Context(), r.ID, store.RulePatch{Name: &name})
	require.NoError(t, err)
	require.EqualValues(t, 1, cs.loads.Load(), "one read of the rule")
	require.EqualValues(t, 1, cs.commits.Load())
	read, err := f.svc.GetRule(t.Context(), r.ID)
	require.NoError(t, err)
	require.Equal(t, read, got, "the PATCH answers the rule as a GET reads it")
	require.Greater(t, got.StateVersion, r.StateVersion)

	cs.loads.Store(0)
	cs.commits.Store(0)
	require.NoError(t, svc.DeleteRule(t.Context(), r.ID))
	require.EqualValues(t, 1, cs.loads.Load(), "one read of the rule; the sweep does not read it again")
	require.EqualValues(t, 2, cs.commits.Load(), "the deletion, then the sweep of its open alert")
}

// TestPatchRetriesWhenAnEvaluationMovesTheSequence: an evaluation that commits
// between the read and the write moves the sequence only; the PATCH reads
// again and lands, at the rule's next version.
func TestPatchRetriesWhenAnEvaluationMovesTheSequence(t *testing.T) {
	f := newPortFixture(t)
	r := f.rule(true)
	rc := &racingCS{Store: f.cs, before: func() { f.evaluate(r.ID) }}
	res := engine.Resolvers{Ledger: f.l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	racing := NewPortService(rc, eng, templates.DefaultRegistry(), res, WithPortClock(f.now))

	name := "renamed"
	got, err := racing.PatchRule(t.Context(), r.ID, store.RulePatch{Name: &name})
	require.NoError(t, err)
	read, err := f.svc.GetRule(t.Context(), r.ID)
	require.NoError(t, err)
	require.Equal(t, "renamed", read.Name)
	require.Equal(t, read.StateVersion, got.StateVersion, "the response carries the version written")
}

// barrierRefs answers a transaction only once every expected read has
// started; delay holds one reference's answer back.
type barrierRefs struct {
	want    int32
	started atomic.Int32
	all     chan struct{}
	once    sync.Once
	txs     map[string]CheckedTransaction
	slow    string
}

func (b *barrierRefs) Transaction(ctx context.Context, ref TransactionRef) (CheckedTransaction, error) {
	if b.started.Add(1) == b.want {
		b.once.Do(func() { close(b.all) })
	}
	select {
	case <-b.all:
	case <-ctx.Done():
		return CheckedTransaction{}, ctx.Err()
	}
	if ref.String() == b.slow {
		time.Sleep(20 * time.Millisecond) // answers last
	}
	tx, ok := b.txs[ref.String()]
	if !ok {
		return CheckedTransaction{}, ledger.ErrTransactionNotFound
	}
	return tx, nil
}

// TestTransactionRefsAreReadAtOnce: a resolution's references are read in
// parallel, and the error is the first failing reference in the request's
// order, whichever answers first.
func TestTransactionRefsAreReadAtOnce(t *testing.T) {
	f := newPortFixture(t)
	opened := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	refs := &barrierRefs{want: 3, all: make(chan struct{}), slow: "control#2", txs: map[string]CheckedTransaction{
		"control#1": {ID: 1, InsertedAt: opened.Add(time.Hour)},
		"control#2": {ID: 2, InsertedAt: opened.Add(time.Hour), Reverted: true},
	}}
	res := engine.Resolvers{Ledger: f.l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := NewPortService(f.cs, eng, templates.DefaultRegistry(), res, WithPortClock(f.now), WithTransactionChecker(refs))
	id := func(n uint64) *uint64 { return &n }

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err = svc.checkTransactionRefs(ctx, TransactionRefs{
		{Ledger: "control", TransactionID: id(1)},
		{Ledger: "control", TransactionID: id(2)}, // reverted, answers last
		{Ledger: "control", TransactionID: id(3)}, // missing, answers first
	}, opened, nil)
	require.ErrorIs(t, err, ErrTransactionRefMismatch)
	require.ErrorContains(t, err, "transactionRefs[1]", "the first failing reference in the request's order")
	require.ErrorContains(t, err, "reverted")
}
