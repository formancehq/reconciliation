package ledgerstate

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// A claim marker (RFC 0022, Idempotency-Key storage) is one transaction with
// the reference claimRefPrefix+Ref, which posts one unit of the record asset
// from the gauge of the unit's first entity back to itself. It carries no
// record kind and no subject metadata, so Records and Feed never return it.
// Its fields are transaction metadata under claimMetaPrefix, written once with
// the marker and never changed.
const (
	claimRefPrefix  = "idem:"
	claimMetaPrefix = "cs_claim."
)

// claimRequest is the marker's transaction, first in its batch: a replay of
// a held Ref is refused on the marker before any other request.
func (s *Store) claimRequest(uow controlstate.UnitOfWork) (*servicepb.Request, error) {
	gauge, err := s.layout.Gauge(uow.Put[0].Key)
	if err != nil {
		return nil, err
	}
	return s.apply(&servicepb.CreateTransactionPayload{
		Reference:       claimRefPrefix + uow.Claim.Ref,
		Metadata:        commonpb.MetadataFromMap(claimMeta(uow.Claim.Fields)),
		ScriptReference: recordScript(gauge),
	}), nil
}

// claimMeta encodes fields as marker metadata.
func claimMeta(fields map[string]string) map[string]string {
	out := make(map[string]string, len(fields))
	for k, v := range fields {
		out[claimMetaPrefix+k] = v
	}
	return out
}

// claimFields decodes marker metadata back into fields.
func claimFields(md map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range md {
		if name, ok := strings.CutPrefix(k, claimMetaPrefix); ok {
			out[name] = v
		}
	}
	return out
}

// LookupClaim implements controlstate.ClaimStore through the transaction
// reference index, which Provision creates.
func (s *Store) LookupClaim(ctx context.Context, ref string) (controlstate.Claimed, bool, error) {
	tx, err := s.client.GetTransactionByReference(ctx, s.ledger, claimRefPrefix+ref)
	switch {
	case errors.Is(err, ledger.ErrTransactionNotFound):
		return controlstate.Claimed{}, false, nil
	case err != nil:
		return controlstate.Claimed{}, false, mapReadError(fmt.Errorf("lookup claim: %w", err))
	}
	fields := claimFields(commonpb.MetadataToMap(tx.GetMetadata()))
	return controlstate.Claimed{Claim: controlstate.Claim{Ref: ref, Fields: fields}, Seq: tx.GetId()}, true, nil
}

// claimHeld recognizes the refusal of a batch on a claim marker's reference:
// the ledger names the reference in the ErrorInfo metadata.
func claimHeld(st *status.Status) bool {
	for _, d := range st.Details() {
		info, ok := d.(*errdetails.ErrorInfo)
		if ok && info.GetDomain() == ledger.ErrorDomain && info.GetReason() == ledger.ReasonTransactionReferenceConflict {
			return strings.HasPrefix(info.GetMetadata()["reference"], claimRefPrefix)
		}
	}
	return false
}
