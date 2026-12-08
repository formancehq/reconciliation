package ledger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// TestAddAccountTypeIsAdditive: adding a type the ledger already has is a
// no-op, so provisioning an existing ledger converges; any other refusal
// surfaces.
func TestAddAccountTypeIsAdditive(t *testing.T) {
	typ := &commonpb.AccountType{Name: "gauge"}

	srv := &signingServer{}
	client := dialBufconn(t, srv)
	require.NoError(t, client.AddAccountType(context.Background(), "recon", typ))
	req := srv.lastApply(t).GetUnsigned().GetRequests()[0].GetAddAccountType()
	require.Equal(t, "recon", req.GetLedger())
	require.Equal(t, "gauge", req.GetAccountType().GetName())

	srv.applyErr = status.Error(codes.AlreadyExists, "account type gauge exists")
	require.NoError(t, client.AddAccountType(context.Background(), "recon", typ), "already there: converged")

	srv.applyErr = status.Error(codes.FailedPrecondition, "account type gauge holds accounts")
	require.Equal(t, codes.FailedPrecondition, status.Code(client.AddAccountType(context.Background(), "recon", typ)))
}
