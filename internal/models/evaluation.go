package models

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
