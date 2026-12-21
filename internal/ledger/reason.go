package ledger

import (
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"
)

// ErrorInfo domains and reasons the client classifies Ledger refusals by. A
// refusal is classified by its reason, never by its message (AGENTS.md,
// invariant 3). Ledger main f919af17d: internal/adapter/grpc/errors.go
// (domain "ledger"), internal/adapter/grpcerr/signing.go:14-22 (domain
// "ledger.signing"), internal/domain/errors.go:349.
const (
	ErrorDomain        = "ledger"
	SigningErrorDomain = "ledger.signing"

	ReasonIndexNotFound = "INDEX_NOT_FOUND"
	// A query the Ledger cannot plan, and a ledger that is gone (Ledger main
	// f75d690cf, internal/domain/errors.go:319-320,363).
	ReasonFilterCompilation = "FILTER_COMPILATION_ERROR"
	ReasonLedgerNotFound    = "LEDGER_NOT_FOUND"
	ReasonLedgerDeleted     = "LEDGER_DELETED"
	ReasonMissingSignature  = "MISSING_SIGNATURE"
	// A reused idempotency key with another payload, and a transaction
	// reference another transaction holds (Ledger main f75d690cf,
	// internal/domain/errors.go:321-322).
	ReasonIdempotencyKeyConflict       = "IDEMPOTENCY_KEY_CONFLICT"
	ReasonTransactionReferenceConflict = "TRANSACTION_REFERENCE_CONFLICT"
	// A Numscript that failed on its own terms, a negative amount among them
	// (Ledger main d26078811, misc/proto/common.proto ErrorReason 71).
	ReasonNumscriptExecution = "NUMSCRIPT_EXECUTION_ERROR"
)

// ErrorReason returns the reason of the ErrorInfo a gRPC error carries in
// domain, or "" when it carries none. The error may be wrapped.
func ErrorReason(err error, domain string) string {
	st, ok := status.FromError(err)
	if !ok || err == nil {
		return ""
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetDomain() == domain {
			return info.GetReason()
		}
	}

	return ""
}

// ErrorMetadata returns the metadata of the ErrorInfo a gRPC error carries in
// domain, or nil when it carries none. The error may be wrapped.
func ErrorMetadata(err error, domain string) map[string]string {
	st, ok := status.FromError(err)
	if !ok || err == nil {
		return nil
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetDomain() == domain {
			return info.GetMetadata()
		}
	}

	return nil
}
