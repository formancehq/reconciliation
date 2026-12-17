package ledgerschema

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

func TestFormatFilter(t *testing.T) {
	t.Parallel()
	hasAsset := func(asset string) *commonpb.QueryFilter {
		f, err := FilterAccountHasAsset(asset)
		require.NoError(t, err)
		return f
	}
	batch, done := FilterAddressPrefix("batch:"), FilterMetadataString("status", "completed")
	five := int64(5)

	for want, f := range map[string]*commonpb.QueryFilter{
		`address ^= "batch:" and metadata[status] == "completed" and has asset EUR/2`: FilterAll(batch, done, hasAsset("EUR/2")),
		// The template joins its own condition to a query that is an $and.
		`address ^= "batch:" and metadata[status] == "completed" and has asset JPY`: FilterAll(FilterAll(batch, done), hasAsset("JPY")),
		`(address ^= "batch:" or address == "batch") and has asset EUR/2`:           FilterAll(FilterAny(batch, FilterAddressExact("batch")), hasAsset("EUR/2")),
		`not (address ^= "batch:" and metadata[status] == "completed")`:             FilterNot(FilterAll(batch, done)),
		`not metadata[status] exists`:                                               FilterNot(FilterMetadataExists("status", false)),
		`metadata["x-network"] == 'say "go"'`:                                       FilterMetadataString("x-network", `say "go"`),
		`metadata["source"] == "true"`:                                              FilterMetadataString("source", "true"),
		`metadata[open] == true`:                                                    FilterMetadataBool("open", true),
		`metadata[n] == 5`:                                                          FilterMetadataInt64Range("n", &five, &five, false, false),
		`metadata[n] > 5`:                                                           FilterMetadataInt64Range("n", &five, nil, true, false),
		`metadata[n] >= 5`:                                                          FilterMetadataInt64Range("n", &five, nil, false, false),
		`metadata[n] < 5`:                                                           FilterMetadataInt64Range("n", nil, &five, false, true),
		`metadata[n] <= 5`:                                                          FilterMetadataInt64Range("n", nil, &five, false, false),
	} {
		got, ok := FormatFilter(f)
		require.True(t, ok, want)
		require.Equal(t, want, got)
	}

	for name, f := range map[string]*commonpb.QueryFilter{
		"both kinds of quotes": FilterAll(batch, FilterMetadataString("k", `'"`)),
		"no operand":           FilterAll(),
		"not an account field": FilterReference("r"),
		"nothing":              nil,
	} {
		_, ok := FormatFilter(f)
		require.False(t, ok, "%s: a partial rendering would select other accounts", name)
	}
}

func TestFilterAccountHasAsset(t *testing.T) {
	t.Parallel()
	f, err := FilterAccountHasAsset("EUR/2")
	require.NoError(t, err)
	require.Equal(t, "EUR", f.GetAccountHasAsset().GetAssetBase())
	require.EqualValues(t, 2, f.GetAccountHasAsset().GetPrecision())
	f, err = FilterAccountHasAsset("JPY")
	require.NoError(t, err)
	require.Equal(t, "JPY", f.GetAccountHasAsset().GetAssetBase())
	require.Zero(t, f.GetAccountHasAsset().GetPrecision())
	for _, bad := range []string{"", "EUR/", "EUR/x", "/2", "EUR/-1"} {
		_, err := FilterAccountHasAsset(bad)
		require.Error(t, err, bad)
	}
}
