//go:build it

package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A cluster that does not require signatures takes an unsigned client: the
// policy check reads GetSigningConfig and lets it start (RFC 0022, M1).
func TestIntegration_UnsignedClientOnAClusterThatAllowsIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client, err := NewClient(itAddr(), nil)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	require.False(t, client.Signs())
	require.NoError(t, client.CheckSigningPolicy(ctx))
}
