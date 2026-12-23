package service

import (
	"context"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// countingReads counts the reads a list makes on the store.
type countingReads struct {
	controlstate.Store
	records, pages, lists, loads atomic.Int32
}

func (c *countingReads) List(ctx context.Context, kind string, match controlstate.Match) ([]controlstate.Entry, error) {
	c.lists.Add(1)
	return c.Store.List(ctx, kind, match)
}

func (c *countingReads) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	c.loads.Add(1)
	return c.Store.Load(ctx, keys...)
}

func (c *countingReads) Records(ctx context.Context, subject controlstate.Key, q controlstate.RecordQuery, cursor string, limit int) ([]controlstate.Recorded, string, error) {
	c.records.Add(1)
	return c.Store.Records(ctx, subject, q, cursor, limit)
}

func (c *countingReads) ListPage(ctx context.Context, kind string, match controlstate.Match, page controlstate.Page) ([]controlstate.Entry, string, error) {
	c.pages.Add(1)
	return c.Store.ListPage(ctx, kind, match, page)
}

// follow decodes a next cursor into the query of the following page.
func follow[Q any](t *testing.T, next string) Q {
	t.Helper()
	var q Q
	require.NoError(t, bunpaginate.UnmarshalCursor(next, &q))
	return q
}

// A page of captures costs one read on the store, whatever the history: the
// list pages on the store's cursor instead of reading every capture.
func TestPortCapturesPageOnTheStore(t *testing.T) {
	f := newPortFixture(t)
	rule := f.rule(true)
	for range 25 {
		f.evaluate(rule.ID)
	}
	c := &countingReads{Store: f.cs}
	f.svc.cs = c

	q := store.Page[store.CapturesFilters]{PageSize: 10}
	seen := map[uuid.UUID]bool{}
	var sizes []int
	var last uint64
	for {
		page, err := f.svc.ListCaptures(t.Context(), rule.ID, q)
		require.NoError(t, err)
		sizes = append(sizes, len(page.Data))
		assert.Empty(t, page.Previous, "the store pages forward only")
		for _, cp := range page.Data {
			assert.False(t, seen[cp.EvaluationID], "no capture twice")
			seen[cp.EvaluationID] = true
			if last != 0 {
				assert.Less(t, cp.TransactionID, last, "newest first")
			}
			last = cp.TransactionID
		}
		if page.Next == "" {
			assert.False(t, page.HasMore)
			break
		}
		assert.True(t, page.HasMore)
		q = follow[store.Page[store.CapturesFilters]](t, page.Next)
	}
	assert.Equal(t, []int{10, 10, 5}, sizes)
	assert.Len(t, seen, 25)
	assert.Equal(t, int32(3), c.records.Load(), "one store read per page")
}

func TestPortCapturesFilterOnTheStore(t *testing.T) {
	f := newPortFixture(t)
	rule := f.rule(true)
	f.evaluate(rule.ID) // fail: the balances differ
	f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])
	f.evaluate(rule.ID) // pass
	f.evaluate(rule.ID)

	list := func(filters store.CapturesFilters) []models.Capture {
		t.Helper()
		page, err := f.svc.ListCaptures(t.Context(), rule.ID, store.Page[store.CapturesFilters]{Filters: filters})
		require.NoError(t, err)
		return page.Data
	}
	assert.Len(t, list(store.CapturesFilters{Verdict: "pass"}), 2)
	assert.Len(t, list(store.CapturesFilters{Verdict: "fail"}), 1)
	assert.Empty(t, list(store.CapturesFilters{Verdict: "error"}))
	assert.Len(t, list(store.CapturesFilters{Period: "continuous"}), 3)
	assert.Empty(t, list(store.CapturesFilters{Period: "2026-12"}))
}

// The default alert list reads the open and the acknowledged alerts, one store
// page per request.
func TestPortAlertsPageThroughTheActiveView(t *testing.T) {
	f := newPortFixture(t)
	var acked uuid.UUID
	for i := range 4 {
		r := f.rule(true)
		f.evaluate(r.ID)
		if i == 0 {
			a := f.onlyAlert(r.ID)
			_, err := f.svc.AckAlert(t.Context(), a.ID, &AckAlertRequest{})
			require.NoError(t, err)
			acked = a.ID
		}
	}
	resolved := f.rule(true)
	f.evaluate(resolved.ID)
	until := f.clock.Add(24 * time.Hour)
	_, err := f.svc.AcceptAlert(t.Context(), f.onlyAlert(resolved.ID).ID, &AcceptAlertRequest{Note: "known", ExpiresAt: &until})
	require.NoError(t, err)

	c := &countingReads{Store: f.cs}
	f.svc.cs = c
	q := store.Page[store.AlertsFilters]{PageSize: 2}
	var statuses []models.AlertStatus
	var rules []string
	requests := 0
	for {
		page, err := f.svc.ListAlerts(t.Context(), q)
		require.NoError(t, err)
		requests++
		require.LessOrEqual(t, len(page.Data), 2)
		for _, a := range page.Data {
			statuses = append(statuses, a.Status)
			rules = append(rules, a.RuleID.String())
			if a.Status == models.AlertAcknowledged {
				assert.Equal(t, acked, a.ID)
			}
		}
		if page.Next == "" {
			break
		}
		q = follow[store.Page[store.AlertsFilters]](t, page.Next)
	}
	assert.ElementsMatch(t, []models.AlertStatus{models.AlertOpen, models.AlertOpen, models.AlertOpen, models.AlertAcknowledged}, statuses,
		"the accepted alert is not in the active view")
	assert.IsIncreasing(t, rules, "one order for the whole list, whatever the status")
	assert.Equal(t, 2, requests)
	assert.Equal(t, requests, int(c.pages.Load()), "one store page per request")
}

// An alert acknowledged while a client goes through the pages is not listed a
// second time.
func TestPortAlertsPageAcrossAnAck(t *testing.T) {
	f := newPortFixture(t)
	var want []uuid.UUID
	for range 3 {
		r := f.rule(true)
		f.evaluate(r.ID)
		want = append(want, f.onlyAlert(r.ID).ID)
	}
	first, err := f.svc.ListAlerts(t.Context(), store.Page[store.AlertsFilters]{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, first.Data, 2)
	_, err = f.svc.AckAlert(t.Context(), first.Data[0].ID, &AckAlertRequest{})
	require.NoError(t, err)
	second, err := f.svc.ListAlerts(t.Context(), follow[store.Page[store.AlertsFilters]](t, first.Next))
	require.NoError(t, err)
	var got []uuid.UUID
	for _, a := range append(first.Data, second.Data...) {
		got = append(got, a.ID)
	}
	assert.ElementsMatch(t, want, got)
	assert.False(t, second.HasMore)
}

func TestPortTimelinesPageOnTheStore(t *testing.T) {
	f := newPortFixture(t)
	rule := f.rule(true)
	for range 3 {
		f.evaluateMoved(rule.ID)
	}
	alert := f.onlyAlert(rule.ID)
	c := &countingReads{Store: f.cs}
	f.svc.cs = c

	events := store.Page[store.AlertEventsFilters]{PageSize: 1}
	n := 0
	for {
		page, err := f.svc.ListAlertEvents(t.Context(), alert.ID, events)
		require.NoError(t, err)
		n += len(page.Data)
		if page.Next == "" {
			break
		}
		events = follow[store.Page[store.AlertEventsFilters]](t, page.Next)
	}
	assert.Equal(t, 3, n, "opened, then two occurrences")

	acts := store.Page[store.RuleActivitiesFilters]{PageSize: 2}
	page, err := f.svc.ListRuleActivities(t.Context(), rule.ID, acts)
	require.NoError(t, err)
	require.NotEmpty(t, page.Next, "four records: the creation and three captures")
	assert.GreaterOrEqual(t, len(page.Data), 2, "a capture brings its transitions along")
	page, err = f.svc.ListRuleActivities(t.Context(), rule.ID, follow[store.Page[store.RuleActivitiesFilters]](t, page.Next))
	require.NoError(t, err)
	assert.Empty(t, page.Next)
}
