package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/formancehq/go-libs/api"
	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// writeLedgerReadError answers a failed read of the Ledger on the audit and
// introspection routes. An outage answers 503, never an empty list that would
// read as "nothing there"; what is missing answers 404; a refused query 400.
// Anything else is logged and answers 500 without the Ledger's internals.
func writeLedgerReadError(w http.ResponseWriter, r *http.Request, what string, err error) {
	code := codes.Unknown
	var withStatus interface{ GRPCStatus() *status.Status }
	if errors.As(err, &withStatus) {
		code = withStatus.GRPCStatus().Code()
	}
	switch code {
	case codes.NotFound:
		api.NotFound(w, fmt.Errorf("%s: not found", what))
	case codes.InvalidArgument, codes.FailedPrecondition, codes.OutOfRange:
		api.BadRequest(w, ErrValidation, fmt.Errorf("%s: %s", what, status.Convert(err).Message()))
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
		v5log.FromContext(r.Context()).Errorf("%s: %v", what, err)
		api.WriteErrorResponse(w, http.StatusServiceUnavailable, ErrUnavailable, fmt.Errorf("%s: the ledger is unavailable", what))
	default:
		v5log.FromContext(r.Context()).Errorf("%s: %v", what, err)
		api.WriteErrorResponse(w, http.StatusInternalServerError, "INTERNAL", fmt.Errorf("%s failed", what))
	}
}
