package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/formancehq/reconciliation/internal/controlstate"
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

// GetCapture returns the capture of one evaluation of the rule. marker is the
// position of the claim marker committed with it: the marker comes first in the
// batch of the capture, so the capture is the rule's first one after it.
func (s *PortService) GetCapture(ctx context.Context, ruleID, evaluationID uuid.UUID, marker uint64) (*models.Capture, error) {
	page, _, err := s.visibleRecords(ctx, ruleID, controlstate.RecordQuery{Kind: "capture", After: marker, OldestFirst: true}, "", 1)
	if err != nil {
		return nil, err
	}
	if len(page) == 0 || page[0].Fields["evaluation"] != evaluationID.String() {
		return nil, fmt.Errorf("evaluation %s of rule %s: %w", evaluationID, ruleID, store.ErrNotFound)
	}
	c, err := captureOf(ruleID, page[0])
	return &c, err
}
