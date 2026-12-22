package scheduler

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
)

func schedulerCommand(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	AddFlags(cmd.Flags())
	require.NoError(t, cmd.Flags().Parse(args))
	return cmd
}

// TestSchedulerModuleIsOffByDefault: without --scheduler-enabled the module
// adds nothing, so a replica that does not schedule needs no tick service.
func TestSchedulerModuleIsOffByDefault(t *testing.T) {
	cmd := schedulerCommand(t)
	require.False(t, Enabled(cmd))
	app := fx.New(fx.NopLogger, FXModuleFromFlags(cmd))
	require.NoError(t, app.Err())
}
