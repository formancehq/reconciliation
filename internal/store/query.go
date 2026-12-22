package store

import "encoding/json"

// Page asks for one page of a list: what to keep, how many items, and where to
// resume. The cursor of the API is this value, encoded: a client only sends it
// back.
type Page[F any] struct {
	// List names the list the page belongs to: a cursor reads no other list.
	List string `json:"list,omitempty"`
	// PageSize is the default size when zero.
	PageSize uint64 `json:"pageSize"`
	Filters  F      `json:"filters"`
	// Continue is where a list read on the Ledger resumes: the Ledger's own
	// cursor, empty at the start of Phase. Phase numbers the successive reads
	// one list is made of, such as one status after another.
	Continue string `json:"continue,omitempty"`
	Phase    int    `json:"phase,omitempty"`
	// Offset is where the rules list resumes: it is read whole, then cut.
	Offset uint64 `json:"offset,omitempty"`
}

// Expression is the filter of the rules and alerts lists: the `query` of the
// API, as sent. Empty keeps everything.
type Expression = json.RawMessage

// AlertEventsFilters narrow an alert's events. Changes hides the
// occurrences: it keeps the transitions only.
type AlertEventsFilters struct {
	Changes bool `json:"changes,omitempty"`
}

// CapturesFilters narrows a rule's capture history. Period is optional: empty
// lists every period of the rule.
type CapturesFilters struct {
	Period  string `json:"period,omitempty"`
	Verdict string `json:"verdict,omitempty"`
	// AfterTransactionID and BeforeTransactionID keep the captures recorded
	// strictly between these control-ledger transactions; zero leaves that
	// side open. OldestFirst lists them oldest first.
	AfterTransactionID  uint64 `json:"afterTransactionID,omitempty"`
	BeforeTransactionID uint64 `json:"beforeTransactionID,omitempty"`
	OldestFirst         bool   `json:"oldestFirst,omitempty"`
}
