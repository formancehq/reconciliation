package ledger

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// listAccountsError answers every ListAccounts with one gRPC status.
type listAccountsError struct {
	servicepb.UnimplementedBucketServiceServer
	code codes.Code
}

func (s listAccountsError) ListAccounts(*servicepb.ListAccountsRequest, grpc.ServerStreamingServer[commonpb.Account]) error {
	return status.Error(s.code, "from the ledger")
}

// A rule or a preview on a data ledger that does not exist is the caller's
// mistake: ValidateQuery names it, so the API answers 400, not 500.
func TestValidateQueryOnAMissingLedger(t *testing.T) {
	t.Parallel()

	reader := NewReader(dialBufconn(t, listAccountsError{code: codes.NotFound}))
	err := reader.ValidateQuery(t.Context(), "nope", []byte(`{"$match":{"address":"treasury:*"}}`))
	require.ErrorIs(t, err, ErrLedgerNotFound)
	require.Contains(t, err.Error(), `"nope"`)
}

// A Ledger that stays unavailable through the retries is not the caller's
// mistake: ValidateQuery says so, so the API answers 503, which can be retried.
func TestValidateQueryOnAnUnavailableLedger(t *testing.T) {
	t.Parallel()

	reader := NewReader(dialBufconn(t, listAccountsError{code: codes.Unavailable}))
	err := reader.ValidateQuery(t.Context(), "books", []byte(`{"$match":{"address":"treasury:*"}}`))
	require.ErrorIs(t, err, ErrLedgerUnavailable)
}
