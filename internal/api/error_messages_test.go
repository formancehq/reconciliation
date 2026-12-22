package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/store"
)

// internalWords are what the adapters and the lifecycle packages write in
// their errors: package prefixes, control-ledger keys, Ledger refusal text and
// internal statuses. None reaches an errorMessage.
var internalWords = []string{"controlstate:", "alertlife:", "templates:", "ledgerstate", ":continuous:", "insufficient funds", "an alert ack "}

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
	t.Run("a cursor the control ledger cannot read", func(t *testing.T) {
		forged := store.NewGetCapturesQuery(store.NewPaginatedQueryOptions(store.CapturesFilters{}).WithPageSize(10))
		forged.Options.Continue = "not a cursor"
		rec := do(t, h, http.MethodGet, "/rules/"+ruleID+"/captures?cursor="+url.QueryEscape(bunpaginate.EncodeCursor(forged)), "")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, errorMessage(t, rec), "invalid cursor")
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

// TestAcceptMistakesSayWhatIsWrong: an acceptance the person got wrong
// answers 400 VALIDATION with what to change, never the message of a unit of
// work the control ledger refuses, which says to read the service logs and is
// logged as a bug.
func TestAcceptMistakesSayWhatIsWrong(t *testing.T) {
	t.Parallel()
	soon := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	tooFar := time.Now().Add(91 * 24 * time.Hour).UTC().Format(time.RFC3339)
	for name, tc := range map[string]struct {
		periodic bool
		body     string
		want     string
	}{
		"continuous without expiresAt": {false, `{"note":"lag"}`, "expiresAt"},
		"continuous beyond 90 days":    {false, `{"note":"lag","expiresAt":"` + tooFar + `"}`, "expiresAt"},
		"periodic with expiresAt":      {true, `{"note":"lag","expiresAt":"` + soon + `"}`, "expiresAt"},
		"limit and margin":             {false, `{"note":"lag","limit":"-100","marginBps":10,"expiresAt":"` + soon + `"}`, "limit or a margin"},
		"margin above 100 %":           {false, `{"note":"lag","marginBps":20000,"expiresAt":"` + soon + `"}`, "margin"},
		"limit on the other side":      {false, `{"note":"lag","limit":"5","expiresAt":"` + soon + `"}`, "limit"},
		"limit not an integer":         {false, `{"note":"lag","limit":"-1.5","expiresAt":"` + soon + `"}`, "limit"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := memstateRouter(t)
			rule := parityRule
			if tc.periodic {
				rule = strings.Replace(parityRule, `"severity":"high"`, `"severity":"high","periodType":"daily"`, 1)
			}
			created := do(t, h, http.MethodPost, "/rules", rule)
			require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
			var r sharedapi.BaseResponse[ruleResponse]
			sharedapi.Decode(t, created.Body, &r)
			require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+r.Data.ID+"/evaluate", `{}`).Code)
			var alerts struct {
				Cursor struct {
					Data []alertResponse `json:"data"`
				} `json:"cursor"`
			}
			require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts", "").Body.Bytes(), &alerts))
			require.Len(t, alerts.Cursor.Data, 1)

			rec := do(t, h, http.MethodPost, "/alerts/"+alerts.Cursor.Data[0].ID+"/accept", tc.body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			msg := errorMessage(t, rec)
			require.NotContains(t, msg, "control ledger")
			require.Contains(t, msg, tc.want)
		})
	}
}

// TestRuleMistakesNameNoPackage: the 400 of a refused rule says what is wrong
// with it, without the name of the Go package that found it.
func TestRuleMistakesNameNoPackage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ path, body, want string }{
		"create, invalid spec":  {"/rules", `{"name":"a","severity":"low","templateKind":"balance_equation","templateSpec":{"sources":[]}}`, "invalid spec: sources"},
		"create, unknown kind":  {"/rules", `{"name":"a","severity":"low","templateKind":"nope","templateSpec":{}}`, "unknown template kind"},
		"preview, invalid spec": {"/rules/preview", `{"templateKind":"balance_equation","templateSpec":{"sources":[]}}`, "invalid spec: sources"},
		"preview, unknown kind": {"/rules/preview", `{"templateKind":"nope","templateSpec":{}}`, "unknown template kind"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := memstateRouter(t)
			rec := do(t, h, http.MethodPost, tc.path, tc.body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			message := errorMessage(t, rec)
			require.True(t, strings.HasPrefix(message, tc.want), message)
		})
	}
}
