package backend

import (
	"context"

	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// Service is what the HTTP handlers and the scheduler need from the service.
//
//go:generate mockgen -source backend.go -destination backend_generated.go -package backend . Service
type Service interface {
	// Rules
	CreateRule(ctx context.Context, req *service.CreateRuleRequest) (*models.Rule, error)
	GetRule(ctx context.Context, id uuid.UUID) (*models.Rule, error)
	ListRules(ctx context.Context, q store.Page[store.Expression]) (*bunpaginate.Cursor[models.Rule], error)
	PatchRule(ctx context.Context, id uuid.UUID, patch store.RulePatch) (*models.Rule, error)
	DeleteRule(ctx context.Context, id uuid.UUID) error
	EvaluateRule(ctx context.Context, id uuid.UUID) (*models.Capture, error)
	// PreviewRule evaluates a rule configuration on the current balances
	// without writing anything.
	PreviewRule(ctx context.Context, req *service.PreviewRuleRequest) (*service.RulePreview, error)
	// GetCapture reads one evaluation back, from its idempotency marker.
	GetCapture(ctx context.Context, ruleID, evaluationID uuid.UUID, marker uint64) (*models.Capture, error)
	ListCaptures(ctx context.Context, ruleID uuid.UUID, q store.Page[store.CapturesFilters]) (*bunpaginate.Cursor[models.Capture], error)
	ListRuleActivities(ctx context.Context, ruleID uuid.UUID, q store.Page[store.RuleActivitiesFilters]) (*bunpaginate.Cursor[models.RuleActivity], error)

	// Alerts
	GetAlert(ctx context.Context, id uuid.UUID) (*models.Alert, error)
	ListAlerts(ctx context.Context, q store.Page[store.Expression]) (*bunpaginate.Cursor[models.Alert], error)
	ListAlertEvents(ctx context.Context, alertID uuid.UUID, q store.Page[store.AlertEventsFilters]) (*bunpaginate.Cursor[models.AlertEvent], error)
	AckAlert(ctx context.Context, id uuid.UUID, req *service.AckAlertRequest) (*models.Alert, error)
	ResolveAlert(ctx context.Context, id uuid.UUID, req *service.ResolveAlertRequest) (*models.Alert, error)
	AcceptAlert(ctx context.Context, id uuid.UUID, req *service.AcceptAlertRequest) (*models.Alert, error)
	SnoozeAlert(ctx context.Context, id uuid.UUID, req *service.SnoozeAlertRequest) (*models.Alert, error)
	UnsnoozeAlert(ctx context.Context, id uuid.UUID, req *service.UnsnoozeAlertRequest) (*models.Alert, error)

	// LookupClaim reads the marker of an Idempotency-Key, if any; ReadClaim
	// reads one by its position, and CommitClaim writes one on its own.
	LookupClaim(ctx context.Context, ref string) (controlstate.Claimed, bool, error)
	ReadClaim(ctx context.Context, seq uint64) (controlstate.Claimed, error)
	CommitClaim(ctx context.Context, in *controlstate.ClaimIntent) error
}
