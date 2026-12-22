//go:build it

package service

import (
	"context"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
)

// TestIntegration_RandomScenarios plays a few of TestRandomScenarios with the
// control ledger on a live Ledger.
func TestIntegration_RandomScenarios(t *testing.T) {
	client, err := ledger.NewClient(evalItAddr(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	for i := range uint64(6) {
		t.Run(strconv.FormatUint(i, 10), func(t *testing.T) {
			t.Parallel()
			name := "recon-it-scenario-" + uuid.NewString()[:8]
			t.Cleanup(func() { _ = ledgertest.DeleteLedger(context.Background(), client, name) })
			st := ledgerstate.New(client, name, ledgerstate.Recon{})
			require.NoError(t, st.Claim(t.Context()))
			require.NoError(t, st.Provision(t.Context()))
			newScenario(t, st, i).play(40)
		})
	}
}
