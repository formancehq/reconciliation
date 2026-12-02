package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAuditSigningSeed(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "seed")
	require.NoError(t, os.WriteFile(file, []byte("  c2VlZA==\n"), 0o600))

	got, err := auditSigningSeed("abc", "")
	require.NoError(t, err)
	require.Equal(t, "abc", got, "the flag or AUDIT_SIGNING_KEY_SEED")

	got, err = auditSigningSeed("", file)
	require.NoError(t, err)
	require.Equal(t, "c2VlZA==", got, "the file, trimmed")

	_, err = auditSigningSeed("abc", file)
	require.Error(t, err, "both is ambiguous")

	empty := filepath.Join(t.TempDir(), "empty")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	_, err = auditSigningSeed("", empty)
	require.Error(t, err)

	got, err = auditSigningSeed("", "")
	require.NoError(t, err)
	require.Empty(t, got, "no seed: the caller refuses to start unless the ephemeral flag is set")
}
