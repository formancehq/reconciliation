package api

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/formancehq/go-libs/v5/pkg/query"
	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// maxQueryBuilderBodySize bounds the optional request body carrying query
// filters on list endpoints: without it, io.ReadAll would buffer an
// arbitrarily large body in memory (main: #78).
const maxQueryBuilderBodySize = 1 << 20 // 1MiB

// readExpression reads the `query` filter of the rules and alerts lists, from
// the body or the query parameter. An empty object filters nothing.
func readExpression(r *http.Request) (store.Expression, error) {
	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxQueryBuilderBodySize))
	if err != nil {
		return nil, err
	}

	if len(data) == 0 {
		data = []byte(r.URL.Query().Get(QueryKeyQuery))
	}
	expr, err := query.ParseJSON(string(data))
	if err != nil || expr == nil {
		return nil, err
	}
	return data, nil
}

// readPage reads the page a list request asks for: from its cursor, or, on the
// first page, from its parameters. list names the list read, with the rule or
// the alert it belongs to: a cursor names its own, and another list refuses it
// instead of resuming at a position that means nothing there. check runs on the
// filters a cursor carries, which are client input like the parameters filters
// reads.
func readPage[F any](r *http.Request, list string, filters func(*http.Request) (F, error), check func(F) error) (page store.Page[F], err error) {
	raw := r.URL.Query().Get(QueryKeyCursor)
	if raw == "" {
		if page.PageSize, err = getPageSize(r); err != nil {
			return page, err
		}
		page.List = list
		page.Filters, err = filters(r)
		return page, err
	}
	if err := bunpaginate.UnmarshalCursor(raw, &page); err != nil {
		return page, fmt.Errorf("invalid '%s' query param", QueryKeyCursor)
	}
	if page.List != list {
		return page, fmt.Errorf("invalid '%s' query param: it belongs to another list", QueryKeyCursor)
	}
	err = validateCursorPageSize(page.PageSize)
	if err == nil && check != nil {
		err = check(page.Filters)
	}
	if err != nil {
		return page, fmt.Errorf("invalid '%s' query param: %w", QueryKeyCursor, err)
	}
	return page, nil
}

// alertEventsFilters reads an alert's timeline filter: view=changes keeps the
// transitions and hides the occurrences.
func alertEventsFilters(r *http.Request) (f store.AlertEventsFilters, err error) {
	switch r.URL.Query().Get(QueryKeyView) {
	case "", "all":
	case "changes":
		f.Changes = true
	default:
		return f, fmt.Errorf("invalid '%s' query param: all or changes", QueryKeyView)
	}
	return f, nil
}

// capturesFilters reads the captures filters: periodID, verdict, the
// transaction range and the order, all applied by the Ledger.
func capturesFilters(r *http.Request) (f store.CapturesFilters, err error) {
	qs := r.URL.Query()
	f = store.CapturesFilters{Period: qs.Get(QueryKeyPeriod), Verdict: qs.Get(QueryKeyVerdict)}
	for _, b := range []struct {
		key string
		dst *uint64
	}{{QueryKeyAfterTx, &f.AfterTransactionID}, {QueryKeyBeforeTx, &f.BeforeTransactionID}} {
		if raw := qs.Get(b.key); raw != "" {
			if *b.dst, err = strconv.ParseUint(raw, 10, 64); err != nil {
				return f, fmt.Errorf("invalid '%s' query param: a transaction ID", b.key)
			}
		}
	}
	// Zero is an open bound in the filters: a range that ends before
	// transaction 0 or 1 holds nothing, so it is refused, not read as open.
	if qs.Get(QueryKeyBeforeTx) != "" && f.BeforeTransactionID == 0 {
		return f, fmt.Errorf("invalid '%s' query param: above '%s' plus one", QueryKeyBeforeTx, QueryKeyAfterTx)
	}
	switch qs.Get(QueryKeyOrder) {
	case "", "desc":
	case "asc":
		f.OldestFirst = true
	default:
		return f, fmt.Errorf("invalid '%s' query param: asc or desc", QueryKeyOrder)
	}
	if err := validateCapturesFilters(f); err != nil {
		return f, err
	}
	return f, nil
}

// validateCapturesFilters checks the captures filters, from the query or
// from a cursor: a cursor is the caller's, so it is checked too.
func validateCapturesFilters(f store.CapturesFilters) error {
	if f.Verdict != "" && !models.Verdict(f.Verdict).Valid() {
		return fmt.Errorf("invalid '%s' query param: pass, fail or error", QueryKeyVerdict)
	}
	// before-after, never after+1: after+1 overflows at the largest ID.
	if b, a := f.BeforeTransactionID, f.AfterTransactionID; b != 0 && (b <= a || b-a < 2) {
		return fmt.Errorf("'%s' must be above '%s' plus one: the range is exclusive", QueryKeyBeforeTx, QueryKeyAfterTx)
	}
	return nil
}

// ruleActivitiesFilters reads a rule's timeline filters:
// view (all or changes), category (rule or evaluation), the evaluations'
// period and verdict, and the [startTime, endTime) window, RFC 3339.
func ruleActivitiesFilters(r *http.Request) (f store.RuleActivitiesFilters, err error) {
	qs := r.URL.Query()
	switch qs.Get(QueryKeyView) {
	case "", "all":
	case "changes":
		f.Changes = true
	default:
		return f, fmt.Errorf("invalid '%s' query param: all or changes", QueryKeyView)
	}
	f.Category = qs.Get(QueryKeyCategory)
	f.Verdict, f.Period = qs.Get(QueryKeyVerdict), qs.Get(QueryKeyPeriod)
	for _, b := range []struct {
		key string
		dst *time.Time
	}{{QueryKeyStartTime, &f.StartTime}, {QueryKeyEndTime, &f.EndTime}} {
		if raw := qs.Get(b.key); raw != "" {
			if *b.dst, err = time.Parse(time.RFC3339Nano, raw); err != nil {
				return f, fmt.Errorf("invalid '%s' query param: an RFC 3339 time", b.key)
			}
		}
	}
	now := time.Now()
	if err := validateRuleActivitiesFilters(f, now); err != nil {
		return f, err
	}
	// Freeze an open end at the first page: the cursor then carries one
	// window, and its later pages pass the same check.
	if !f.StartTime.IsZero() && f.EndTime.IsZero() {
		f.EndTime = now
	}
	return f, nil
}

// validateRuleActivitiesFilters checks a timeline's filters, on the first
// page and on a cursor alike: a cursor is client input, and it must not widen
// the window past MaxTimelineWindow.
func validateRuleActivitiesFilters(f store.RuleActivitiesFilters, now time.Time) error {
	switch f.Category {
	case "", "rule", "evaluation":
	default:
		return fmt.Errorf("invalid '%s' query param: rule or evaluation", QueryKeyCategory)
	}
	if f.Verdict != "" && !models.Verdict(f.Verdict).Valid() {
		return fmt.Errorf("invalid '%s' query param: pass, fail or error", QueryKeyVerdict)
	}
	if (f.Verdict != "" || f.Period != "") && f.Category == "rule" {
		return fmt.Errorf("'%s' and '%s' filter evaluations, not rule changes", QueryKeyVerdict, QueryKeyPeriod)
	}
	if !f.StartTime.IsZero() && !f.EndTime.IsZero() && !f.EndTime.After(f.StartTime) {
		return fmt.Errorf("'%s' must be after '%s'", QueryKeyEndTime, QueryKeyStartTime)
	}
	return checkTimelineWindow(f.StartTime, f.EndTime, now)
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
