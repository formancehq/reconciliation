package api

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/formancehq/go-libs/pointer"
	"github.com/formancehq/go-libs/query"
	"github.com/formancehq/reconciliation/internal/store"
)

// maxQueryBuilderBodySize bounds the optional request body carrying query
// filters on list endpoints: without it, io.ReadAll would buffer an
// arbitrarily large body in memory (main: #78).
const maxQueryBuilderBodySize = 1 << 20 // 1MiB

func getQueryBuilder(r *http.Request) (query.Builder, error) {
	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxQueryBuilderBodySize))
	if err != nil {
		return nil, err
	}

	if len(data) > 0 {
		return query.ParseJSON(string(data))
	}

	// If we don't have a body, we use the query param
	return query.ParseJSON(r.URL.Query().Get(QueryKeyQuery))
}

func getPaginatedQueryOptionsRules(r *http.Request) (*store.PaginatedQueryOptions[store.RulesFilters], error) {
	qb, err := getQueryBuilder(r)
	if err != nil {
		return nil, err
	}
	pageSize, err := getPageSize(r)
	if err != nil {
		return nil, err
	}
	return pointer.For(store.NewPaginatedQueryOptions(store.RulesFilters{}).
		WithQueryBuilder(qb).
		WithPageSize(pageSize)), nil
}

func getPaginatedQueryOptionsAlerts(r *http.Request) (*store.PaginatedQueryOptions[store.AlertsFilters], error) {
	qb, err := getQueryBuilder(r)
	if err != nil {
		return nil, err
	}
	pageSize, err := getPageSize(r)
	if err != nil {
		return nil, err
	}
	return pointer.For(store.NewPaginatedQueryOptions(store.AlertsFilters{}).
		WithQueryBuilder(qb).
		WithPageSize(pageSize)), nil
}

func getPaginatedQueryOptionsAlertEvents(r *http.Request) (*store.PaginatedQueryOptions[store.AlertEventsFilters], error) {
	pageSize, err := getPageSize(r)
	if err != nil {
		return nil, err
	}
	// The alert id comes from the path. `view=changes` keeps the transitions
	// and hides the occurrences.
	var f store.AlertEventsFilters
	switch r.URL.Query().Get(QueryKeyView) {
	case "", "all":
	case "changes":
		f.Changes = true
	default:
		return nil, fmt.Errorf("invalid '%s' query param: all or changes", QueryKeyView)
	}
	return pointer.For(store.NewPaginatedQueryOptions(f).
		WithPageSize(pageSize)), nil
}

func getPaginatedQueryOptionsCaptures(r *http.Request) (*store.PaginatedQueryOptions[store.CapturesFilters], error) {
	pageSize, err := getPageSize(r)
	if err != nil {
		return nil, err
	}
	// The rule id comes from the path; `periodID` and `verdict` are the
	// optional filters, both applied by the Ledger.
	verdict := r.URL.Query().Get(QueryKeyVerdict)
	switch verdict {
	case "", "pass", "fail", "error":
	default:
		return nil, fmt.Errorf("invalid '%s' query param: pass, fail or error", QueryKeyVerdict)
	}
	return pointer.For(store.NewPaginatedQueryOptions(store.CapturesFilters{
		Period: r.URL.Query().Get(QueryKeyPeriod), Verdict: verdict,
	}).WithPageSize(pageSize)), nil
}

// getPaginatedQueryOptionsRuleActivities reads a rule's timeline filters:
// view (all or changes), category (rule or evaluation), the evaluations'
// period and verdict, and the [startTime, endTime) window, RFC 3339.
func getPaginatedQueryOptionsRuleActivities(r *http.Request) (*store.PaginatedQueryOptions[store.RuleActivitiesFilters], error) {
	pageSize, err := getPageSize(r)
	if err != nil {
		return nil, err
	}
	qs := r.URL.Query()
	var f store.RuleActivitiesFilters
	switch qs.Get(QueryKeyView) {
	case "", "all":
	case "changes":
		f.Changes = true
	default:
		return nil, fmt.Errorf("invalid '%s' query param: all or changes", QueryKeyView)
	}
	f.Category = qs.Get(QueryKeyCategory)
	switch f.Category {
	case "", "rule", "evaluation":
	default:
		return nil, fmt.Errorf("invalid '%s' query param: rule or evaluation", QueryKeyCategory)
	}
	f.Verdict, f.Period = qs.Get(QueryKeyVerdict), qs.Get(QueryKeyPeriod)
	switch f.Verdict {
	case "", "pass", "fail", "error":
	default:
		return nil, fmt.Errorf("invalid '%s' query param: pass, fail or error", QueryKeyVerdict)
	}
	if (f.Verdict != "" || f.Period != "") && f.Category == "rule" {
		return nil, fmt.Errorf("'%s' and '%s' filter evaluations, not rule changes", QueryKeyVerdict, QueryKeyPeriod)
	}
	for _, b := range []struct {
		key string
		dst *time.Time
	}{{QueryKeyStartTime, &f.StartTime}, {QueryKeyEndTime, &f.EndTime}} {
		if raw := qs.Get(b.key); raw != "" {
			if *b.dst, err = time.Parse(time.RFC3339Nano, raw); err != nil {
				return nil, fmt.Errorf("invalid '%s' query param: an RFC 3339 time", b.key)
			}
		}
	}
	if !f.StartTime.IsZero() && !f.EndTime.IsZero() && !f.EndTime.After(f.StartTime) {
		return nil, fmt.Errorf("'%s' must be after '%s'", QueryKeyEndTime, QueryKeyStartTime)
	}
	if err := checkTimelineWindow(f.StartTime, f.EndTime, time.Now()); err != nil {
		return nil, err
	}
	return pointer.For(store.NewPaginatedQueryOptions(f).WithPageSize(pageSize)), nil
}

// MaxTimelineWindow caps a timeline's time window at one month (owner,
// 2026-12-08). The Ledger materializes the whole window over the control
// ledger, every rule's records included, before it keeps the rule's: the cost
// grows with the window, whatever the rule. Open bounds are materialized too,
// so a window needs a start, and an open end runs to now.
const MaxTimelineWindow = 31 * 24 * time.Hour

func checkTimelineWindow(start, end, now time.Time) error {
	if start.IsZero() {
		if !end.IsZero() {
			return fmt.Errorf("'%s' needs a '%s': a window spans %d days at most", QueryKeyEndTime, QueryKeyStartTime, int(MaxTimelineWindow.Hours()/24))
		}
		return nil
	}
	if end.IsZero() {
		end = now
	}
	if end.Sub(start) > MaxTimelineWindow {
		return fmt.Errorf("a window spans %d days at most, from '%s' to '%s' (or to now)", int(MaxTimelineWindow.Hours()/24), QueryKeyStartTime, QueryKeyEndTime)
	}
	return nil
}
