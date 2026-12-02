package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// EvaluationResult is the outcome of a single rule execution. PASS / FAIL drive
// the alert layer; ERROR is reserved for engine-side failures (a source
// resolver failed or timed out, the account budget was exceeded) and raises a separate
// evaluation.failed meta-alert rather than a data alert.
type EvaluationResult string

const (
	EvaluationPass  EvaluationResult = "PASS"
	EvaluationFail  EvaluationResult = "FAIL"
	EvaluationError EvaluationResult = "ERROR"
)

// Evaluation is persisted on every rule execution — pass or fail — so the audit
// trail and incident evidence stay reproducible. Ledger sources are read live
// at the evaluation instant — a single aggregate is an internally consistent
// snapshot (ADR-003).
type Evaluation struct {
	ID              uuid.UUID        `json:"id"`
	ContractVersion ContractVersion  `json:"-"`
	RuleID          uuid.UUID        `json:"ruleID"`
	StartedAt       time.Time        `json:"startedAt"`
	EndedAt         time.Time        `json:"endedAt"`
	Result          EvaluationResult `json:"result"`
	Evidence        json.RawMessage  `json:"evidence,omitempty"`
	Error           string           `json:"error,omitempty"`
	CostUnits       int64            `json:"costUnits"`
	CreatedAt       time.Time        `json:"createdAt"`
	// CaptureTransactionID is the control-ledger transaction of the capture
	// (RFC 0022), taken from the commit's response.
	CaptureTransactionID uint64 `json:"-"`
}
