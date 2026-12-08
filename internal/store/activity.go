package store

import "time"

// RuleActivitiesFilters narrows a rule's timeline. The zero value lists it
// whole.
type RuleActivitiesFilters struct {
	// Changes hides the routine evaluations: it keeps the rule changes and
	// the evaluations whose verdict changed or that moved an alert other
	// than by a new occurrence.
	Changes bool `json:"changes,omitempty"`
	// Category keeps the rule changes ("rule") or the evaluations and the
	// alert transitions they made ("evaluation"); empty keeps both.
	Category string `json:"category,omitempty"`
	// Period and Verdict keep the evaluations of one period, with one
	// verdict; either one implies Category "evaluation".
	Period  string `json:"period,omitempty"`
	Verdict string `json:"verdict,omitempty"`
	// StartTime and EndTime keep what was recorded in [StartTime, EndTime);
	// a zero bound leaves that side open.
	StartTime time.Time `json:"startTime,omitzero"`
	EndTime   time.Time `json:"endTime,omitzero"`
}
