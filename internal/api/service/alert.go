package service

import (
	"time"
)

// AckAlertRequest is the body of POST /alerts/{id}/ack.
type AckAlertRequest struct {
	By   string `json:"by"`
	Note string `json:"note,omitempty"`
}

// ResolveAlertRequest is the body of POST /alerts/{id}/resolve. When
// TransactionRefs is non-empty the resolution kind is `fixed_by_booking`;
// otherwise the caller is recording a system-attributed auto-resolution. The
// `accepted_by_business` path is a separate endpoint (AcceptAlert).
type ResolveAlertRequest struct {
	By   string `json:"by"`
	Note string `json:"note,omitempty"`
	// TransactionRefs cite the bookings that fixed the gap: objects
	// {ledger, transactionID | reference}. The prototype store also takes
	// plain strings and keeps them unchecked.
	TransactionRefs TransactionRefs `json:"transactionRefs,omitempty"`
}

// AcceptAlertRequest is the body of POST /alerts/{id}/accept. The note field
// is required by spec — see PRD §6.4 (Resolution model).
//
// ExpiresAt is required on a continuous rule (90 days at most) and refused on
// a periodic one, whose acceptance ends with the period. Mode is "exact"
// (default: the acceptance holds for the gap accepted only) or "up_to" (it
// holds while the gap stays on the same side and within a ceiling). Limit
// (a signed integer in minor units) or MarginBps (basis points on the gap
// accepted) set that ceiling, and imply up_to.
type AcceptAlertRequest struct {
	By        string     `json:"by"`
	Note      string     `json:"note"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Mode      string     `json:"mode,omitempty"`
	Limit     string     `json:"limit,omitempty"`
	MarginBps int64      `json:"marginBps,omitempty"`
}

// SnoozeAlertRequest is the body of POST /alerts/{id}/snooze. `until` is the
// instant the mute lifts; it must be in the future. The alert stays OPEN and
// keeps counting against period-green — only its notifications are silenced.
type SnoozeAlertRequest struct {
	By    string    `json:"by"`
	Until time.Time `json:"until"`
	Note  string    `json:"note,omitempty"`
}

// UnsnoozeAlertRequest is the body of POST /alerts/{id}/unsnooze. `by`
// attributes the action in the append-only log.
type UnsnoozeAlertRequest struct {
	By string `json:"by"`
}
