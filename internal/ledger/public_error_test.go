package ledger

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A transport error never shows where the Ledger runs; a refusal of the Ledger
// keeps its message.
func TestPublicError(t *testing.T) {
	dial := `connection error: desc = "transport: Error while dialing: dial tcp 10.4.7.12:8888: connect: connection refused"`
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"unavailable":       {status.Error(codes.Unavailable, dial), "the Ledger is unavailable"},
		"deadline":          {status.Error(codes.DeadlineExceeded, "context deadline exceeded"), "the Ledger did not answer in time"},
		"unauthenticated":   {status.Error(codes.Unauthenticated, "token of http://auth.internal"), "the Ledger refused the access of Reconciliation"},
		"no such ledger":    {status.Error(codes.NotFound, "not found"), "the ledger does not exist"},
		"another code":      {status.Error(codes.Internal, "stream 10.4.7.12"), "the Ledger answered an error (Internal)"},
		"a Ledger's reason": {withReason(t, codes.FailedPrecondition, "index not found: metadata[tag]", ErrorDomain, ReasonIndexNotFound), "index not found: metadata[tag]"},
	} {
		got := PublicError(fmt.Errorf("aggregate volumes on main: %w", c.err))
		assert.EqualError(t, got, "aggregate volumes on main: "+c.want, name)
		assert.Equal(t, status.Code(c.err), status.Code(got), "%s: the cause stays", name)
	}
	plain := errors.New("more than 50000 accounts")
	assert.Equal(t, plain, PublicError(plain), "an error of Reconciliation is written for the caller")
	assert.NoError(t, PublicError(nil))
}
