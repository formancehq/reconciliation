//go:build it

package ledgerstate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// TestIntegration_ClaimControlLedger checks the ownership guard on a real
// Ledger: Claim creates the control ledger with its marker, accepts it again
// on the next start, and refuses a ledger it did not create, even one with
// the same chart in STRICT mode, before writing anything to it.
func TestIntegration_ClaimControlLedger(t *testing.T) {
	ctx := context.Background()
	client, err := ledger.NewClient(ledgerAddr(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	t.Run("creates the ledger with its marker, then accepts it again", func(t *testing.T) {
		name := "recon-it-claim-" + uuid.NewString()[:8]
		t.Cleanup(func() { _ = ledgertest.DeleteLedger(ctx, client, name) })
		store := ledgerstate.New(client, name, ledgerstate.Recon{})

		require.NoError(t, store.Claim(ctx))
		info, err := client.GetLedgerInfo(ctx, name)
		require.NoError(t, err)
		require.Equal(t, ledgerstate.OwnerValue, info.GetMetadata()[ledgerstate.OwnerKey].GetStringValue())
		require.Equal(t, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT, info.GetDefaultEnforcementMode())

		require.NoError(t, store.Claim(ctx), "a restart claims its own ledger again")
		require.NoError(t, store.Provision(ctx))
	})

	t.Run("refuses a ledger it did not create, and leaves it untouched", func(t *testing.T) {
		name := "recon-it-foreign-" + uuid.NewString()[:8]
		t.Cleanup(func() { _ = ledgertest.DeleteLedger(ctx, client, name) })
		require.NoError(t, ledgertest.CreateLedger(ctx, client, name, nil, ledgerstate.Recon{}.AccountTypes(), commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT))
		before, err := client.GetLedgerInfo(ctx, name)
		require.NoError(t, err)

		err = ledgerstate.New(client, name, ledgerstate.Recon{}).Claim(ctx)
		require.ErrorIs(t, err, ledgerstate.ErrNotOwned)

		after, err := client.GetLedgerInfo(ctx, name)
		require.NoError(t, err)
		require.Empty(t, after.GetMetadata(), "no marker written")
		require.Equal(t, len(before.GetMetadataSchema().GetAccountFields()), len(after.GetMetadataSchema().GetAccountFields()), "no index declared")
	})
}
