package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/formancehq/reconciliation/internal/templates"
)

// EvaluateRuleRequest carries the PIT context for a rule evaluation.
//   - PIT defaults to time.Now() when zero. It is the nominal instant used to
//     derive the reconciliation period and as the Tier-2 (pool) audit timestamp;
//     ledger reads are live (ADR-003).
//   - Trigger records what fired the evaluation on the capture record; defaults
//     to manual.
type EvaluateRuleRequest struct {
	PIT     time.Time
	Trigger string
}

// Evaluation trigger values recorded on the capture (ADR-003).
const (
	TriggerScheduled = "scheduled"
	TriggerManual    = "manual"
)

// marshalOutcomes encodes the evidence persisted on the evaluation row.
//
// The caller supplies the bounded roster selected by alertTransitionPlan: every
// failing outcome plus only passing outcomes that document an automatic alert
// resolution. Persisting the full passing roster remains intentionally avoided:
// a wide rule can produce thousands of fingerprints on every evaluation.
//
// The per-entry `passed` field distinguishes break evidence from successful
// resolution evidence without changing the existing response shape.
func marshalOutcomes(outcomes []templates.Outcome) (json.RawMessage, error) {
	type encoded struct {
		Fingerprint string         `json:"fingerprint"`
		Passed      bool           `json:"passed"`
		Evidence    map[string]any `json:"evidence,omitempty"`
	}
	enc := make([]encoded, 0, len(outcomes))
	for _, o := range outcomes {
		enc = append(enc, encoded{
			Fingerprint: o.Fingerprint,
			Passed:      o.Passed,
			Evidence:    o.Evidence,
		})
	}
	if len(enc) == 0 {
		return json.RawMessage("[]"), nil
	}
	b, err := json.Marshal(enc)
	if err != nil {
		return nil, fmt.Errorf("marshal outcomes evidence: %w", err)
	}
	return b, nil
}

func marshalErrorEvidence(err error) (json.RawMessage, error) {
	b, mErr := json.Marshal(map[string]any{"error": err.Error()})
	if mErr != nil {
		return nil, fmt.Errorf("marshal error evidence: %w", mErr)
	}
	return b, nil
}
