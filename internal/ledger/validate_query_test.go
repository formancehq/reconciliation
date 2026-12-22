package ledger

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// listAccountsError answers every ListAccounts with one gRPC status, and
// the ErrorInfo reason of the Ledger's domain when reason is set.
type listAccountsError struct {
	servicepb.UnimplementedBucketServiceServer
	code   codes.Code
	reason string
}

func (s listAccountsError) ListAccounts(*servicepb.ListAccountsRequest, grpc.ServerStreamingServer[commonpb.Account]) error {
	st := status.New(s.code, "from the ledger")
	if s.reason != "" {
		var err error
		if st, err = st.WithDetails(&errdetails.ErrorInfo{Domain: ErrorDomain, Reason: s.reason}); err != nil {
			return err
		}
	}
	return st.Err()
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

// countingReads counts the reads that reach the Ledger.
type countingReads struct {
	servicepb.UnimplementedBucketServiceServer
	reads atomic.Int32
}

func (s *countingReads) ListAccounts(*servicepb.ListAccountsRequest, grpc.ServerStreamingServer[commonpb.Account]) error {
	s.reads.Add(1)
	return nil
}

func (s *countingReads) AggregateVolumes(context.Context, *servicepb.AggregateVolumesRequest) (*commonpb.AggregateResult, error) {
	s.reads.Add(1)
	return &commonpb.AggregateResult{}, nil
}

// A query that sums the whole ledger, whose balances sum to zero in double
// entry, or matches no account at all gives a rule that passes without checking
// anything. Every read refuses it before it reaches the Ledger: a rule that
// holds one fails its evaluation instead of passing. A read account by account
// takes the whole ledger, since it checks each account alone.
func TestAQueryThatChecksNothingNeverReachesTheLedger(t *testing.T) {
	t.Parallel()

	srv := &countingReads{}
	reader := NewReader(dialBufconn(t, srv))
	for _, q := range []string{
		`{}`,
		`{"$and":[]}`,
		`{"$not":{"$or":[]}}`,
		`{"$match":{"address":""}}`,
		`{"$match":{"address":"treasury:"}}`,
		`{"$and":[{"$match":{"address":"bank:*"}},{"$match":{"address":"psp:*"}}]}`,
		`{"$match":{"address":"treasury:*"},"$match":{"address":"bank:*"}}`,
	} {
		query := json.RawMessage(q)
		require.ErrorIs(t, reader.ValidateQuery(t.Context(), "books", query), ErrQueryUnsupported, q)
		_, err := reader.AggregateBalance(t.Context(), "books", query)
		require.Error(t, err, q)
		_, err = reader.ListAccounts(t.Context(), "books", query, 10)
		require.Error(t, err, q)
		require.ErrorIs(t, reader.ValidateHoldingsQuery(t.Context(), "books", query, "EUR/2"), ErrQueryUnsupported, q)
		_, err = reader.ListHoldings(t.Context(), "books", query, "EUR/2", 10)
		require.Error(t, err, q)
	}
	all := json.RawMessage(`{"$match":{"address":"*"}}`)
	require.ErrorIs(t, reader.ValidateQuery(t.Context(), "books", all), ErrQueryUnsupported)
	_, err := reader.AggregateBalance(t.Context(), "books", all)
	require.ErrorIs(t, err, schema.ErrMatchesAll)
	require.Zero(t, srv.reads.Load())

	require.NoError(t, reader.ValidateHoldingsQuery(t.Context(), "books", all, "EUR/2"))
	_, err = reader.ListHoldings(t.Context(), "books", all, "EUR/2", 10)
	require.NoError(t, err)
	require.Equal(t, int32(2), srv.reads.Load())
}

// ValidateQuery blames the query only for the reasons the Ledger gives a
// query it cannot plan, never for a gRPC code alone (AGENTS.md, invariant 3).
// A refusal that is not the query's, such as the protocol gate, which sends
// no reason, is returned as it is: the API answers 500, not 400.
func TestValidateQueryClassifiesByReason(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		code   codes.Code
		reason string
		want   error
	}{
		{"a metadata key with no index", codes.FailedPrecondition, "INDEX_NOT_FOUND", ErrQueryIndex},
		{"a condition the target refuses", codes.InvalidArgument, "FILTER_COMPILATION_ERROR", ErrQueryIndex},
		{"a ledger that does not exist", codes.NotFound, "LEDGER_NOT_FOUND", ErrLedgerNotFound},
		{"a deleted ledger", codes.FailedPrecondition, "LEDGER_DELETED", ErrLedgerNotFound},
		{"the protocol gate, with no reason", codes.FailedPrecondition, "", nil},
		{"a request the Ledger finds invalid", codes.InvalidArgument, "VALIDATION", nil},
		// What the Ledger answers an account read on a missing ledger.
		{"a bare not-found", codes.NotFound, "", ErrLedgerNotFound},
		{"a not-found with another reason", codes.NotFound, "ACCOUNT_NOT_FOUND", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader := NewReader(dialBufconn(t, listAccountsError{code: tc.code, reason: tc.reason}))
			err := reader.ValidateQuery(t.Context(), "books", []byte(`{"$match":{"metadata[desk]":"ops"}}`))
			require.Error(t, err)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				return
			}
			for _, caller := range []error{ErrQueryIndex, ErrQueryUnsupported, ErrLedgerNotFound, ErrLedgerUnavailable} {
				require.NotErrorIs(t, err, caller, "a refusal that is not the caller's mistake")
			}
		})
	}
}
