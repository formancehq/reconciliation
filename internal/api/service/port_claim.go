package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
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
// store.ErrNotFound. marker is the position of the claim marker committed with
// the evaluation, zero when unknown: the marker is first in the evaluation's
// batch and the batch claims the rule's sequence, so the capture is the
// rule's first capture after it, one record read alongside the rule check.
// Without a marker, or when that record is another evaluation, it reads the
// rule's captures newest first.
func (s *PortService) GetCapture(ctx context.Context, ruleID, evaluationID uuid.UUID, marker uint64) (*models.Capture, error) {
	want := evaluationID.String()
	if marker > 0 {
		page, _, err := s.visibleRecords(ctx, ruleID, controlstate.RecordQuery{Kind: "capture", After: marker, OldestFirst: true}, "", 1)
		if err != nil {
			return nil, err
		}
		if c, ok, err := captureNamed(ruleID, page, want); err != nil || ok {
			return c, err
		}
	} else if err := s.ruleHistoryVisible(ctx, ruleID); err != nil {
		return nil, err
	}
	_, seqKey := rulelife.Keys(ruleID.String())
	for cursor := ""; ; {
		page, next, err := s.cs.Records(ctx, seqKey, controlstate.RecordQuery{Kind: "capture"}, cursor, 0)
		if err != nil {
			return nil, portErr(err)
		}
		if c, ok, err := captureNamed(ruleID, page, want); err != nil || ok {
			return c, err
		}
		if next == "" {
			return nil, fmt.Errorf("evaluation %s of rule %s: %w", evaluationID, ruleID, store.ErrNotFound)
		}
		cursor = next
	}
}

// captureNamed returns the capture record of evaluation want in page.
func captureNamed(ruleID uuid.UUID, page []controlstate.Recorded, want string) (*models.Capture, bool, error) {
	for _, r := range page {
		if r.Fields["evaluation"] == want { // the capture record's field, as captureOf reads it
			c, err := captureOf(ruleID, r)
			if err != nil {
				return nil, false, err
			}
			return &c, true, nil
		}
	}
	return nil, false, nil
}
