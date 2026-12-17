package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// AlertStatus is the lifecycle state of an Alert. An alert is the stable
// entity identified by (rule_id, fingerprint, period_id) and stays at the same
// id for its period's lifetime — re-opens within the period are status
// transitions in place, not new rows. The audit trail of every transition
// lives in AlertEvent.
type AlertStatus string

const (
	AlertOpen         AlertStatus = "OPEN"
	AlertAcknowledged AlertStatus = "ACKNOWLEDGED"
	AlertResolved     AlertStatus = "RESOLVED"
)

// ResolutionKind says how an alert closed.
type ResolutionKind string

const (
	// ResolutionAuto is set when the next evaluation passes against the same
	// fingerprint and the system closes the alert with no operator action.
	ResolutionAuto ResolutionKind = "auto"
	// ResolutionFixedByBooking is set when an operator marks an alert
	// resolved after posting corrective transactions. TransactionRefs is
	// optional but encouraged for audit replay.
	ResolutionFixedByBooking ResolutionKind = "fixed_by_booking"
	// ResolutionAcceptedByBusiness is set when an operator formally
	// acknowledges the discrepancy as acceptable. Note is required;
	// EvidenceSnapshot freezes the breaking evidence at decision time;
	// ExpiresAt optionally re-raises the alert if it's still failing
	// after the acceptance window.
	//
	// The literal matches the OpenAPI enum and the user-facing docs, which
	// use the same "accepted_by_business" form to mirror the
	// "fixed_by_booking" naming pattern.
	ResolutionAcceptedByBusiness ResolutionKind = "accepted_by_business"
	// ResolutionNotReported closes an alert the evaluation no longer reports,
	// for example after a rule change renamed its sources: the gap did not
	// pass, it left the result.
	ResolutionNotReported ResolutionKind = "not_reported"
	// ResolutionRuleDeleted closes an open or acknowledged alert of a deleted
	// rule: the deletion sweep resolves it, no evaluation or person does.
	ResolutionRuleDeleted ResolutionKind = "rule_deleted"
)

// ActorSource records how an actor identity was obtained, and therefore how far
// it can be trusted. It travels inside the signed transition metadata, so an
// auditor reading a control-ledger entry can tell a cryptographically-grounded actor
// apart from a free-text claim.
type ActorSource string

const (
	// ActorSourceToken means Subject is the verified subject of the caller's
	// authenticated access token — the authoritative actor, bound into the
	// signed write. Only reconciliation's own service identity is what the
	// ledger's CallerSnapshot records; this is what pins the *human*.
	ActorSourceToken ActorSource = "token"
	// ActorSourceAnonymous means the caller was not authenticated (auth
	// disabled), so no identity is recorded.
	ActorSourceAnonymous ActorSource = "anonymous"
)

// Actor is who performed a lifecycle transition, carrying its provenance so the
// signed record is self-describing (EN-1930, P1.2). When Source is
// ActorSourceToken, Subject is the authenticated principal and is authoritative;
// when it is ActorSourceAnonymous, Subject is empty. Requests carry no `by`
// (RFC 0022), so no actor is self-declared.
type Actor struct {
	Subject string      `json:"subject,omitempty"`
	Source  ActorSource `json:"source"`
}

// Ack captures who acknowledged an alert and when. The CURRENT ack lives on
// the alert's record; earlier acks (e.g. an alert acked, resolved, re-opened,
// acked again) are preserved as AlertEvent entries of type ack.
type Ack struct {
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Note  string    `json:"note,omitempty"`
	Actor *Actor    `json:"actor,omitempty"`
}

// Snooze is a time-boxed, operator-initiated mute of an alert's notifications.
// While Until is in the future the alert keeps failing, keeps its status, and
// keeps counting against period-green. Reconciliation records the snooze and
// publishes SNOOZED_ALERT / UNSNOOZED_ALERT; the consumer of the events holds
// the alert's notifications until Until. Unlike Ack, a snooze ends by itself
// at Until (it stays on the alert, with a past Until, until the next change).
// Every transition that closes the alert clears it, so a reopened alert is
// never muted by an earlier snooze.
type Snooze struct {
	Until time.Time `json:"until"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Note  string    `json:"note,omitempty"`
	Actor *Actor    `json:"actor,omitempty"`
}

// Resolution is the audit-trailed closure of an alert. Stored on the alert's
// record (the *current* resolution). Earlier resolutions across reopen cycles
// live as AlertEvent entries of type resolve or accept.
// Some fields apply to only certain kinds:
//   - TransactionRefs:  fixed_by_booking only
//   - EvidenceSnapshot: accepted only (frozen at decision time)
//   - ExpiresAt:        accepted only, optional
type Resolution struct {
	Kind             ResolutionKind  `json:"kind"`
	By               string          `json:"by"`
	At               time.Time       `json:"at"`
	Note             string          `json:"note,omitempty"`
	TransactionRefs  []string        `json:"transactionRefs,omitempty"`
	EvidenceSnapshot json.RawMessage `json:"evidenceSnapshot,omitempty"`
	ExpiresAt        *time.Time      `json:"expiresAt,omitempty"`
	Actor            *Actor          `json:"actor,omitempty"`
	// Acceptance window (accepted_by_business only): the gap accepted, the
	// mode (exact or up_to), the ceiling of an up_to acceptance and the
	// margin it was asked with. A later failure within them stays accepted.
	AcceptedAmount  string `json:"acceptedAmount,omitempty"`
	AcceptMode      string `json:"acceptMode,omitempty"`
	AcceptLimit     string `json:"acceptLimit,omitempty"`
	AcceptMarginBps int64  `json:"acceptMarginBps,omitempty"`
}

// Alert is the stable, dedup'd record of a failing fingerprint within a
// reconciliation period. Its control-ledger account,
// alert:rule:{rule}:per:{period}:fp:{fingerprint}, guarantees one alert per
// triple: concurrent failing evaluations of the same period update the same
// alert under its version, and re-opens within the period transition status
// back to OPEN in place. The same fingerprint failing in a
// new period is a separate alert (see PeriodID / models.PeriodType).
//
// OccurrenceCount is the count of FAIL events on this alert across reopen
// cycles within its period (for a rule with periodType continuous, that is the lifetime
// count). For finer per-episode counts, query AlertEvent.
// AlertCounts is a rule's live alert tally, read from the rule's gauge on the
// control ledger rather than by listing alerts: each open, acknowledged or
// accepted alert holds one status unit drawn from it. A resolved alert holds
// none, so it is in no figure.
type AlertCounts struct {
	Open         int64 `json:"open"`
	Acknowledged int64 `json:"acknowledged"`
	Accepted     int64 `json:"accepted"`
}

// AlertCap is what an alert.cap meta-alert reports: the alert writes the last
// capped evaluation planned, their size, and the bound of each.
type AlertCap struct {
	PlannedTransitions int64 `json:"plannedTransitions"`
	MaxTransitions     int64 `json:"maxTransitions"`
	PlannedBytes       int64 `json:"plannedBytes"`
	MaxBytes           int64 `json:"maxBytes"`
}

type Alert struct {
	ID          uuid.UUID `json:"id"`
	RuleID      uuid.UUID `json:"ruleID"`
	Fingerprint string    `json:"fingerprint"`
	// PeriodID scopes the alert to a reconciliation period (e.g. "2026-03",
	// or "continuous" for a live-monitoring rule). The dedup identity is
	// (rule_id, fingerprint, period_id): a new period opens a fresh case
	// rather than reopening a prior period's. See models.PeriodType.PeriodID.
	PeriodID         string          `json:"periodID"`
	Status           AlertStatus     `json:"status"`
	Severity         Severity        `json:"severity"`
	FirstSeenAt      time.Time       `json:"firstSeenAt"`
	LastSeenAt       time.Time       `json:"lastSeenAt"`
	OccurrenceCount  int64           `json:"occurrenceCount"`
	LastEvaluationID uuid.UUID       `json:"lastEvaluationID"`
	Evidence         json.RawMessage `json:"evidence,omitempty"`
	// Cap is set on an alert.cap meta-alert only.
	Cap        *AlertCap         `json:"cap,omitempty"`
	Ack        *Ack              `json:"ack,omitempty"`
	Resolution *Resolution       `json:"resolution,omitempty"`
	Snooze     *Snooze           `json:"snooze,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	CreatedAt  time.Time         `json:"createdAt"`
	UpdatedAt  time.Time         `json:"updatedAt"`
	// StateVersion is the alert's version on the control ledger (its V
	// balance, RFC 0022), which an occurrence does not change; the API serves
	// it as the ETag. Zero on a store that has no versions.
	StateVersion uint64 `json:"-"`
}

// AlertEventType discriminates the trigger of an event. Reopen is not a
// distinct type: a fail event that takes the alert from RESOLVED to OPEN is one
// (IsReopen).
type AlertEventType string

const (
	// AlertEventFail is recorded for every failing evaluation against the alert.
	AlertEventFail AlertEventType = "fail"
	// AlertEventPass is recorded when an evaluation passes and the alert
	// auto-resolves. One pass event per resolved alert per evaluation.
	AlertEventPass AlertEventType = "pass"
	// AlertEventAck is a manual transition to ACKNOWLEDGED.
	AlertEventAck AlertEventType = "ack"
	// AlertEventResolve is a manual transition with kind=fixed_by_booking.
	AlertEventResolve AlertEventType = "resolve"
	// AlertEventAccept is a manual transition with kind=accepted_by_business.
	AlertEventAccept AlertEventType = "accept"
	// AlertEventSnooze records an operator muting the alert's notifications
	// until a future instant. Status-neutral: prev_status == new_status.
	AlertEventSnooze AlertEventType = "snooze"
	// AlertEventUnsnooze records an operator (or the auto-expiry sweep) lifting
	// a snooze early. Status-neutral: prev_status == new_status.
	AlertEventUnsnooze AlertEventType = "unsnooze"
)

// AlertEvent is one entry of the alert's history. Together with the alert's
// current state, the history is the complete picture of its lifecycle,
// including every prior resolution across reopen cycles.
//
// Each event is read back from the control-ledger transaction that recorded
// the transition, so the history is append-only and covered by the ledger's
// audit chain: nothing rewrites it.
type AlertEvent struct {
	ID           uuid.UUID       `json:"id"`
	AlertID      uuid.UUID       `json:"alertID"`
	EvaluationID *uuid.UUID      `json:"evaluationID,omitempty"`
	Type         AlertEventType  `json:"type"`
	PrevStatus   *AlertStatus    `json:"prevStatus,omitempty"`
	NewStatus    AlertStatus     `json:"newStatus"`
	Payload      json.RawMessage `json:"payload,omitempty"`
	// Notify says whether the transition is published to the message bus. The
	// control-ledger reader sets it true on every event: the relay publishes
	// every recorded transition, and none is suppressed.
	Notify    bool      `json:"notify"`
	At        time.Time `json:"at"`
	CreatedAt time.Time `json:"createdAt"`
	// TransactionID is the control-ledger transaction id of the write that
	// recorded this event — the identifier of the exact ledger write behind the
	// transition. That write is covered by the ledger's signed audit chain (every
	// control-ledger write is audited), so an auditor with the ledger can locate
	// and verify it; note this is the transaction id, NOT the bucket-wide audit
	// sequence that indexes the Ledger audit API. Projection-only: set by the
	// ledger-backed reader, never persisted.
	TransactionID *uint64 `json:"transactionID,omitempty"`
}

// IsReopen reports whether this fail event opened a resolved or accepted alert
// again. An accepted alert reads as RESOLVED, so the previous status alone does
// not tell: a failure its acceptance covers leaves it RESOLVED, and is an
// occurrence.
func (e *AlertEvent) IsReopen() bool {
	return e.Type == AlertEventFail && e.PrevStatus != nil && *e.PrevStatus == AlertResolved && e.NewStatus == AlertOpen
}
