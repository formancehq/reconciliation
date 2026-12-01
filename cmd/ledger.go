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
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerschema"
	"github.com/formancehq/reconciliation/internal/ledgerstore"
	"github.com/formancehq/reconciliation/internal/scheduler"
	"github.com/formancehq/reconciliation/internal/templates"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.uber.org/fx"
)

// The control-ledger LedgerStore is the sole storage backend — assert it
// satisfies the service contract at the wiring seam (keeps the ledgerstore
// package from depending on the service layer).
var _ service.Store = (*ledgerstore.LedgerStore)(nil)

// addLedgerFlags registers the control-ledger transport + naming flags.
func addLedgerFlags(flags *pflag.FlagSet) {
	flags.String(ledgerAddressFlag, "127.0.0.1:8888", "Ledger v3 gRPC address (control-ledger + data-ledger reads)")
	flags.String(ledgerControlNameFlag, ledgerschema.DefaultControlLedger, "Name of the control-ledger holding reconciliation state")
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
	flags.String(auditSigningKeySeedFlag, "", "Ed25519 seed (base64 or hex) for signing control-ledger writes; empty generates one at boot and logs its seed")
	flags.String(eventsSinkURLFlag, "", "HTTP webhook URL for the ledger events sink (alert transition delivery); empty disables the sink")
	flags.String(eventsSinkSecretFlag, "", "Optional HMAC-SHA256 secret for the events sink X-Webhook-Signature header")
	flags.String(controlStoreFlag, controlStoreV3, "Control state storage: v3 (RFC 0022 layout, one account per entity, STRICT chart) or prototype (the earlier store)")
	flags.String(controlLedgerV3Flag, "recon-control", "Name of the control ledger of the v3 store; created STRICT with its chart when absent")
	flags.String(controlScriptsFlag, "stored", "How the v3 store sends Numscript: stored (programs saved at a pinned version, run by reference: 36% smaller batches), vars (constant programs with variables) or inline")
}

const (
	ledgerAuthScopesFlag    = "ledger-auth-scopes"
	ledgerAuthSuperuserFlag = "ledger-auth-superuser"
	controlStoreFlag        = "control-store"
	controlScriptsFlag      = "control-scripts"
	controlLedgerV3Flag     = "ledger-control-v3-name"
	controlStoreV3          = "v3"
	controlStoreProto       = "prototype"
)

// reconciliationEventsSinkName is the stable name of the webhook sink recon
// provisions. Per-sink cursor/status key off the name, so it must be constant
// across boots (the server is add-only: AddEventsSink skips an existing sink).
const reconciliationEventsSinkName = "reconciliation"

// reconciliationSinkEventTypes are the ledger event types that carry alert
// transitions. Current lifecycle and snooze/unsnooze writes are
// COMMITTED_TRANSACTION events because they append activity atomically. Metadata
// events remain subscribed for compatibility with older or direct writers.
func reconciliationSinkEventTypes() []commonpb.EventType {
	return []commonpb.EventType{
		commonpb.EventType_COMMITTED_TRANSACTION,
		commonpb.EventType_SAVED_METADATA,
		commonpb.EventType_DELETED_METADATA,
	}
}

// ledgerClientModule wires the ledger gRPC client (secure transport per F2),
// binds the LedgerStore as the sole service.Store, and provisions the
// control-ledger at startup.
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

			// Audit content-signing (EN-1930, Phase 1): load or mint the Ed25519
			// key recon signs every control-ledger write with, and attach it before
			// the client is shared. Registration with the ledger happens in the
			// provisioning hook below, before the first signed batch.
			signingKey, err := auditSigningKey(flagStr(cmd, auditSigningKeySeedFlag))
			if err != nil {
				return nil, err
			}
			client.UseSigningKey(&signingKey)
			if flagStr(cmd, auditSigningKeySeedFlag) == "" {
				// No pinned seed: a fresh key every boot, so entries signed now
				// cannot be verified after a restart. Warn — but NEVER log the seed:
				// the private half in centralized logs, next to the openly-served
				// public key, would let anyone with log access forge signed entries
				// and defeat the whole non-repudiation guarantee. Pin a key by
				// supplying --audit-signing-key-seed from a secrets manager (any
				// 32-byte base64/hex value, e.g. `openssl rand -base64 32`).
				logger.Infof("audit: generated an EPHEMERAL signing key %q (public key %s); it will not survive a restart — set --audit-signing-key-seed to pin one", signingKey.ID, signingKey.PublicKeyBase64())
			} else {
				logger.Infof("audit: signing control-ledger writes with key %q (public key %s)", signingKey.ID, signingKey.PublicKeyBase64())
			}

			lc.Append(fx.Hook{OnStop: func(context.Context) error { return client.Close() }})
			return client, nil
		}),

		controlStoreModule(cmd),

		// Provision the control-ledger (chart + metadata indexes + numscripts) at
		// startup. Idempotent: a restart against an existing ledger is a no-op.
		fx.Invoke(func(lc fx.Lifecycle, client *ledger.Client, logger v5log.Logger) {
			control := flagStr(cmd, ledgerControlNameFlag)
			lc.Append(fx.Hook{
				OnStart: func(ctx context.Context) error {
					// Register recon's signing key first, so provisioning and every
					// operational write after it commit as verifiable signed batches
					// (EN-1930). No-op when signing is disabled. Idempotent.
					if err := client.RegisterConfiguredSigningKey(ctx); err != nil {
						return fmt.Errorf("register audit signing key: %w", err)
					}

					if flagStr(cmd, controlStoreFlag) == controlStoreProto {
						prov := ledger.NewProvisioner(client, control, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT)
						if err := prov.Provision(ctx); err != nil {
							return err
						}
					}

					// Register the alert-transition delivery sink (RFC §4.4), when
					// configured. Idempotent and add-only, so a sink already
					// registered keeps its config; the sink delivers the
					// self-describing transition events (ED-1) to the webhook.
					if url := flagStr(cmd, eventsSinkURLFlag); url != "" {
						if err := client.AddEventsSink(ctx, ledger.EventSinkConfig{
							Name:       reconciliationEventsSinkName,
							Endpoint:   url,
							Secret:     flagStr(cmd, eventsSinkSecretFlag),
							EventTypes: reconciliationSinkEventTypes(),
						}); err != nil {
							return err // a misconfigured sink should fail boot loudly
						}

						logger.Infof("events sink %q → %s registered", reconciliationEventsSinkName, url)
					}

					return nil
				},
			})
		}),
	)
}

// controlStoreModule provides the service on the chosen control store: the
// controlstate port on the RFC 0022 layout (v3), or the prototype store.
func controlStoreModule(cmd *cobra.Command) fx.Option {
	switch store := flagStr(cmd, controlStoreFlag); store {
	case controlStoreProto:
		return fx.Options(
			fx.Provide(func(client *ledger.Client) service.Store {
				return ledgerstore.New(client, flagStr(cmd, ledgerControlNameFlag))
			}),
			api.PrototypeServiceModule(),
			// Expose the control-ledger name to the HTTP layer so the audit
			// handlers can scope the bucket-wide audit trail to recon's entries.
			fx.Supply(api.ControlLedger(flagStr(cmd, ledgerControlNameFlag))),
		)
	case controlStoreV3:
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
				lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
					if err := provisionV3(ctx, client, st, name, logger); err != nil {
						return err
					}
					logger.Infof("control store v3 on ledger %q (STRICT, RFC 0022 layout)", name)
					// Finish the sweeps a crash cut short. A failure is logged,
					// not fatal: the next start, deletion or tick runs them again.
					if port, ok := svc.(*service.PortService); ok {
						rec, err := port.Recover(ctx)
						if err != nil {
							logger.Errorf("startup recovery: %s", err)
						} else {
							logger.Infof("startup recovery: %d deleted rules finished (%d alerts closed), %d expired acceptances reopened", rec.DeletedRules, rec.AlertsClosed, rec.AcceptancesReopened)
						}
					}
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
	default:
		return fx.Error(fmt.Errorf("--%s must be %s or %s, got %q", controlStoreFlag, controlStoreV3, controlStoreProto, store))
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
	// Every write below is a signed batch: a scope-checking ledger refuses a
	// batch signed by a key it does not know. Registering is idempotent, and
	// the ledgerClientModule hook doing it too may run after this one.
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

// auditSigningKey resolves the Ed25519 key recon signs control-ledger writes
// with: rebuilt from the operator-supplied seed when set, otherwise freshly
// generated (dev/demo convenience — the caller logs the seed so it can be
// pinned).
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
