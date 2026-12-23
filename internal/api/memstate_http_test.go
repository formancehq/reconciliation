package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/engine"
)

// balances is a data-ledger resolver whose balances a test can move.
type balances struct {
	mu sync.Mutex
	by map[string]*big.Int // ledger → USD/2 balance
	// assets, when set, gives every ledger its balance in each of them
	// instead of USD/2.
	assets []string
	// holdings are the accounts every query matches.
	holdings []engine.Holding
}

func (b *balances) setAssets(assets []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.assets = assets
}

func (b *balances) set(ledger string, v int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.by[ledger] = big.NewInt(v)
}

func (b *balances) hold(accounts ...engine.Holding) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdings = accounts
}

func (b *balances) AggregateBalance(_ context.Context, ledger string, _ json.RawMessage) (map[string]*big.Int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.assets) == 0 {
		return map[string]*big.Int{"USD/2": new(big.Int).Set(b.by[ledger])}, nil
	}
	out := make(map[string]*big.Int, len(b.assets))
	for _, asset := range b.assets {
		out[asset] = new(big.Int).Set(b.by[ledger])
	}
	return out, nil
}

func (b *balances) ListHoldings(_ context.Context, _ string, _ json.RawMessage, _ string, limit int) ([]engine.Holding, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.holdings) > limit {
		return nil, errors.New("more accounts than the budget")
	}
	return b.holdings, nil
}

func (b *balances) ListAccounts(context.Context, string, json.RawMessage, int) ([]engine.Account, error) {
	return nil, errors.New("not used")
}

// memstateRouter is the real wiring without a Ledger: router → PortService →
// memstate. Unlike the handler tests, nothing is mocked between the request
// and the write, so If-Match, error mapping and rendering are proven together.
func memstateRouter(t *testing.T) (http.Handler, *balances) {
	t.Helper()
	return routerWith(t, func(s *service.PortService) backend.Service { return s })
}

func do(t *testing.T, h http.Handler, method, path, body string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

const parityRule = `{"name":"parity","templateKind":"balance_equation","severity":"high","templateSpec":{
	"sources":[{"id":"sub","ledger":"sub","query":{"$match":{"address":"a"}},"asset":"USD/2"},
	           {"id":"control","ledger":"control","query":{"$match":{"address":"a"}},"asset":"USD/2"}],
	"terms":[{"source":"sub","coefficient":1},{"source":"control","coefficient":-1}]}}`

func TestHTTPOnMemstate(t *testing.T) {
	t.Parallel()
	h, l := memstateRouter(t)

	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	require.Equal(t, `"1"`, created.Header().Get("ETag"), "a new rule answers its version")
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)

	t.Run("a stale If-Match on a rule reaches the write and answers 409 with the current ETag", func(t *testing.T) {
		rec := do(t, h, http.MethodPatch, "/rules/"+rule.Data.ID, `{"name":"renamed"}`, "If-Match", `"7"`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		require.Equal(t, `"1"`, rec.Header().Get("ETag"))
	})

	// Only a bare * matches any version (RFC 9110, section 13.1.1). An empty
	// tag, a client's lost ETag, matches none: it never skips the check.
	for _, tag := range []string{`""`, `W/""`, `"*"`} {
		t.Run("If-Match "+tag+" on a rule answers 409, it does not skip the check", func(t *testing.T) {
			rec := do(t, h, http.MethodPatch, "/rules/"+rule.Data.ID, `{"name":"renamed"}`, "If-Match", tag)
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Equal(t, `"1"`, rec.Header().Get("ETag"))
		})
	}

	ev := do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "")
	require.Equal(t, http.StatusOK, ev.Code, ev.Body.String())
	var capture sharedapi.BaseResponse[captureResponse]
	sharedapi.Decode(t, ev.Body, &capture)
	require.Equal(t, "fail", capture.Data.Verdict, "evaluate returns the capture it committed")
	require.NotZero(t, capture.Data.TransactionID)

	list := do(t, h, http.MethodGet, "/alerts", "")
	require.Equal(t, http.StatusOK, list.Code)
	var alerts sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, list.Body, &alerts)
	require.Len(t, alerts.Cursor.Data, 1)
	alert := alerts.Cursor.Data[0]

	t.Run("every transaction ID is transactionID, an integer", func(t *testing.T) {
		for _, path := range []string{
			"/rules/" + rule.Data.ID + "/captures",
			"/rules/" + rule.Data.ID + "/timeline",
			"/alerts/" + alert.ID + "/events",
		} {
			rec := do(t, h, http.MethodGet, path, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var page struct {
				Cursor struct {
					Data []map[string]any `json:"data"`
				} `json:"cursor"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
			require.NotEmpty(t, page.Cursor.Data, path)
			for _, item := range page.Cursor.Data {
				assert.IsType(t, float64(0), item["transactionID"], path)
				assert.NotContains(t, item, "transactionId", path)
				assert.NotContains(t, item, "sequence", path)
			}
		}
	})

	t.Run("a dated evaluation is refused", func(t *testing.T) {
		rec := do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", `{"at":"2026-01-01T00:00:00Z"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("a stale If-Match on an alert answers 409 with the current ETag", func(t *testing.T) {
		rec := do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/ack", `{}`, "If-Match", `"9"`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		require.Equal(t, fmt.Sprintf(`"%d"`, alert.Version), rec.Header().Get("ETag"))
	})

	for _, tag := range []string{`""`, `W/""`, `"*"`} {
		t.Run("If-Match "+tag+" on an alert answers 409, it does not skip the check", func(t *testing.T) {
			rec := do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/ack", `{}`, "If-Match", tag)
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Equal(t, fmt.Sprintf(`"%d"`, alert.Version), rec.Header().Get("ETag"))
		})
	}

	t.Run("a weak or bare If-Match that matches is accepted", func(t *testing.T) {
		rec := do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/ack", `{}`, "If-Match", fmt.Sprintf(`W/"%d"`, alert.Version))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})

	t.Run("an action that names its actor in by answers 400: the actor comes from the token", func(t *testing.T) {
		rec := do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/snooze", `{"by":"ops","until":"2099-01-01T00:00:00Z"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), `unknown field \"by\"`)
	})

	t.Run("an unknown field answers 400", func(t *testing.T) {
		rec := do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/snooze", `{"untill":"2099-01-01T00:00:00Z"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "untill")
		var e sharedapi.ErrorResponse
		sharedapi.Decode(t, rec.Body, &e)
		require.Equal(t, ErrValidation, e.ErrorCode)
		require.Equal(t, "body", e.Details)
	})

	t.Run("the rules list counts the alert from the rule's state", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "/rules", "")
		require.Equal(t, http.StatusOK, rec.Code)
		var rules sharedapi.BaseResponse[ruleResponse]
		sharedapi.Decode(t, rec.Body, &rules)
		require.Len(t, rules.Cursor.Data, 1)
		require.Equal(t, int64(1), rules.Cursor.Data[0].Alerts.Acknowledged)
	})

	t.Run("a filter on an unknown severity answers 400", func(t *testing.T) {
		rec := do(t, h, http.MethodGet, "/alerts?severity=urgent", "")
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	l.set("control", 100)
	ev = do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "")
	require.Equal(t, http.StatusOK, ev.Code)
	sharedapi.Decode(t, ev.Body, &capture)
	require.Equal(t, "pass", capture.Data.Verdict)

	t.Run("a deleted rule answers 404, and a second DELETE finishes its sweep", func(t *testing.T) {
		require.Equal(t, http.StatusNoContent, do(t, h, http.MethodDelete, "/rules/"+rule.Data.ID, "").Code)
		require.Equal(t, http.StatusNotFound, do(t, h, http.MethodGet, "/rules/"+rule.Data.ID, "").Code)
		require.Equal(t, http.StatusNoContent, do(t, h, http.MethodDelete, "/rules/"+rule.Data.ID, "").Code)
		require.Equal(t, http.StatusOK, do(t, h, http.MethodGet, "/rules/"+rule.Data.ID+"/captures", "").Code,
			"a deleted rule's captures stay readable")
	})
}

// A rule on each account alone, from its preview to its resolution: the
// answers of a preview and of an evaluation list the accounts, and nothing
// that is kept or published names one.
func TestHTTPAccountDifferences(t *testing.T) {
	t.Parallel()
	h, l := memstateRouter(t)
	l.hold(
		engine.Holding{Address: "batch:more", Input: big.NewInt(2500), Output: new(big.Int)},
		engine.Holding{Address: "batch:less", Input: new(big.Int), Output: big.NewInt(2500)},
		engine.Holding{Address: "batch:done", Input: big.NewInt(9), Output: big.NewInt(9)},
	)
	const definition = `"templateKind":"account_differences","templateSpec":{
		"accounts":{"id":"batches","ledger":"books","query":{"$match":{"address":"batch:*"}},"asset":"EUR/2"},
		"limit":{"min":"-500","max":"500"}}`

	type outcome struct {
		Fingerprint string `json:"fingerprint"`
		Passed      bool   `json:"passed"`
		Evidence    struct {
			AccountsRead  int    `json:"accountsRead"`
			AccountsAbove int    `json:"accountsAbove"`
			AbovePositive string `json:"abovePositive"`
			AboveNegative string `json:"aboveNegative"`
		} `json:"evidence"`
	}
	outcomeOf := func(t *testing.T, rec *httptest.ResponseRecorder) outcome {
		t.Helper()
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var body struct {
			Data struct {
				Evidence []outcome `json:"evidence"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.NotContains(t, rec.Body.String(), "batch:", "an answer names no account")
		require.Len(t, body.Data.Evidence, 1)
		return body.Data.Evidence[0]
	}

	created := do(t, h, http.MethodPost, "/rules", `{"name":"batches",`+definition+`}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	evaluate := func(t *testing.T) outcome {
		t.Helper()
		return outcomeOf(t, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", `{}`))
	}

	for name, got := range map[string]outcome{
		"preview":    outcomeOf(t, do(t, h, http.MethodPost, "/rules/preview", `{`+definition+`}`)),
		"evaluation": evaluate(t),
	} {
		require.False(t, got.Passed, name)
		require.Equal(t, "accounts:batches|asset:EUR/2", got.Fingerprint, name)
		require.Equal(t, 3, got.Evidence.AccountsRead, name)
		require.Equal(t, 2, got.Evidence.AccountsAbove, name)
		require.Equal(t, "2500", got.Evidence.AbovePositive, name)
		require.Equal(t, "-2500", got.Evidence.AboveNegative, name)
	}

	alerts := func(t *testing.T) []alertResponse {
		t.Helper()
		var body struct {
			Cursor struct {
				Data []alertResponse `json:"data"`
			} `json:"cursor"`
		}
		require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts", "").Body.Bytes(), &body))
		return body.Cursor.Data
	}
	require.Len(t, alerts(t), 1, "one alert, whatever the number of accounts")
	id := alerts(t)[0].ID
	for _, path := range []string{"/alerts", "/alerts/" + id, "/alerts/" + id + "/events", "/rules/" + rule.Data.ID + "/captures", "/rules/" + rule.Data.ID + "/timeline"} {
		rec := do(t, h, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rec.Code, path)
		for _, account := range []string{"batch:more", "batch:less"} {
			require.NotContains(t, rec.Body.String(), account, path)
		}
	}

	refused := do(t, h, http.MethodPost, "/alerts/"+id+"/accept", `{"note":"known"}`)
	require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
	require.Contains(t, refused.Body.String(), "INVALID_TRANSITION")
	require.Contains(t, refused.Body.String(), "no stored list of accounts")
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/alerts/"+id+"/ack", `{"note":"looking"}`).Code)

	l.hold(engine.Holding{Address: "batch:more", Input: big.NewInt(500), Output: new(big.Int)})
	got := evaluate(t)
	require.True(t, got.Passed)
	closed := do(t, h, http.MethodGet, "/alerts/"+id, "")
	require.Contains(t, closed.Body.String(), `"status":"RESOLVED"`, "the alert closes on its own")
	require.Contains(t, closed.Body.String(), `"kind":"auto"`)
}

// Resolving an alert that is resolved already is refused as such, on a
// continuous rule too: the alert exists.
func TestResolvingAResolvedAlertIsAnInvalidTransition(t *testing.T) {
	t.Parallel()
	h, l := memstateRouter(t)
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, do(t, h, http.MethodPost, "/rules", parityRule).Body, &rule)
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "").Code)
	var alerts struct {
		Cursor struct {
			Data []alertResponse `json:"data"`
		} `json:"cursor"`
	}
	require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts", "").Body.Bytes(), &alerts))
	require.Len(t, alerts.Cursor.Data, 1)
	l.set("control", 100)
	resolve := func() *httptest.ResponseRecorder {
		return do(t, h, http.MethodPost, "/alerts/"+alerts.Cursor.Data[0].ID+"/resolve", `{"note":"booked"}`)
	}
	require.Equal(t, http.StatusOK, resolve().Code)
	again := resolve()
	require.Equal(t, http.StatusConflict, again.Code, again.Body.String())
	require.Contains(t, again.Body.String(), "INVALID_TRANSITION")
}

// A request without a body reads as an empty one: what the operation requires
// says so, and nothing else does.
func TestARequestWithoutABodyReadsAsAnEmptyOne(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]int{
		"POST /rules":               http.StatusBadRequest,
		"POST /rules/preview":       http.StatusBadRequest,
		"PATCH /rules/{rule}":       http.StatusOK,
		"POST /alerts/{id}/accept":  http.StatusBadRequest,
		"POST /alerts/{id}/snooze":  http.StatusBadRequest,
		"POST /alerts/{id}/resolve": http.StatusConflict, // the check still fails
		"POST /alerts/{id}/ack":     http.StatusOK,
	} {
		for _, body := range []string{"", "{}"} {
			h, _ := memstateRouter(t)
			a := openAlert(t, h)
			method, target, _ := strings.Cut(strings.NewReplacer("{rule}", a.RuleID, "{id}", a.ID).Replace(path), " ")
			rec := do(t, h, method, target, body)
			assert.Equal(t, want, rec.Code, "%s with the body %q: %s", path, body, rec.Body.String())
			if method == http.MethodPatch {
				assert.Equal(t, `"1"`, rec.Header().Get("ETag"), "nothing changed")
			}
		}
	}
}
