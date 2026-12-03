package ledgerstate

import (
	"math/big"
	"testing"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestGaugeCountsReadsNegativeBalancesAsCounts(t *testing.T) {
	counts, err := gaugeCounts(gaugeAccount(map[string]string{"OPEN": "-3", "ACK": "0"}))
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"OPEN": 3}, counts)
}

// A gauge that holds units, or a count past int64, is a broken invariant.
// It must fail the read: a silent zero would skip a sweep.
func TestGaugeCountsNeverReadsABrokenGaugeAsZero(t *testing.T) {
	for _, dec := range []string{"1", "-9223372036854775809"} {
		_, err := gaugeCounts(gaugeAccount(map[string]string{"OPEN": dec}))
		assert.Error(t, err, dec)
	}
}
