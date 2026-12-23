package api

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// rulesFilters reads the filters of the rules list.
func rulesFilters(r *http.Request) (store.RulesFilters, error) {
	qs := r.URL.Query()
	return store.RulesFilters{Enabled: qs.Get(QueryKeyEnabled), TemplateKind: qs.Get(QueryKeyTemplateKind)}, nil
}

// alertsFilters reads the filters of the alerts list.
func alertsFilters(r *http.Request) (store.AlertsFilters, error) {
	qs := r.URL.Query()
	f := store.AlertsFilters{
		Status: qs.Get(QueryKeyStatus), Accepted: qs.Get(QueryKeyAccepted), PeriodID: qs.Get(QueryKeyPeriod),
		Fingerprint: qs.Get(QueryKeyFingerprint), Severity: qs.Get(QueryKeySeverity),
	}
	if v := qs.Get(QueryKeyRule); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return f, fmt.Errorf("invalid '%s' query param: not a UUID", QueryKeyRule)
		}
		f.RuleID = id.String()
	}
	return f, nil
}

// readPage reads the page a list request asks for: from its cursor, or, on the
// first page, from its parameters. The cursor names the list it belongs to by
// its path: another list refuses it instead of resuming at a position that
// means nothing there. A cursor is client input like the parameters, so check
// runs on both.
func readPage[F any](r *http.Request, filters func(*http.Request) (F, error), check func(F) error) (page store.Page[F], err error) {
	if raw := r.URL.Query().Get(QueryKeyCursor); raw != "" {
		if err := bunpaginate.UnmarshalCursor(raw, &page); err != nil {
			return page, fmt.Errorf("invalid '%s' query param", QueryKeyCursor)
		}
		if page.List != r.URL.Path {
			return page, fmt.Errorf("invalid '%s' query param: it belongs to another list", QueryKeyCursor)
		}
		err = validateCursorPageSize(page.PageSize)
	} else {
		page.List = r.URL.Path
		page.PageSize, err = getPageSize(r)
		if err == nil {
			page.Filters, err = filters(r)
		}
	}
	if err == nil && check != nil {
		err = check(page.Filters)
	}
	return page, err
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
	return f, nil
}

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
	// An open end runs to now: the cursor then carries one window, whatever
	// the time its later pages are read at. One that starts later is empty.
	if !f.StartTime.IsZero() && f.EndTime.IsZero() {
		if f.EndTime = time.Now(); !f.EndTime.After(f.StartTime) {
			f.EndTime = f.StartTime.Add(time.Second)
		}
	}
	return f, nil
}

// validateRuleActivitiesFilters checks a timeline's filters. Its window has a
// start and an end: the Ledger reads an open bound to the end of the ledger.
func validateRuleActivitiesFilters(f store.RuleActivitiesFilters) error {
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
	days := int(MaxTimelineWindow.Hours() / 24)
	switch {
	case f.StartTime.IsZero() && f.EndTime.IsZero():
	case f.StartTime.IsZero() || f.EndTime.IsZero():
		return fmt.Errorf("'%s' needs a '%s': a window spans %d days at most", QueryKeyEndTime, QueryKeyStartTime, days)
	case !f.EndTime.After(f.StartTime):
		return fmt.Errorf("'%s' must be after '%s'", QueryKeyEndTime, QueryKeyStartTime)
	case f.EndTime.Sub(f.StartTime) > MaxTimelineWindow:
		return fmt.Errorf("a window spans %d days at most, from '%s' to '%s' (or to now)", days, QueryKeyStartTime, QueryKeyEndTime)
	}
	return nil
}

// MaxTimelineWindow caps a timeline's time window at one month. The Ledger
// materializes the whole window over the control ledger, every rule's records
// included, before it keeps the rule's: the cost grows with the window,
// whatever the rule. Open bounds are materialized too, so a window needs a
// start, and an open end runs to now.
const MaxTimelineWindow = 31 * 24 * time.Hour
