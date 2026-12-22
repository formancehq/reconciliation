package cmd

import (
	"os"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/go-libs/v5/pkg/audit"

	"github.com/formancehq/reconciliation/internal/scheduler"
)

// The flags this repository defines, and their text defaults, are in
// configuration.md. The flags of go-libs are left out: an upgrade that adds one
// must not fail this test.
func TestEveryOwnFlagIsDocumented(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile("../docs/technical/configuration.md")
	require.NoError(t, err)

	own := pflag.NewFlagSet("own", pflag.ContinueOnError)
	addLedgerFlags(own)
	scheduler.AddFlags(own)
	serve := newServeCommand("test").Flags()
	for _, name := range []string{listenFlag, uiURLFlag, audit.AuditEnabledFlag} {
		flag := serve.Lookup(name)
		require.NotNil(t, flag, name)
		own.AddFlag(flag)
	}

	own.VisitAll(func(flag *pflag.Flag) {
		require.Contains(t, string(page), "`--"+flag.Name+"`")
		// The address of the UI comes from the environment of the test.
		if flag.Value.Type() == "string" && flag.DefValue != "" && flag.Name != uiURLFlag {
			require.Contains(t, string(page), "`"+flag.DefValue+"`", "the default of --%s", flag.Name)
		}
	})
	for _, scope := range serve.Lookup(ledgerAuthScopesFlag).Value.(pflag.SliceValue).GetSlice() {
		require.Contains(t, string(page), "`"+scope+"`")
	}
}
