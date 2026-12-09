package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/templates"
)

// queryValidator is the optional capability the production ledger resolver
// (internal/ledgerresolver) carries to validate a data-ledger query against its
// target ledger before a rule is persisted. It is deliberately not on
// engine.LedgerResolver (the kernel's read contract) and is detected by type
// assertion, so in-memory test resolvers can omit it — validation is then skipped,
// not failed.
type queryValidator interface {
	ValidateQuery(ctx context.Context, ledger string, query json.RawMessage) error
}

// validateQueries probes every (ledger, query) source the template reads from so a
// query that is untranslatable or references an unindexed / type-incompatible
// metadata key is rejected at create time (400 VALIDATION) rather than left to
// ERROR at evaluation. A data ledger that does not exist is rejected the same
// way (400 VALIDATION); a Ledger that is unavailable is ErrUnavailable (503,
// retry). It is a no-op when the resolver cannot validate (tests) or is unset.
// Any other error is returned unwrapped (500). Call after Validate — the spec is
// well-formed by then.
func (s *Service) validateQueries(ctx context.Context, ev templates.Evaluator, spec json.RawMessage) error {
	v, ok := s.resolvers.Ledger.(queryValidator)
	if !ok {
		return nil
	}

	sources, err := ev.Queries(spec)
	if err != nil {
		return err
	}

	for _, src := range sources {
		if err := v.ValidateQuery(ctx, src.Ledger, src.Query); err != nil {
			switch {
			case errors.Is(err, ledger.ErrQueryUnsupported), errors.Is(err, ledger.ErrQueryIndex),
				errors.Is(err, ledger.ErrLedgerNotFound):
				return fmt.Errorf("%w: %v", templates.ErrInvalidSpec, err)
			case errors.Is(err, ledger.ErrLedgerUnavailable):
				return fmt.Errorf("%w: %w", ErrUnavailable, err)
			}

			return err
		}
	}

	return nil
}

// CreateRuleRequest is what the API hands to the service. The service validates,
// and persists. A spec the template accepts is never rejected by a second
// parser (ADR-006).
type CreateRuleRequest struct {
	Name         string              `json:"name"`
	TemplateKind models.TemplateKind `json:"templateKind"`
	TemplateSpec json.RawMessage     `json:"templateSpec"`
	Schedule     *models.Schedule    `json:"schedule,omitempty"`
	Severity     models.Severity     `json:"severity,omitempty"`
	// PeriodType sets how long a reconciliation period is — continuous
	// (default), daily, weekly or monthly. It scopes alerts into periods so each
	// period is an independently-closable, immutable case. This is not how often
	// the rule runs; that is Schedule. See models.PeriodType.
	PeriodType models.PeriodType `json:"periodType,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Enabled    *bool             `json:"enabled,omitempty"`
}

// Validate is invoked at the API boundary; surface the result as 400 VALIDATION.
func (r *CreateRuleRequest) Validate() error {
	if r.Name == "" {
		return errors.New("name is required")
	}
	if r.TemplateKind == "" {
		return errors.New("templateKind is required")
	}
	if len(r.TemplateSpec) == 0 {
		return errors.New("templateSpec is required")
	}
	if r.PeriodType != "" && !r.PeriodType.Valid() {
		return fmt.Errorf("periodType must be one of continuous, daily, weekly, monthly (got %q)", r.PeriodType)
	}
	if r.Severity != "" && !validSeverity(r.Severity) {
		return fmt.Errorf("severity must be one of info, low, medium, high, critical (got %q)", r.Severity)
	}
	if err := checkLabels(r.Labels); err != nil {
		return err
	}
	return validateSchedule(r.Schedule)
}

func validSeverity(s models.Severity) bool {
	switch s {
	case models.SeverityInfo, models.SeverityLow, models.SeverityMedium, models.SeverityHigh, models.SeverityCritical:
		return true
	}
	return false
}

// validateSchedule fails fast on a bad schedule, at create and at patch,
// rather than letting the scheduler discover it (and skip the rule) at run
// time.
func validateSchedule(s *models.Schedule) error {
	if s == nil {
		return nil
	}
	switch s.Kind {
	case models.ScheduleOnDemand:
		return nil
	case models.ScheduleCron:
	default:
		return fmt.Errorf("schedule.kind must be one of on_demand, cron (got %q)", s.Kind)
	}
	if s.Expr == "" {
		return errors.New("schedule.expr is required for a cron schedule")
	}
	schedule, err := ParseCron(s.Expr, s.TZ)
	if err != nil {
		return fmt.Errorf("schedule.expr is not a valid cron expression: %v", err)
	}
	// A cron that parses can still have no firing, such as February 30th:
	// robfig/cron searches five years ahead and answers the zero time.
	if schedule.Next(time.Now()).IsZero() {
		return fmt.Errorf("schedule.expr %q never fires", s.Expr)
	}
	return nil
}

// ParseCron reads a cron schedule in its time zone, UTC when tz is empty:
// five fields, or a calendar descriptor (@yearly, @monthly, @weekly, @daily,
// @hourly). The validation and the scheduler both read it here, so a rule is
// scheduled exactly as it was accepted. @every is refused: it is a fixed
// delay with no floor but the second, and @every 1s woke the scheduler and
// wrote a capture every second.
func ParseCron(expr, tz string) (cron.Schedule, error) {
	if strings.HasPrefix(strings.TrimSpace(expr), "@every") {
		return nil, errors.New("@every is not supported: use a five-field cron or @hourly, @daily, @weekly, @monthly, @yearly")
	}
	return cron.ParseStandard(fmt.Sprintf("CRON_TZ=%s %s", cmp.Or(tz, "UTC"), expr))
}

// validatePatch checks the fields a patch changes, as create checks them.
func validatePatch(next *models.Rule) error {
	if next.Name == "" {
		return errors.New("name cannot be empty")
	}
	if !validSeverity(next.Severity) {
		return fmt.Errorf("severity must be one of info, low, medium, high, critical (got %q)", next.Severity)
	}
	if err := checkLabels(next.Labels); err != nil {
		return err
	}
	return validateSchedule(next.Schedule)
}
