package ledgerstate

import (
	"context"
	"fmt"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/grpcprotocol"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// CheckProtocol asks the ledger, before anything else, which protocol it
// speaks. One that this build does not speak fails here with a clear message,
// instead of a FailedPrecondition on the first write. It returns the ledger's
// version.
func (s *Store) CheckProtocol(ctx context.Context) (version string, err error) {
	resp, err := s.client.Service().Discovery(ctx, &servicepb.DiscoveryRequest{})
	if err != nil {
		return "", mapReadError(fmt.Errorf("discovery: %w", err))
	}
	info := resp.GetServerInfo()
	if p := info.GetProtocolVersion(); p != grpcprotocol.Version {
		return info.GetVersion(), fmt.Errorf("%w: the ledger speaks gRPC protocol %q, this build speaks %q: deploy a matching pair", controlstate.ErrRejected, p, grpcprotocol.Version)
	}
	return info.GetVersion(), nil
}
