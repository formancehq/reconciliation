//go:build it

package ledger

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestIntegration_SnapshotReadAcrossLedgers drives Ledger EN-1480 through
// Reconciliation's reader: a PSP ledger and a product ledger receive every
// settlement in one atomic Apply, so their balances are equal at any
// consistent cut. While settlements land, per-source reads disagree; one
// AggregateBalances call never does.
//
//	RECON_LEDGER_ADDR=127.0.0.1:8888 go test -tags it -run TestIntegration_SnapshotReadAcrossLedgers -v ./internal/ledger/...
func TestIntegration_SnapshotReadAcrossLedgers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	client, err := NewClient(itAddr(), nil)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	const asset = "USD/2"
	psp := "recon-it-psp-" + uuid.NewString()
	product := "recon-it-product-" + uuid.NewString()
	for _, l := range []string{psp, product} {
		require.NoError(t, client.CreateLedger(ctx, l, nil, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT), "create %s", l)
		defer func() { _ = client.DeleteLedger(ctx, l) }()
	}

	mint := func(ledgerName, account string) *servicepb.Request {
		return &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
			Ledger: ledgerName,
			Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{
				CreateTransaction: &servicepb.CreateTransactionPayload{Postings: []*commonpb.Posting{{
					Source: "world", Destination: account, Amount: commonpb.NewUint256FromUint64(1), Asset: asset,
				}}},
			}},
		}}}
	}

	reader := NewReader(client)
	sources := []SourceQuery{
		{Ledger: psp, Query: addressQuery("psp:cash")},
		{Ledger: product, Query: addressQuery("product:cash")},
	}

	// Seed once and check the batched read is served.
	_, err = client.Apply(ctx, mint(psp, "psp:cash"), mint(product, "product:cash"))
	require.NoError(t, err)
	batch, err := reader.AggregateBalances(ctx, sources)
	if errors.Is(err, ErrBatchAggregateUnsupported) {
		t.Skip("the ledger under test predates BatchAggregateVolumes (EN-1480)")
	}
	require.NoError(t, err)
	require.Len(t, batch.Balances, 2)
	require.NotZero(t, batch.LogSequence)
	require.Equal(t, "1", batch.Balances[0][asset].String())
	require.Equal(t, "1", batch.Balances[1][asset].String())
	// A ledger with a response-signing key attests the read (EN-1873); the
	// client has verified it against Discovery before returning it.
	if batch.Attestation != nil {
		require.NotZero(t, batch.AuditSequence)
		require.NotEmpty(t, batch.AuditHash)
		t.Logf("read attested by key %s at audit sequence %d", batch.Attestation.GetKeyId(), batch.AuditSequence)
	} else {
		t.Log("the ledger under test does not sign reads")
	}

	const settlements = 150
	var (
		done          atomic.Bool
		wg            sync.WaitGroup
		writeErr      error
		batchReads    int
		batchSkews    int
		separateReads int
		separateSkews int
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer done.Store(true)
		for range settlements {
			if _, err := client.Apply(ctx, mint(psp, "psp:cash"), mint(product, "product:cash")); err != nil {
				writeErr = err

				return
			}
		}
	}()

	for !done.Load() {
		got, err := reader.AggregateBalances(ctx, sources)
		require.NoError(t, err)
		batchReads++
		if got.Balances[0][asset].Cmp(got.Balances[1][asset]) != 0 {
			batchSkews++
		}

		a, err := reader.AggregateBalance(ctx, psp, sources[0].Query)
		require.NoError(t, err)
		b, err := reader.AggregateBalance(ctx, product, sources[1].Query)
		require.NoError(t, err)
		separateReads++
		if a[asset].Cmp(b[asset]) != 0 {
			separateSkews++
		}
	}
	wg.Wait()
	require.NoError(t, writeErr)

	t.Logf("batch: %d reads, %d skewed; separate: %d reads, %d skewed", batchReads, batchSkews, separateReads, separateSkews)
	require.Positive(t, batchReads)
	require.Zero(t, batchSkews, "one snapshot read must never see the two ledgers at different points")
}
