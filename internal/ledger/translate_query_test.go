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
		wantErr string
	}{
		{name: "an empty query is refused", query: "", wantErr: "no predicate"},
		{name: "an empty object is refused", query: `{}`, wantErr: "no predicate"},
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
			name:    "a segment prefix without its star, as Ledger v2 wrote it",
			query:   `{"$match":{"address":"treasury:"}}`,
			wantErr: `write "treasury:*"`,
		},
		{name: "an empty address", query: `{"$match":{"address":""}}`, wantErr: "cannot be an account"},
		{name: "a star before the end", query: `{"$match":{"address":"users:*:main"}}`, wantErr: "cannot be an account"},
		{name: "a space", query: `{"$match":{"address":"treasury main"}}`, wantErr: "cannot be an account"},
		{name: "an empty segment", query: `{"$match":{"address":"treasury::main"}}`, wantErr: "cannot be an account"},
		{name: "an empty segment in a prefix", query: `{"$match":{"address":"treasury::*"}}`, wantErr: "cannot start an account"},
		{name: "a leading colon in a prefix", query: `{"$match":{"address":":*"}}`, wantErr: "cannot start an account"},
		{name: "two stars", query: `{"$match":{"address":"a:**"}}`, wantErr: "cannot start an account"},
		{name: "a prefix within a segment", query: `{"$match":{"address":"treas*"}}`},
		{name: "every character of an address", query: `{"$match":{"address":"Az09_-:b"}}`},
		{
			name:    "every account",
			query:   `{"$match":{"address":"*"}}`,
			wantErr: "every account",
		},
		{
			name:  "a metadata filter on every account",
			query: `{"$and":[{"$match":{"address":"*"}},{"$match":{"metadata[desk]":"ops1"}}]}`,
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

			filter, err := schema.TranslateSumQuery(json.RawMessage(tc.query), dataLedgerLeaf)
			if tc.wantErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.wantErr)

				return
			}
			require.NoError(t, err)
			require.NotNil(t, filter)
		})
	}
}
