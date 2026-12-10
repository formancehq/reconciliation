package scheduler

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.uber.org/fx"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"

	"github.com/formancehq/reconciliation/internal/api/backend"
)

const (
	enabledFlag  = "scheduler-enabled"
	intervalFlag = "scheduler-interval"
)

// AddFlags registers the scheduler's flags on the serve command.
func AddFlags(flags *pflag.FlagSet) {
	flags.Bool(enabledFlag, false, "Run the in-process cron scheduler and, with a broker, the alert event relay. Safe on several replicas; run it on one to avoid duplicate events.")
	flags.Duration(intervalFlag, time.Minute, "Scheduler poll interval: how late a new or changed rule is seen and how often expired acceptances are swept. Cron firings wake the scheduler on time.")
}

// Enabled reports whether this process runs the scheduler (--scheduler-enabled).
// The event relay follows it, so that one replica publishes.
func Enabled(cmd *cobra.Command) bool {
	on, _ := cmd.Flags().GetBool(enabledFlag)
	return on
}

// FXModuleFromFlags wires the scheduler into the fx graph when --scheduler-enabled
// is set; otherwise it is a no-op. Off by default: enable it on one replica,
// which also runs the alert event relay.
func FXModuleFromFlags(cmd *cobra.Command) fx.Option {
	if !Enabled(cmd) {
		return fx.Options()
	}
	interval, _ := cmd.Flags().GetDuration(intervalFlag)
	return fx.Invoke(func(lc fx.Lifecycle, svc backend.Service, logger v5log.Logger) error {
		ts, ok := svc.(TickService)
		if !ok {
			return fmt.Errorf("scheduler: the service %T cannot run scheduled ticks", svc)
		}
		s := New(ts, interval, logger)
		// Detached context: the loop lives for the app's lifetime, not the
		// (short-lived) OnStart context. OnStop cancels it.
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		lc.Append(fx.Hook{
			OnStart: func(context.Context) error {
				go func() {
					defer close(stopped)
					s.Run(ctx)
				}()
				return nil
			},
			// Cancelling only tells the loop to stop starting work; Run then
			// drains the evaluations already in flight before returning. Waiting
			// here is what makes that drain mean anything — returning straight
			// after cancel would let the process exit mid-evaluation, which is
			// the very thing Run's split contexts exist to prevent.
			//
			// Run bounds the drain itself (defaultShutdownGrace). The stop
			// context carries go-libs' --total-stop-timeout, shared with the
			// other hooks: when it runs out first, the wait ends there. It
			// never fails shutdown: by this point the loop is stopped either
			// way, and returning an error would only mask the real cause.
			OnStop: func(stopCtx context.Context) error {
				cancel()
				select {
				case <-stopped:
				case <-stopCtx.Done():
					logger.Errorf("reconciliation scheduler did not drain within the shutdown budget: %s", stopCtx.Err())
				}
				return nil
			},
		})
		return nil
	})
}
