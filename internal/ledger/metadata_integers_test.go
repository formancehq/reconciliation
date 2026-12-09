package ledger

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// A metadata integer reaches the Ledger exactly, over the whole int64 range
// the Ledger indexes: no float ever holds it (AGENTS.md, invariant 1). A
// value that is not an int64 is refused, never rounded.
func TestMetadataIntegersAreExact(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, query string
		min, max    int64
		hasMax      bool
		wantErr     string
	}{
		{name: "2^53 + 1, the first integer a float64 rounds", query: `{"$gte":{"metadata[n]":9007199254740993}}`, min: 9007199254740993},
		{name: "its negative, on $match", query: `{"$match":{"metadata[n]":-9007199254740993}}`, min: -9007199254740993, max: -9007199254740993, hasMax: true},
		{name: "10^18, an amount in wei", query: `{"$lt":{"metadata[n]":1000000000000000000}}`, max: 1000000000000000000, hasMax: true},
		{name: "the largest int64", query: `{"$gt":{"metadata[n]":9223372036854775807}}`, min: 9223372036854775807},
		{name: "the smallest int64", query: `{"$lte":{"metadata[n]":-9223372036854775808}}`, max: -9223372036854775808, hasMax: true},
		{name: "a datetime in microseconds", query: `{"$lte":{"metadata[n]":1757322900000000}}`, max: 1757322900000000, hasMax: true},
		{name: "past int64", query: `{"$gt":{"metadata[n]":9223372036854775808}}`, wantErr: "integer"},
		{name: "a fraction", query: `{"$gt":{"metadata[n]":1.5}}`, wantErr: "integer"},
		{name: "an exponent", query: `{"$gt":{"metadata[n]":1e3}}`, wantErr: "integer"},
		{name: "a fraction on $match", query: `{"$match":{"metadata[n]":2.0}}`, wantErr: "integer"},
		{name: "a string on a comparison", query: `{"$gt":{"metadata[n]":"12"}}`, wantErr: "numeric"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			filter, err := schema.TranslateQuery(json.RawMessage(tc.query), dataLedgerLeaf)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			cond := filter.GetField().GetIntCond()
			require.NotNil(t, cond, "an integer condition")
			if tc.min != 0 {
				require.Equal(t, tc.min, cond.GetMin())
			}
			if tc.hasMax {
				require.Equal(t, tc.max, cond.GetMax())
			}
		})
	}
}
