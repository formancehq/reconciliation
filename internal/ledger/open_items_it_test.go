//go:build it

package ledger

import (
	"context"
	"maps"
	"math"
	"math/big"
	"slices"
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

// TestIntegration_OpenItemsQuery records what the read of the open_items
// design (docs/technical/open-items.md) returns, one account query
//
//	address prefix  AND  metadata[entered_at] <= cutoff  AND  has asset EUR/2
//
// The Ledger keeps every account at zero (formancehq/ledger#2842), so the
// query lists every item past its deadline, released or not: the design,
// which counted on released items leaving the read, has to be revised.
//
//	go test -tags it -run TestIntegration_OpenItemsQuery ./internal/ledger/...
//
// It checks that:
//
//   - a released item still matches, at zero, with its entry time, one funded
//     and released in the same transaction included;
//   - a partly released item matches with what is left;
//   - an item that re-enters keeps its old entry time until a new one is
//     written;
//   - an entry time written before the item is funded is kept;
//   - an open item with no readable entry time never matches the deadline
//     range, and the complement of the range lists it;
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
			"item": {Name: "item", Pattern: "clearing:{state}:{item}", SegmentTypes: itemSegments},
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
	item := func(name string) string { return "clearing:" + state + ":" + name }
	var (
		openOld    = item("openold")    // 2500 open, entered 72h ago: match
		openRecent = item("openrecent") // 2500 open, entered 1h ago: before its deadline
		released   = item("released")   // funded then fully released: match, at zero
		partial    = item("partial")    // 2500 in, 1000 out: 1500 still open
		reentered  = item("reentered")  // released, then funded again
		otherOnly  = item("otheronly")  // holds USD/2 only
		sameTx     = item("sametx")     // funded and released in one transaction
		redated    = item("redated")    // released, then funded again with a new entry time
		undated    = item("undated")    // funded, entry time never written
		datedFirst = item("datedfirst") // entry time written before the funding
		misdated   = item("misdated")   // entry time written as text the Ledger cannot read as a date
	)

	for _, addr := range []string{openOld, openRecent, released, partial, reentered, redated, undated, misdated} {
		writeBalance(ctx, t, client, ledgerName, addr, asset, 2500)
	}
	setEnteredAt(ctx, t, client, ledgerName, datedFirst, enteredKey, old)
	writeBalance(ctx, t, client, ledgerName, datedFirst, asset, 2500)
	writeBalance(ctx, t, client, ledgerName, otherOnly, otherAsset, 2500)
	// The entry time is written while the item is funded, as a booking would
	// write it with the posting that moves the item into the state.
	for addr, at := range map[string]time.Time{
		openOld: old, openRecent: recent, released: old, partial: old,
		reentered: old, otherOnly: old, redated: old,
	} {
		setEnteredAt(ctx, t, client, ledgerName, addr, enteredKey, at)
	}
	require.NoError(t, ledgertest.SaveAccountMetadataValues(ctx, client, ledgerName, misdated, map[string]*commonpb.MetadataValue{
		enteredKey: {Type: &commonpb.MetadataValue_StringValue{StringValue: "soon"}},
	}), "the Ledger accepts an unreadable date")
	drain(ctx, t, client, ledgerName, released, asset, 2500)
	drain(ctx, t, client, ledgerName, partial, asset, 1000)
	drain(ctx, t, client, ledgerName, reentered, asset, 2500)
	writeBalance(ctx, t, client, ledgerName, reentered, asset, 700)
	drain(ctx, t, client, ledgerName, redated, asset, 2500)
	writeBalance(ctx, t, client, ledgerName, redated, asset, 700)
	setEnteredAt(ctx, t, client, ledgerName, redated, enteredKey, recent)

	// Funded and released in one transaction, with its entry time in the same
	// batch.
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

	// The entry time is read back as a datetime and filtered in raw micros.
	byAddress := schema.FilterAddressPrefix("clearing:" + state + ":")
	cutoffMicros := cutoff.UnixMicro()
	pastDeadline := schema.FilterMetadataInt64Range(enteredKey, nil, &cutoffMicros, false, false)
	hasAsset := &commonpb.QueryFilter{Filter: &commonpb.QueryFilter_AccountHasAsset{
		AccountHasAsset: &commonpb.AccountHasAssetCondition{AssetBase: "EUR", Precision: 2},
	}}

	openPastDeadline := schema.FilterAll(byAddress, pastDeadline, hasAsset)
	withoutHasAsset := schema.FilterAll(byAddress, pastDeadline)

	// An open item whose entry time the range cannot read is outside every
	// range on the key, so the complement of the widest range lists it.
	anyInt := int64(math.MinInt64)
	noEntryTime := schema.FilterAll(byAddress, hasAsset,
		schema.FilterNot(schema.FilterMetadataInt64Range(enteredKey, &anyInt, nil, false, false)))

	wantLate := map[string]string{
		openOld: "2500", partial: "1500", reentered: "700", datedFirst: "2500",
		released: "0", sameTx: "0",
	}
	wantNoEntryTime := map[string]string{undated: "2500", misdated: "2500"}
	wantWithoutHasAsset := slices.Concat(slices.Collect(maps.Keys(wantLate)), []string{otherOnly})

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		queryAccounts(ctx, c, client, ledgerName, openPastDeadline, asset)
	}, 30*time.Second, 50*time.Millisecond, "the two indexes are ready")

	_, late := queryAccounts(ctx, t, client, ledgerName, openPastDeadline, asset)
	require.Equal(t, wantLate, late, "past the cutoff, released items at zero included")
	_, gotNoEntryTime := queryAccounts(ctx, t, client, ledgerName, noEntryTime, asset)
	require.Equal(t, wantNoEntryTime, gotNoEntryTime, "open, and missing from every deadline range")
	without, _ := queryAccounts(ctx, t, client, ledgerName, withoutHasAsset, asset)
	require.ElementsMatch(t, wantWithoutHasAsset, without, "without has asset")

	// The aggregate over the same filter is the open total, with no listing.
	wantTotal := new(big.Int)
	for _, balance := range wantLate {
		n, ok := new(big.Int).SetString(balance, 10)
		require.True(t, ok)
		wantTotal.Add(wantTotal, n)
	}
	agg, err := client.AggregateVolumes(ctx, ledgerName, openPastDeadline)
	require.NoError(t, err)
	require.Equal(t, wantTotal.String(), agg[asset].String())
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
