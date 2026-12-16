//go:build it

package ledger

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// TestIntegration_AccountDifferencesQuery proves the read the per-account
// design (docs/technical/account-differences.md) rests on. Each settlement
// batch has its own EPHEMERAL account, tagged completed in the request that
// books its bank transfer. One account query
//
//	address prefix  AND  metadata[status] == completed  AND  has asset EUR/2
//
// lists the completed batches that keep a difference.
//
//	go test -tags it -run TestIntegration_AccountDifferencesQuery ./internal/ledger/...
//
// It holds on both purge behaviours of the Ledger, like
// TestIntegration_OpenItemsQuery: a drained EPHEMERAL account keeps its
// metadata up to rc.6, and loses it with formancehq/ledger#2779 (EN-2036).
//
// What it checks on both:
//
//   - a read that starts after the booking returned sees the tag and the
//     balance at once, with no retry (the Ledger's default linearizable read);
//   - a batch that settles to zero in the tagging request never matches;
//   - a positive and a negative difference both match, one by one, while their
//     aggregate nets to zero;
//   - a batch that is not completed yet does not match;
//   - a difference written off later leaves the read at the next query, and a
//     query on its exact address returns no balance for it;
//   - a NORMAL batch account settled to zero keeps matching.
//
// What differs:
//
//   - a booking that reaches a batch after it settled to zero matches up to
//     rc.6, through the tag that was kept. With #2779 it does not match;
//   - a batch that touches zero between two transfers keeps its reported
//     amount up to rc.6, and loses it with #2779.
func TestIntegration_AccountDifferencesQuery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	client, err := NewClient(itAddr(), nil)
	require.NoError(t, err)

	defer func() { _ = client.Close() }()

	const (
		asset       = "EUR/2"
		statusKey   = "status"
		completed   = "completed"
		reportedKey = "reportedAmount"
	)
	ledgerName := "recon-it-differences-" + uuid.NewString()
	defer func() { _ = ledgertest.DeleteLedger(ctx, client, ledgerName) }()

	segments := map[string]*commonpb.SegmentType{
		"batch": {Constraint: &commonpb.SegmentType_Regex{Regex: `^[a-z0-9]+$`}},
	}
	require.NoError(t, ledgertest.CreateLedger(ctx, client, ledgerName,
		[]*commonpb.SetMetadataFieldTypeCommand{{
			TargetType: commonpb.TargetType_TARGET_TYPE_ACCOUNT,
			Key:        statusKey,
			Type:       commonpb.MetadataType_METADATA_TYPE_STRING,
		}},
		map[string]*commonpb.AccountType{
			"batch-ephemeral": {
				Name: "batch-ephemeral", Pattern: "batch:{batch}:incoming",
				Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_EPHEMERAL, SegmentTypes: segments,
			},
			"batch-normal": {
				Name: "batch-normal", Pattern: "normal:{batch}:incoming",
				Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_NORMAL, SegmentTypes: segments,
			},
		},
		commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	require.NoError(t, client.CreateIndex(ctx, ledgerName,
		&servicepb.CreateIndexRequest{Id: commonpb.AccountMetadataIndexID(statusKey)}))
	require.NoError(t, client.CreateIndex(ctx, ledgerName,
		&servicepb.CreateIndexRequest{Id: &commonpb.IndexID{Kind: &commonpb.IndexID_AccountBuiltin{
			AccountBuiltin: commonpb.AccountBuiltinIndex_ACCT_BUILTIN_INDEX_ASSET,
		}}}))

	filterOf := func(prefix string) *commonpb.QueryFilter {
		return schema.FilterAll(
			schema.FilterAddressPrefix(prefix),
			schema.FilterMetadataString(statusKey, completed),
			&commonpb.QueryFilter{Filter: &commonpb.QueryFilter_AccountHasAsset{
				AccountHasAsset: &commonpb.AccountHasAssetCondition{AssetBase: "EUR", Precision: 2},
			}},
		)
	}
	// list reads once, at once: it fails if the read lags the write.
	list := func(prefix string) map[string]string {
		t.Helper()
		_, balances := queryAccounts(ctx, t, client, ledgerName, filterOf(prefix), asset)
		require.False(t, t.Failed())
		return balances
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		queryAccounts(ctx, c, client, ledgerName, filterOf("batch:"), asset)
	}, 15*time.Second, 50*time.Millisecond, "the two indexes are ready")

	// report books the amount the network reported, then writes it on the
	// account as metadata.
	report := func(address string, amount uint64) {
		t.Helper()
		writeBalance(ctx, t, client, ledgerName, address, asset, amount)
		require.NoError(t, ledgertest.SaveAccountMetadataValues(ctx, client, ledgerName, address, map[string]*commonpb.MetadataValue{
			reportedKey: {Type: &commonpb.MetadataValue_IntValue{IntValue: int64(amount)}},
		}))
	}
	// complete books a bank transfer and the tag in one request. The transfer
	// may exceed what was reported, so it is forced.
	complete := func(address string, transferred uint64) {
		t.Helper()
		_, err := client.Apply(ctx,
			&servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
				Ledger: ledgerName,
				Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{
					CreateTransaction: &servicepb.CreateTransactionPayload{Force: true, Postings: []*commonpb.Posting{{
						Source: address, Destination: "bank", Amount: commonpb.NewUint256FromUint64(transferred), Asset: asset,
					}}},
				}},
			}}},
			ledgertest.AddMetadataRequest(ledgerName, address, map[string]*commonpb.MetadataValue{
				statusKey: {Type: &commonpb.MetadataValue_StringValue{StringValue: completed}},
			}))
		require.NoError(t, err, "complete %s", address)
	}
	settle := func(address string, reported, transferred uint64) {
		t.Helper()
		report(address, reported)
		complete(address, transferred)
	}

	const exact, under, over, waiting = "batch:exact:incoming", "batch:under:incoming", "batch:over:incoming", "batch:waiting:incoming"
	writeBalance(ctx, t, client, ledgerName, waiting, asset, 9000)
	settle(exact, 10000, 10000)
	settle(under, 10000, 7500)
	settle(over, 10000, 12500)

	require.Equal(t, map[string]string{under: "2500", over: "-2500"}, list("batch:"))

	// Which purge this Ledger has: the settled batch keeps its tag, or is gone
	// as a whole.
	exactAcct := currentAccount(ctx, t, client, ledgerName, exact)
	require.Empty(t, exactAcct.GetVolumes())
	purgesMetadata := exactAcct == nil
	if !purgesMetadata {
		require.Contains(t, exactAcct.GetMetadata(), statusKey, "the tag outlives the purge")
	}
	t.Logf("a drained EPHEMERAL account loses its metadata: %t", purgesMetadata)

	agg, err := client.AggregateVolumes(ctx, ledgerName, filterOf("batch:"))
	require.NoError(t, err)
	require.Equal(t, "0", agg[asset].String(), "an aggregate nets the two differences")

	// Read right after each booking, with no retry.
	for i := range 50 {
		address := fmt.Sprintf("batch:loop%d:incoming", i)
		settle(address, 100, 99)
		require.Equal(t, "1", list("batch:")[address], "a read after the booking sees it")
	}

	drain(ctx, t, client, ledgerName, under, asset, 2500)
	require.NotContains(t, list("batch:"), under, "a written-off difference leaves the read")

	// The second read of the design: the exact addresses of the open alerts.
	// The written-off account is absent or has no balance, never an error.
	_, reread := queryAccounts(ctx, t, client, ledgerName,
		schema.FilterAny(schema.FilterAddressExact(under), schema.FilterAddressExact(over)), asset)
	wantReread := map[string]string{over: "-2500"}
	if !purgesMetadata {
		wantReread[under] = "0"
	}
	require.Equal(t, wantReread, reread)

	// A late booking on a batch that settled to zero.
	writeBalance(ctx, t, client, ledgerName, exact, asset, 300)
	late, matches := list("batch:")[exact]
	require.Equal(t, !purgesMetadata, matches, "the late booking matches only through a tag that was kept (balance %q)", late)

	// Two transfers: the first brings the batch to zero, the second below it.
	const split = "batch:split:incoming"
	report(split, 10000)
	drain(ctx, t, client, ledgerName, split, asset, 10000)
	complete(split, 2500)
	require.Equal(t, "-2500", list("batch:")[split])
	_, hasReported := currentAccount(ctx, t, client, ledgerName, split).GetMetadata()[reportedKey]
	require.Equal(t, !purgesMetadata, hasReported, "the reported amount is lost when the batch touches zero")

	settle("normal:exact:incoming", 10000, 10000)
	require.Equal(t, map[string]string{"normal:exact:incoming": "0"}, list("normal:"),
		"a NORMAL account settled to zero keeps its cell")
}
