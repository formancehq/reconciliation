package scheduler

import (
	"io"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/mock/gomock"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"

	"github.com/formancehq/reconciliation/internal/api/backend"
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

// TestSchedulerModuleRefusesAServiceThatCannotTick: a scheduler wired to a
// service without scheduled ticks fails at startup, not on its first tick.
func TestSchedulerModuleRefusesAServiceThatCannotTick(t *testing.T) {
	cmd := schedulerCommand(t, "--scheduler-enabled")
	require.True(t, Enabled(cmd))
	svc := backend.NewMockService(gomock.NewController(t))
	app := fx.New(fx.NopLogger,
		fx.Supply(fx.Annotate(svc, fx.As(new(backend.Service)))),
		fx.Supply(fx.Annotate(v5log.NewDefaultLogger(io.Discard, false, false, false), fx.As(new(v5log.Logger)))),
		FXModuleFromFlags(cmd),
	)
	require.ErrorContains(t, app.Err(), "cannot run scheduled ticks")
}
