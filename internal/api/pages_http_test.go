package api

import (
	"net/http"
	"net/url"
	"testing"

	sharedapi "github.com/formancehq/go-libs/api"
	"github.com/formancehq/go-libs/bun/bunpaginate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	tampered := bunpaginate.OffsetPaginatedQuery[store.PaginatedQueryOptions[store.CapturesFilters]]{
		PageSize: 2, Options: store.PaginatedQueryOptions[store.CapturesFilters]{PageSize: 2, Continue: "not-a-position"},
	}
	rec := do(t, h, http.MethodGet, path+"?cursor="+url.QueryEscape(tampered.EncodeAsCursor()), "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

// GET /alerts defaults to the active view, as the v3.0.0 contract does.
func TestAlertsListDefaultsToTheActiveView(t *testing.T) {
	t.Parallel()
	h, l := memstateRouter(t)
	alert := openAlert(t, h)
	l.set("control", 100)
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/resolve", `{"by":"ops","note":"done"}`).Code)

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
