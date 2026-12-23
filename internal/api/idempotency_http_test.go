package api

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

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

	t.Run("a refusal is not recorded: the retry runs again", func(t *testing.T) {
		resolve := func() *httptest.ResponseRecorder {
			return do(t, h, http.MethodPost, "/alerts/"+alert.ID+"/resolve", `{"note":"booked"}`, headerIdempotencyKey, "resolve-1")
		}
		refused := resolve()
		require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
		require.Equal(t, ErrInvalidTransition, errorCode(t, refused), "the gap is still there")
		l.set("control", 40) // another gap: still refused
		require.Equal(t, http.StatusConflict, resolve().Code)
		l.set("control", 100) // the correction is booked
		resolved := resolve()
		require.Equal(t, http.StatusOK, resolved.Code, resolved.Body.String())
		assert.Empty(t, resolved.Header().Get(headerIdempotentReplay), "it ran")
		requireReplay(t, resolved, resolve())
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

// A stale If-Match is refused again by its version, with nothing recorded.
func TestIdempotencyKeyStaleIfMatchIsRefusedAgain(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	patch := func(ifMatch, key string) *httptest.ResponseRecorder {
		return do(t, h, http.MethodPatch, "/rules/"+rule.Data.ID, `{"name":"renamed"}`, "If-Match", ifMatch, headerIdempotencyKey, key)
	}

	for range 2 {
		stale := patch(`"7"`, "patch-1")
		require.Equal(t, http.StatusConflict, stale.Code, stale.Body.String())
		assert.Equal(t, `"1"`, stale.Header().Get("ETag"), "the current version")
		assert.Empty(t, stale.Header().Get(headerIdempotentReplay))
	}

	ok := patch(`"1"`, "patch-2")
	require.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
	requireReplay(t, ok, patch(`"1"`, "patch-2"))
	require.Equal(t, http.StatusConflict, patch(`"2"`, "patch-2").Code, "If-Match is part of the request")
}

// Two requests with one key: the second looks the key up before the first
// commits, then runs on what the first wrote and is refused. It answers as
// the replay of the first, not with that refusal.
func TestIdempotencyKeyRefusedByItsOwnTwinReplays(t *testing.T) {
	t.Parallel()
	miss := new(atomic.Int32)
	h, _ := routerWith(t, func(s *service.PortService) backend.Service {
		return failingClaims{PortService: s, miss: miss}
	})
	ack := "/alerts/" + openAlert(t, h).ID + "/ack"
	first := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "twin")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	miss.Store(1)
	requireReplay(t, first, do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "twin"))
}

// A checked resolve that its own twin closed first is refused by the alert's
// status, not by a version: it answers the twin's response all the same.
func TestIdempotencyKeyResolveRefusedByItsOwnTwinReplays(t *testing.T) {
	t.Parallel()
	miss := new(atomic.Int32)
	h, l := routerWith(t, func(s *service.PortService) backend.Service {
		return failingClaims{PortService: s, miss: miss}
	})
	resolve := "/alerts/" + openAlert(t, h).ID + "/resolve"
	l.set("control", 100)
	first := do(t, h, http.MethodPost, resolve, `{"note":"booked"}`, headerIdempotencyKey, "twin")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	miss.Store(1)
	requireReplay(t, first, do(t, h, http.MethodPost, resolve, `{"note":"booked"}`, headerIdempotencyKey, "twin"))
}

// A PATCH whose own twin wrote first finds nothing to change: it answers the
// twin's response, and says it is a replay.
func TestIdempotencyKeyTwinWithNothingLeftToWriteReplays(t *testing.T) {
	t.Parallel()
	miss := new(atomic.Int32)
	h, _ := routerWith(t, func(s *service.PortService) backend.Service {
		return failingClaims{PortService: s, miss: miss}
	})
	path := "/rules/" + createRule(t, h)
	first := do(t, h, http.MethodPatch, path, `{"name":"renamed"}`, headerIdempotencyKey, "twin")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	miss.Store(1)
	requireReplay(t, first, do(t, h, http.MethodPatch, path, `{"name":"renamed"}`, headerIdempotencyKey, "twin"))
}

// meetingStore holds each commit until as many as meet counts have arrived.
type meetingStore struct {
	controlstate.Store
	meet *sync.WaitGroup
}

func (s *meetingStore) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if s.meet != nil {
		s.meet.Done()
		s.meet.Wait()
	}
	return s.Store.Commit(ctx, uow)
}

// Two sends of one request read the same rule at the same instant, so they
// write the same content. One of them wrote; the other must say it replays.
func TestIdempotencyKeyTwinsWithTheSameContent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { // the clock stands still
		cs := &meetingStore{Store: memstate.New()}
		h := routerOn(service.NewPortService(cs, templates.DefaultRegistry(), nil))
		path := "/rules/" + createRule(t, h)
		cs.meet = new(sync.WaitGroup)
		cs.meet.Add(2)
		recs := make([]*httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		for i := range recs {
			wg.Go(func() { recs[i] = do(t, h, http.MethodPatch, path, `{"name":"renamed"}`, headerIdempotencyKey, "twin") })
		}
		wg.Wait()
		if recs[0].Header().Get(headerIdempotentReplay) != "" {
			slices.Reverse(recs)
		}
		requireReplay(t, recs[0], recs[1])
	})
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
	b := service.NewPortService(memstate.New(), templates.DefaultRegistry(), nil)
	held := controlstate.Claimed{Claim: controlstate.Claim{Fields: map[string]string{claimFingerprint: "fp"}}, Seq: 7}
	for name, replay := range map[string]replayFunc{"create": replayCreatedRule(b), "evaluate": replayEvaluation(b)} {
		t.Run(name, func(t *testing.T) {
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("ruleID", uuid.NewString())
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
			rec := httptest.NewRecorder()
			serveClaim(rec, r, replay, held, "fp")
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
}

// A request with nothing to write records nothing: its retry runs again, on the
// state it finds.
func TestIdempotencyKeyRecordsNoSuccessWithoutAWrite(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)
	path := "/rules/" + createRule(t, h)

	// The rule is already named parity: the PATCH writes nothing.
	noop := do(t, h, http.MethodPatch, path, `{"name":"parity"}`, headerIdempotencyKey, "noop")
	require.Equal(t, http.StatusOK, noop.Code, noop.Body.String())
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPatch, path, `{"name":"renamed"}`).Code)

	again := do(t, h, http.MethodPatch, path, `{"name":"parity"}`, headerIdempotencyKey, "noop")
	require.Equal(t, http.StatusOK, again.Code, again.Body.String())
	assert.Empty(t, again.Header().Get(headerIdempotentReplay), "it ran")
	assert.Contains(t, again.Body.String(), `"parity"`)
	requireReplay(t, again, do(t, h, http.MethodPatch, path, `{"name":"parity"}`, headerIdempotencyKey, "noop"))
}

// failingClaims is the service with a claim store that fails on demand.
type failingClaims struct {
	*service.PortService
	lookup error
	// miss makes that many lookups find nothing.
	miss *atomic.Int32
}

func (f failingClaims) LookupClaim(ctx context.Context, ref string) (controlstate.Claimed, bool, error) {
	if f.lookup != nil {
		return controlstate.Claimed{}, false, f.lookup
	}
	if f.miss != nil && f.miss.Add(-1) >= 0 {
		return controlstate.Claimed{}, false, nil
	}
	return f.PortService.LookupClaim(ctx, ref)
}

func routerWith(t *testing.T, wrap func(*service.PortService) backend.Service) (http.Handler, *balances) {
	t.Helper()
	l := &balances{by: map[string]*big.Int{"sub": big.NewInt(100), "control": big.NewInt(50)}}
	return routerOn(wrap(service.NewPortService(memstate.New(), templates.DefaultRegistry(), l))), l
}

func routerOn(svc backend.Service) http.Handler {
	return newRouter(svc, sharedapi.ServiceInfo{}, ModuleInfo{},
		auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
}

// createRule creates the parity rule and returns its ID.
func createRule(t *testing.T, h http.Handler) string {
	t.Helper()
	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	return rule.Data.ID
}

func TestIdempotencyKeyLookupFailureRunsNothing(t *testing.T) {
	t.Parallel()
	h, _ := routerWith(t, func(s *service.PortService) backend.Service {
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
