package ledger

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// pagedAccounts serves one account per page and keeps the filter it was asked.
type pagedAccounts struct {
	servicepb.UnimplementedBucketServiceServer
	accounts []*commonpb.Account
	filter   *commonpb.QueryFilter
}

func (s *pagedAccounts) ListAccounts(req *servicepb.ListAccountsRequest, stream grpc.ServerStreamingServer[commonpb.Account]) error {
	s.filter = req.GetOptions().GetFilter()
	i := len(req.GetOptions().GetCursor())
	if i+1 < len(s.accounts) {
		stream.SetTrailer(metadata.Pairs(nextCursorTrailerKey, "xxxxxxxx"[:i+1]))
	}
	return stream.Send(s.accounts[i])
}

func TestListHoldings(t *testing.T) {
	t.Parallel()
	volume := func(asset, color, in, out string) *commonpb.AccountVolume {
		return &commonpb.AccountVolume{Asset: asset, Color: color, Volumes: &commonpb.VolumesWithBalance{Input: bigUint(t, in), Output: bigUint(t, out)}}
	}
	query := json.RawMessage(`{"$and":[{"$match":{"address":"batch:*"}},{"$match":{"metadata[status]":"completed"}}]}`)
	huge := "123456789012345678901234567890123456789012345678901234567890"

	srv := &pagedAccounts{accounts: []*commonpb.Account{
		{Address: "batch:a", Volumes: []*commonpb.AccountVolume{volume("EUR/2", "", "100", "40"), volume("EUR/2", "red", huge, "0"), volume("EUR/3", "", "7", "0")},
			Metadata: map[string]*commonpb.MetadataValue{"reportedAmount": {Type: &commonpb.MetadataValue_IntValue{IntValue: 100}}}},
		{Address: "batch:b", Volumes: []*commonpb.AccountVolume{volume("EUR/2", "", "10", "35")}},
	}}
	reader := NewReader(dialBufconn(t, srv))

	got, err := reader.ListHoldings(t.Context(), "books", query, "EUR/2", 2)
	require.NoError(t, err)
	requireHoldingsFilter(t, srv.filter, query)
	require.Len(t, got.Accounts, 2, "every page is read")
	require.Equal(t, "123456789012345678901234567890123456789012345678901234567990", got.Accounts[0].Input.String(), "summed across colors, exactly")
	require.Equal(t, "40", got.Accounts[0].Output.String())
	require.Equal(t, map[string]string{"reportedAmount": "100"}, got.Accounts[0].Metadata)
	require.Equal(t, "35", got.Accounts[1].Output.String())

	_, err = reader.ListHoldings(t.Context(), "books", query, "EUR/2", 1)
	require.ErrorContains(t, err, "matched more than 1 accounts", "over the budget is an error, never a shorter list")

}

// An account that matched and whose volume does not read stops the read: as a
// zero, it would pass the check.
func TestListHoldingsNeverReadsAZeroInstead(t *testing.T) {
	t.Parallel()
	for name, volumes := range map[string][]*commonpb.AccountVolume{
		"no volume":          nil,
		"another asset only": {{Asset: "EUR/3", Volumes: &commonpb.VolumesWithBalance{Input: bigUint(t, "1")}}},
		"an empty cell":      {{Asset: "EUR/2"}},
		"a malformed input":  {{Asset: "EUR/2", Volumes: &commonpb.VolumesWithBalance{Input: &commonpb.BigUint{Magnitude: []byte{0, 1}}}}},
		"a malformed output": {{Asset: "EUR/2", Volumes: &commonpb.VolumesWithBalance{Output: &commonpb.BigUint{Magnitude: []byte{0, 1}}}}},
	} {
		reader := NewReader(dialBufconn(t, &pagedAccounts{accounts: []*commonpb.Account{{Address: "batch:a", Volumes: volumes}}}))
		_, err := reader.ListHoldings(t.Context(), "books", json.RawMessage(`{"$match":{"address":"batch:*"}}`), "EUR/2", 10)
		require.ErrorContains(t, err, "account 1 of the list", name)
		require.NotContains(t, err.Error(), "batch:a", "%s: the error ends up in an alert, which names no account", name)
	}
}

// The create-time probe asks for has asset too: a ledger that cannot answer
// it would accept the rule, then fail each of its evaluations.
func TestValidateHoldingsQueryProbesTheHoldings(t *testing.T) {
	t.Parallel()
	srv := &pagedAccounts{accounts: []*commonpb.Account{{Address: "batch:a"}}}
	query := json.RawMessage(`{"$match":{"address":"batch:*"}}`)
	require.NoError(t, NewReader(dialBufconn(t, srv)).ValidateHoldingsQuery(t.Context(), "books", query, "EUR/2"))
	requireHoldingsFilter(t, srv.filter, query)

	noIndex := listAccountsError{code: codes.FailedPrecondition, reason: "INDEX_NOT_FOUND"}
	require.ErrorIs(t, NewReader(dialBufconn(t, noIndex)).ValidateHoldingsQuery(t.Context(), "books", query, "EUR/2"), ErrQueryIndex)
}

// requireHoldingsFilter checks that a read sent the rule's query and has asset
// EUR/2, which the query dialect of a rule does not offer.
func requireHoldingsFilter(t *testing.T, sent *commonpb.QueryFilter, query json.RawMessage) {
	t.Helper()
	terms := sent.GetAnd().GetFilters()
	require.Len(t, terms, 2, "the query and has asset")
	translated, err := schema.TranslateQuery(query, dataLedgerLeaf)
	require.NoError(t, err)
	require.True(t, proto.Equal(translated, terms[0]), "the rule's query: %v", terms[0])
	require.Equal(t, "EUR", terms[1].GetAccountHasAsset().GetAssetBase())
	require.Equal(t, uint32(2), terms[1].GetAccountHasAsset().GetPrecision())
}
