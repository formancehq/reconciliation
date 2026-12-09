package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// countingAccounts streams more accounts than fit in the HTTP/2 flow-control
// window, so a handler whose client stops reading blocks in Send until the
// client cancels the stream. It counts the handlers that started and ended.
type countingAccounts struct {
	servicepb.UnimplementedBucketServiceServer
	started, ended atomic.Int32
}

func (s *countingAccounts) ListAccounts(_ *servicepb.ListAccountsRequest, stream grpc.ServerStreamingServer[commonpb.Account]) error {
	s.started.Add(1)
	defer s.ended.Add(1)
	pad := &commonpb.MetadataValue{Type: &commonpb.MetadataValue_StringValue{StringValue: strings.Repeat("x", 4096)}}
	for i := range 200 {
		if err := stream.Send(&commonpb.Account{Address: fmt.Sprintf("a:%04d", i), Metadata: map[string]*commonpb.MetadataValue{"pad": pad}}); err != nil {
			return err
		}
	}
	return nil
}

// TestAStoppedAccountReadClosesItsStream: a read that stops before the end of
// the stream, past the accounts budget or once a query is validated, closes
// the stream, so the Ledger's handler ends. The scheduler reads under a
// context that lasts as long as the process: an open stream would otherwise
// hold a Ledger read until shutdown, one more on every tick.
func TestAStoppedAccountReadClosesItsStream(t *testing.T) {
	srv := &countingAccounts{}
	reader := NewReader(dialBufconn(t, srv))
	query := json.RawMessage(`{"$match":{"address":"a:*"}}`)

	_, err := reader.ListAccounts(context.Background(), "data", query, 1)
	require.ErrorContains(t, err, "accounts budget")
	require.NoError(t, reader.ValidateQuery(context.Background(), "data", query))

	require.Eventually(t, func() bool { return srv.ended.Load() == 2 }, 5*time.Second, 10*time.Millisecond,
		"handlers started %d, ended %d", srv.started.Load(), srv.ended.Load())
}
