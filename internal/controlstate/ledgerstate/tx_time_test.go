package ledgerstate

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// A record's transaction without a date is an error, never year 1
// (AGENTS.md, invariant 2).
func TestARecordWithoutACommitTimeIsAnError(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	got, err := txTime(&commonpb.Transaction{Id: 7, Timestamp: &commonpb.Timestamp{Data: uint64(at.UnixMicro())}})
	require.NoError(t, err)
	require.Equal(t, at, got)

	_, err = txTime(&commonpb.Transaction{Id: 7})
	require.ErrorContains(t, err, "transaction 7")
}
