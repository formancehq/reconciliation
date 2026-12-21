package ledgerstate

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/controlstate"
)

func ledgerErr(t *testing.T, code codes.Code, reason, msg string) error {
	t.Helper()
	return ledgerErrMeta(t, code, reason, msg, nil)
}

func ledgerErrMeta(t *testing.T, code codes.Code, reason, msg string, md map[string]string) error {
	t.Helper()
	st := status.New(code, msg)
	if reason != "" {
		var err error
		st, err = st.WithDetails(&errdetails.ErrorInfo{Domain: "ledger", Reason: reason, Metadata: md})
		if err != nil {
			t.Fatal(err)
		}
	}
	return fmt.Errorf("apply: %w", st.Err())
}

func TestMapErrorClassifiesEveryKind(t *testing.T) {
	for _, tc := range []struct {
		code   codes.Code
		reason string
		msg    string
		want   error
	}{
		{codes.AlreadyExists, "TRANSACTION_REFERENCE_CONFLICT", "reference exists", controlstate.ErrConflict},
		{codes.FailedPrecondition, "INSUFFICIENT_FUNDS", "", controlstate.ErrConflict},
		{codes.FailedPrecondition, "INSUFFICIENT_FUNDS", "numscript insufficient funds: amount=\"5\"", controlstate.ErrConflict},
		// The message is never read: a Numscript error that says
		// "insufficient" without the reason is not a conflict.
		{codes.FailedPrecondition, "NUMSCRIPT_EXECUTION_ERROR", "insufficient funds on @x", controlstate.ErrRejected},
		{codes.AlreadyExists, "IDEMPOTENCY_KEY_CONFLICT", "", controlstate.ErrKeyReused},
		{codes.Unavailable, "MAINTENANCE_MODE", "", controlstate.ErrUnavailable},
		{codes.Unavailable, "STALE_PROPOSAL", "", controlstate.ErrUnavailable},
		// A balance the preload missed, as after a node starts: a retry
		// preloads it again (ledger main f75d690cf,
		// internal/domain/errors.go:1383-1401).
		{codes.Unavailable, "BALANCE_NOT_PRELOADED", "balance not preloaded", controlstate.ErrUnavailable},
		// The Ledger sends every reason of its unavailable kind with the code
		// Unavailable (internal/adapter/grpcerr/errors.go:115-116): one this
		// list does not know yet is retried, not refused for good.
		{codes.Unavailable, "A_REASON_ADDED_LATER", "", controlstate.ErrUnavailable},
		{codes.Unavailable, "", "connection reset", controlstate.ErrUnavailable},
		{codes.DeadlineExceeded, "", "", controlstate.ErrUnavailable},
		{codes.InvalidArgument, "METADATA_LIMIT_EXCEEDED", "", controlstate.ErrRejected},
		{codes.FailedPrecondition, "ACCOUNT_NOT_MATCHING_TYPE", "", controlstate.ErrRejected},
		{codes.FailedPrecondition, "NUMSCRIPT_EXECUTION_ERROR", "division by zero", controlstate.ErrRejected},
		{codes.NotFound, "LEDGER_NOT_FOUND", "", controlstate.ErrRejected},
		{codes.PermissionDenied, "", "missing required scope", controlstate.ErrRejected},
		// No reason is never a conflict: the protocol gate refuses that way.
		{codes.FailedPrecondition, "", "incompatible Ledger gRPC protocol", controlstate.ErrRejected},
		{codes.AlreadyExists, "", "exists", controlstate.ErrRejected},
		{codes.AlreadyExists, "", "idempotency key already used", controlstate.ErrRejected},
		// A transport failure with no reason may have landed: retry with the
		// same key (a landed batch replays), never "rejected".
		{codes.Internal, "", "stream reset", controlstate.ErrUnavailable},
		{codes.Unknown, "", "", controlstate.ErrUnavailable},
		{codes.Internal, "SOME_REASON", "", controlstate.ErrRejected},
	} {
		got := mapError(ledgerErr(t, tc.code, tc.reason, tc.msg))
		assert.ErrorIs(t, got, tc.want, "%s %s", tc.code, tc.reason)
	}
	// A guard or a hold that found another balance: a negative save, read
	// from the ErrorInfo metadata, never from the message.
	for _, tc := range []struct {
		md   map[string]string
		want error
	}{
		{map[string]string{"amount": "-1"}, controlstate.ErrConflict},
		{map[string]string{"amount": "-12"}, controlstate.ErrConflict},
		{map[string]string{"amount": "5"}, controlstate.ErrRejected},
		{nil, controlstate.ErrRejected},
	} {
		got := mapError(ledgerErrMeta(t, codes.FailedPrecondition, "NUMSCRIPT_EXECUTION_ERROR", "numscript negative amount", tc.md))
		assert.ErrorIs(t, got, tc.want, "%v", tc.md)
	}
	got := mapError(ledgerErrMeta(t, codes.FailedPrecondition, "INVALID_SCRIPT", "", map[string]string{"amount": "-1"}))
	assert.ErrorIs(t, got, controlstate.ErrRejected, "a negative amount under another reason")

	plain := errors.New("not grpc")
	assert.Equal(t, plain, mapError(plain))
}

func TestMapReadErrorMarksTransientOnly(t *testing.T) {
	assert.ErrorIs(t, mapReadError(fmt.Errorf("list: %w", ledgerErr(t, codes.Unavailable, "", ""))), controlstate.ErrUnavailable)
	notFound := ledgerErr(t, codes.NotFound, "LEDGER_NOT_FOUND", "")
	assert.NotErrorIs(t, mapReadError(notFound), controlstate.ErrUnavailable)
	assert.NoError(t, mapReadError(nil))
}

// A read fails on the transport as a commit does: Internal or Unknown with no
// reason is a stream reset, not the Ledger's own error (that one carries its
// ErrorInfo, grpcerr/errors.go:24 on ledger main f75d690cf). A read classifies
// it as a commit does, so the API answers 503 for both, never 500 for one.
func TestMapReadErrorClassifiesTheTransportAsACommitDoes(t *testing.T) {
	for _, tc := range []struct {
		code   codes.Code
		reason string
		want   bool
	}{
		{codes.Internal, "", true},
		{codes.Unknown, "", true},
		{codes.Internal, "SOME_REASON", false},
		{codes.InvalidArgument, "", false},
	} {
		err := ledgerErr(t, tc.code, tc.reason, "stream reset")
		read := errors.Is(mapReadError(fmt.Errorf("load: %w", err)), controlstate.ErrUnavailable)
		commit := errors.Is(mapError(err), controlstate.ErrUnavailable)
		assert.Equal(t, tc.want, read, "read %s %q", tc.code, tc.reason)
		assert.Equal(t, commit, read, "a read and a commit classify %s %q alike", tc.code, tc.reason)
	}
}

// TestMapCursorErrorBlamesOnlyTheCallersCursor: a refused read with the
// caller's cursor is a bad cursor (400); without one, or for another code, the
// error stays as the read mapped it.
func TestMapCursorErrorBlamesOnlyTheCallersCursor(t *testing.T) {
	refused := ledgerErr(t, codes.InvalidArgument, "", "bad cursor")
	assert.ErrorIs(t, mapCursorError("abc", refused), controlstate.ErrInvalid)
	assert.NotErrorIs(t, mapCursorError("", refused), controlstate.ErrInvalid, "the adapter's own filters, not the caller's")
	other := ledgerErr(t, codes.Internal, "", "boom")
	assert.Same(t, other, mapCursorError("abc", other))
	plain := errors.New("not a status")
	assert.Same(t, plain, mapCursorError("abc", plain))
}
