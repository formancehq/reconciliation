package templates

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNamedSourceRejectsAnIncompleteSource: each missing field of a source
// answers 400 VALIDATION and names the field path the client sent.
func TestNamedSourceRejectsAnIncompleteSource(t *testing.T) {
	t.Parallel()
	valid := V2NamedSource{ID: "bank", Ledger: "bank", Query: json.RawMessage(`{"$match":{"address":"stmt:*"}}`), Asset: "USD/2"}
	for _, tc := range []struct {
		name   string
		edit   func(*V2NamedSource)
		reason string
	}{
		{"no ledger", func(s *V2NamedSource) { s.Ledger = "" }, "missing a ledger (field: sources[1].ledger)"},
		{"no query", func(s *V2NamedSource) { s.Query = nil }, "missing a query (field: sources[1].query)"},
		{"a null query", func(s *V2NamedSource) { s.Query = json.RawMessage(` null `) }, "missing a query (field: sources[1].query)"},
		{"an empty object, which would read the whole ledger", func(s *V2NamedSource) { s.Query = json.RawMessage(`{}`) }, "missing a query (field: sources[1].query)"},
		{"an empty object with spaces, which would read the whole ledger", func(s *V2NamedSource) { s.Query = json.RawMessage(` { } `) }, "missing a query (field: sources[1].query)"},
		{"an empty string, which would read the whole ledger", func(s *V2NamedSource) { s.Query = json.RawMessage(`""`) }, "missing a query (field: sources[1].query)"},
		{"a string-wrapped empty object, which would read the whole ledger", func(s *V2NamedSource) { s.Query = json.RawMessage(`"{}"`) }, "missing a query (field: sources[1].query)"},
		{"a string-wrapped null, which would read the whole ledger", func(s *V2NamedSource) { s.Query = json.RawMessage(`"null"`) }, "missing a query (field: sources[1].query)"},
		{"a metadata source without its key", func(s *V2NamedSource) { s.Kind = SourceAccountMetadata }, "missing metadataKey for kind \"account_metadata\" (field: sources[1].metadataKey)"},
		{"an unknown kind", func(s *V2NamedSource) { s.Kind = "csv" }, "kind \"csv\" must be one of \"ledger\", \"account_metadata\" (field: sources[1].kind)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := valid
			tc.edit(&s)
			err := s.validate(1)
			require.ErrorIs(t, err, ErrInvalidSpec)
			require.ErrorContains(t, err, tc.reason)
		})
	}
	require.NoError(t, valid.validate(1))
	metadata := valid
	metadata.Kind, metadata.MetadataKey = SourceAccountMetadata, "closingBalance"
	require.NoError(t, metadata.validate(1), "a metadata source with its key and asset")
}
