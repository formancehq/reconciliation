package service

import "errors"

var (
	ErrValidation = errors.New("validation error")
	ErrInvalidID  = errors.New("invalid id")
	// ErrRuleDisabled refuses to evaluate a rule that is turned off, on
	// demand as on a schedule. RFC 0022 maps a forbidden state to 409.
	ErrRuleDisabled = errors.New("rule is disabled")
	// ErrAlertStillFailing refuses a resolution on a continuous rule while
	// the evaluation run for it still finds the gap (409).
	ErrAlertStillFailing = errors.New("alert is still failing")
	// ErrResolutionNotChecked means the evaluation that checks a resolution
	// could not read or evaluate the sources (503): nothing was written.
	ErrResolutionNotChecked = errors.New("the resolution could not be checked")
)
