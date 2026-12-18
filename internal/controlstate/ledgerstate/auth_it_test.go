//go:build it

package ledgerstate_test

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerauth"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// authLedger returns a client of the scope-checking ledger at
// RECON_LEDGER_AUTH_ADDR (TLS required, Ed25519 keys). RECON_LEDGER_AUTH_DIR
// holds server.crt and one <keyId>.seed per key.
func authLedger(t *testing.T, keyID string, scopes []string) *ledger.Client {
	t.Helper()
	addr, dir := os.Getenv("RECON_LEDGER_AUTH_ADDR"), os.Getenv("RECON_LEDGER_AUTH_DIR")
	if addr == "" || dir == "" {
		t.Skip("set RECON_LEDGER_AUTH_ADDR and RECON_LEDGER_AUTH_DIR")
	}
	cfg := ledgerauth.Config{
		Address: addr, TLS: ledgerauth.TLSConfig{CAFile: filepath.Join(dir, "server.crt")},
		AuthKeyID: keyID, AuthKeyFile: filepath.Join(dir, keyID+".seed"), AuthSubject: "reconciliation-it", AuthScopes: scopes,
	}
	creds, opts, err := cfg.Build()
	require.NoError(t, err)
	c, err := ledger.NewClient(addr, creds, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// staticToken sends one bearer token on every call.
type staticToken string

func (s staticToken) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(s)}, nil
}
func (staticToken) RequireTransportSecurity() bool { return true }

// TestIntegration_LeastPrivilegeScopes runs the control store's whole cycle
// with the default scopes on a scope-checking ledger, and checks what the
// ledger refuses: the former god claim, and provisioning without its scopes.
func TestIntegration_LeastPrivilegeScopes(t *testing.T) {
	ctx := t.Context()
	recon := authLedger(t, "recon", ledgerauth.DefaultScopes)
	name := "auth-" + uuid.NewString()[:8]

	store := ledgerstate.New(recon, name, ledgerstate.Recon{})
	store.SetScriptMode(ledgerstate.ScriptsStored) // the default: needs WriteLedger to save, WriteTransaction to run
	_, err := store.Discover(ctx)
	require.NoError(t, err)
	require.NoError(t, ledgertest.CreateLedger(ctx, recon, name, nil, ledgerstate.Recon{}.AccountTypes(), commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT))
	require.NoError(t, store.Provision(ctx))

	rid := uuid.NewString()
	_, err = rulelife.Create(ctx, store, rid, map[string]string{"template": "balance_bounds"}, uuid.NewString(), nil)
	require.NoError(t, err)
	run := alertlife.Run{RuleID: rid, Period: "continuous", At: time.Now(), Trigger: "manual"}
	sum, err := alertlife.Evaluate(ctx, store, run, func(context.Context, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{{Fingerprint: "asset:USD/2", Amount: "-500"}}, nil
	}, 3)
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Opened)
	alerts, err := store.List(ctx, rulelife.KindAlert, map[string]string{alertlife.FieldRule: rid})
	require.NoError(t, err)
	require.Len(t, alerts, 1)
	_, seq := rulelife.Keys(rid)
	recs, _, err := store.Records(ctx, seq, controlstate.RecordQuery{Kind: "capture"}, "", 10)
	require.NoError(t, err)
	require.Len(t, recs, 1)

	// The runtime scopes run the service, and cannot provision.
	runtime := authLedger(t, "runtime", ledgerauth.RuntimeScopes)
	rstore := ledgerstate.New(runtime, name, ledgerstate.Recon{})
	rstore.SetScriptMode(ledgerstate.ScriptsStored)
	run.At = time.Now()
	_, err = alertlife.Evaluate(ctx, rstore, run, func(context.Context, []string) ([]alertlife.Outcome, error) {
		return []alertlife.Outcome{{Fingerprint: "asset:USD/2", Amount: "-500"}}, nil
	}, 3)
	require.NoError(t, err, "an evaluation needs only the runtime scopes")
	err = ledgertest.CreateLedger(ctx, runtime, "denied-"+uuid.NewString()[:8], nil, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "creating a ledger needs WriteLedger: %v", err)

	// A token that claims more than its key allows is refused outright.
	greedy := authLedger(t, "runtime", ledgerauth.DefaultScopes)
	_, err = greedy.Service().GetLedger(ctx, &servicepb.GetLedgerRequest{Ledger: name})
	assert.Contains(t, []codes.Code{codes.PermissionDenied, codes.Unauthenticated}, status.Code(err), "%v", err)

	// The former token: god=true, no scope. Ledger v3 ignores god.
	seed, err := os.ReadFile(filepath.Join(os.Getenv("RECON_LEDGER_AUTH_DIR"), "recon.seed"))
	require.NoError(t, err)
	raw, err := hex.DecodeString(strings.TrimSpace(string(seed)))
	require.NoError(t, err)
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: ed25519.NewKeyFromSeed(raw)}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "recon"))
	require.NoError(t, err)
	tok, err := jwt.Signed(sig).Claims(jwt.Claims{Subject: "reconciliation", IssuedAt: jwt.NewNumericDate(time.Now()), Expiry: jwt.NewNumericDate(time.Now().Add(time.Minute))}).
		Claims(map[string]any{"god": true}).Serialize()
	require.NoError(t, err)
	creds, _, err := ledgerauth.Config{Address: os.Getenv("RECON_LEDGER_AUTH_ADDR"), TLS: ledgerauth.TLSConfig{CAFile: filepath.Join(os.Getenv("RECON_LEDGER_AUTH_DIR"), "server.crt")}}.Build()
	require.NoError(t, err)
	god, err := ledger.NewClient(os.Getenv("RECON_LEDGER_AUTH_ADDR"), creds, grpc.WithPerRPCCredentials(staticToken(tok)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = god.Close() })
	_, err = god.Service().GetLedger(ctx, &servicepb.GetLedgerRequest{Ledger: name})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "god is not a ledger claim: %v", err)
	_, err = ledgerstate.New(god, name, ledgerstate.Recon{}).Load(ctx, controlstate.Key{Kind: rulelife.KindRule, ID: rid})
	assert.Error(t, err, "the former token cannot even read")
}
