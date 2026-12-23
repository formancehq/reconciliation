package api

import (
	"encoding/base64"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/store"
)

// The captures list pages on the control ledger's cursor through the API:
// next carries it, the filters ride in the cursor, previous is never set.
func TestCapturesPageThroughTheAPI(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	path := "/rules/" + rule.Data.ID + "/captures"
	for range 3 {
		require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "").Code)
	}

	seen := map[string]bool{}
	next := path + "?pageSize=2&verdict=fail"
	pages := 0
	for next != "" {
		rec := do(t, h, http.MethodGet, next, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var page sharedapi.BaseResponse[captureResponse]
		sharedapi.Decode(t, rec.Body, &page)
		pages++
		assert.Empty(t, page.Cursor.Previous)
		for _, c := range page.Cursor.Data {
			assert.Equal(t, "fail", c.Verdict)
			assert.False(t, seen[c.EvaluationID])
			seen[c.EvaluationID] = true
		}
		next = ""
		if page.Cursor.Next != "" {
			next = path + "?cursor=" + url.QueryEscape(page.Cursor.Next)
		}
	}
	assert.Equal(t, 2, pages)
	assert.Len(t, seen, 3)

	none := do(t, h, http.MethodGet, path+"?verdict=pass", "")
	require.Equal(t, http.StatusOK, none.Code)
	var empty sharedapi.BaseResponse[captureResponse]
	sharedapi.Decode(t, none.Body, &empty)
	assert.Empty(t, empty.Cursor.Data)
	assert.False(t, empty.Cursor.HasMore)

	bad := do(t, h, http.MethodGet, path+"?verdict=maybe", "")
	require.Equal(t, http.StatusBadRequest, bad.Code)
	assert.Equal(t, ErrValidation, errorCode(t, bad))

	// A cursor whose continuation the store cannot read is a bad request.
	tampered := store.Page[store.CapturesFilters]{List: "/rules/" + rule.Data.ID + "/captures", PageSize: 2, Continue: "not-a-position"}
	rec := do(t, h, http.MethodGet, path+"?cursor="+url.QueryEscape(bunpaginate.EncodeCursor(tampered)), "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

// The captures list reads a range of control-ledger transactions, both bounds
// exclusive, newest first or oldest first, and the cursor keeps both across
// pages.
func TestCapturesByTransactionRange(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	path := "/rules/" + rule.Data.ID + "/captures"
	for range 5 {
		require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "").Code)
	}
	list := func(target string) (ids []uint64, next string) {
		t.Helper()
		rec := do(t, h, http.MethodGet, target, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var page sharedapi.BaseResponse[captureResponse]
		sharedapi.Decode(t, rec.Body, &page)
		for _, c := range page.Cursor.Data {
			ids = append(ids, c.TransactionID)
		}
		return ids, page.Cursor.Next
	}
	all, _ := list(path)
	require.Len(t, all, 5)                                               // newest first
	tx := func(i int) string { return strconv.FormatUint(all[4-i], 10) } // i=0 is the oldest

	between, _ := list(path + "?afterTransactionID=" + tx(0) + "&beforeTransactionID=" + tx(4))
	assert.Equal(t, []uint64{all[1], all[2], all[3]}, between, "both bounds exclusive, newest first")

	var walked []uint64
	ids, next := list(path + "?afterTransactionID=" + tx(1) + "&order=asc&pageSize=2")
	walked = append(walked, ids...)
	for next != "" {
		ids, next = list(path + "?cursor=" + url.QueryEscape(next))
		walked = append(walked, ids...)
	}
	assert.Equal(t, []uint64{all[2], all[1], all[0]}, walked, "oldest first, the range and order kept by the cursor")

	for _, q := range []string{"order=up", "afterTransactionID=-1", "afterTransactionID=x", "afterTransactionID=5&beforeTransactionID=6", "afterTransactionID=6&beforeTransactionID=5", "beforeTransactionID=0",
		// after+1 overflows at the largest ID: the range is still empty.
		"afterTransactionID=18446744073709551615&beforeTransactionID=5"} {
		bad := do(t, h, http.MethodGet, path+"?"+q, "")
		require.Equal(t, http.StatusBadRequest, bad.Code, q)
		assert.Equal(t, ErrValidation, errorCode(t, bad), q)
	}

	// A cursor is the caller's: its range is checked like the query's.
	tampered := store.Page[store.CapturesFilters]{List: "/rules/" + rule.Data.ID + "/captures", PageSize: 2, Filters: store.CapturesFilters{AfterTransactionID: 9, BeforeTransactionID: 10}}
	rec := do(t, h, http.MethodGet, path+"?cursor="+url.QueryEscape(bunpaginate.EncodeCursor(tampered)), "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	tampered.Filters = store.CapturesFilters{AfterTransactionID: math.MaxUint64, BeforeTransactionID: 5}
	rec = do(t, h, http.MethodGet, path+"?cursor="+url.QueryEscape(bunpaginate.EncodeCursor(tampered)), "")
	require.Equal(t, http.StatusBadRequest, rec.Code, "a cursor whose range overflows is refused too: %s", rec.Body.String())
}

// GET /alerts defaults to the active view, as the v3.0.0 contract does.
func TestAlertsListDefaultsToTheActiveView(t *testing.T) {
	t.Parallel()
	h, l := memstateRouter(t)
	alert := openAlert(t, h)
	l.set("control", 100)
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/resolve", `{"note":"done"}`).Code)

	active := do(t, h, http.MethodGet, "/alerts", "")
	require.Equal(t, http.StatusOK, active.Code, active.Body.String())
	var page sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, active.Body, &page)
	assert.Empty(t, page.Cursor.Data, "a resolved alert leaves the default list")

	resolved := do(t, h, http.MethodGet, "/alerts?query="+url.QueryEscape(`{"$match":{"status":"RESOLVED"}}`), "")
	require.Equal(t, http.StatusOK, resolved.Code, resolved.Body.String())
	sharedapi.Decode(t, resolved.Body, &page)
	require.Len(t, page.Cursor.Data, 1)
	assert.Equal(t, alert.ID, page.Cursor.Data[0].ID)
}

// A cursor is a position in one list. Read by another, a rule's captures
// cursor would skip the other rule's newest captures and answer 200, so every
// list refuses a cursor that is not its own.
func TestACursorReadsItsOwnListOnly(t *testing.T) {
	t.Parallel()
	h, l := memstateRouter(t)
	l.set("control", 50)
	var rules, alerts []string
	for range 2 {
		created := do(t, h, http.MethodPost, "/rules", parityRule)
		require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
		var rule sharedapi.BaseResponse[ruleResponse]
		sharedapi.Decode(t, created.Body, &rule)
		rules = append(rules, rule.Data.ID)
		// Two gaps on one alert: two captures, two activities and two events.
		for _, balance := range []int64{50, 40} {
			l.set("control", balance)
			require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "").Code)
		}
	}
	page := func(path string) *bunpaginate.Cursor[map[string]any] {
		t.Helper()
		rec := do(t, h, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var body sharedapi.BaseResponse[map[string]any]
		sharedapi.Decode(t, rec.Body, &body)
		return body.Cursor
	}
	for _, a := range page("/alerts").Data {
		alerts = append(alerts, a["id"].(string))
	}
	require.Len(t, alerts, 2)

	lists := []string{"/rules", "/alerts"}
	for i := range 2 {
		lists = append(lists, "/rules/"+rules[i]+"/captures", "/rules/"+rules[i]+"/timeline", "/alerts/"+alerts[i]+"/events")
	}
	for _, from := range lists {
		next := page(from + "?pageSize=1").Next
		require.NotEmpty(t, next, "%s has a second page", from)
		for _, to := range lists {
			rec := do(t, h, http.MethodGet, to+"?cursor="+url.QueryEscape(next), "")
			if to == from {
				assert.Equal(t, http.StatusOK, rec.Code, "%s reads its own cursor: %s", to, rec.Body.String())
				continue
			}
			assert.Equal(t, http.StatusBadRequest, rec.Code, "%s refuses the cursor of %s", to, from)
			assert.Contains(t, errorMessage(t, rec), "it belongs to another list")
		}
	}
	for _, to := range lists {
		rec := do(t, h, http.MethodGet, to+"?cursor="+base64.RawURLEncoding.EncodeToString([]byte(`{"pageSize":2}`)), "")
		assert.Equal(t, http.StatusBadRequest, rec.Code, "%s refuses a cursor that names no list", to)
	}
}
