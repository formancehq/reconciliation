package ledgerschema_test

import (
	"encoding/json"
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
	require.False(t, schema.IsEmptyQuery(json.RawMessage(`{"$match":{"address":"a:"}}`)))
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
