package ledgerstate

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

func gaugeAccount(balances map[string]string) *commonpb.Account {
	acct := &commonpb.Account{Address: "pool:rule:r1"}
	for asset, dec := range balances {
		b, _ := new(big.Int).SetString(dec, 10)
		acct.Volumes = append(acct.Volumes, &commonpb.AccountVolume{
			Asset:   asset,
			Volumes: &commonpb.VolumesWithBalance{Balance: commonpb.NewSignedBigInt(b)},
		})
	}
	return acct
}

func TestCountsReadsNegativeBalancesAsCounts(t *testing.T) {
	counts, err := countsOf(controlstate.Key{}, gaugeAccount(map[string]string{"OPEN": "-3", "ACK": "0", assetVersion: "-7"}))
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"OPEN": 3}, counts.Balances)
}

// A gauge that holds units, or a count past int64, is a broken invariant.
// It must fail the read: a silent zero would skip a sweep.
func TestCountsNeverReadsABrokenGaugeAsZero(t *testing.T) {
	for _, dec := range []string{"1", "-9223372036854775809"} {
		_, err := countsOf(controlstate.Key{}, gaugeAccount(map[string]string{"OPEN": dec}))
		assert.Error(t, err, dec)
	}
}

// TestBalanceOfReadsTheBalanceOrTheVolumes: the Ledger's balance when it
// sends one, input minus output otherwise, and a malformed volume is an
// error, never a zero.
func TestBalanceOfReadsTheBalanceOrTheVolumes(t *testing.T) {
	b, err := balanceOf(nil)
	require.NoError(t, err)
	assert.Zero(t, b.Sign(), "no volumes: nothing held")

	b, err = balanceOf(&commonpb.VolumesWithBalance{Balance: commonpb.NewSignedBigInt(big.NewInt(-4))})
	require.NoError(t, err)
	assert.Equal(t, "-4", b.String())

	b, err = balanceOf(&commonpb.VolumesWithBalance{Input: commonpb.NewBigUintFromUint64(10), Output: commonpb.NewBigUintFromUint64(13)})
	require.NoError(t, err)
	assert.Equal(t, "-3", b.String(), "input minus output")

	bad := &commonpb.BigUint{Magnitude: []byte{0, 1}}
	_, err = balanceOf(&commonpb.VolumesWithBalance{Input: bad, Output: commonpb.NewBigUintFromUint64(1)})
	require.Error(t, err, "a malformed input")
	_, err = balanceOf(&commonpb.VolumesWithBalance{Input: commonpb.NewBigUintFromUint64(1), Output: bad})
	require.Error(t, err, "a malformed output")
}
