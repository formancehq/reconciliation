package cmd

import (
	"cmp"
	"context"
	"fmt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"os"
	"strings"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"github.com/formancehq/reconciliation/internal/api"
	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledgerauth"
	"github.com/formancehq/reconciliation/internal/scheduler"
	"github.com/formancehq/reconciliation/internal/templates"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.uber.org/fx"
)

// addLedgerFlags registers the control-ledger transport + naming flags.
func addLedgerFlags(flags *pflag.FlagSet) {
	flags.String(ledgerAddressFlag, "127.0.0.1:8888", "Ledger v3 gRPC address (control-ledger + data-ledger reads)")
	flags.String(ledgerAuthKeyIDFlag, "", "Ed25519 signing key ID (JWT kid) for ledger request signing")
	flags.String(ledgerAuthKeyFileFlag, "", "Path to the Ed25519 seed file for ledger request signing")
	flags.String(ledgerAuthSubjectFlag, "reconciliation", "JWT subject for ledger request signing")
	flags.StringSlice(ledgerAuthScopesFlag, ledgerauth.DefaultScopes, "Ledger scopes the signed JWT claims (least privilege by default; the ledger's key config must allow them)")
	flags.Bool(ledgerAuthSuperuserFlag, false, "Claim superuser mode instead of scopes (the ledger must declare the key superuser); for local setups")
	flags.String(ledgerTLSCAFlag, "", "PEM CA bundle to verify the ledger server certificate")
	flags.String(ledgerTLSCertFlag, "", "PEM client certificate for mTLS to the ledger")
	flags.String(ledgerTLSKeyFlag, "", "PEM client key for mTLS to the ledger")
	flags.String(ledgerTLSServerNameFlag, "", "Override the TLS server name for the ledger handshake")
	flags.Bool(ledgerTLSSkipVerifyFlag, false, "Disable ledger TLS certificate verification (dev only)")
	flags.Bool(ledgerInsecureFlag, false, "Allow a plaintext, unauthenticated ledger connection (local/dev only)")
	flags.String(auditSigningKeySeedFlag, "", "Ed25519 seed (base64 or hex) for signing control-ledger writes; prefer the AUDIT_SIGNING_KEY_SEED environment variable or --"+auditSigningKeySeedFileFlag+" to keeping it in the command line")
	flags.String(auditSigningKeySeedFileFlag, "", "Path to a file holding the Ed25519 seed (base64 or hex) for signing control-ledger writes")
	flags.Bool(auditSigningKeyEphemeralFlag, false, "Development only: sign with a key generated at boot when no seed is set; its signatures cannot be verified after a restart. Without a seed or this flag, writes are unsigned")
	flags.String(controlLedgerV3Flag, "recon-control", "Name of the control ledger of the v3 store; created STRICT with its chart when absent")
	flags.String(controlScriptsFlag, "stored", "How the v3 store sends Numscript: stored (programs saved at a pinned version, run by reference: 36% smaller batches), vars (constant programs with variables) or inline")
}

const (
	ledgerAuthScopesFlag    = "ledger-auth-scopes"
	ledgerAuthSuperuserFlag = "ledger-auth-superuser"
	controlScriptsFlag      = "control-scripts"
	controlLedgerV3Flag     = "ledger-control-v3-name"
)

// ledgerClientModule wires the ledger gRPC client (secure transport per F2)
// and the service on the control ledger, which startup provisions.
func ledgerClientModule(cmd *cobra.Command) fx.Option {
	return fx.Options(
		fx.Provide(func(lc fx.Lifecycle, logger v5log.Logger) (*ledger.Client, error) {
			cfg := ledgerauth.Config{
				Address:       flagStr(cmd, ledgerAddressFlag),
				AllowInsecure: flagBool(cmd, ledgerInsecureFlag),
				AuthKeyID:     flagStr(cmd, ledgerAuthKeyIDFlag),
				AuthKeyFile:   flagStr(cmd, ledgerAuthKeyFileFlag),
				AuthSubject:   flagStr(cmd, ledgerAuthSubjectFlag),
				AuthScopes:    flagStrings(cmd, ledgerAuthScopesFlag),
				AuthSuperuser: flagBool(cmd, ledgerAuthSuperuserFlag),
				TLS: ledgerauth.TLSConfig{
					CAFile:             flagStr(cmd, ledgerTLSCAFlag),
					CertFile:           flagStr(cmd, ledgerTLSCertFlag),
					KeyFile:            flagStr(cmd, ledgerTLSKeyFlag),
					ServerName:         flagStr(cmd, ledgerTLSServerNameFlag),
					InsecureSkipVerify: flagBool(cmd, ledgerTLSSkipVerifyFlag),
				},
			}

			creds, dialOpts, err := cfg.Build()
			if err != nil {
				return nil, err
			}

			client, err := ledger.NewClient(cfg.Address, creds, dialOpts...)
			if err != nil {
				return nil, err
			}

			// Audit content-signing (EN-1930) is optional (RFC 0022, M1): with a
			// seed, every control-ledger write is signed; without one, writes
			// are unsigned, which a cluster that requires signatures refuses at
			// startup (CheckSigningPolicy in provisionV3). Registration with the
			// ledger happens in the provisioning hook, before the first write.
			seed, err := auditSigningSeed(flagStr(cmd, auditSigningKeySeedFlag), flagStr(cmd, auditSigningKeySeedFileFlag))
			if err != nil {
				return nil, err
			}
			ephemeral, _ := cmd.Flags().GetBool(auditSigningKeyEphemeralFlag)
			switch {
			case seed == "" && !ephemeral:
				logger.Infof("audit: no signing seed, control-ledger writes are unsigned")
			default:
				signingKey, err := auditSigningKey(seed)
				if err != nil {
					return nil, err
				}
				client.UseSigningKey(&signingKey)
				if seed == "" {
					// Development only: a fresh key every boot, so entries signed now
					// cannot be verified after a restart. Never log the seed: the
					// private half in centralized logs, next to the openly served
					// public key, would let anyone with log access forge signed entries.
					logger.Infof("audit: generated an EPHEMERAL signing key %q (public key %s) because --%s is set; it will not survive a restart", signingKey.ID, signingKey.PublicKeyBase64(), auditSigningKeyEphemeralFlag)
				} else {
					logger.Infof("audit: signing control-ledger writes with key %q (public key %s)", signingKey.ID, signingKey.PublicKeyBase64())
				}
			}

			lc.Append(fx.Hook{OnStop: func(context.Context) error { return client.Close() }})
			return client, nil
		}),

		controlStoreModule(cmd),
	)
}

// controlStoreModule provides the service on the controlstate port, on the
// RFC 0022 control ledger layout.
func controlStoreModule(cmd *cobra.Command) fx.Option {
	{
		name := flagStr(cmd, controlLedgerV3Flag)
		return fx.Options(
			fx.Supply(api.ControlLedger(name)),
			fx.Provide(func(client *ledger.Client) (*ledgerstate.Store, error) {
				mode, err := ledgerstate.ParseScriptMode(flagStr(cmd, controlScriptsFlag))
				if err != nil {
					return nil, err
				}
				st := ledgerstate.New(client, name, ledgerstate.Recon{})
				st.SetScriptMode(mode)
				return st, nil
			}),
			fx.Provide(func(st *ledgerstate.Store, client *ledger.Client, eng *engine.Engine, reg *templates.Registry, res engine.Resolvers) backend.Service {
				return service.NewPortService(st, eng, reg, res,
					service.WithPortInstance(instanceName()),
					service.WithTransactionChecker(service.LedgerTransactions{Client: client}))
			}),
			fx.Invoke(func(lc fx.Lifecycle, st *ledgerstate.Store, client *ledger.Client, svc backend.Service, logger v5log.Logger) {
				recoverCtx, stopRecover := context.WithCancel(context.Background())
				lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
					if err := provisionV3(ctx, client, st, name, logger); err != nil {
						return err
					}
					logger.Infof("control store v3 on ledger %q (STRICT, RFC 0022 layout)", name)
					// Finish the sweeps a crash cut short, in the background:
					// the walk reads every rule, which may outlast the start
					// budget. A failure is logged, not fatal. The next start
					// or a second DELETE finishes a deletion sweep; the next
					// tick or start, an expiry sweep.
					if port, ok := svc.(*service.PortService); ok {
						go func() {
							rec, err := port.Recover(recoverCtx)
							if err != nil {
								logger.Errorf("startup recovery: %d rules failed: %s", rec.Failed, err)
							}
							logger.Infof("startup recovery: %d deleted rules finished (%d alerts closed), %d expired acceptances reopened, %d rules failed", rec.DeletedRules, rec.AlertsClosed, rec.AcceptancesReopened, rec.Failed)
						}()
					}
					return nil
				}, OnStop: func(context.Context) error {
					stopRecover()
					return nil
				}})
			}),
			fx.Invoke(func(lc fx.Lifecycle, st *ledgerstate.Store, svc backend.Service, pub message.Publisher, logger v5log.Logger) {
				port, ok := svc.(*service.PortService)
				if !ok {
					return
				}
				// Without a broker, go-libs publishes into an in-memory channel
				// nobody reads: the relay would move its cursor past events
				// no consumer saw. The events wait in the control ledger
				// instead, and go out once a broker is configured.
				if run, reason := relayMode(cmd); !run {
					logger.Infof("alert events: the relay is off on this replica: %s; events wait in the control ledger", reason)
					return
				}
				relay := service.NewEventRelay(st, pub, port)
				runCtx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				lc.Append(fx.Hook{
					OnStart: func(context.Context) error {
						go func() {
							defer close(done)
							relay.Run(runCtx, func(err error) { logger.Errorf("alert events relay: %s", err) })
						}()
						logger.Infof("alert events: relay on, topic %q", service.EventTopic)
						return nil
					},
					OnStop: func(ctx context.Context) error {
						cancel()
						select {
						case <-done:
						case <-ctx.Done():
						}
						return nil
					},
				})
			}),
		)
	}
}

// provisionV3 claims the control ledger (creates it in STRICT mode with the
// Reconciliation marker, or checks an existing one carries the marker), then
// declares the chart and indexes the store reads through. A ledger without
// the marker, or not STRICT, is refused before anything is written to it.
func provisionV3(ctx context.Context, client *ledger.Client, st *ledgerstate.Store, name string, logger v5log.Logger) error {
	// Protocol and cluster policy first: an incompatible ledger fails here,
	// with a clear message, before any write.
	d, err := st.Discover(ctx)
	if err != nil {
		return err
	}
	// A cluster that requires signatures refuses every unsigned write: stop
	// here with an actionable error rather than on the first write.
	if err := client.CheckSigningPolicy(ctx); err != nil {
		return err
	}
	// With a key, every write below is a signed batch: a scope-checking
	// ledger refuses a batch signed by a key it does not know. Registering is
	// idempotent, and the ledgerClientModule hook doing it too may run after
	// this one. Without a key it does nothing.
	if err := client.RegisterConfiguredSigningKey(ctx); err != nil {
		if status.Code(err) == codes.Unauthenticated && strings.Contains(err.Error(), "missing signature") {
			// The ledger takes an unsigned registration only while it has no
			// key at all (bootstrap). On a shared cluster the platform
			// registers this key (RFC 0022, UQ5).
			return fmt.Errorf("register audit signing key: the ledger already has signing keys, so it needs this public key registered by its operator: %w", err)
		}
		return fmt.Errorf("register audit signing key: %w", err)
	}
	logger.Infof("ledger %s, protocol %s; metadata limits %d B per value, %d B per entity; idempotency keys kept %s",
		d.ServerVersion, d.ProtocolVersion, d.Limits.ValueBytes, d.Limits.EntityBytes, d.Limits.IdempotencyTTL)
	// Ownership before any write: a ledger Reconciliation did not create is
	// refused, whatever its chart.
	if err := st.Claim(ctx); err != nil {
		return fmt.Errorf("%w (--%s)", err, controlLedgerV3Flag)
	}
	return st.Provision(ctx)
}

// relayMode tells whether this replica runs the event relay, and why not.
// It needs a real broker, and it runs where the scheduler runs (RFC 0022,
// One scheduler): every other replica would read the same records and
// publish the same events again. A commit made on another replica is
// published at the relay's next poll, two seconds at most.
func relayMode(cmd *cobra.Command) (bool, string) {
	switch {
	case !brokerEnabled(cmd):
		return false, "no broker configured"
	case !scheduler.Enabled(cmd):
		return false, "this replica does not run the scheduler"
	}
	return true, ""
}

// brokerEnabled reports whether a real broker is configured for publishing.
func brokerEnabled(cmd *cobra.Command) bool {
	for _, f := range []string{publish.PublisherHttpEnabledFlag, publish.PublisherNatsEnabledFlag, publish.PublisherKafkaEnabledFlag, publish.PublisherSnsEnabledFlag} {
		if on, _ := cmd.Flags().GetBool(f); on {
			return true
		}
	}
	return false
}

// instanceName names this replica in the scheduler's idempotency keys.
func instanceName() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s-%d", cmp.Or(host, "recon"), os.Getpid())
}

// auditSigningSeed returns the configured seed: the flag or its environment
// variable, or the content of the seed file. Setting both is refused.
func auditSigningSeed(seed, file string) (string, error) {
	if file == "" {
		return seed, nil
	}
	if seed != "" {
		return "", fmt.Errorf("audit signing key: set the seed or --%s, not both", auditSigningKeySeedFileFlag)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("audit signing key: read --%s: %w", auditSigningKeySeedFileFlag, err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", fmt.Errorf("audit signing key: %s is empty", file)
	}
	return s, nil
}

// auditSigningKey resolves the Ed25519 key recon signs control-ledger writes
// with: rebuilt from the seed when set, otherwise freshly generated, which the
// caller allows only with --audit-signing-key-ephemeral.
func auditSigningKey(seed string) (ledger.SigningKey, error) {
	if seed != "" {
		key, err := ledger.SigningKeyFromSeed(seed)
		if err != nil {
			return ledger.SigningKey{}, fmt.Errorf("audit signing key: %w", err)
		}
		return key, nil
	}

	key, err := ledger.GenerateSigningKey()
	if err != nil {
		return ledger.SigningKey{}, fmt.Errorf("audit signing key: %w", err)
	}
	return key, nil
}

func flagStr(cmd *cobra.Command, name string) string {
	v, _ := cmd.Flags().GetString(name)
	return v
}

func flagStrings(cmd *cobra.Command, name string) []string {
	v, _ := cmd.Flags().GetStringSlice(name)
	return v
}

func flagBool(cmd *cobra.Command, name string) bool {
	v, _ := cmd.Flags().GetBool(name)
	return v
}

var (
	_ backend.Service         = (*service.PortService)(nil)
	_ scheduler.TickService   = (*service.PortService)(nil)
	_ ledgerstateStoreChecked = (*ledgerstate.Store)(nil)
)

// ledgerstateStoreChecked keeps the adapter's capabilities the service
// detects at run time (the gauge read) visible at the wiring seam.
type ledgerstateStoreChecked interface {
	Gauges(ctx context.Context, keys ...controlstate.Key) (map[controlstate.Key]map[string]int64, error)
}
