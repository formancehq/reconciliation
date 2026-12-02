package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sharedapi "github.com/formancehq/go-libs/api"
	"github.com/formancehq/go-libs/auth"
	"github.com/formancehq/go-libs/bun/bunpaginate"
	"github.com/formancehq/go-libs/v5/pkg/audit"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	gomock "go.uber.org/mock/gomock"
)

// --- Rule handler tests -----------------------------------------------------

func TestCreateRule_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	req := &service.CreateRuleRequest{
		Name:         "buildr-trust",
		TemplateKind: models.TemplateBalanceEquation,
		TemplateSpec: json.RawMessage(`{"terms":[],"tolerances":{}}`),
		Severity:     models.SeverityHigh,
	}
	resp := &models.Rule{
		ID:           uuid.New(),
		Name:         req.Name,
		TemplateKind: req.TemplateKind,
		TemplateSpec: req.TemplateSpec,
		Enabled:      true,
		Severity:     req.Severity,
		PeriodType:   models.PeriodTypeMonthly,
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	mockSvc.EXPECT().CreateRule(gomock.Any(), req).Return(resp, nil)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/rules", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusCreated, rec.Code)
	raw := rec.Body.String()
	require.NotContains(t, raw, "compiledCEL", "CEL leaves the v3 API (ADR-006)")
	var got sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, strings.NewReader(raw), &got)
	require.Equal(t, resp.ID.String(), got.Data.ID)
	require.Equal(t, "monthly", got.Data.PeriodType, "rule response must expose periodType")
}

func TestCreateRule_RejectsInvalidSpec(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	req := &service.CreateRuleRequest{Name: "x", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: json.RawMessage(`{}`)}
	mockSvc.EXPECT().CreateRule(gomock.Any(), req).Return(nil, templates.ErrInvalidSpec)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/rules", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	var e sharedapi.ErrorResponse
	sharedapi.Decode(t, rec.Body, &e)
	require.EqualValues(t, ErrValidation, e.ErrorCode)
}

func TestGetRule_NotFound(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	mockSvc.EXPECT().GetRule(gomock.Any(), id).Return(nil, errNotFoundForTest())

	r := httptest.NewRequest(http.MethodGet, "/rules/"+id.String(), nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestGetRule_InvalidUUID(t *testing.T) {
	t.Parallel()
	b, _ := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	r := httptest.NewRequest(http.MethodGet, "/rules/not-a-uuid", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	var e sharedapi.ErrorResponse
	sharedapi.Decode(t, rec.Body, &e)
	require.EqualValues(t, ErrInvalidID, e.ErrorCode)
}

func TestDeleteRule_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	mockSvc.EXPECT().DeleteRule(gomock.Any(), id).Return(nil)

	r := httptest.NewRequest(http.MethodDelete, "/rules/"+id.String(), nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusNoContent, rec.Code)
}

func TestEvaluateRule_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	resp := &models.Capture{
		TransactionID: 12, EvaluationID: uuid.New(), RuleID: id, PeriodID: "continuous",
		TemplateKind: "balance_equation", Verdict: "pass", Trigger: "manual",
		CapturedAt: time.Now().UTC(), StartedAt: time.Now().UTC(), Result: models.EvaluationPass,
		ContractVersion: models.ContractVersionV2,
	}
	mockSvc.EXPECT().EvaluateRule(gomock.Any(), id, gomock.Any()).Return(resp, nil)

	r := httptest.NewRequest(http.MethodPost, "/rules/"+id.String()+"/evaluate", bytes.NewReader([]byte(`{}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[captureResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Equal(t, string(models.EvaluationPass), got.Data.Result, "evaluate returns the capture it committed")
	require.Equal(t, uint64(12), got.Data.TransactionID)
	require.Equal(t, "continuous", got.Data.PeriodID)
}

func TestEvaluateRule_DisabledRuleConflicts(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	mockSvc.EXPECT().EvaluateRule(gomock.Any(), id, gomock.Any()).Return(nil, fmt.Errorf("%w: turn rule %s on to evaluate it", service.ErrRuleDisabled, id))

	r := httptest.NewRequest(http.MethodPost, "/rules/"+id.String()+"/evaluate", bytes.NewReader([]byte(`{}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusConflict, rec.Code, "a rule turned off is a forbidden state, not a server error")
	require.Contains(t, rec.Body.String(), ErrInvalidTransition)
}

func TestResolveAlert_StillFailingConflictsAndUncheckedIsUnavailable(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		code int
		body string
	}{
		"still failing": {service.ErrAlertStillFailing, http.StatusConflict, ErrInvalidTransition},
		"not checked":   {service.ErrResolutionNotChecked, http.StatusServiceUnavailable, ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			b, mockSvc := newTestingBackend(t)
			router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})
			id := uuid.New()
			mockSvc.EXPECT().ResolveAlert(gomock.Any(), id, gomock.Any()).Return(nil, fmt.Errorf("%w: asset:USD/2", tc.err))
			r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/resolve", bytes.NewReader([]byte(`{"note":"booked"}`)))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, r)
			require.Equal(t, tc.code, rec.Code)
			require.Contains(t, rec.Body.String(), tc.body)
		})
	}
}

func TestPreviewRule_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	req := &service.PreviewRuleRequest{TemplateKind: models.TemplateBalanceBounds, TemplateSpec: json.RawMessage(`{"x":1}`)}
	mockSvc.EXPECT().PreviewRule(gomock.Any(), req).Return(&service.RulePreview{
		Result:   models.EvaluationFail,
		Evidence: json.RawMessage(`[{"fingerprint":"asset:USD/2","passed":false}]`),
		PIT:      time.Now().UTC(),
	}, nil)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/rules/preview", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code, "a preview stores nothing, so it is not a 201")
	var got sharedapi.BaseResponse[rulePreviewResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Equal(t, string(models.EvaluationFail), got.Data.Result)
	require.JSONEq(t, `[{"fingerprint":"asset:USD/2","passed":false}]`, string(got.Data.Evidence))
}

func TestPreviewRule_RejectsInvalidSpec(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	mockSvc.EXPECT().PreviewRule(gomock.Any(), gomock.Any()).Return(nil, templates.ErrInvalidSpec)

	r := httptest.NewRequest(http.MethodPost, "/rules/preview", bytes.NewReader([]byte(`{"templateKind":"balance_bounds","templateSpec":{}}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	var e sharedapi.ErrorResponse
	sharedapi.Decode(t, rec.Body, &e)
	require.EqualValues(t, ErrValidation, e.ErrorCode)
}

// --- Alert handler tests -----------------------------------------------------

func TestAckAlert_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	req := &service.AckAlertRequest{By: "ops@buildr.com", Note: "investigating"}
	resp := &models.Alert{
		ID:               id,
		RuleID:           uuid.New(),
		Fingerprint:      "asset:USD/2",
		Status:           models.AlertAcknowledged,
		Severity:         models.SeverityHigh,
		LastEvaluationID: uuid.New(),
	}
	mockSvc.EXPECT().AckAlert(gomock.Any(), id, req).Return(resp, nil)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/ack", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Equal(t, string(models.AlertAcknowledged), got.Data.Status)
}

func TestResolveAlert_FixedByBooking(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	req := &service.ResolveAlertRequest{By: "ops", Note: "posted tx_abc", TransactionRefs: service.TransactionRefs{{Ledger: "main", TransactionID: new(uint64(42))}}}
	resp := &models.Alert{
		ID:               id,
		RuleID:           uuid.New(),
		Fingerprint:      "asset:USD/2",
		Status:           models.AlertResolved,
		Severity:         models.SeverityHigh,
		LastEvaluationID: uuid.New(),
		Resolution: &models.Resolution{
			Kind: models.ResolutionFixedByBooking,
			By:   req.By,
			At:   time.Now().UTC(),
		},
	}
	mockSvc.EXPECT().ResolveAlert(gomock.Any(), id, req).Return(resp, nil)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/resolve", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
}

func TestAcceptAlert_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	req := &service.AcceptAlertRequest{By: "treasurer", Note: "settlement lag"}
	resp := &models.Alert{
		ID:               id,
		RuleID:           uuid.New(),
		Fingerprint:      "asset:USD/2",
		Status:           models.AlertResolved,
		Severity:         models.SeverityHigh,
		LastEvaluationID: uuid.New(),
		Resolution: &models.Resolution{
			Kind: models.ResolutionAcceptedByBusiness,
			By:   req.By,
			Note: req.Note,
			At:   time.Now().UTC(),
		},
	}
	mockSvc.EXPECT().AcceptAlert(gomock.Any(), id, req).Return(resp, nil)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/accept", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
}

func TestSnoozeAlert_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	until := time.Now().UTC().Add(time.Hour).Round(time.Millisecond)
	req := &service.SnoozeAlertRequest{By: "alice", Until: until, Note: "migration"}
	resp := &models.Alert{
		ID:               id,
		RuleID:           uuid.New(),
		Fingerprint:      "asset:USD/2",
		Status:           models.AlertOpen,
		Severity:         models.SeverityHigh,
		LastEvaluationID: uuid.New(),
		Snooze:           &models.Snooze{Until: until, By: req.By, At: time.Now().UTC(), Note: req.Note},
	}
	mockSvc.EXPECT().SnoozeAlert(gomock.Any(), id, req).Return(resp, nil)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/snooze", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
}

func TestUnsnoozeAlert_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	req := &service.UnsnoozeAlertRequest{By: "bob"}
	resp := &models.Alert{
		ID:               id,
		RuleID:           uuid.New(),
		Fingerprint:      "asset:USD/2",
		Status:           models.AlertOpen,
		Severity:         models.SeverityHigh,
		LastEvaluationID: uuid.New(),
	}
	mockSvc.EXPECT().UnsnoozeAlert(gomock.Any(), id, req).Return(resp, nil)

	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/unsnooze", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
}

// TestListAlertEvents_Nominal — new endpoint surface for the event timeline.
func TestListAlertEvents_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	resolved := models.AlertResolved
	cursor := &bunpaginate.Cursor[models.AlertEvent]{
		Data: []models.AlertEvent{
			{ID: uuid.New(), AlertID: id, Type: models.AlertEventFail, PrevStatus: &resolved, NewStatus: models.AlertOpen, At: time.Now().UTC()},
			{ID: uuid.New(), AlertID: id, Type: models.AlertEventFail, NewStatus: models.AlertOpen, At: time.Now().UTC().Add(-time.Hour)},
		},
	}
	mockSvc.EXPECT().ListAlertEvents(gomock.Any(), id, gomock.Any()).Return(cursor, nil)

	r := httptest.NewRequest(http.MethodGet, "/alerts/"+id.String()+"/events", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[alertEventResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Len(t, got.Cursor.Data, 2)
	// First event was a reopen — predicate must propagate to the response.
	require.True(t, got.Cursor.Data[0].IsReopen)
	require.False(t, got.Cursor.Data[1].IsReopen)
}

// --- List handlers ----------------------------------------------------------

func TestListRules_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	cursor := &bunpaginate.Cursor[models.Rule]{
		PageSize: 15,
		Data: []models.Rule{
			{ID: uuid.New(), Name: "a", TemplateKind: models.TemplateBalanceEquation},
			{ID: uuid.New(), Name: "b", TemplateKind: models.TemplateBalanceBounds},
		},
	}
	mockSvc.EXPECT().ListRules(gomock.Any(), gomock.Any()).Return(cursor, nil)
	mockSvc.EXPECT().AlertCountsByRule(gomock.Any(), gomock.Any()).Return(nil, nil)

	r := httptest.NewRequest(http.MethodGet, "/rules", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[models.Rule]
	sharedapi.Decode(t, rec.Body, &got)
	require.Len(t, got.Cursor.Data, 2)
}

// The live alert tally rides on the list response, read in one aggregate for the
// whole page rather than one query per rule (EN-2240).
func TestListRules_CarriesAlertCounts(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	noisy, quiet := uuid.New(), uuid.New()
	cursor := &bunpaginate.Cursor[models.Rule]{
		PageSize: 15,
		Data: []models.Rule{
			{ID: noisy, Name: "noisy", TemplateKind: models.TemplateBalanceEquation},
			{ID: quiet, Name: "quiet", TemplateKind: models.TemplateBalanceBounds},
		},
	}
	mockSvc.EXPECT().ListRules(gomock.Any(), gomock.Any()).Return(cursor, nil)
	// One call, carrying every rule on the page.
	mockSvc.EXPECT().AlertCountsByRule(gomock.Any(), []uuid.UUID{noisy, quiet}).
		Return(map[uuid.UUID]models.AlertCounts{
			noisy: {Open: 3, Acknowledged: 1},
			quiet: {},
		}, nil)

	r := httptest.NewRequest(http.MethodGet, "/rules", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)

	var got struct {
		Cursor struct {
			Data []struct {
				ID     string              `json:"id"`
				Alerts *models.AlertCounts `json:"alerts"`
			} `json:"data"`
		} `json:"cursor"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Cursor.Data, 2)

	require.Equal(t, noisy.String(), got.Cursor.Data[0].ID)
	require.Equal(t, &models.AlertCounts{Open: 3, Acknowledged: 1}, got.Cursor.Data[0].Alerts)
	// A rule with nothing live still reports, explicitly, that it has nothing —
	// an absent tally would read as "not counted".
	require.Equal(t, &models.AlertCounts{}, got.Cursor.Data[1].Alerts)
}

// A tally that cannot be read fails the list rather than being dropped: it comes
// from the same control ledger as the rules themselves.
func TestListRules_AlertCountFailureFailsTheList(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	cursor := &bunpaginate.Cursor[models.Rule]{
		Data: []models.Rule{{ID: uuid.New(), Name: "a", TemplateKind: models.TemplateBalanceEquation}},
	}
	mockSvc.EXPECT().ListRules(gomock.Any(), gomock.Any()).Return(cursor, nil)
	mockSvc.EXPECT().AlertCountsByRule(gomock.Any(), gomock.Any()).Return(nil, errors.New("boom"))

	r := httptest.NewRequest(http.MethodGet, "/rules", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.GreaterOrEqual(t, rec.Code, http.StatusInternalServerError)
}

// TestListRuleCaptures_Nominal — the capture-history endpoint: DTO rendering plus
// the optional ?period= filter threaded into the query.
func TestListRuleCaptures_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	ruleID := uuid.New()
	cursor := &bunpaginate.Cursor[models.Capture]{
		Data: []models.Capture{
			{TransactionID: 3, RuleID: ruleID, PeriodID: "2026-03", EvaluationID: uuid.New(), Verdict: "fail", Trigger: "manual", CapturedAt: time.Now().UTC()},
		},
	}

	mockSvc.EXPECT().
		ListCaptures(gomock.Any(), ruleID, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ uuid.UUID, q store.GetCapturesQuery) (*bunpaginate.Cursor[models.Capture], error) {
			require.Equal(t, "2026-03", q.Options.Options.Period, "period query param is threaded into the filter")
			return cursor, nil
		})

	r := httptest.NewRequest(http.MethodGet, "/rules/"+ruleID.String()+"/captures?period=2026-03", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[captureResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Len(t, got.Cursor.Data, 1)
	require.Equal(t, uint64(3), got.Cursor.Data[0].TransactionID)
	require.Equal(t, "fail", got.Cursor.Data[0].Verdict)
	require.Equal(t, ruleID.String(), got.Cursor.Data[0].RuleID)
}

// TestListRules_InvalidPageSize the pageSize param must reject non-integer
// values; the handler short-circuits at the boundary rather than handing
// garbage to storage.
func TestListRules_InvalidPageSize(t *testing.T) {
	t.Parallel()
	b, _ := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	r := httptest.NewRequest(http.MethodGet, "/rules?pageSize=not-a-number", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestListAlerts_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	cursor := &bunpaginate.Cursor[models.Alert]{
		PageSize: 15,
		Data: []models.Alert{
			{
				ID: uuid.New(), RuleID: uuid.New(),
				Fingerprint: "asset:USD/2",
				Status:      models.AlertOpen,
				Severity:    models.SeverityHigh,
			},
		},
	}
	mockSvc.EXPECT().ListAlerts(gomock.Any(), gomock.Any()).Return(cursor, nil)

	r := httptest.NewRequest(http.MethodGet, "/alerts", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[models.Alert]
	sharedapi.Decode(t, rec.Body, &got)
	require.Len(t, got.Cursor.Data, 1)
	require.Equal(t, "asset:USD/2", got.Cursor.Data[0].Fingerprint)
}

func TestGetAlert_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	alert := &models.Alert{
		ID:          id,
		RuleID:      uuid.New(),
		Fingerprint: "asset:USD/2",
		Status:      models.AlertResolved,
		Severity:    models.SeverityHigh,
	}
	mockSvc.EXPECT().GetAlert(gomock.Any(), id).Return(alert, nil)

	r := httptest.NewRequest(http.MethodGet, "/alerts/"+id.String(), nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Equal(t, id.String(), got.Data.ID)
	require.Equal(t, string(models.AlertResolved), got.Data.Status)
}

// --- PATCH /rules handler ---------------------------------------------------

func TestPatchRule_Nominal(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	// PATCH handler does PatchRule + GetRule (re-fetch after patch). Both must
	// be mocked, in order.
	mockSvc.EXPECT().PatchRule(gomock.Any(), id, gomock.Any()).Return(nil)
	mockSvc.EXPECT().GetRule(gomock.Any(), id).Return(&models.Rule{
		ID: id, Name: "patched", TemplateKind: models.TemplateBalanceEquation, Enabled: false,
	}, nil)

	body := []byte(`{"name":"patched","enabled":false}`)
	r := httptest.NewRequest(http.MethodPatch, "/rules/"+id.String(), bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	var got sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Equal(t, "patched", got.Data.Name)
	require.False(t, got.Data.Enabled)
}

func TestPatchRule_InvalidBody(t *testing.T) {
	t.Parallel()
	b, _ := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	r := httptest.NewRequest(http.MethodPatch, "/rules/"+uuid.New().String(), bytes.NewReader([]byte(`not-json`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

// The rule's ETag is its version on the control ledger. The service checks
// If-Match inside the write; a stale one answers 409 CONFLICT with the
// current ETag. TestHTTPOnMemstate proves the header reaches the write.
func TestPatchRule_IfMatchStale(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	gomock.InOrder(
		mockSvc.EXPECT().PatchRule(gomock.Any(), id, gomock.Any()).Return(fmt.Errorf("%w: rule changed", service.ErrConflict)),
		mockSvc.EXPECT().GetRule(gomock.Any(), id).Return(&models.Rule{ID: id, Name: "r", Revision: "rev-2", StateVersion: 2}, nil),
	)

	r := httptest.NewRequest(http.MethodPatch, "/rules/"+id.String(), bytes.NewReader([]byte(`{"name":"mine"}`)))
	r.Header.Set("If-Match", `"1"`)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, `"2"`, rec.Header().Get("ETag"))
	require.Contains(t, rec.Body.String(), ErrConflict)
}

func TestPatchRule_IfMatchCurrent(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	gomock.InOrder(
		mockSvc.EXPECT().PatchRule(gomock.Any(), id, gomock.Any()).Return(nil),
		mockSvc.EXPECT().GetRule(gomock.Any(), id).Return(&models.Rule{ID: id, Name: "mine", Revision: "rev-2", StateVersion: 2}, nil),
	)

	r := httptest.NewRequest(http.MethodPatch, "/rules/"+id.String(), bytes.NewReader([]byte(`{"name":"mine"}`)))
	r.Header.Set("If-Match", `"1"`)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, `"2"`, rec.Header().Get("ETag"), "the response carries the new ETag")
}

// --- helpers ---------------------------------------------------------------

// errNotFoundForTest returns the sentinel storage.ErrNotFound without forcing
// the test to import storage just for one line.
func errNotFoundForTest() error {
	return notFoundErr{}
}

type notFoundErr struct{}

func (notFoundErr) Error() string { return "not found" }
func (notFoundErr) Is(target error) bool {
	return target.Error() == "not found"
}

// A rule's liveness fields are read-only projections of its latest evaluation.
// They must reach the wire — a multi-stack collector reads them to tell a rule
// that ran and passed from one that silently stopped running — and they must be
// absent, not zero, before the first evaluation.
func TestRenderRule_Liveness(t *testing.T) {
	t.Parallel()

	at := time.Now().UTC().Truncate(time.Second)
	rendered := renderRule(&models.Rule{ID: uuid.New(), LastEvaluatedAt: &at, LastVerdict: "error"})
	require.NotNil(t, rendered.LastEvaluatedAt)
	require.True(t, at.Equal(*rendered.LastEvaluatedAt))
	require.Equal(t, "error", rendered.LastVerdict)

	body, err := json.Marshal(renderRule(&models.Rule{ID: uuid.New()}))
	require.NoError(t, err)
	require.NotContains(t, string(body), "lastEvaluatedAt", "never evaluated must read as unknown, not as a run at the zero instant")
	require.NotContains(t, string(body), "lastVerdict")
}

// The ETags are the control-ledger versions, nothing else: no hash of the
// lifecycle and no configuration revision stands in when a version is missing.
func TestETagsAreTheControlLedgerVersions(t *testing.T) {
	t.Parallel()
	require.Equal(t, "7", alertVersion(&models.Alert{StateVersion: 7, Status: models.AlertOpen}))
	require.Empty(t, alertVersion(&models.Alert{Status: models.AlertOpen}))
	require.Equal(t, `"3"`, ruleETag(&models.Rule{StateVersion: 3, Revision: "sha256:ab"}))
	require.Empty(t, ruleETag(&models.Rule{Revision: "sha256:ab"}))
}

// An alert action whose If-Match is stale answers 409 CONFLICT with the
// current ETag, and the action is not applied.
func TestAckAlert_StaleIfMatchConflicts(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	current := &models.Alert{ID: id, RuleID: uuid.New(), Status: models.AlertAcknowledged,
		Ack: &models.Ack{By: "someone-else", At: time.Now()}, LastEvaluationID: uuid.New(), StateVersion: 2}
	gomock.InOrder(
		mockSvc.EXPECT().AckAlert(gomock.Any(), id, gomock.Any()).Return(nil, fmt.Errorf("%w: alert changed", service.ErrConflict)),
		mockSvc.EXPECT().GetAlert(gomock.Any(), id).Return(current, nil),
	)

	r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/ack", strings.NewReader(`{"by":"ops"}`))
	r.Header.Set("If-Match", `"1"`)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, `"`+alertVersion(current)+`"`, rec.Header().Get("ETag"))
	var e sharedapi.ErrorResponse
	sharedapi.Decode(t, rec.Body, &e)
	require.EqualValues(t, ErrConflict, e.ErrorCode)
}

// A current If-Match lets the action through, and the response carries the
// alert's new version as body field and ETag.
func TestAckAlert_CurrentIfMatchApplies(t *testing.T) {
	t.Parallel()
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, nil, ControlLedger(""), auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})

	id := uuid.New()
	before := &models.Alert{ID: id, RuleID: uuid.New(), Status: models.AlertOpen, LastEvaluationID: uuid.New(), StateVersion: 1}
	after := *before
	after.StateVersion = 2
	after.Status = models.AlertAcknowledged
	after.Ack = &models.Ack{By: "ops", At: time.Now()}
	mockSvc.EXPECT().AckAlert(gomock.Any(), id, gomock.Any()).Return(&after, nil)

	r := httptest.NewRequest(http.MethodPost, "/alerts/"+id.String()+"/ack", strings.NewReader(`{"by":"ops"}`))
	r.Header.Set("If-Match", `"`+alertVersion(before)+`"`)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, `"`+alertVersion(&after)+`"`, rec.Header().Get("ETag"))
	var got sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, rec.Body, &got)
	require.Equal(t, alertVersion(&after), got.Data.Version)
}
