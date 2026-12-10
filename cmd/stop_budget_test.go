package cmd

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/formancehq/go-libs/v5/pkg/service"
)

// --total-stop-timeout bounds the OnStop hooks: a hook that never returns
// still lets the process stop, past the budget, with an error. Up to go-libs
// v5.6.1 the stop context had no deadline, the flag had no effect, and only
// Kubernetes' kill bounded shutdown.
func TestTheTotalStopTimeoutBoundsShutdown(t *testing.T) {
	t.Parallel()

	app := service.New(io.Discard, fx.Invoke(func(lc fx.Lifecycle) {
		lc.Append(fx.Hook{OnStop: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}})
	}))
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true, RunE: func(cmd *cobra.Command, _ []string) error { return app.Run(cmd) }}
	service.AddFlags(cmd.Flags())
	cmd.SetArgs([]string{"--total-stop-timeout", "200ms"})
	ctx, stop := context.WithCancel(t.Context())
	cmd.SetContext(ctx)

	returned := make(chan error, 1)
	go func() { returned <- cmd.Execute() }()
	time.Sleep(50 * time.Millisecond)
	stop()

	select {
	case err := <-returned:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("the stop hooks ran past --total-stop-timeout")
	}
}
