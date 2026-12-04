package ledger

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// dataLedgerLeaf is how every source query reaches the ledger, so this pins
// the dialect rather than the plumbing: the shape a rule's
// source.query is written in, nested $and / $or / $exists included. A change
// here changes what an operator can write in a source query.
func TestDataLedgerQueryDialect(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		query   string
		wantNil bool
		wantErr string
	}{
		{name: "empty query is no filter", query: "", wantNil: true},
		{name: "empty object is no filter", query: `{}`, wantNil: true},
		{name: "exact address", query: `{"$match":{"address":"holds:h-1"}}`},
		{name: "address prefix", query: `{"$match":{"address":"holds:*"}}`},
		{name: "metadata string", query: `{"$match":{"metadata[desk]":"ops1"}}`},
		{name: "metadata integer bound", query: `{"$lte":{"metadata[hold_expires_at]":1757322900000000}}`},
		{name: "metadata exists", query: `{"$exists":{"metadata[hold_expires_at]":true}}`},
		{name: "and over leaves", query: `{"$and":[{"$match":{"address":"holds:*"}},{"$match":{"metadata[desk]":"ops1"}}]}`},
		{name: "not", query: `{"$not":{"$match":{"address":"holds:h-1"}}}`},
		{
			// A nested $and / $or / $exists tree on metadata.
			name: "a nested metadata fallback tree",
			query: `{"$and":[{"$match":{"address":"holds:*"}},{"$or":[` +
				`{"$and":[{"$exists":{"metadata[hold_expires_at]":true}},{"$lte":{"metadata[hold_expires_at]":1757322900000000}}]},` +
				`{"$and":[{"$exists":{"metadata[hold_expires_at]":false}},{"$lte":{"metadata[hold_created_at]":1757150100000000}}]}]}]}`,
		},
		{
			name:    "malformed JSON names the input",
			query:   `{{{`,
			wantErr: "invalid character",
		},
		{
			name:    "unsupported operator on address",
			query:   `{"$nope":{"address":"x"}}`,
			wantErr: "address supports only $match",
		},
		{
			name:    "unsupported field",
			query:   `{"$match":{"balance":"1"}}`,
			wantErr: "unsupported key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			filter, err := schema.TranslateQuery(json.RawMessage(tc.query), dataLedgerLeaf)
			if tc.wantErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.wantErr)

				return
			}
			require.NoError(t, err)
			if tc.wantNil {
				require.Nil(t, filter, "an unconstrained query must leave the caller to decide the default")

				return
			}
			require.NotNil(t, filter)
		})
	}
}
