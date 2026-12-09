package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate"
)

// internalWords are what the adapters and the lifecycle packages write in
// their errors: package prefixes, control-ledger keys, Ledger refusal text and
// internal statuses. None reaches an errorMessage.
var internalWords = []string{"controlstate:", "alertlife:", "ledgerstate", ":continuous:", "insufficient funds", "an alert ack "}

func errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		ErrorMessage string `json:"errorMessage"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body %q", rec.Body.String())
	for _, w := range internalWords {
		require.NotContains(t, body.ErrorMessage, w)
	}
	return body.ErrorMessage
}

// A 409 or a 400 tells the caller what it can act on in the API's words; the
// adapter's cause goes to the logs, as a 503's does.
func TestErrorMessagesSpeakTheAPI(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	ruleID := rule.Data.ID
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+ruleID+"/evaluate", `{}`).Code)
	var alerts struct {
		Cursor struct {
			Data []alertResponse `json:"data"`
		} `json:"cursor"`
	}
	require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts", "").Body.Bytes(), &alerts))
	require.Len(t, alerts.Cursor.Data, 1)
	alertID := alerts.Cursor.Data[0].ID

	t.Run("a stale If-Match on a rule", func(t *testing.T) {
		rec := do(t, h, http.MethodDelete, "/rules/"+ruleID, "", "If-Match", `"7"`)
		require.Equal(t, http.StatusConflict, rec.Code)
		require.Contains(t, errorMessage(t, rec), "the rule changed since it was read")
		require.NotEmpty(t, rec.Header().Get("ETag"))
	})
	t.Run("a stale If-Match on an alert", func(t *testing.T) {
		rec := do(t, h, http.MethodPost, "/alerts/"+alertID+"/ack", `{}`, "If-Match", `"7"`)
		require.Equal(t, http.StatusConflict, rec.Code)
		require.Contains(t, errorMessage(t, rec), "the alert changed since it was read")
	})
	t.Run("an action the alert's status forbids", func(t *testing.T) {
		require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/alerts/"+alertID+"/ack", `{}`).Code)
		rec := do(t, h, http.MethodPost, "/alerts/"+alertID+"/ack", `{}`)
		require.Equal(t, http.StatusConflict, rec.Code)
		require.Contains(t, errorMessage(t, rec), "an alert that is ACKNOWLEDGED cannot be acknowledged")
	})
	// What the Ledger adapter wraps: a lost race carries the Ledger's refusal,
	// a unit of work past a Ledger limit names transactions and keys.
	for name, err := range map[string]error{
		"a race lost on the Ledger": fmt.Errorf("%w: %w", service.ErrConflict,
			fmt.Errorf("%w: running numscript: insufficient funds on account recon:alert:r:continuous:fp", controlstate.ErrConflict)),
		"a unit of work past a Ledger limit": fmt.Errorf("%w: %w", service.ErrValidation,
			fmt.Errorf("%w: transaction 3: alert r:continuous:fp carries 17000 bytes of metadata, the ledger allows 16384", controlstate.ErrInvalid)),
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handleServiceErrors(rec, httptest.NewRequest(http.MethodPost, "/alerts/"+alertID+"/ack", nil), err)
			require.Contains(t, []int{http.StatusConflict, http.StatusBadRequest}, rec.Code)
			require.NotEmpty(t, errorMessage(t, rec))
		})
	}
}
