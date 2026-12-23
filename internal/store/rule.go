package store

import (
	"encoding/json"

	"github.com/formancehq/reconciliation/internal/models"
)

// RulePatch is the body of PATCH /rules/{ruleID}: an absent field is left
// unchanged.
type RulePatch struct {
	Name         *string              `json:"name,omitempty"`
	TemplateKind *models.TemplateKind `json:"templateKind,omitempty"`
	TemplateSpec json.RawMessage      `json:"templateSpec,omitempty"`
	Enabled      *bool                `json:"enabled,omitempty"`
	Severity     *models.Severity     `json:"severity,omitempty"`
	Schedule     *models.Schedule     `json:"schedule,omitempty"`
	Labels       *map[string]string   `json:"labels,omitempty"`
}
