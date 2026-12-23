package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledger"
)

func TestAuditSigningKey(t *testing.T) {
	t.Parallel()

	const seed = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	want, err := ledger.SigningKeyFromSeed(seed)
	require.NoError(t, err)
	write := func(name, content string) string {
		file := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		return file
	}
	file := write("seed", "  "+seed+"\n")

	got, err := auditSigningKey(seed, "")
	require.NoError(t, err)
	require.Equal(t, &want, got, "the flag or AUDIT_SIGNING_KEY_SEED")

	got, err = auditSigningKey("", file)
	require.NoError(t, err)
	require.Equal(t, &want, got, "the file, trimmed")

	got, err = auditSigningKey("", "")
	require.NoError(t, err)
	require.Nil(t, got, "no seed: the writes are unsigned")

	for name, bad := range map[string][2]string{
		"both is ambiguous": {seed, file},
		"an empty file":     {"", write("empty", "")},
		"a missing file":    {"", filepath.Join(t.TempDir(), "absent")},
		"not a seed":        {"c2VlZA==", ""},
	} {
		_, err = auditSigningKey(bad[0], bad[1])
		require.Error(t, err, name)
	}
}
