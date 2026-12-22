//go:build it

package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// signingSeed is fixed, so a local Ledger kept between runs already knows the
// key: the Ledger takes an unsigned key registration only while it knows no
// key at all, and a fresh seed on a later run could not register.
func signingSeed() string {
	sum := sha256.Sum256([]byte("reconciliation signing integration test"))
	return hex.EncodeToString(sum[:])
}

// TestIntegration_SignedServeOnAClusterThatRequiresSignatures runs the serve
// command with a signing seed against a Ledger of its own, then makes the
// cluster require signatures (RFC 0022, M1):
//
//   - with a seed, startup registers the key, or finds it registered after a
//     restart, and every write is signed, provisioning and API writes alike;
//   - without one, startup refuses to run on a cluster that requires
//     signatures, and the Ledger refuses an unsigned write.
//
// require_signatures is cluster-wide and a registered key closes the Ledger's
// unsigned bootstrap window for good, so the test needs a Ledger no other
// test uses: RECON_LEDGER_SIGNING_ADDR.
func TestIntegration_SignedServeOnAClusterThatRequiresSignatures(t *testing.T) {
	addr := os.Getenv("RECON_LEDGER_SIGNING_ADDR")
	if addr == "" {
		t.Skip("set RECON_LEDGER_SIGNING_ADDR to a Ledger no other test uses")
	}
	ctx := t.Context()

	key, err := ledger.SigningKeyFromSeed(signingSeed())
	require.NoError(t, err)
	signed, err := ledger.NewClient(addr, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = signed.Close() })
	signed.UseSigningKey(&key)
	unsigned, err := ledger.NewClient(addr, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unsigned.Close() })

	// A run cut short may have left the policy on; only a signed request
	// turns it off once the cluster knows a key.
	// Two replicas register the same key at once: both must start.
	replica, err := ledger.NewClient(addr, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = replica.Close() })
	replica.UseSigningKey(&key)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []*ledger.Client{signed, replica} {
		wg.Go(func() { errs[i] = c.RegisterConfiguredSigningKey(ctx) })
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	require.NoError(t, ledgertest.SetSigningConfig(ctx, signed, false))

	control := "recon-it-signing-" + uuid.NewString()[:8]
	data := control + "-data"
	require.NoError(t, ledgertest.CreateLedger(ctx, signed, data, nil, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	t.Cleanup(func() {
		// Turn the policy off first, so a failure leaves the Ledger usable.
		bg := context.Background()
		assert.NoError(t, ledgertest.SetSigningConfig(bg, signed, false))
		_ = ledgertest.DeleteLedger(bg, signed, control)
		_ = ledgertest.DeleteLedger(bg, signed, data)
	})

	serveArgs := func(extra ...string) []string {
		return append([]string{
			"--ledger-grpc-address", addr,
			"--ledger-insecure",
			"--" + controlLedgerV3Flag, control,
			"--ui-url", "http://ui.example",
		}, extra...)
	}
	seed := "--" + auditSigningKeySeedFlag + "=" + signingSeed()

	// First start, signed, on a cluster that does not require signatures:
	// the key is registered and the control ledger provisioned with signed
	// writes.
	runServe(t, serveArgs(seed), func(string) {})
	keys, err := signed.ListSigningKeys(ctx)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(keys, func(k ledger.SigningKeyInfo) bool { return k.KeyID == key.ID }),
		"startup registers the configured key")

	// A key the cluster does not know cannot register itself once the cluster
	// has one: the Ledger refuses the unsigned registration (reason
	// MISSING_SIGNATURE), and startup says the operator must register it.
	other := sha256.Sum256([]byte("a key the cluster does not know"))
	err = serveOnce(t, serveArgs("--"+auditSigningKeySeedFlag+"="+hex.EncodeToString(other[:])))
	require.ErrorContains(t, err, "needs this public key registered by its operator")

	require.NoError(t, ledgertest.SetSigningConfig(ctx, signed, true))

	// Without a seed, startup stops before any write.
	err = serveOnce(t, serveArgs())
	require.ErrorIs(t, err, ledger.ErrSignaturesRequired)
	require.ErrorIs(t, unsigned.CheckSigningPolicy(ctx), ledger.ErrSignaturesRequired)
	require.NoError(t, signed.CheckSigningPolicy(ctx))

	// The Ledger refuses an unsigned write: the refusal the startup check
	// spares the operator.
	err = ledgertest.SaveAccountMetadataValues(ctx, unsigned, data, "users:1", map[string]*commonpb.MetadataValue{
		"note": {Type: &commonpb.MetadataValue_StringValue{StringValue: "unsigned"}},
	})
	require.Error(t, err, "a cluster that requires signatures refuses an unsigned write")
	st, _ := status.FromError(err)
	reason := ""
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			reason = info.GetReason()
		}
	}
	t.Logf("unsigned write: code %s, reason %q: %s", st.Code(), reason, st.Message())
	// Ledger main f919af17d, internal/adapter/grpcerr/signing.go:19.
	require.Equal(t, "MISSING_SIGNATURE", reason)
	require.Equal(t, codes.Unauthenticated, st.Code())

	// Restart, signed: the key is found registered (a blind unsigned
	// registration would now be refused), provisioning runs again, and an API
	// write commits as a signed batch.
	runServe(t, serveArgs(seed), func(base string) {
		rule := `{"name":"signed","templateKind":"balance_equation","templateSpec":{
			"sources":[{"id":"a","ledger":"` + data + `","query":{"$match":{"address":"a"}},"asset":"USD/2"},
			           {"id":"b","ledger":"` + data + `","query":{"$match":{"address":"b"}},"asset":"USD/2"}],
			"terms":[{"source":"a","coefficient":1},{"source":"b","coefficient":-1}]}}`
		res, err := http.Post(base+"/rules", "application/json", bytes.NewBufferString(rule))
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		var body bytes.Buffer
		_, _ = body.ReadFrom(res.Body)
		require.Equal(t, http.StatusCreated, res.StatusCode, body.String())

		var rules struct {
			Cursor struct {
				Data []json.RawMessage `json:"data"`
			} `json:"cursor"`
		}
		getJSON(t, base+"/rules", &rules)
		require.Len(t, rules.Cursor.Data, 1, "the signed rule is on the control ledger")
	})
}

// runServe starts the serve command, waits until it is healthy, runs check
// against its base URL, then stops it and requires a clean stop.
func runServe(t *testing.T, args []string, check func(base string)) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	listen := l.Addr().String()
	require.NoError(t, l.Close())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	root := NewRootCommand()
	root.SetArgs(append([]string{"serve", "--listen", listen}, args...))
	root.SetOut(&testWriter{t})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	base := "http://" + listen
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("serve stopped before it became healthy: %v", err)
		default:
		}
		if res, err := http.Get(base + "/_healthcheck"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		require.True(t, time.Now().Before(deadline), "the service becomes healthy within 30 s")
		time.Sleep(100 * time.Millisecond)
	}

	check(base)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err, "a cancelled serve stops cleanly")
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}
}

// serveOnce runs the serve command and returns its error, for a start that
// must fail.
func serveOnce(t *testing.T, args []string) error {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	listen := l.Addr().String()
	require.NoError(t, l.Close())

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root := NewRootCommand()
	root.SetArgs(append([]string{"serve", "--listen", listen}, args...))
	root.SetOut(&testWriter{t})

	return root.ExecuteContext(ctx)
}
