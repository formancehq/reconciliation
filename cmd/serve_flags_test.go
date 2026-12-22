package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Without a configured UI, /_info advertises none: a development address would
// make the console shell embed a page that does not exist.
func TestNoUIURLByDefault(t *testing.T) {
	for env, want := range map[string]string{"": "", "https://recon.example": "https://recon.example"} {
		t.Setenv("RECONCILIATION_UI_URL", env)
		got, err := newServeCommand("test").Flags().GetString(uiURLFlag)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}
