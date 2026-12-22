package ledger

import (
	"errors"
	"fmt"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PublicError returns err with a message that a caller, an alert and an event
// may show. The text of a gRPC error names internal addresses, certificates
// and proxies: a sentence for its code replaces it, unless the Ledger states
// a reason, whose message is written for the caller. What the error's callers
// added around it stays, such as the ledger that was read. The returned error
// wraps err, which is what the logs need.
func PublicError(err error) error {
	st, ok := errors.AsType[interface {
		error
		GRPCStatus() *status.Status
	}](err)
	if !ok {
		return err
	}
	text := publicText(st.GRPCStatus())
	if msg := err.Error(); strings.Contains(msg, st.Error()) {
		text = strings.Replace(msg, st.Error(), text, 1)
	}
	return &publicError{text: text, cause: err}
}

func publicText(st *status.Status) string {
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetReason() != "" {
			return st.Message()
		}
	}
	switch st.Code() {
	case codes.Unavailable:
		return "the Ledger is unavailable"
	case codes.DeadlineExceeded:
		return "the Ledger did not answer in time"
	case codes.Canceled:
		return "the read was interrupted"
	case codes.Unauthenticated, codes.PermissionDenied:
		return "the Ledger refused the access of Reconciliation"
	case codes.NotFound:
		return "the ledger does not exist"
	default:
		return fmt.Sprintf("the Ledger answered an error (%s)", st.Code())
	}
}

type publicError struct {
	text  string
	cause error
}

func (e *publicError) Error() string { return e.text }
func (e *publicError) Unwrap() error { return e.cause }
