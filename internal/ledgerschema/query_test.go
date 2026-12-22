package ledgerschema_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// echoLeaf maps a leaf to a metadata-string filter keyed by the predicate key,
// so tests can assert the tree shape without a resource-specific mapper.
func echoLeaf(_, key string, value any) (*commonpb.QueryFilter, error) {
	return schema.FilterMetadataString(key, value.(string)), nil
}

// TestTranslateQuery_Empty: a query with no predicate is refused, never read
// as no filter. No filter reads the whole ledger, whose balances sum to zero
// in double entry: a rule on it would pass without checking anything.
func TestTranslateQuery_Empty(t *testing.T) {
	t.Parallel()

	for _, q := range []string{``, `null`, `{}`, ` { } `, `""`, `"{}"`, `"null"`} {
		f, err := schema.TranslateQuery(json.RawMessage(q), echoLeaf)
		require.ErrorIs(t, err, schema.ErrEmptyQuery, "query %q", q)
		require.Nil(t, f, "query %q", q)
		require.True(t, schema.IsEmptyQuery(json.RawMessage(q)), "query %q", q)
	}
	require.False(t, schema.IsEmptyQuery(json.RawMessage(`{"$match":{"address":"a:*"}}`)))
	require.False(t, schema.IsEmptyQuery(json.RawMessage(`{"$match"`)), "a malformed query is not empty: the translation reports it")
}

func TestTranslateQuery_Leaf(t *testing.T) {
	t.Parallel()

	f, err := schema.TranslateQuery(json.RawMessage(`{"$match":{"status":"OPEN"}}`), echoLeaf)
	require.NoError(t, err)
	require.Equal(t, "status", f.GetField().GetField().GetMetadata())
	require.Equal(t, "OPEN", f.GetField().GetStringCond().GetHardcoded())
}

func TestTranslateQuery_AndOrNot(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"$and":[{"$match":{"a":"1"}},{"$or":[{"$match":{"b":"2"}},{"$not":{"$match":{"c":"3"}}}]}]}`)
	f, err := schema.TranslateQuery(raw, echoLeaf)
	require.NoError(t, err)

	and := f.GetAnd().GetFilters()
	require.Len(t, and, 2)
	require.Equal(t, "a", and[0].GetField().GetField().GetMetadata())

	or := and[1].GetOr().GetFilters()
	require.Len(t, or, 2)
	require.Equal(t, "b", or[0].GetField().GetField().GetMetadata())
	require.Equal(t, "c", or[1].GetNot().GetFilter().GetField().GetField().GetMetadata())
}

func TestTranslateQuery_StringWrapped(t *testing.T) {
	t.Parallel()

	// A JSON string wrapping the object (some template compilers emit that).
	f, err := schema.TranslateQuery(json.RawMessage(`"{\"$match\":{\"k\":\"v\"}}"`), echoLeaf)
	require.NoError(t, err)
	require.Equal(t, "k", f.GetField().GetField().GetMetadata())
}

func TestTranslateQuery_Malformed(t *testing.T) {
	t.Parallel()

	_, err := schema.TranslateQuery(json.RawMessage(`{"$and":{"not":"an array"}}`), echoLeaf)
	require.Error(t, err)
}

// addressLeaf reads the address dialect alone: a trailing * is a prefix.
func addressLeaf(_, key string, value any) (*commonpb.QueryFilter, error) {
	if key != "address" {
		return schema.FilterMetadataString(key, value.(string)), nil
	}
	if prefix, ok := strings.CutSuffix(value.(string), "*"); ok {
		return schema.FilterAddressPrefix(prefix), nil
	}
	return schema.FilterAddressExact(value.(string)), nil
}

// A rule passes whatever happens on the sum of a whole ledger, zero in double
// entry, and on no account at all. Whatever the way to write such a query, the
// translation refuses it.
func TestTranslateQueryRefusesAWholeLedgerAndNoAccount(t *testing.T) {
	t.Parallel()

	const (
		all    = `{"$match":{"address":"*"}}`
		bank   = `{"$match":{"address":"bank:*"}}`
		main   = `{"$match":{"address":"bank:main"}}`
		psp    = `{"$match":{"address":"psp:*"}}`
		active = `{"$match":{"metadata[status]":"active"}}`
	)
	for _, tc := range []struct {
		query string
		want  error
	}{
		{`{"$and":[]}`, schema.ErrEmptyQuery},
		{`{"$or":[]}`, schema.ErrEmptyQuery},
		{`{"$and":[{"$and":[]}]}`, schema.ErrEmptyQuery},
		{`{"$not":{"$or":[]}}`, schema.ErrEmptyQuery},
		{`{"$not":{"$and":[]}}`, schema.ErrEmptyQuery},
		{`{"$and":[` + bank + `,{"$or":[]}]}`, schema.ErrEmptyQuery},
		{`{"$or":[` + bank + `,{}]}`, schema.ErrEmptyQuery},

		{all, schema.ErrMatchesAll},
		{`{"$and":[` + all + `,` + all + `]}`, schema.ErrMatchesAll},
		{`{"$or":[` + bank + `,` + all + `]}`, schema.ErrMatchesAll},
		{`{"$not":{"$not":` + all + `}}`, schema.ErrMatchesAll},

		{`{"$not":` + all + `}`, schema.ErrMatchesNone},
		{`{"$and":[` + bank + `,{"$not":` + all + `}]}`, schema.ErrMatchesNone},
		{`{"$and":[` + bank + `,` + psp + `]}`, schema.ErrMatchesNone},
		{`{"$and":[` + main + `,` + psp + `]}`, schema.ErrMatchesNone},
		{`{"$and":[` + main + `,{"$match":{"address":"bank:other"}}]}`, schema.ErrMatchesNone},
		{`{"$and":[` + bank + `,{"$and":[` + active + `,` + psp + `]}]}`, schema.ErrMatchesNone},

		{bank, nil},
		{main, nil},
		{active, nil},
		{`{"$or":[` + bank + `,` + psp + `]}`, nil},
		{`{"$not":` + bank + `}`, nil},
		{`{"$and":[` + all + `,` + active + `]}`, nil}, // the console sends this form for a metadata filter alone
		{`{"$and":[` + bank + `,` + main + `]}`, nil},
		{`{"$and":[` + bank + `,{"$not":` + main + `}]}`, nil},
		{`{"$or":[` + bank + `,{"$not":` + all + `}]}`, nil},
	} {
		f, err := schema.TranslateSumQuery(json.RawMessage(tc.query), addressLeaf)
		if tc.want == nil {
			require.NoError(t, err, tc.query)
			require.NotNil(t, f, tc.query)
			continue
		}
		require.ErrorIs(t, err, tc.want, tc.query)
		_, err = schema.TranslateQuery(json.RawMessage(tc.query), addressLeaf)
		if errors.Is(tc.want, schema.ErrMatchesAll) {
			require.NoError(t, err, "only a sum over the whole ledger checks nothing: %s", tc.query)
			continue
		}
		require.ErrorIs(t, err, tc.want, tc.query)
	}
}

// encoding/json keeps the last value of a key written twice, without a word:
// the rule would check something else than what its author reads in it.
func TestDuplicateKey(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ raw, want string }{
		{`{"a":1,"a":2}`, "a"},
		{`{"a":{"b":1,"b":1}}`, "b"},
		{`[{"a":1},{"a":1,"c":[],"a":1}]`, "a"},
		{`{"a":1e999,"a":1}`, "a"},
		{`{"min":"0","Min":"1"}`, "Min"}, // encoding/json reads both into the same field
		{`{"\u0061":1,"a":2}`, "a"},
		{`{"a":{"b":1},"b":{"b":1}}`, ""},
		{`{"a":"a","b":["a","a"]}`, ""},
		{`{"a":1,"a"`, "a"},
		{`{"a":`, ""},
		{`1`, ""},
		{``, ""},
	} {
		require.Equal(t, tc.want, schema.DuplicateKey(json.RawMessage(tc.raw)), tc.raw)
	}

	_, err := schema.TranslateQuery(json.RawMessage(`{"$match":{"address":"a:*"},"$match":{"address":"b:*"}}`), addressLeaf)
	require.ErrorContains(t, err, `"$match" is written twice`)
}
