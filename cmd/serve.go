package cmd

import (
	"os"

	"github.com/spf13/cobra"
	"go.uber.org/fx"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	"github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/authn/licence"
	"github.com/formancehq/go-libs/v5/pkg/fx/authnfx"
	"github.com/formancehq/go-libs/v5/pkg/fx/messagingfx"
	"github.com/formancehq/go-libs/v5/pkg/fx/observefx"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	"github.com/formancehq/go-libs/v5/pkg/observe"
	"github.com/formancehq/go-libs/v5/pkg/observe/metrics"
	"github.com/formancehq/go-libs/v5/pkg/observe/traces"
	"github.com/formancehq/go-libs/v5/pkg/service"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api"
	"github.com/formancehq/reconciliation/internal/scheduler"
)

func newServeCommand(version string) *cobra.Command {
	cmd := &cobra.Command{
		Use:  "serve",
		RunE: runServer(version),
	}
	cmd.Flags().String(listenFlag, ":8080", "Listening address")
	cmd.Flags().String(uiURLFlag, defaultUIURL(), "Base URL where this module's business UI is served (advertised at /_info for the console shell to embed)")
	// Opt-in, not opt-out: the audit middleware warns that a client sending the
	// X-Formance-Audit header can bypass the trail unless a handled-header secret
	// is configured, so it should not be on by default (main: #96).
	cmd.Flags().Bool(audit.AuditEnabledFlag, false, "Enable HTTP audit")

	// Telemetry is on when an exporter is named: --otel-traces-exporter and
	// --otel-metrics-exporter (stdout or otlp); empty, the default, turns it off.
	metrics.AddFlags(cmd.Flags())
	traces.AddFlags(cmd.Flags())
	jwt.AddFlags(cmd.Flags())
	addLedgerFlags(cmd.Flags())
	service.AddFlags(cmd.Flags())
	licence.AddFlags(cmd.Flags())
	publish.AddFlags(ServiceName, cmd.Flags())
	scheduler.AddFlags(cmd.Flags())

	return cmd
}

// defaultUIURL is the standalone frontend dev URL unless overridden by env.
func defaultUIURL() string {
	if v := os.Getenv("RECONCILIATION_UI_URL"); v != "" {
		return v
	}

	return "http://localhost:3003"
}

func runServer(version string) func(cmd *cobra.Command, args []string) error {
	return func(cmd *cobra.Command, args []string) error {
		options := make([]fx.Option, 0)
		options = append(options,
			ledgerClientModule(cmd),
			observefx.ResourceModuleFromFlags(cmd, observe.WithServiceVersion(version)),
			observefx.TracesModuleFromFlags(cmd),
			observefx.MetricsModuleFromFlags(cmd),
			authnfx.JWTModuleFromFlags(cmd),
		)

		listen, _ := cmd.Flags().GetString(listenFlag)
		uiURL, _ := cmd.Flags().GetString(uiURLFlag)
		auditEnabled, _ := cmd.Flags().GetBool(audit.AuditEnabledFlag)
		// Whether auth is enforced decides whether the API may trust the access
		// token's subject as the actor on a lifecycle write; authnfx.JWTModuleFromFlags
		// consumes the same flag but does not expose the answer to the graph.
		authEnabled, _ := cmd.Flags().GetBool(jwt.AuthEnabledFlag)
		options = append(options,
			fx.Supply(audit.Config{Enabled: auditEnabled}),
			fx.Supply(api.AuthConfig{Enabled: authEnabled}),
			api.HTTPModule(sharedapi.ServiceInfo{
				Version: version,
				Debug:   service.IsDebug(cmd),
			}, api.ModuleInfo{
				Version: version,
				Debug:   service.IsDebug(cmd),
				Name:    "reconciliation",
				Label:   "Reconciliation",
				Icon:    "scale",
				UIURL:   uiURL,
			}, listen),
			messagingfx.PublishModuleFromFlags(cmd, service.IsDebug(cmd)),
			authnfx.LicenceModuleFromFlags(cmd, ServiceName),
			scheduler.FXModuleFromFlags(cmd),
		)

		return service.New(cmd.OutOrStdout(), options...).Run(cmd)
	}
}
