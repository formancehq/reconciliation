package ledgerstate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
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
// from its subject's gauge back to itself. It carries no record kind and no
// subject metadata, so Records and Feed never return it. Its fields are
// transaction metadata under claimMetaPrefix, written once with the marker
// and never changed (controlstate.Claim bounds them, each and together,
// below the ledger's metadata limits).
const (
	claimRefPrefix  = "idem:"
	claimMetaPrefix = "cs_claim."
)

// claimRequest is the marker's transaction, first in its batch: a replay of
// a held Ref is refused on the marker before any other request.
func (s *Store) claimRequest(c *controlstate.Claim) (*servicepb.Request, error) {
	gauge, err := s.layout.Gauge(c.Subject)
	if err != nil {
		return nil, err
	}
	payload := &servicepb.CreateTransactionPayload{
		Reference: claimRefPrefix + c.Ref,
		Metadata:  commonpb.MetadataFromMap(claimMeta(c.Fields)),
	}
	s.setScript(payload, "cs_record", map[string]string{"gauge": gauge}, send(assetRecord, 1, gauge+" allowing unbounded overdraft", gauge))
	return s.apply(payload), nil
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

// claimOf reads a marker transaction.
func claimOf(tx *commonpb.Transaction) (controlstate.Claimed, error) {
	ref, ok := strings.CutPrefix(tx.GetReference(), claimRefPrefix)
	if !ok {
		return controlstate.Claimed{}, fmt.Errorf("%w: transaction %d is no claim marker", controlstate.ErrInvalid, tx.GetId())
	}
	return controlstate.Claimed{Ref: ref, Seq: tx.GetId(), Fields: claimFields(commonpb.MetadataToMap(tx.GetMetadata()))}, nil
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
	c, err := claimOf(tx)
	return c, err == nil, err
}

// ReadClaim implements controlstate.ClaimStore: a read by transaction ID,
// which needs no index.
func (s *Store) ReadClaim(ctx context.Context, seq uint64) (controlstate.Claimed, error) {
	tx, err := s.client.GetTransaction(ctx, s.ledger, seq)
	if errors.Is(err, ledger.ErrTransactionNotFound) {
		return controlstate.Claimed{}, fmt.Errorf("%w: %w", controlstate.ErrInvalid, err)
	}
	if err != nil {
		return controlstate.Claimed{}, mapReadError(fmt.Errorf("read claim: %w", err))
	}
	return claimOf(tx)
}

// claimedError recognizes the refusal of a batch on a claim marker's
// reference: the ledger names the reference and the transaction that holds
// it in the ErrorInfo metadata.
func claimedError(st *status.Status) (*controlstate.ClaimedError, bool) {
	for _, d := range st.Details() {
		info, ok := d.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != ledger.ErrorDomain || info.GetReason() != ledger.ReasonTransactionReferenceConflict {
			continue
		}
		ref, ok := strings.CutPrefix(info.GetMetadata()["reference"], claimRefPrefix)
		if !ok {
			return nil, false
		}
		seq, _ := strconv.ParseUint(info.GetMetadata()["existingTransactionId"], 10, 64)
		return &controlstate.ClaimedError{Ref: ref, Seq: seq}, true
	}
	return nil, false
}
