package api

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/templates"
)

// The Idempotency-Key tests run the real wiring on memstate: router →
// middleware → PortService → claiming store. The Ledger adapter passes the
// same claim contract (controlstatetest).

func countRules(t *testing.T, h http.Handler) int {
	t.Helper()
	rec := do(t, h, http.MethodGet, "/rules", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var page sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, rec.Body, &page)
	return len(page.Cursor.Data)
}

// requireReplay checks a replay on a state that has not moved since the
// first request: it reads the same.
func requireReplay(t *testing.T, first, again *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, first.Code, again.Code, again.Body.String())
	assert.JSONEq(t, first.Body.String(), again.Body.String(), "the state has not moved")
	assert.Equal(t, first.Header().Get("ETag"), again.Header().Get("ETag"))
	assert.Empty(t, first.Header().Get(headerIdempotentReplay))
	assert.Equal(t, "true", again.Header().Get(headerIdempotentReplay))
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e sharedapi.ErrorResponse
	sharedapi.Decode(t, rec.Body, &e)
	return e.ErrorCode
}

func TestIdempotencyKeyOnCreate(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)

	first := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "create-1")
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())

	t.Run("a replay with the same request answers 201 with the rule and creates nothing", func(t *testing.T) {
		// Same content, other key order and spacing.
		reordered := strings.Replace(parityRule, `"name":"parity","templateKind":"balance_equation"`, `"templateKind":"balance_equation",  "name":"parity"`, 1)
		again := do(t, h, http.MethodPost, "/rules", reordered, headerIdempotencyKey, "create-1")
		requireReplay(t, first, again)
		assert.Equal(t, 1, countRules(t, h))
	})

	t.Run("the same key with another request answers 409 IDEMPOTENCY_KEY_REUSED", func(t *testing.T) {
		other := strings.Replace(parityRule, `"parity"`, `"other"`, 1)
		rec := do(t, h, http.MethodPost, "/rules", other, headerIdempotencyKey, "create-1")
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, ErrIdempotencyKeyReused, errorCode(t, rec))
		assert.Equal(t, 1, countRules(t, h))
	})

	t.Run("a key on another operation is another key", func(t *testing.T) {
		var rule sharedapi.BaseResponse[ruleResponse]
		sharedapi.Decode(t, first.Body, &rule)
		rec := do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "", headerIdempotencyKey, "create-1")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})

	t.Run("a validation failure records nothing: the key stays free", func(t *testing.T) {
		bad := do(t, h, http.MethodPost, "/rules", `{"name":""}`, headerIdempotencyKey, "create-2")
		require.Equal(t, http.StatusBadRequest, bad.Code, bad.Body.String())
		ok := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "create-2")
		require.Equal(t, http.StatusCreated, ok.Code, ok.Body.String())
		assert.Equal(t, 2, countRules(t, h))
	})

	t.Run("without the header, every request runs", func(t *testing.T) {
		require.Equal(t, http.StatusCreated, do(t, h, http.MethodPost, "/rules", parityRule).Code)
		require.Equal(t, http.StatusCreated, do(t, h, http.MethodPost, "/rules", parityRule).Code)
		assert.Equal(t, 4, countRules(t, h))
	})
}

func TestIdempotencyKeyValidation(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	for name, header := range map[string]string{
		"too long":         strings.Repeat("k", maxIdempotencyKeyBytes+1),
		"a control char":   "a\tb",
		"a space":          "a b",
		"a non-ASCII rune": "clé",
	} {
		t.Run(name, func(t *testing.T) {
			rec := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, header)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Equal(t, ErrValidation, errorCode(t, rec))
		})
	}
	t.Run("two headers", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/rules", strings.NewReader(parityRule))
		r.Header.Add(headerIdempotencyKey, "a")
		r.Header.Add(headerIdempotencyKey, "b")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
	assert.Equal(t, 0, countRules(t, h))
	rec := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, strings.Repeat("k", maxIdempotencyKeyBytes))
	require.Equal(t, http.StatusCreated, rec.Code, "256 characters fit")
}

// openAlert creates the parity rule and evaluates it: the balances differ,
// so one alert opens.
func openAlert(t *testing.T, h http.Handler) alertResponse {
	t.Helper()
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "").Code)
	list := do(t, h, http.MethodGet, "/alerts", "")
	var alerts sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, list.Body, &alerts)
	require.Len(t, alerts.Cursor.Data, 1)
	return alerts.Cursor.Data[0]
}

func TestIdempotencyKeyOnAlertActions(t *testing.T) {
	t.Parallel()
	h, l := memstateRouter(t)
	alert := openAlert(t, h)
	ack := "/alerts/" + alert.ID + "/ack"

	first := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "ack-1")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())

	t.Run("a replay answers like the first request and acts once", func(t *testing.T) {
		again := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "ack-1")
		requireReplay(t, first, again)
		events := do(t, h, http.MethodGet, "/alerts/"+alert.ID+"/events", "")
		require.Equal(t, http.StatusOK, events.Code)
		assert.Equal(t, 1, strings.Count(events.Body.String(), `"alert.acknowledged"`), events.Body.String())
	})

	t.Run("a refused transition is recorded and replayed word for word", func(t *testing.T) {
		refused := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "ack-2")
		require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
		refusal := refused.Body.String()
		require.Equal(t, ErrInvalidTransition, errorCode(t, refused))
		// The alert changes (the balances agree again, it is resolved): the
		// replay still answers the recorded refusal.
		l.set("control", 100)
		resolved := do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/resolve", `{"note":"done"}`)
		require.Equal(t, http.StatusOK, resolved.Code, resolved.Body.String())
		again := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "ack-2")
		require.Equal(t, http.StatusConflict, again.Code)
		assert.Equal(t, refusal, again.Body.String())
		assert.Equal(t, "true", again.Header().Get(headerIdempotentReplay))
	})

	t.Run("a replay after the state moved answers the alert as it is now", func(t *testing.T) {
		again := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "ack-1")
		require.Equal(t, http.StatusOK, again.Code, again.Body.String())
		assert.Equal(t, "true", again.Header().Get(headerIdempotentReplay))
		var got sharedapi.BaseResponse[alertResponse]
		sharedapi.Decode(t, again.Body, &got)
		assert.Equal(t, "RESOLVED", got.Data.Status, "the current status, not the acknowledged one")
		current := do(t, h, http.MethodGet, "/alerts/"+alert.ID, "")
		assert.Equal(t, current.Header().Get("ETag"), again.Header().Get("ETag"), "the current version, ready for If-Match")
		events := do(t, h, http.MethodGet, "/alerts/"+alert.ID+"/events", "")
		assert.Equal(t, 1, strings.Count(events.Body.String(), `"alert.acknowledged"`), "the replay acted on nothing")
	})
}

func TestIdempotencyKeyRecordsAStaleIfMatch(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	patch := func(ifMatch, key string) *httptest.ResponseRecorder {
		return do(t, h, http.MethodPatch, "/rules/"+rule.Data.ID, `{"name":"renamed"}`, "If-Match", ifMatch, headerIdempotencyKey, key)
	}

	stale := patch(`"7"`, "patch-1")
	require.Equal(t, http.StatusConflict, stale.Code, stale.Body.String())
	again := patch(`"7"`, "patch-1")
	requireReplay(t, stale, again)

	ok := patch(`"1"`, "patch-2")
	require.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
	requireReplay(t, ok, patch(`"1"`, "patch-2"))
	require.Equal(t, http.StatusConflict, patch(`"2"`, "patch-2").Code, "If-Match is part of the request")
}

func TestIdempotencyKeyConcurrentRequestsRunOnce(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	const n = 8
	recs := make([]*httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { recs[i] = do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "race") })
	}
	wg.Wait()
	replays := 0
	for _, rec := range recs {
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		assert.Equal(t, recs[0].Body.String(), rec.Body.String(), "every request answers the one rule")
		if rec.Header().Get(headerIdempotentReplay) == "true" {
			replays++
		}
	}
	assert.Equal(t, n-1, replays)
	assert.Equal(t, 1, countRules(t, h))
}

func TestIdempotencyKeyOnEvaluate(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	path := "/rules/" + rule.Data.ID

	first := do(t, h, http.MethodPost, path+"/evaluate", "", headerIdempotencyKey, "eval-1")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	// Another evaluation in between: the replay still answers the first one.
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, path+"/evaluate", "").Code)
	again := do(t, h, http.MethodPost, path+"/evaluate", "", headerIdempotencyKey, "eval-1")
	require.Equal(t, http.StatusOK, again.Code, again.Body.String())
	assert.Equal(t, "true", again.Header().Get(headerIdempotentReplay))
	var a, b sharedapi.BaseResponse[captureResponse]
	sharedapi.Decode(t, first.Body, &a)
	sharedapi.Decode(t, again.Body, &b)
	assert.Equal(t, a.Data.EvaluationID, b.Data.EvaluationID)
	assert.Equal(t, a.Data.TransactionID, b.Data.TransactionID)
	assert.Equal(t, a.Data.Verdict, b.Data.Verdict)
	assert.Equal(t, a.Data.TransitionCount, b.Data.TransitionCount)
	assert.Equal(t, a.Data.Notable, b.Data.Notable)

	captures := do(t, h, http.MethodGet, path+"/captures", "")
	var page sharedapi.BaseResponse[captureResponse]
	sharedapi.Decode(t, captures.Body, &page)
	assert.Len(t, page.Cursor.Data, 2, "the replay ran no evaluation")
}

func TestIdempotencyKeyReplayOfADeletedRule(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	first := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "gone")
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, first.Body, &rule)
	require.Equal(t, http.StatusNoContent, do(t, h, http.MethodDelete, "/rules/"+rule.Data.ID, "").Code)

	again := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "gone")
	require.Equal(t, http.StatusNotFound, again.Code, "answers as a GET would")
	assert.Equal(t, "true", again.Header().Get(headerIdempotentReplay))
	assert.Equal(t, 0, countRules(t, h), "the replay created nothing")
}

func TestReplayWithoutWhatItNeeds(t *testing.T) {
	t.Parallel()
	b := backend.NewDefaultBackend(service.NewPortService(memstate.New(), nil, templates.DefaultRegistry(), engine.Resolvers{}))
	held := controlstate.Claimed{Seq: 7, Fields: map[string]string{claimFingerprint: "fp"}}
	for name, replay := range map[string]replayFunc{"create": replayCreatedRule, "evaluate": replayEvaluation} {
		t.Run(name, func(t *testing.T) {
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("ruleID", uuid.NewString())
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
			rec := httptest.NewRecorder()
			serveClaim(rec, r, b, replay, held, "fp")
			require.Equal(t, http.StatusInternalServerError, rec.Code, "a marker of the route always names its entity")
			assert.Equal(t, ErrInternal, errorCode(t, rec))
		})
	}
}

func TestClaimRefScopesCallerOperationAndKey(t *testing.T) {
	t.Parallel()
	base := claimRef("alice", "POST /rules", "k")
	assert.NotEqual(t, base, claimRef("bob", "POST /rules", "k"))
	assert.NotEqual(t, base, claimRef("alice", "PATCH /rules/{ruleID}", "k"))
	assert.NotEqual(t, base, claimRef("alice", "POST /rules", "k2"))
	assert.NotEqual(t, claimRef("a", "b:c", "k"), claimRef("a:b", "c", "k"), "parts cannot shift")
	assert.LessOrEqual(t, len(base), controlstate.MaxClaimRef)
}

func TestIdempotencyKeyRecordsANoOpSuccess(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	path := "/rules/" + rule.Data.ID

	// The rule is already named parity: the PATCH writes nothing.
	noop := do(t, h, http.MethodPatch, path, `{"name":"parity"}`, headerIdempotencyKey, "noop")
	require.Equal(t, http.StatusOK, noop.Code, noop.Body.String())
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPatch, path, `{"name":"renamed"}`).Code)

	// The retry must not run again and undo the rename: it answers the rule
	// as it is now.
	again := do(t, h, http.MethodPatch, path, `{"name":"parity"}`, headerIdempotencyKey, "noop")
	require.Equal(t, http.StatusOK, again.Code, again.Body.String())
	assert.Equal(t, "true", again.Header().Get(headerIdempotentReplay))
	assert.Contains(t, again.Body.String(), `"renamed"`)
	got := do(t, h, http.MethodGet, path, "")
	assert.Contains(t, got.Body.String(), `"renamed"`)
}

// failingClaims is the service with a claim store that fails on demand.
type failingClaims struct {
	*service.PortService
	lookup, commit error
}

func (f failingClaims) LookupClaim(ctx context.Context, ref string) (controlstate.Claimed, bool, error) {
	if f.lookup != nil {
		return controlstate.Claimed{}, false, f.lookup
	}
	return f.PortService.LookupClaim(ctx, ref)
}

func (f failingClaims) CommitClaim(ctx context.Context, in *controlstate.ClaimIntent, fields map[string]string) error {
	if f.commit != nil {
		return f.commit
	}
	return f.PortService.CommitClaim(ctx, in, fields)
}

func routerWith(t *testing.T, wrap func(*service.PortService) backend.Service) http.Handler {
	t.Helper()
	l := &balances{by: map[string]*big.Int{"sub": big.NewInt(100), "control": big.NewInt(50)}}
	res := engine.Resolvers{Ledger: l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := service.NewPortService(memstate.New(), eng, templates.DefaultRegistry(), res)
	return newRouter(backend.NewDefaultBackend(wrap(svc)), sharedapi.ServiceInfo{}, ModuleInfo{},
		auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
}

// A refusal that cannot be recorded still reaches the client; the key stays
// free, so a retry runs again on the state it finds.
func TestIdempotencyKeyUnrecordedRefusalRunsAgain(t *testing.T) {
	t.Parallel()
	h := routerWith(t, func(s *service.PortService) backend.Service {
		return failingClaims{PortService: s, commit: errors.New("down")}
	})
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	patch := func(ifMatch string) *httptest.ResponseRecorder {
		return do(t, h, http.MethodPatch, "/rules/"+rule.Data.ID, `{"name":"renamed"}`, "If-Match", ifMatch, headerIdempotencyKey, "k")
	}
	stale := patch(`"7"`)
	require.Equal(t, http.StatusConflict, stale.Code, stale.Body.String())
	again := patch(`"7"`)
	require.Equal(t, http.StatusConflict, again.Code)
	assert.Empty(t, again.Header().Get(headerIdempotentReplay), "it ran again")
}

func TestIdempotencyKeyLookupFailureRunsNothing(t *testing.T) {
	t.Parallel()
	h := routerWith(t, func(s *service.PortService) backend.Service {
		return failingClaims{PortService: s, lookup: errors.New("down")}
	})
	rec := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "k")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, 0, countRules(t, h))
}

func TestCanonicalJSON(t *testing.T) {
	t.Parallel()
	assert.Equal(t, canonicalJSON([]byte(`{"b":1, "a":2}`)), canonicalJSON([]byte(`{"a":2,"b":1}`)))
	assert.Equal(t, []byte(`{"a":1.50}`), canonicalJSON([]byte(`{"a":1.50}`)), "numbers keep their text")
	assert.Equal(t, []byte(`not json`), canonicalJSON([]byte(`not json`)), "a body that is not JSON counts as it is")
	assert.Equal(t, []byte(`{} {}`), canonicalJSON([]byte(`{} {}`)), "two values are not one")
	assert.Nil(t, canonicalJSON([]byte("  \n")))
}

func TestRecordedWithoutWrite(t *testing.T) {
	t.Parallel()
	req := func(ifMatch string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/x", nil)
		if ifMatch != "" {
			r.Header.Set("If-Match", ifMatch)
		}
		return r
	}
	rec := func(status int, body string) *recorder {
		r := newRecorder()
		r.WriteHeader(status)
		_, _ = r.Write([]byte(body))
		return r
	}
	recorded := func(r *http.Request, rec *recorder) bool {
		_, ok := recordedWithoutWrite(r, rec)
		return ok
	}
	extra, ok := recordedWithoutWrite(req(""), rec(http.StatusOK, `{}`))
	assert.True(t, ok)
	assert.Empty(t, extra, "a success is replayed from the state, not stored")
	extra, ok = recordedWithoutWrite(req(""), rec(http.StatusConflict, `{"errorCode":"INVALID_TRANSITION"}`))
	assert.True(t, ok)
	assert.Equal(t, map[string]string{claimStatus: "409", claimBody: `{"errorCode":"INVALID_TRANSITION"}`}, extra)
	stale := rec(http.StatusConflict, `{"errorCode":"CONFLICT"}`)
	stale.Header().Set("ETag", `"4"`)
	extra, ok = recordedWithoutWrite(req(`"3"`), stale)
	assert.True(t, ok)
	assert.Equal(t, `"4"`, extra[claimETag], "the version it was refused against")
	assert.True(t, recorded(req(""), rec(http.StatusConflict, `{"errorCode":"TRANSACTION_REF_MISMATCH"}`)))
	assert.True(t, recorded(req(`"3"`), rec(http.StatusConflict, `{"errorCode":"CONFLICT"}`)))
	assert.False(t, recorded(req(""), rec(http.StatusConflict, `{"errorCode":"CONFLICT"}`)), "a lost race is retried")
	assert.False(t, recorded(req(""), rec(http.StatusConflict, `not json`)))
	long := `{"errorCode":"INVALID_TRANSITION","errorMessage":"` + strings.Repeat("x", controlstate.MaxClaimFieldBytes) + `"}`
	assert.False(t, recorded(req(""), rec(http.StatusConflict, long)), "too long for a marker")
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		assert.False(t, recorded(req(""), rec(status, `{"errorCode":"X"}`)), status)
	}
}

func TestReadHeldWithoutAPosition(t *testing.T) {
	t.Parallel()
	s := failingClaims{PortService: service.NewPortService(memstate.New(), nil, nil, engine.Resolvers{})}
	_, err := readHeld(t.Context(), s, "missing", 0)
	assert.Error(t, err, "a refusal on a marker nobody can read is an error")
}
