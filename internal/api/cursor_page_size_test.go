package api

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A cursor is client-supplied, so its decoded page size is untrusted: it gets the
// bounds getPageSize enforces on the query parameter (main: #73). readPage
// checks it for every list.
func TestValidateCursorPageSize(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		pageSize uint64
		wantErr  bool
	}{
		"zero":              {0, true},
		"one":               {1, false},
		"at the cap":        {MaxPageSize, false},
		"just over the cap": {MaxPageSize + 1, true},
		"absurd":            {1 << 40, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := validateCursorPageSize(tc.pageSize)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrInvalidPageSize)
				return
			}
			require.NoError(t, err)
		})
	}
}
