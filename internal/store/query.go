package store

// Page asks for one page of a list: what to keep, how many items, and where to
// resume. The cursor of the API is this value, encoded: a client only sends it
// back.
type Page[F any] struct {
	// List names the list the page belongs to: a cursor reads no other list.
	List string `json:"list,omitempty"`
	// PageSize is the default size when zero.
	PageSize uint64 `json:"pageSize"`
	Filters  F      `json:"filters"`
	// Continue is where the list resumes: the Ledger's own cursor.
	Continue string `json:"continue,omitempty"`
}

// RulesFilters narrow the rules list: exact matches, an empty field keeps
// everything.
type RulesFilters struct {
	Enabled      string `json:"enabled,omitempty"`
	TemplateKind string `json:"templateKind,omitempty"`
}

// AlertsFilters narrow the alerts list: exact matches. An empty field keeps
// everything, but Status, whose default is the active view.
type AlertsFilters struct {
	Status      string `json:"status,omitempty"`
	Accepted    string `json:"accepted,omitempty"`
	RuleID      string `json:"ruleID,omitempty"`
	PeriodID    string `json:"periodID,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Severity    string `json:"severity,omitempty"`
}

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
