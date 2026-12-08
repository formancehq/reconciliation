//go:build it

package ledger

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// TestIntegration_TransactionLookups checks the reads behind the check of a
// resolution's transaction references: by ID, and by reference, which needs
// the ledger's reference index.
func TestIntegration_TransactionLookups(t *testing.T) {
	ctx := t.Context()
	client, err := NewClient(itAddr(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	name := "refs-" + uuid.NewString()[:8]
	require.NoError(t, ledgertest.CreateLedger(ctx, client, name, nil, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	t.Cleanup(func() { _ = ledgertest.DeleteLedger(ctx, client, name) })

	ref := "fix-" + uuid.NewString()[:8]
	_, err = ledgertest.ApplyIdempotent(ctx, client, uuid.NewString(), &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: name,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{
			Script:    &commonpb.Script{Plain: "send [USD/2 100] (\n\tsource = @world allowing unbounded overdraft\n\tdestination = @bank\n)\n"},
			Reference: ref,
		}}},
	}}})
	require.NoError(t, err)

	page, _, err := client.ListTransactionsPage(ctx, name, nil, "", 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	id := page[0].GetId()

	tx, err := client.GetTransaction(ctx, name, id)
	require.NoError(t, err)
	assert.Equal(t, ref, tx.GetReference())
	assert.False(t, tx.GetReverted())
	assert.WithinDuration(t, time.Now(), time.UnixMicro(int64(tx.GetInsertedAt().GetData())), time.Minute)

	_, err = client.GetTransaction(ctx, name, id+1000)
	require.ErrorIs(t, err, ErrTransactionNotFound)
	_, err = client.GetTransaction(ctx, "no-such-"+name, id)
	require.ErrorIs(t, err, ErrTransactionNotFound, "an unknown ledger reads as a missing transaction")

	_, err = client.GetTransactionByReference(ctx, name, ref)
	require.ErrorIs(t, err, ErrNoReferenceIndex, "a ledger without the reference index cannot look a reference up")

	require.NoError(t, client.CreateIndex(ctx, name, &servicepb.CreateIndexRequest{Id: commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_REFERENCE)}))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got, err := client.GetTransactionByReference(ctx, name, ref)
		require.NoError(c, err)
		assert.Equal(c, id, got.GetId())
	}, 20*time.Second, 200*time.Millisecond, "the index is built from the existing transactions")
	_, err = client.GetTransactionByReference(ctx, name, "no-such-ref")
	require.ErrorIs(t, err, ErrTransactionNotFound)
}
