package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// A path no route serves, or a method a route does not take, answers the
// ErrorResponse every endpoint shares, with a code of the contract's enum: a
// client that decodes errors as JSON reads it like any other. A 405 names
// every method the path takes.
func TestUnknownRoutesAndMethodsAnswerTheErrorContract(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	for _, tc := range []struct {
		method, path string
		status       int
		code, allow  string
	}{
		{http.MethodGet, "/nope", http.StatusNotFound, "NOT_FOUND", ""},
		{http.MethodGet, "/alerts/x/y/z", http.StatusNotFound, "NOT_FOUND", ""},
		{http.MethodPut, "/rules", http.StatusMethodNotAllowed, "VALIDATION", "GET, POST"},
		{http.MethodPost, "/rules/0f7a1b9e-3c4d-4e5f-8a6b-7c8d9e0f1a2b", http.StatusMethodNotAllowed, "VALIDATION", "GET, PATCH, DELETE"},
		{http.MethodDelete, "/alerts", http.StatusMethodNotAllowed, "VALIDATION", "GET"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := do(t, h, tc.method, tc.path, "")
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			var body struct {
				ErrorCode    string `json:"errorCode"`
				ErrorMessage string `json:"errorMessage"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body %q", rec.Body.String())
			require.Equal(t, tc.code, body.ErrorCode)
			require.Contains(t, body.ErrorMessage, tc.path)
			require.Equal(t, tc.allow, rec.Header().Get("Allow"))
		})
	}
}
