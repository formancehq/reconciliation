//go:build it

package cmd

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIntegration_ServeAnswersAndStops runs the serve command as a
// deployment does, scheduler on, against a live Ledger: the whole fx graph
// starts, the operational endpoints answer, the API reads the control ledger,
// and cancelling the command stops it cleanly.
func TestIntegration_ServeAnswersAndStops(t *testing.T) {
	addr := os.Getenv("RECON_LEDGER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8888"
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	listen := l.Addr().String()
	require.NoError(t, l.Close())

	ctx, cancel := context.WithCancel(t.Context())
	root := NewRootCommand()
	root.SetArgs([]string{"serve",
		"--listen", listen,
		"--ledger-grpc-address", addr,
		"--ledger-insecure",
		"--" + controlLedgerV3Flag, "recon-it-serve-" + uuid.NewString(),
		"--scheduler-enabled",
		"--scheduler-interval", "1s",
		"--ui-url", "http://ui.example",
	})
	root.SetOut(&testWriter{t})
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	base := "http://" + listen
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		res, err := http.Get(base + "/_healthcheck")
		if assert.NoError(c, err) {
			_ = res.Body.Close()
			assert.Equal(c, http.StatusOK, res.StatusCode)
		}
	}, 30*time.Second, 100*time.Millisecond, "the service becomes healthy")

	var info struct {
		Name  string `json:"name"`
		UIURL string `json:"uiUrl"`
	}
	getJSON(t, base+"/_info", &info)
	require.Equal(t, "reconciliation", info.Name)
	require.Equal(t, "http://ui.example", info.UIURL)

	var rules struct {
		Cursor struct {
			Data []json.RawMessage `json:"data"`
		} `json:"cursor"`
	}
	getJSON(t, base+"/rules", &rules)
	require.Empty(t, rules.Cursor.Data, "a new control ledger holds no rule")

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err, "a cancelled serve stops cleanly")
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	res, err := http.Get(url)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode, url)
	require.NoError(t, json.NewDecoder(res.Body).Decode(out))
}

// testWriter sends the service's logs to the test log.
type testWriter struct{ t *testing.T }

func (w *testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(p))
	return len(p), nil
}
