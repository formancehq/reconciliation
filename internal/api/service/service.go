package service

import (
	"context"
	"errors"
	"time"

	"github.com/formancehq/go-libs/bun/bunpaginate"

	"github.com/formancehq/reconciliation/internal/contractversion"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
	"github.com/google/uuid"
)

// Store is the storage surface the Service depends on — the V1
// Rule/Evaluation/Alert methods, one mockable boundary for tests.
type Store interface {
	Ping() error

	// V1 — Rule
	CreateRule(ctx context.Context, rule *models.Rule) error
	GetRule(ctx context.Context, id uuid.UUID) (*models.Rule, error)
	DeleteRule(ctx context.Context, id uuid.UUID) error
	PatchRule(ctx context.Context, id uuid.UUID, patch store.RulePatch) error
	ListRules(ctx context.Context, q store.GetRulesQuery) (*bunpaginate.Cursor[models.Rule], error)

	// V1 — Evaluation. Evaluations are not a durable, queryable entity
	// (RFC §4.4.2): the run result is returned from EvaluateRule and failing
	// evidence lives on the alert (Evidence + LastEvaluationID). There
	// is no read surface. CreateEvaluation persists on Postgres today; the
	// ledger-native store treats it as a no-op (step 6a-5).
	CreateEvaluation(ctx context.Context, ev *models.Evaluation) error

	// RecordCapture writes the immutable audit record of an evaluation to the
	// control ledger (ADR-003): a capture transaction carrying the observed
	// snapshot (verdict, evidence, trigger). This is the durable "what reconciled
	// and when": all failures plus passes retained to document automatic alert
	// resolution, recorded independently of the alert lifecycle.
	RecordCapture(ctx context.Context, in store.CaptureInput) error

	// ListCaptures returns a rule's evaluation history — the captures recorded by
	// RecordCapture, read back live from the control ledger (they are ledger
	// transactions, so no event sink is needed), newest first.
	ListCaptures(ctx context.Context, ruleID uuid.UUID, q store.GetCapturesQuery) (*bunpaginate.Cursor[models.Capture], error)

	// V1 — Alert
	OpenOrUpdateAlert(ctx context.Context, in store.OpenAlertInput) (*store.OpenAlertResult, error)
	AutoResolveAlert(ctx context.Context, ruleID uuid.UUID, fingerprint, periodID string, evaluationID uuid.UUID, at time.Time, kind models.ResolutionKind) (*models.Alert, error)
	ListActiveAlertFingerprints(ctx context.Context, ruleID uuid.UUID, periodID string) ([]string, error)
	AckAlert(ctx context.Context, id uuid.UUID, ack *models.Ack) (*models.Alert, error)
	ResolveAlertManual(ctx context.Context, id uuid.UUID, resolution *models.Resolution) (*models.Alert, error)
	AcceptAlert(ctx context.Context, id uuid.UUID, resolution *models.Resolution) (*models.Alert, error)
	SnoozeAlert(ctx context.Context, id uuid.UUID, snooze *models.Snooze) (*models.Alert, error)
	UnsnoozeAlert(ctx context.Context, id uuid.UUID, by string, actor *models.Actor) (*models.Alert, error)
	GetAlert(ctx context.Context, id uuid.UUID) (*models.Alert, error)
	ListAlerts(ctx context.Context, q store.GetAlertsQuery) (*bunpaginate.Cursor[models.Alert], error)
	ListAlertEvents(ctx context.Context, alertID uuid.UUID, q store.GetAlertEventsQuery) (*bunpaginate.Cursor[models.AlertEvent], error)
}

// alertCountStore is the optional capability of counting live alerts per rule.
// Like ruleActivityStore it sits outside the Store contract so in-memory test
// fakes stay minimal; the ledger-native store implements it.
type alertCountStore interface {
	CountAlertsByRule(ctx context.Context, ruleIDs []uuid.UUID) (map[uuid.UUID]models.AlertCounts, error)
}

// AlertCountsByRule returns each rule's live (open / acknowledged) alert tally.
// It is one aggregate over the control ledger's marker accounts, not a scan, so
// the cost does not grow with the number of alerts — see
// docs/technical/ledger-v3-storage.md.
//
// A store without the capability returns a nil map and no error: the tally
// decorates a list, and a fake that cannot count should not fail the list.
func (s *Service) AlertCountsByRule(ctx context.Context, ruleIDs []uuid.UUID) (map[uuid.UUID]models.AlertCounts, error) {
	countStore, ok := s.store.(alertCountStore)
	if !ok {
		return nil, nil
	}

	return countStore.CountAlertsByRule(ctx, ruleIDs)
}

type ruleActivityStore interface {
	ListRuleActivities(context.Context, uuid.UUID, store.GetRuleActivitiesQuery) (*bunpaginate.Cursor[models.RuleActivity], error)
}

func (s *Service) ListRuleActivities(ctx context.Context, ruleID uuid.UUID, q store.GetRuleActivitiesQuery) (*bunpaginate.Cursor[models.RuleActivity], error) {
	activityStore, ok := s.store.(ruleActivityStore)
	if !ok {
		return nil, errors.New("rule activity history is not supported by this store")
	}
	if version, ok := contractversion.FromContext(ctx); ok {
		q.Options.Options.ContractVersion = &version
	}
	return activityStore.ListRuleActivities(ctx, ruleID, q)
}

// Service is the orchestrator for the V1 rule/evaluation/alert surface.
type Service struct {
	store     Store
	engine    *engine.Engine
	templates *templates.Registry
	resolvers engine.Resolvers

	maxNewAlerts int
}

// DefaultMaxNewAlertsPerEvaluation is how many alerts one evaluation may newly
// open before the service withholds its alert transitions entirely and raises a
// single meta-alert instead.
//
// This guards a resource the engine's accounts budget does not: that budget caps
// how much of the *ledger* one evaluation may read, while a fan-out rule (one
// whose sources declare asset "*", so it emits an outcome per asset) turns
// matched assets into alerts — each a control-ledger read and
// write, a notification, and a line in an inbox someone is meant to triage. A
// rule that finds hundreds of new breaks at once is reporting one systemic
// failure; opening hundreds of tickets buries it.
//
// The number is a starting point, not a law: raise it with
// WithMaxNewAlertsPerEvaluation for a deployment whose operators genuinely work
// queues that size. Zero disables the cap.
const DefaultMaxNewAlertsPerEvaluation = 200

// Option customises the service at construction.
type Option func(*Service)

// WithMaxNewAlertsPerEvaluation overrides DefaultMaxNewAlertsPerEvaluation. Zero
// disables the cap, restoring the unbounded behaviour.
func WithMaxNewAlertsPerEvaluation(n int) Option {
	return func(s *Service) { s.maxNewAlerts = n }
}

// NewService constructs the service with all collaborators. V1 work requires
// non-nil engine + templates + resolvers.
func NewService(store Store, eng *engine.Engine, reg *templates.Registry, res engine.Resolvers, opts ...Option) *Service {
	s := &Service{
		store:        store,
		engine:       eng,
		templates:    reg,
		resolvers:    res,
		maxNewAlerts: DefaultMaxNewAlertsPerEvaluation,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// inTx runs fn against the store. The ledger-native store is idempotent and
// has no cross-store transaction boundary, so there is nothing to open or
// commit here — fn runs directly against the shared store. Kept as a seam so
// callers that want all-or-nothing semantics have a single place to express
// it if a transactional store returns.
func (s *Service) inTx(ctx context.Context, fn func(ctx context.Context, store Store) error) error {
	return fn(ctx, s.store)
}
