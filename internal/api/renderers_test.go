package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/models"
)

func TestRenderersAlwaysExposeAuditFields(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	ruleJSON, err := json.Marshal(renderRule(&models.Rule{
		ID: uuid.New(), Revision: "sha256:revision",
		Name: "v1", TemplateKind: models.TemplateBalanceEquation, TemplateSpec: json.RawMessage(`{}`),
		Enabled: true, Severity: models.SeverityMedium, PeriodType: models.PeriodTypeContinuous,
		CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, err)
	var rule map[string]any
	require.NoError(t, json.Unmarshal(ruleJSON, &rule))
	// These were V2-only while two contracts coexisted. With one contract they
	// are unconditional, and this is the pin that keeps them from silently going
	// missing again.
	require.Contains(t, rule, "revision")
	require.NotContains(t, rule, "contractVersion", "one contract: no stamp")

	captureJSON, err := json.Marshal(renderCapture(&models.Capture{
		TransactionID: 1, RuleID: uuid.New(),
		EvaluationID: uuid.New(), PeriodID: "continuous", TemplateKind: string(models.TemplateBalanceEquation),
		Verdict: "pass", Trigger: "manual", CapturedAt: now, RuleRevision: "sha256:revision",
		PIT: now, StartedAt: now, TransitionCount: 3, OccurrencesUnchanged: 2, ResolutionsDeferred: 1,
	}))
	require.NoError(t, err)
	var capture map[string]any
	require.NoError(t, json.Unmarshal(captureJSON, &capture))
	for _, field := range []string{"ruleRevision", "pit", "startedAt", "transitionCount", "notable", "occurrencesUnchanged", "resolutionsDeferred"} {
		require.Contains(t, capture, field)
	}
	require.NotContains(t, capture, "result", "the contract names the outcome verdict only")
}

func TestAlertEventsRouteIsMounted(t *testing.T) {
	t.Parallel()

	// The alert event log is a projection of the control-ledger activity stream.
	b, svc := newTestingBackend(t)
	svc.EXPECT().ListAlertEvents(gomock.Any(), gomock.Any(), gomock.Any()).
		Return(&bunpaginate.Cursor[models.AlertEvent]{Data: []models.AlertEvent{}}, nil)

	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
	req := httptest.NewRequest(http.MethodGet, "/alerts/"+uuid.NewString()+"/events", nil)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code)
}

func TestCreateRouteRendersTheRule(t *testing.T) {
	t.Parallel()

	b, svc := newTestingBackend(t)
	svc.EXPECT().CreateRule(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req *service.CreateRuleRequest) (*models.Rule, error) {
		return &models.Rule{
			ID:           uuid.New(),
			Name:         req.Name,
			TemplateKind: req.TemplateKind,
			TemplateSpec: req.TemplateSpec,
		}, nil
	})

	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
	req := httptest.NewRequest(http.MethodPost, "/rules", strings.NewReader(`{"name":"eq","templateKind":"balance_equation","templateSpec":{}}`))
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	require.Equal(t, http.StatusCreated, res.Code)
	var payload struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &payload))
	require.Equal(t, "eq", payload.Data.Name)
	require.NotContains(t, res.Body.String(), "contractVersion", "one contract: no stamp")
	require.NotContains(t, res.Body.String(), "compiledCEL", "CEL leaves the v3 API (ADR-006)")
}
