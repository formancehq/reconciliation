package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Verdict is what an evaluation found: its rule passed, failed, or could
// not be evaluated.
type Verdict string

const (
	VerdictPass  Verdict = "pass"
	VerdictFail  Verdict = "fail"
	VerdictError Verdict = "error"
)

// Valid reports whether v is one of the three verdicts.
func (v Verdict) Valid() bool {
	return v == VerdictPass || v == VerdictFail || v == VerdictError
}

// Capture is one immutable evaluation record read back from the control ledger
// (ADR-003). Every rule evaluation mints a capture transaction in the
// `capture:rule:{ruleID}:per:{period}` bucket carrying this self-describing
// snapshot. Its evidence contains every outcome and the exact values used by
// that evaluation. It is reconstructed from the capture
// transaction's metadata plus its ledger id.
//
// Unlike an AlertEvent (the alert transition timeline, sink-gated), a Capture is
// a first-class ledger transaction, so a rule's capture history is queryable live
// via ListTransactions on the bucket address.
type Capture struct {
	// TransactionID is the ledger-local id of the capture transaction — a stable
	// handle for the record within the control ledger.
	TransactionID uint64          `json:"transactionID"`
	RuleID        uuid.UUID       `json:"ruleID"`
	PeriodID      string          `json:"periodID"`
	EvaluationID  uuid.UUID       `json:"evaluationID"`
	TemplateKind  string          `json:"templateKind"`
	Verdict       Verdict         `json:"verdict"`
	Trigger       string          `json:"trigger"` // "scheduled" | "manual" | "resolve"
	CapturedAt    time.Time       `json:"capturedAt"`
	Evidence      json.RawMessage `json:"evidence,omitempty"`
	RuleRevision  string          `json:"ruleRevision,omitempty"`
	PIT           time.Time       `json:"pit,omitzero"`
	StartedAt     time.Time       `json:"startedAt,omitzero"`
	Error         string          `json:"error,omitempty"`
	// FailedStage is where a failed evaluation stopped: read, evaluate or commit.
	FailedStage string `json:"failedStage,omitempty"`
	// TransitionCount is how many alert transitions the evaluation made. The
	// rule's timeline lists the first 50 at most; the rule's alerts hold
	// them all.
	TransitionCount int `json:"transitionCount"`
	// OccurrencesUnchanged counts the failures that reported what their
	// alert's last occurrence did: nothing moved, so no occurrence and no
	// event were recorded for them.
	OccurrencesUnchanged int `json:"occurrencesUnchanged,omitempty"`
	// Actor is who asked for the evaluation; nil on a scheduled one.
	Actor *Actor `json:"actor,omitempty"`
	// ChangesDeferred counts the resolutions and occurrences past what one
	// evaluation writes, left to the next evaluations.
	ChangesDeferred int `json:"changesDeferred,omitempty"`
	// Notable is true when the evaluation changed the verdict, or opened,
	// reopened or resolved an alert: the capture a rule's changes view keeps.
	Notable bool `json:"notable"`
}
