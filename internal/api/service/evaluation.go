package service

import (
	"encoding/json"
	"fmt"

	"github.com/formancehq/reconciliation/internal/templates"
)

// EvaluateRuleRequest describes an on-demand evaluation. It runs at the
// service's clock: ledger reads are live (ADR-003), so an evaluation belongs
// to the period of its own run time and records it as its read time.
//   - Trigger records what fired the evaluation on the capture record; defaults
//     to manual.
type EvaluateRuleRequest struct {
	Trigger string
}

// Evaluation trigger values recorded on the capture (ADR-003).
const (
	TriggerScheduled = "scheduled"
	TriggerManual    = "manual"
)

// marshalOutcomes encodes every outcome of a run for the answer of an
// evaluation or a preview, in the shape of a capture's evidence. It has no size
// limit. What is stored is encoded apart, from Outcome.Evidence alone, so the
// listed accounts reach the caller and nothing else.
func marshalOutcomes(outcomes []templates.Outcome) (json.RawMessage, error) {
	type encoded struct {
		Fingerprint string         `json:"fingerprint"`
		Passed      bool           `json:"passed"`
		Evidence    map[string]any `json:"evidence,omitempty"`

		Accounts []templates.AccountDifference `json:"accounts,omitempty"`
	}
	enc := make([]encoded, 0, len(outcomes))
	for _, o := range outcomes {
		enc = append(enc, encoded{
			Fingerprint: o.Fingerprint,
			Passed:      o.Passed,
			Evidence:    o.Evidence,
			Accounts:    o.Accounts,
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
