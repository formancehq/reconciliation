package ledgerstate

import (
	"context"
	"errors"
	"fmt"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// OwnerKey is the ledger metadata key that marks a control ledger. Claim
// writes it atomically with the ledger's creation, and nothing else writes
// it: a ledger without it was not created by Reconciliation.
const OwnerKey = "reconciliation.control"

// OwnerValue names the layout the ledger was created for. A ledger marked
// with another value belongs to another layout version: it is refused, not
// adopted, until a migration handles it.
const OwnerValue = "rfc0022/v1"

// ErrNotOwned is returned when the control ledger exists but carries no
// Reconciliation marker: it may hold someone else's data.
var ErrNotOwned = errors.New("not a Reconciliation control ledger")

func stringValue(s string) *commonpb.MetadataValue {
	return &commonpb.MetadataValue{Type: &commonpb.MetadataValue_StringValue{StringValue: s}}
}

func ownerMetadata() map[string]*commonpb.MetadataValue {
	return map[string]*commonpb.MetadataValue{OwnerKey: stringValue(OwnerValue)}
}

// Claim makes sure the store's ledger is a control ledger created by
// Reconciliation, before anything is written to it. It creates the ledger
// when absent, with the layout's chart in STRICT mode and the marker in the
// same command. An existing ledger must carry the marker: Claim never marks
// a ledger it did not create, so pointing the store at a business ledger by
// mistake fails here instead of declaring a chart and indexes in it.
//
// Two replicas starting together both try to create; the second gets
// AlreadyExists (ignored by the client) and reads the first one's marker.
func (s *Store) Claim(ctx context.Context) error {
	if err := s.client.CreateLedgerWithMetadata(ctx, s.ledger, nil, s.layout.AccountTypes(),
		commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT, ownerMetadata()); err != nil {
		return fmt.Errorf("create control ledger %q: %w", s.ledger, err)
	}
	info, err := s.client.GetLedgerInfo(ctx, s.ledger)
	if err != nil {
		return fmt.Errorf("read control ledger %q: %w", s.ledger, err)
	}
	return checkOwner(s.ledger, info)
}

// checkOwner accepts a live, normal, STRICT ledger that carries this
// layout's marker.
func checkOwner(name string, info *commonpb.LedgerInfo) error {
	switch {
	case info == nil:
		return fmt.Errorf("control ledger %q: not found after creation", name)
	case info.GetDeletedAt() != nil:
		return fmt.Errorf("control ledger %q is deleted: choose another name", name)
	case info.GetMode() != commonpb.LedgerMode_LEDGER_MODE_NORMAL:
		return fmt.Errorf("control ledger %q is a %s ledger: it must be a normal one", name, info.GetMode())
	}
	marker, ok := info.GetMetadata()[OwnerKey]
	if !ok || marker.GetType() == nil {
		return fmt.Errorf("ledger %q: %w (no %q metadata): it was not created by Reconciliation and may hold other data; choose another name", name, ErrNotOwned, OwnerKey)
	}
	str, ok := marker.GetType().(*commonpb.MetadataValue_StringValue)
	if !ok {
		return fmt.Errorf("ledger %q: %w (%q is not a string)", name, ErrNotOwned, OwnerKey)
	}
	if str.StringValue != OwnerValue {
		return fmt.Errorf("control ledger %q was created for layout %q, this version uses %q: it needs a migration", name, str.StringValue, OwnerValue)
	}
	if mode := info.GetDefaultEnforcementMode(); mode != commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT {
		return fmt.Errorf("control ledger %q enforces its chart in mode %s: the layout needs STRICT", name, mode)
	}
	return nil
}
