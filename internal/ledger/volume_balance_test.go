package ledger

import (
	"context"
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

func bigUint(t *testing.T, decimal string) *commonpb.BigUint {
	t.Helper()
	n, ok := new(big.Int).SetString(decimal, 10)
	require.True(t, ok)
	return &commonpb.BigUint{Magnitude: n.Bytes()}
}

// A reconciliation verdict reads these balances: a value the Ledger encoded
// wrongly must stop the evaluation, never read as zero.
func TestVolumeBalance(t *testing.T) {
	huge := "123456789012345678901234567890123456789012345678901234567890"

	got, err := volumeBalance(&commonpb.AggregatedVolume{Asset: "USD/2", Input: bigUint(t, huge), Output: bigUint(t, "1")})
	require.NoError(t, err)
	want, _ := new(big.Int).SetString(huge, 10)
	require.Zero(t, want.Sub(want, big.NewInt(1)).Cmp(got), "exact beyond int64")

	got, err = volumeBalance(&commonpb.AggregatedVolume{Asset: "USD/2", Output: bigUint(t, "500")})
	require.NoError(t, err)
	require.Equal(t, "-500", got.String(), "an absent input is zero, the balance can be negative")

	got, err = volumeBalance(&commonpb.AggregatedVolume{Asset: "USD/2"})
	require.NoError(t, err)
	require.Equal(t, "0", got.String())

	_, err = volumeBalance(&commonpb.AggregatedVolume{Asset: "USD/2", Input: &commonpb.BigUint{Magnitude: []byte{0, 1}}})
	require.Error(t, err, "a non-canonical magnitude is malformed, not zero")

	_, err = volumeBalance(&commonpb.AggregatedVolume{Input: bigUint(t, "1")})
	require.Error(t, err, "a volume without an asset cannot be attributed")
}

type precisionBucketClient struct {
	servicepb.BucketServiceClient
	request *servicepb.AggregateVolumesRequest
	volumes []*commonpb.AggregatedVolume
}

func (c *precisionBucketClient) AggregateVolumes(_ context.Context, request *servicepb.AggregateVolumesRequest, _ ...grpc.CallOption) (*commonpb.AggregateResult, error) {
	c.request = request
	return &commonpb.AggregateResult{Volumes: c.volumes}, nil
}

// The same currency at two precisions is two assets: reconciliation never asks
// the Ledger to rescale them (use_max_precision) and never sums them.
func TestAggregateVolumesKeepsPrecisionsApart(t *testing.T) {
	service := &precisionBucketClient{volumes: []*commonpb.AggregatedVolume{
		{Asset: "USD/2", Input: commonpb.NewBigUintFromUint64(150)},
		{Asset: "USD/4", Input: commonpb.NewBigUintFromUint64(15000)},
		{Asset: "USD", Input: commonpb.NewBigUintFromUint64(2)},
	}}
	client := &Client{service: service}

	balances, err := client.AggregateVolumes(context.Background(), "default", nil)
	require.NoError(t, err)
	require.False(t, service.request.GetUseMaxPrecision(), "no rescaling across precisions")
	require.Equal(t, map[string]string{"USD/2": "150", "USD/4": "15000", "USD": "2"}, map[string]string{
		"USD/2": balances["USD/2"].String(), "USD/4": balances["USD/4"].String(), "USD": balances["USD"].String(),
	})
	require.Len(t, balances, 3)
}

func TestAggregateVolumesRefusesAMalformedAmount(t *testing.T) {
	service := &precisionBucketClient{volumes: []*commonpb.AggregatedVolume{
		{Asset: "USD/2", Input: &commonpb.BigUint{Magnitude: []byte{0, 7}}},
	}}
	_, err := (&Client{service: service}).AggregateVolumes(context.Background(), "default", nil)
	require.Error(t, err, "an evaluation stops on a malformed amount instead of reading zero")
}
