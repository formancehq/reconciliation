package ledgerresolver

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledger"
)

func TestToEngineAccounts(t *testing.T) {
	t.Parallel()

	in := []ledger.Account{
		{
			Address:  "acct:a",
			Ledger:   "ledgerA",
			Metadata: map[string]string{"type": "payout"},
		},
		{
			Address: "acct:b",
			Ledger:  "ledgerA",
		},
	}

	out := toEngineAccounts(in)
	require.Len(t, out, 2)

	require.Equal(t, "acct:a", out[0].Address)
	require.Equal(t, "ledgerA", out[0].Ledger)
	require.Equal(t, map[string]string{"type": "payout"}, out[0].Metadata)

	require.Equal(t, "acct:b", out[1].Address)
	require.Empty(t, out[1].Metadata)
}

func TestToEngineAccounts_Empty(t *testing.T) {
	t.Parallel()

	require.Empty(t, toEngineAccounts(nil))
}
