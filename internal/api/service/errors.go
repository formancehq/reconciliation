package service

import "errors"

var (
	ErrValidation = errors.New("validation error")
	ErrInvalidID  = errors.New("invalid id")
	// ErrRuleDisabled refuses to evaluate a rule that is turned off, on
	// demand as on a schedule. RFC 0022 maps a forbidden state to 409.
	ErrRuleDisabled = errors.New("rule is disabled")
)
