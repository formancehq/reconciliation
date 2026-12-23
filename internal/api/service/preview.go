package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/templates"
)

// PreviewRuleRequest is a rule configuration to test before it is saved: the
// template and its spec, as a create or an edit would send them.
type PreviewRuleRequest struct {
	TemplateKind models.TemplateKind `json:"templateKind"`
	TemplateSpec json.RawMessage     `json:"templateSpec"`
}

// RulePreview is what a dry run of a rule configuration found on the current
// balances, in a capture's words, its evidence in full. Nothing is stored.
type RulePreview struct {
	TemplateKind models.TemplateKind `json:"templateKind"`
	Verdict      models.Verdict      `json:"verdict"`
	Evidence     json.RawMessage     `json:"evidence,omitempty"`
	Error        string              `json:"error,omitempty"`
	FailedStage  string              `json:"failedStage,omitempty"`
	StartedAt    time.Time           `json:"startedAt"`
	EndedAt      time.Time           `json:"endedAt"`
}

// PreviewRule evaluates a rule configuration on the current balances without
// writing anything: no rule, no evaluation, no capture, no alert. The spec is
// validated as on create, so an invalid configuration is an ErrInvalidSpec
// (400); a failure while reading the sources is a preview with the verdict
// error, as the same failure on a saved rule is.
func (s *PortService) PreviewRule(ctx context.Context, req *PreviewRuleRequest) (*RulePreview, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: request is nil", templates.ErrInvalidSpec)
	}
	if req.TemplateKind == "" {
		return nil, fmt.Errorf("%w: templateKind is required", templates.ErrInvalidSpec)
	}
	if len(req.TemplateSpec) == 0 {
		return nil, fmt.Errorf("%w: templateSpec is required", templates.ErrInvalidSpec)
	}
	ev, err := s.templates.Get(req.TemplateKind)
	if err != nil {
		return nil, err
	}
	if err := ev.Validate(req.TemplateSpec); err != nil {
		return nil, err
	}
	if err := s.validateQueries(ctx, ev, req.TemplateSpec); err != nil {
		return nil, err
	}

	preview := &RulePreview{TemplateKind: req.TemplateKind, Verdict: models.VerdictPass, StartedAt: s.now()}
	outcomes, evalErr := s.evaluateTemplate(ctx, req.TemplateKind, req.TemplateSpec, nil)
	preview.EndedAt = s.now()
	if failed, ok := errors.AsType[*alertlife.StageError](evalErr); ok {
		preview.Verdict, preview.Error, preview.FailedStage = models.VerdictError, failed.Error(), failed.Stage
		return preview, nil
	}
	if slices.ContainsFunc(outcomes, func(o templates.Outcome) bool { return !o.Passed }) {
		preview.Verdict = models.VerdictFail
	}
	if preview.Evidence, err = marshalOutcomes(outcomes); err != nil {
		return nil, err
	}
	return preview, nil
}
