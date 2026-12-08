package service

import (
	"context"
	"fmt"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/google/uuid"
)

// The Idempotency-Key markers of the control ledger (RFC 0022). The HTTP
// layer binds a controlstate.ClaimIntent to the request's context; the
// service's first commit carries it. A replay reads the marker back and
// renders what the request acted on as it stands now: the marker names
// what a path parameter does not.
const (
	// ClaimRuleField names the rule a create made.
	ClaimRuleField = "rule"
	// ClaimEvaluationField names the evaluation a manual run made.
	ClaimEvaluationField = "evaluation"
)

// LookupClaim returns the marker that holds ref, and false when none does.
func (s *PortService) LookupClaim(ctx context.Context, ref string) (controlstate.Claimed, bool, error) {
	return s.cs.LookupClaim(ctx, ref)
}

// ReadClaim returns the marker at seq.
func (s *PortService) ReadClaim(ctx context.Context, seq uint64) (controlstate.Claimed, error) {
	return s.cs.ReadClaim(ctx, seq)
}

// CommitClaim records the outcome of a request that wrote nothing, such as
// a refused transition, on a marker of its own.
func (s *PortService) CommitClaim(ctx context.Context, in *controlstate.ClaimIntent, fields map[string]string) error {
	_, err := controlstate.CommitClaim(ctx, s.cs, in, fields)
	return err
}

// GetCapture returns the capture of one evaluation of the rule, or
// store.ErrNotFound. It reads the rule's captures newest first, so a recent
// evaluation is on the first page.
func (s *PortService) GetCapture(ctx context.Context, ruleID, evaluationID uuid.UUID) (*models.Capture, error) {
	if err := s.ruleHistoryVisible(ctx, ruleID); err != nil {
		return nil, err
	}
	_, seqKey := rulelife.Keys(ruleID.String())
	want := evaluationID.String()
	for cursor := ""; ; {
		page, next, err := s.cs.Records(ctx, seqKey, controlstate.RecordQuery{Kind: "capture"}, cursor, 0)
		if err != nil {
			return nil, err
		}
		for _, r := range page {
			if r.Fields["evaluation"] == want { // the capture record's field, as captureOf reads it
				c := captureOf(ruleID, r)
				return &c, nil
			}
		}
		if next == "" {
			return nil, fmt.Errorf("evaluation %s of rule %s: %w", evaluationID, ruleID, store.ErrNotFound)
		}
		cursor = next
	}
}
