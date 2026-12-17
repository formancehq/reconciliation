package templates

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledgerschema"
)

// SourceKind discriminates how a source produces its per-asset amount. It is an
// optional discriminator on SourceSpec, defaulting to "ledger" so existing specs
// (which omit it) stay valid — the non-breaking seam ADR-001 §7 reserved.
type SourceKind string

const (
	// SourceLedger (default) reads the posting-derived aggregate balance of a
	// ledger account set (ledger + query).
	SourceLedger SourceKind = "ledger"
	// SourceAccountMetadata reads a scalar synced into account metadata (a
	// "mirror" account whose balance an external connector writes as a metadata
	// value, not as postings). The value of metadataKey — a base-10 integer in
	// the explicitly declared asset's minor units — is summed across the matched
	// accounts. The key is opaque and need not contain the asset code. Reconciles
	// the *sync* against a ledger balance.
	SourceAccountMetadata SourceKind = "account_metadata"
)

// SourceSpec is a reusable, typed descriptor of "where to read a per-asset
// amount from". It is the shared primitive under source_parity: a template
// composes one or more sources and expresses its invariant over their resolved
// balances.
//
// Kind selects the read shape (default "ledger"). For "account_metadata",
// MetadataKey + Asset are required and the amount comes from metadata rather
// than postings. One source describes one metadata key / asset pair.
type SourceSpec struct {
	Kind   SourceKind      `json:"kind,omitempty"`
	Ledger string          `json:"ledger,omitempty"`
	Query  json.RawMessage `json:"query,omitempty"`

	// account_metadata only. MetadataKey is opaque: the asset is declared
	// independently and is not inferred from the key.
	MetadataKey string `json:"metadataKey,omitempty"`
	Asset       string `json:"asset,omitempty"`

	// Holdings is set by a template that reads the source account by account
	// (engine.LedgerResolver.ListHoldings), so the create-time guard probes
	// that read. It is not part of a spec.
	Holdings bool `json:"-"`
}

// kind returns the effective kind, defaulting an empty discriminator to ledger.
func (s SourceSpec) kind() SourceKind {
	if s.Kind == "" {
		return SourceLedger
	}
	return s.Kind
}

// validateAs keeps the stable machine field path separate from the label shown
// to an operator: the message names the source by its label, and the field by
// its path in the spec, such as sources[0].asset.
func (s SourceSpec) validateAs(field, label string) error {
	if s.Ledger == "" {
		return fmt.Errorf("%w: Source %s is missing a ledger (field: %s.ledger)", ErrInvalidSpec, label, field)
	}
	// A query with no predicate ({}, "") would read the whole ledger, whose
	// balances sum to zero: it counts as missing.
	if ledgerschema.IsEmptyQuery(s.Query) {
		return fmt.Errorf("%w: Source %s is missing a query (field: %s.query)", ErrInvalidSpec, label, field)
	}
	switch s.kind() {
	case SourceLedger:
		// ledger + query suffice.
	case SourceAccountMetadata:
		// The asset is checked by the caller (V2NamedSource.validateAt),
		// which knows whether the source fans out.
		if s.MetadataKey == "" {
			return fmt.Errorf("%w: Source %s is missing metadataKey for kind %q (field: %s.metadataKey)", ErrInvalidSpec, label, SourceAccountMetadata, field)
		}
	default:
		return fmt.Errorf("%w: Source %s kind %q must be one of %q, %q (field: %s.kind)", ErrInvalidSpec, label, s.Kind, SourceLedger, SourceAccountMetadata, field)
	}
	return nil
}

// aggregate reads a ledger source's per-asset aggregate, live (ADR-003): one
// internally consistent snapshot. An account_metadata source is read by
// resolveV2Source, and is never a wildcard.
func (s SourceSpec) aggregate(ctx context.Context, resolvers engine.Resolvers) (map[string]*big.Int, error) {
	return resolvers.Ledger.AggregateBalance(ctx, s.Ledger, s.Query)
}
