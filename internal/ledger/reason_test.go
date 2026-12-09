package ledger

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

func withReason(t *testing.T, code codes.Code, msg, domain, reason string) error {
	t.Helper()
	st, err := status.New(code, msg).WithDetails(&errdetails.ErrorInfo{Domain: domain, Reason: reason})
	require.NoError(t, err)

	return st.Err()
}

// A refusal is classified by its ErrorInfo reason, in its domain, never by
// its message (AGENTS.md, invariant 3).
func TestErrorReason(t *testing.T) {
	missing := withReason(t, codes.Unauthenticated, "missing signature", SigningErrorDomain, ReasonMissingSignature)

	assert.Equal(t, ReasonMissingSignature, ErrorReason(missing, SigningErrorDomain))
	assert.Equal(t, ReasonMissingSignature, ErrorReason(fmt.Errorf("register: %w", missing), SigningErrorDomain), "a wrapped error keeps its reason")
	assert.Empty(t, ErrorReason(missing, ErrorDomain), "a reason counts in its own domain only")
	assert.Empty(t, ErrorReason(status.Error(codes.Unauthenticated, "missing signature"), SigningErrorDomain), "the message is not a reason")
	assert.Empty(t, ErrorReason(errors.New("missing signature"), SigningErrorDomain))
	assert.Empty(t, ErrorReason(nil, ErrorDomain))
}

type listTransactionsServer struct {
	servicepb.UnimplementedBucketServiceServer
	err error
}

func (s listTransactionsServer) ListTransactions(*servicepb.ListTransactionsRequest, grpc.ServerStreamingServer[commonpb.Transaction]) error {
	return s.err
}

// The lookup by reference reads the missing index from the reason: the
// Ledger's message is not a contract.
func TestGetTransactionByReferenceReadsTheReason(t *testing.T) {
	ctx := t.Context()

	byReason := dialBufconn(t, listTransactionsServer{err: withReason(t, codes.FailedPrecondition, "precondition failed", ErrorDomain, ReasonIndexNotFound)})
	_, err := byReason.GetTransactionByReference(ctx, "l", "ref")
	require.ErrorIs(t, err, ErrNoReferenceIndex)

	byText := dialBufconn(t, listTransactionsServer{err: status.Error(codes.FailedPrecondition, "index not found")})
	_, err = byText.GetTransactionByReference(ctx, "l", "ref")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNoReferenceIndex, "a message without the reason is not the missing index")

	notFound := dialBufconn(t, listTransactionsServer{err: status.Error(codes.NotFound, "ledger not found")})
	_, err = notFound.GetTransactionByReference(ctx, "l", "ref")
	require.ErrorIs(t, err, ErrTransactionNotFound)
}
