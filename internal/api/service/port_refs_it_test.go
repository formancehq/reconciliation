//go:build it

package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// The production TransactionChecker on a Ledger: a transaction by ID and by
// reference, its commit time, a reverted one, and a missing one.
func TestIntegration_LedgerTransactionsChecker(t *testing.T) {
	ctx := t.Context()
	client, err := ledger.NewClient(evalItAddr(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	name := "refs-" + uuid.NewString()[:8]
	require.NoError(t, ledgertest.CreateLedger(ctx, client, name, nil, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	t.Cleanup(func() { _ = ledgertest.DeleteLedger(ctx, client, name) })
	require.NoError(t, client.CreateIndex(ctx, name, &servicepb.CreateIndexRequest{Id: commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_REFERENCE)}))

	apply := func(action *servicepb.LedgerAction) {
		t.Helper()
		_, err := ledgertest.ApplyIdempotent(ctx, client, uuid.NewString(), &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{Ledger: name, Action: action}}})
		require.NoError(t, err)
	}
	send := func(ref string) {
		apply(&servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{
			Script:    &commonpb.Script{Plain: "send [USD/2 100] (\n\tsource = @world allowing unbounded overdraft\n\tdestination = @bank\n)\n"},
			Reference: ref,
		}}})
	}
	before := time.Now().Add(-time.Second)
	fix := "fix-" + uuid.NewString()[:8]
	send(fix)
	send("")
	page, _, err := client.ListTransactionsPage(ctx, name, nil, "", 10)
	require.NoError(t, err)
	require.Len(t, page, 2)
	byRef, other := page[1].GetId(), page[0].GetId() // newest first
	apply(&servicepb.LedgerAction{Data: &servicepb.LedgerAction_RevertTransaction{RevertTransaction: &servicepb.RevertTransactionPayload{TransactionId: other}}})

	checker := LedgerTransactions{Client: client}

	got, err := checker.Transaction(ctx, TransactionRef{Ledger: name, TransactionID: &byRef})
	require.NoError(t, err)
	assert.Equal(t, byRef, got.ID)
	assert.False(t, got.Reverted)
	assert.True(t, got.InsertedAt.After(before) && got.InsertedAt.Before(time.Now().Add(time.Second)), "the commit time, in UTC microseconds")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got, err := checker.Transaction(ctx, TransactionRef{Ledger: name, Reference: fix})
		require.NoError(c, err)
		assert.Equal(c, byRef, got.ID)
	}, 20*time.Second, 200*time.Millisecond)

	got, err = checker.Transaction(ctx, TransactionRef{Ledger: name, TransactionID: &other})
	require.NoError(t, err)
	assert.True(t, got.Reverted, "a reverted transaction is reported as such")

	missing := other + 1000
	_, err = checker.Transaction(ctx, TransactionRef{Ledger: name, TransactionID: &missing})
	require.ErrorIs(t, err, ledger.ErrTransactionNotFound)
}
