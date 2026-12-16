//go:build it

package ledger

import (
	"context"
	"math/big"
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

// TestIntegration_OpenItemsQuery proves the read the open_items design
// (docs/technical/open-items.md) rests on: on a ledger with the has-asset
// format of Ledger main 30a8654e9 (rc.6 and later), one account query
//
//	address prefix  AND  metadata[entered_at] <= cutoff  AND  has asset EUR/2
//
// lists the per-item accounts that are past their deadline and still open,
// with no write at release, provided the item accounts are EPHEMERAL.
//
//	go test -tags it -run TestIntegration_OpenItemsQuery ./internal/ledger/...
//
// What it checks:
//
//   - a fully released EPHEMERAL item stops matching has asset, although its
//     metadata, entry time included, is kept;
//   - a partly released item still holds a cell and matches;
//   - a NORMAL item drained to zero keeps its cell and still matches, so on a
//     NORMAL book the zero balance is filtered after the read;
//   - an item that re-enters after a full release matches again, with the
//     entry time it had before unless the writer sets it again;
//   - an item funded and released in the same transaction never matches;
//   - the aggregate over the same filter is the open total, with no listing.
func TestIntegration_OpenItemsQuery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	client, err := NewClient(itAddr(), nil)
	require.NoError(t, err)

	defer func() { _ = client.Close() }()

	const (
		asset      = "EUR/2"
		otherAsset = "USD/2"
		enteredKey = "entered_at"
	)
	ledgerName := "recon-it-open-items-" + uuid.NewString()
	defer func() { _ = ledgertest.DeleteLedger(ctx, client, ledgerName) }()

	segment := func(pattern string) *commonpb.SegmentType {
		return &commonpb.SegmentType{Constraint: &commonpb.SegmentType_Regex{Regex: pattern}}
	}
	itemSegments := map[string]*commonpb.SegmentType{"state": segment(`^[a-z]+$`), "item": segment(`^[a-z0-9]+$`)}
	require.NoError(t, ledgertest.CreateLedger(ctx, client, ledgerName,
		[]*commonpb.SetMetadataFieldTypeCommand{{
			TargetType: commonpb.TargetType_TARGET_TYPE_ACCOUNT,
			Key:        enteredKey,
			Type:       commonpb.MetadataType_METADATA_TYPE_DATETIME,
		}},
		map[string]*commonpb.AccountType{
			"item-ephemeral": {
				Name: "item-ephemeral", Pattern: "clearing:{state}:{item}",
				Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_EPHEMERAL, SegmentTypes: itemSegments,
			},
			"item-normal": {
				Name: "item-normal", Pattern: "nrm:{state}:{item}",
				Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_NORMAL, SegmentTypes: itemSegments,
			},
		},
		commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	// The range needs the declared type and the metadata index; has asset
	// needs the account-asset builtin index, which is not built by default.
	require.NoError(t, client.CreateIndex(ctx, ledgerName,
		&servicepb.CreateIndexRequest{Id: commonpb.AccountMetadataIndexID(enteredKey)}))
	require.NoError(t, client.CreateIndex(ctx, ledgerName,
		&servicepb.CreateIndexRequest{Id: &commonpb.IndexID{Kind: &commonpb.IndexID_AccountBuiltin{
			AccountBuiltin: commonpb.AccountBuiltinIndex_ACCT_BUILTIN_INDEX_ASSET,
		}}}))

	now := time.Now().UTC()
	old, recent := now.Add(-72*time.Hour), now.Add(-1*time.Hour)
	cutoff := now.Add(-24 * time.Hour)

	const state = "pending"
	item := func(kind, name string) string { return kind + ":" + state + ":" + name }
	var (
		openOld      = item("clearing", "openold")    // 2500 open, entered 72h ago: match
		openRecent   = item("clearing", "openrecent") // 2500 open, entered 1h ago: before its deadline
		released     = item("clearing", "released")   // funded then fully released: purged
		partial      = item("clearing", "partial")    // 2500 in, 1000 out: 1500 still open
		reentered    = item("clearing", "reentered")  // released, then funded again
		otherOnly    = item("clearing", "otheronly")  // holds USD/2 only
		sameTx       = item("clearing", "sametx")     // funded and released in one transaction
		normalZeroed = item("nrm", "normalzeroed")    // NORMAL, drained to zero
	)

	for _, addr := range []string{openOld, openRecent, released, partial, reentered, normalZeroed} {
		writeBalance(ctx, t, client, ledgerName, addr, asset, 2500)
	}
	writeBalance(ctx, t, client, ledgerName, otherOnly, otherAsset, 2500)
	// The entry time is written while the item is funded, as a booking would
	// write it with the posting that moves the item into the state.
	for addr, at := range map[string]time.Time{
		openOld: old, openRecent: recent, released: old, partial: old,
		reentered: old, otherOnly: old, normalZeroed: old,
	} {
		setEnteredAt(ctx, t, client, ledgerName, addr, enteredKey, at)
	}
	drain(ctx, t, client, ledgerName, released, asset, 2500)
	drain(ctx, t, client, ledgerName, partial, asset, 1000)
	drain(ctx, t, client, ledgerName, reentered, asset, 2500)
	drain(ctx, t, client, ledgerName, normalZeroed, asset, 2500)
	writeBalance(ctx, t, client, ledgerName, reentered, asset, 700)

	// Funded and released in one transaction, with its entry time in the same
	// batch: the EPHEMERAL cell is purged in the proposal that creates it.
	_, err = client.Apply(ctx,
		&servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
			Ledger: ledgerName,
			Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{
				CreateTransaction: &servicepb.CreateTransactionPayload{Postings: []*commonpb.Posting{
					{Source: "world", Destination: sameTx, Amount: commonpb.NewUint256FromUint64(2500), Asset: asset},
					{Source: sameTx, Destination: "world", Amount: commonpb.NewUint256FromUint64(2500), Asset: asset},
				}},
			}},
		}}},
		ledgertest.AddMetadataRequest(ledgerName, sameTx, map[string]*commonpb.MetadataValue{
			enteredKey: {Type: &commonpb.MetadataValue_DatetimeValue{DatetimeValue: old.UnixMicro()}},
		}),
	)
	require.NoError(t, err, "fund and release %s in one transaction", sameTx)

	// A purged EPHEMERAL item keeps its metadata: the entry time alone cannot
	// tell an open item from a released one.
	releasedAcct, err := ledgertest.GetAccount(ctx, client, ledgerName, released)
	require.NoError(t, err)
	require.Empty(t, releasedAcct.GetVolumes(), "a released EPHEMERAL item has no volume cell left")
	require.Contains(t, releasedAcct.GetMetadata(), enteredKey, "account metadata is kept after the purge")

	// A drained NORMAL item keeps its zero cell.
	normalAcct, err := ledgertest.GetAccount(ctx, client, ledgerName, normalZeroed)
	require.NoError(t, err)
	require.NotEmpty(t, normalAcct.GetVolumes(), "a drained NORMAL item keeps its volume cell")

	// The entry time is read back as a datetime and filtered in raw micros.
	byAddress := schema.FilterAddressPrefix("clearing:" + state + ":")
	normalPrefix := schema.FilterAddressPrefix("nrm:" + state + ":")
	cutoffMicros := cutoff.UnixMicro()
	pastDeadline := schema.FilterMetadataInt64Range(enteredKey, nil, &cutoffMicros, false, false)
	hasAsset := &commonpb.QueryFilter{Filter: &commonpb.QueryFilter_AccountHasAsset{
		AccountHasAsset: &commonpb.AccountHasAssetCondition{AssetBase: "EUR", Precision: 2},
	}}

	openPastDeadline := schema.FilterAll(schema.FilterAny(byAddress, normalPrefix), pastDeadline, hasAsset)
	withoutHasAsset := schema.FilterAll(schema.FilterAny(byAddress, normalPrefix), pastDeadline)

	// The read index is eventually consistent with the writes above.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got, balances := queryAccounts(ctx, c, client, ledgerName, openPastDeadline, asset)
		assert.ElementsMatch(c, []string{openOld, partial, reentered, normalZeroed}, got,
			"open and past the cutoff: open, partly released, re-entered; plus the NORMAL zero cell")
		assert.Equal(c, "2500", balances[openOld])
		assert.Equal(c, "1500", balances[partial], "the residual of a partial release stays open")
		assert.Equal(c, "700", balances[reentered], "a re-entered item matches on its old entry time")
		assert.Equal(c, "0", balances[normalZeroed], "a NORMAL item matches at zero: filter it after the read")

		without, _ := queryAccounts(ctx, c, client, ledgerName, withoutHasAsset, asset)
		assert.ElementsMatch(c, []string{openOld, released, partial, reentered, otherOnly, sameTx, normalZeroed}, without,
			"without has asset, every item ever dated before the cutoff matches")
	}, 30*time.Second, 250*time.Millisecond)

	// The aggregate over the same filter is the open total, with no listing.
	agg, err := client.AggregateVolumes(ctx, ledgerName, openPastDeadline)
	require.NoError(t, err)
	require.Equal(t, "4700", agg[asset].String(), "2500 + 1500 + 700 + 0")
}

// queryAccounts lists the accounts a filter matches, with each one's balance
// in asset, summed across colors.
func queryAccounts(ctx context.Context, c assert.TestingT, client *Client, ledgerName string, filter *commonpb.QueryFilter, asset string) ([]string, map[string]string) {
	var addresses []string
	balances := map[string]string{}
	err := client.QueryAccountsFunc(ctx, ledgerName, filter, func(a *commonpb.Account) error {
		addresses = append(addresses, a.GetAddress())
		total := new(big.Int)
		for _, v := range a.GetVolumes() {
			if v.GetAsset() != asset {
				continue
			}
			balance, err := v.GetVolumes().GetBalance().ToBigInt()
			if err != nil {
				return err
			}
			total.Add(total, balance)
		}
		balances[a.GetAddress()] = total.String()
		return nil
	})
	assert.NoError(c, err)

	return addresses, balances
}

// drain moves amount of asset out of an item account, back to world.
func drain(ctx context.Context, t *testing.T, c *Client, ledgerName, account, asset string, amount uint64) {
	t.Helper()

	_, err := c.Apply(ctx, &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: ledgerName,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{
			CreateTransaction: &servicepb.CreateTransactionPayload{Postings: []*commonpb.Posting{{
				Source: account, Destination: "world", Amount: commonpb.NewUint256FromUint64(amount), Asset: asset,
			}}},
		}},
	}}})
	require.NoError(t, err, "drain %d %s from %s", amount, asset, account)
}

// setEnteredAt writes a datetime metadata value on an account.
func setEnteredAt(ctx context.Context, t *testing.T, c *Client, ledgerName, account, key string, at time.Time) {
	t.Helper()

	require.NoError(t, ledgertest.SaveAccountMetadataValues(ctx, c, ledgerName, account, map[string]*commonpb.MetadataValue{
		key: {Type: &commonpb.MetadataValue_DatetimeValue{DatetimeValue: at.UnixMicro()}},
	}))
}
