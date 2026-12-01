package ledgerstate

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

func ownedInfo() *commonpb.LedgerInfo {
	return &commonpb.LedgerInfo{
		Name:                   "recon-control",
		DefaultEnforcementMode: commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT,
		Metadata:               ownerMetadata(),
	}
}

func TestCheckOwner(t *testing.T) {
	t.Parallel()

	t.Run("a ledger created by Reconciliation passes", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, checkOwner("recon-control", ownedInfo()))
	})

	t.Run("a missing ledger is refused", func(t *testing.T) {
		t.Parallel()
		require.Error(t, checkOwner("recon-control", nil))
	})

	t.Run("a ledger without the marker is not ours", func(t *testing.T) {
		t.Parallel()
		info := ownedInfo()
		info.Metadata = map[string]*commonpb.MetadataValue{"team": stringValue("payments")}
		err := checkOwner("payments", info)
		require.True(t, errors.Is(err, ErrNotOwned), "got %v", err)
		require.ErrorContains(t, err, `"payments"`)
	})

	t.Run("a marker that is not a string is not ours", func(t *testing.T) {
		t.Parallel()
		info := ownedInfo()
		info.Metadata = map[string]*commonpb.MetadataValue{OwnerKey: {Type: &commonpb.MetadataValue_IntValue{IntValue: 1}}}
		require.True(t, errors.Is(checkOwner("x", info), ErrNotOwned))
	})

	t.Run("another layout version is refused, not adopted", func(t *testing.T) {
		t.Parallel()
		info := ownedInfo()
		info.Metadata = map[string]*commonpb.MetadataValue{OwnerKey: stringValue("rfc0022/v2")}
		err := checkOwner("x", info)
		require.Error(t, err)
		require.False(t, errors.Is(err, ErrNotOwned))
		require.ErrorContains(t, err, "rfc0022/v2")
	})

	t.Run("a deleted ledger is refused", func(t *testing.T) {
		t.Parallel()
		info := ownedInfo()
		info.DeletedAt = &commonpb.Timestamp{}
		require.Error(t, checkOwner("x", info))
	})

	t.Run("a mirror ledger is refused", func(t *testing.T) {
		t.Parallel()
		info := ownedInfo()
		info.Mode = commonpb.LedgerMode_LEDGER_MODE_MIRROR
		require.Error(t, checkOwner("x", info))
	})

	t.Run("a chart that is not STRICT is refused", func(t *testing.T) {
		t.Parallel()
		info := ownedInfo()
		info.DefaultEnforcementMode = commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT
		require.ErrorContains(t, checkOwner("x", info), "STRICT")
	})
}
