package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// TestRuleTimelineFilters: the timeline's query parameters reach the service
// as filters, and a cursor carries them to the next page.
func TestRuleTimelineFilters(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	recent := time.Now().UTC().Add(-7 * 24 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name  string
		query string
		want  store.RuleActivitiesFilters
	}{
		{name: "none", query: "", want: store.RuleActivitiesFilters{}},
		{name: "all", query: "view=all", want: store.RuleActivitiesFilters{}},
		{name: "changes", query: "view=changes", want: store.RuleActivitiesFilters{Changes: true}},
		{name: "rule changes", query: "category=rule", want: store.RuleActivitiesFilters{Category: "rule"}},
		{
			name:  "failed evaluations of a period",
			query: "category=evaluation&verdict=fail&periodID=2026-12",
			want:  store.RuleActivitiesFilters{Category: "evaluation", Verdict: "fail", Period: "2026-12"},
		},
		{
			name:  "a window",
			query: "startTime=" + url.QueryEscape(start.Format(time.RFC3339)) + "&endTime=" + url.QueryEscape(end.Format(time.RFC3339)),
			want:  store.RuleActivitiesFilters{StartTime: start, EndTime: end},
		},
		{
			name:  "a whole month",
			query: "startTime=" + url.QueryEscape(start.Format(time.RFC3339)) + "&endTime=" + url.QueryEscape(start.Add(MaxTimelineWindow).Format(time.RFC3339)),
			want:  store.RuleActivitiesFilters{StartTime: start, EndTime: start.Add(MaxTimelineWindow)},
		},
		{name: "an open end", query: "startTime=" + url.QueryEscape(recent.Format(time.RFC3339)), want: store.RuleActivitiesFilters{StartTime: recent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, svc := newTestingBackend(t)
			sent := time.Now()
			var got store.GetRuleActivitiesQuery
			svc.EXPECT().ListRuleActivities(gomock.Any(), id, gomock.Any()).DoAndReturn(
				func(_ any, _ uuid.UUID, q store.GetRuleActivitiesQuery) (*bunpaginate.Cursor[models.RuleActivity], error) {
					got = q
					return &bunpaginate.Cursor[models.RuleActivity]{}, nil
				})
			router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rules/"+id.String()+"/timeline?"+tc.query, nil))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			gotFilters := got.Options.Options
			if !tc.want.StartTime.IsZero() && tc.want.EndTime.IsZero() {
				// An open end is frozen at the first page, so every page
				// reads the same window.
				assert.WithinRange(t, gotFilters.EndTime, sent, time.Now())
				gotFilters.EndTime = time.Time{}
			}
			assert.Equal(t, tc.want, gotFilters)

			// The next page's cursor carries the filters.
			var back store.GetRuleActivitiesQuery
			require.NoError(t, bunpaginate.UnmarshalCursor(bunpaginate.EncodeCursor(got), &back))
			assert.True(t, tc.want.StartTime.Equal(back.Options.Options.StartTime))
			assert.Equal(t, tc.want.Changes, back.Options.Options.Changes)
		})
	}
}

func TestRuleTimelineRejectsBadFilters(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	for _, query := range []string{
		"view=routine",
		"category=alert",
		"verdict=maybe",
		"category=rule&verdict=fail",
		"category=rule&periodID=2026-12",
		"startTime=yesterday",
		"endTime=2026-12-08",
		"startTime=2026-12-08T00:00:00Z&endTime=2026-12-08T00:00:00Z",
		"startTime=2026-12-08T00:00:00Z&endTime=2026-12-01T00:00:00Z",
		// One month at most (MaxTimelineWindow), open bounds included.
		"startTime=2026-11-01T00:00:00Z&endTime=2026-12-02T00:00:01Z",
		"endTime=2026-12-08T00:00:00Z",
		"startTime=2026-01-01T00:00:00Z",
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			b, _ := newTestingBackend(t)
			router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rules/"+id.String()+"/timeline?"+query, nil))
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), ErrValidation)
		})
	}
}

// TestRuleTimelineCursorIsChecked: a cursor is the caller's input, so its
// filters pass the first page's checks, the one-month window included.
func TestRuleTimelineCursorIsChecked(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	end := time.Now().UTC().Truncate(time.Second)
	cursor := func(f store.RuleActivitiesFilters) string {
		return bunpaginate.EncodeCursor(store.NewGetRuleActivitiesQuery(store.NewPaginatedQueryOptions(f).WithPageSize(10)))
	}
	for name, f := range map[string]store.RuleActivitiesFilters{
		"a window over a month":     {StartTime: end.Add(-MaxTimelineWindow - time.Second), EndTime: end},
		"an open end too far":       {StartTime: end.Add(-MaxTimelineWindow - time.Hour)},
		"an end without a start":    {EndTime: end},
		"an end before the start":   {StartTime: end, EndTime: end.Add(-time.Hour)},
		"an unknown category":       {Category: "alert"},
		"an unknown verdict":        {Verdict: "maybe"},
		"a verdict on rule changes": {Category: "rule", Verdict: "fail"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, _ := newTestingBackend(t)
			router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rules/"+id.String()+"/timeline?cursor="+url.QueryEscape(cursor(f)), nil))
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), ErrValidation)
		})
	}

	t.Run("a month to a frozen end", func(t *testing.T) {
		t.Parallel()
		b, svc := newTestingBackend(t)
		want := store.RuleActivitiesFilters{StartTime: end.Add(-MaxTimelineWindow), EndTime: end, Changes: true}
		var got store.GetRuleActivitiesQuery
		svc.EXPECT().ListRuleActivities(gomock.Any(), id, gomock.Any()).DoAndReturn(
			func(_ any, _ uuid.UUID, q store.GetRuleActivitiesQuery) (*bunpaginate.Cursor[models.RuleActivity], error) {
				got = q
				return &bunpaginate.Cursor[models.RuleActivity]{}, nil
			})
		router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rules/"+id.String()+"/timeline?cursor="+url.QueryEscape(cursor(want)), nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.True(t, want.StartTime.Equal(got.Options.Options.StartTime))
		assert.True(t, want.EndTime.Equal(got.Options.Options.EndTime))
	})
}

// TestAlertEventsView: view=changes reaches the service, and a cursor carries
// it; any other view answers 400.
func TestAlertEventsView(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	for query, want := range map[string]store.AlertEventsFilters{
		"":             {},
		"view=all":     {},
		"view=changes": {Changes: true},
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			b, svc := newTestingBackend(t)
			var got store.GetAlertEventsQuery
			svc.EXPECT().ListAlertEvents(gomock.Any(), id, gomock.Any()).DoAndReturn(
				func(_ any, _ uuid.UUID, q store.GetAlertEventsQuery) (*bunpaginate.Cursor[models.AlertEvent], error) {
					got = q
					return &bunpaginate.Cursor[models.AlertEvent]{}, nil
				})
			router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/alerts/"+id.String()+"/events?"+query, nil))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, want, got.Options.Options)
			var back store.GetAlertEventsQuery
			require.NoError(t, bunpaginate.UnmarshalCursor(bunpaginate.EncodeCursor(got), &back))
			assert.Equal(t, want, back.Options.Options)
		})
	}
	b, _ := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/alerts/"+id.String()+"/events?view=occurrences", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), ErrValidation)
}

func TestCheckTimelineWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	month := MaxTimelineWindow
	for _, tc := range []struct {
		name       string
		start, end time.Time
		ok         bool
	}{
		{"no bound", time.Time{}, time.Time{}, true},
		{"a closed month", now.Add(-month), now, true},
		{"a second too long", now.Add(-month - time.Second), now, false},
		{"an open end within a month", now.Add(-month), time.Time{}, true},
		{"an open end older than a month", now.Add(-month - time.Second), time.Time{}, false},
		{"an open start", time.Time{}, now, false},
		{"a month in the past", now.AddDate(0, -6, 0), now.AddDate(0, -6, 0).Add(month), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkTimelineWindow(tc.start, tc.end, now)
			if tc.ok {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}
