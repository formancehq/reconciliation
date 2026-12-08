package cmd

import (
	"github.com/spf13/cobra"

	"github.com/formancehq/go-libs/v5/pkg/service"
)

var (
	ServiceName = "reconciliation"
	Version     = "develop"
	BuildDate   = "-"
	Commit      = "-"
)

const (
	listenFlag = "listen"
	uiURLFlag  = "ui-url"

	// The Ledger v3 connection: control ledger and data ledgers. The transport
	// refuses an insecure connection unless --ledger-insecure is set (F2).
	ledgerAddressFlag       = "ledger-grpc-address"
	ledgerAuthKeyIDFlag     = "ledger-auth-key-id"
	ledgerAuthKeyFileFlag   = "ledger-auth-key-file"
	ledgerAuthSubjectFlag   = "ledger-auth-subject"
	ledgerTLSCAFlag         = "ledger-tls-ca-file"
	ledgerTLSCertFlag       = "ledger-tls-cert-file"
	ledgerTLSKeyFlag        = "ledger-tls-key-file"
	ledgerTLSServerNameFlag = "ledger-tls-server-name"
	ledgerTLSSkipVerifyFlag = "ledger-tls-insecure-skip-verify"
	ledgerInsecureFlag      = "ledger-insecure"

	// Audit content-signing (EN-1930): the Ed25519 seed reconciliation signs its
	// control-ledger writes with, so the ledger stores an externally-verifiable
	// signature on each entry. Distinct from the ledger-auth JWT above, which
	// authenticates the transport ("who is calling"); this signs the batch bytes
	// ("this content came from recon, unaltered"). Signing is optional: without a
	// seed, from the environment (AUDIT_SIGNING_KEY_SEED) or a file, the writes
	// are unsigned, and startup stops on a cluster that requires signatures. A
	// key generated at boot changes on every restart, so its signatures cannot be
	// verified later and a ledger that already holds a key refuses the new one;
	// only the explicit development flag allows it.
	auditSigningKeySeedFlag      = "audit-signing-key-seed"
	auditSigningKeySeedFileFlag  = "audit-signing-key-seed-file"
	auditSigningKeyEphemeralFlag = "audit-signing-key-ephemeral"
)

func NewRootCommand() *cobra.Command {
	cmd := &cobra.Command{}

	cobra.EnableTraverseRunHooks = true

	serveCmd := newServeCommand(Version)
	cmd.AddCommand(serveCmd)
	versionCmd := newVersionCommand()
	cmd.AddCommand(versionCmd)
	return cmd
}

func Execute() {
	service.Execute(NewRootCommand())
}
