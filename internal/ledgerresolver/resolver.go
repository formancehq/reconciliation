// Package ledgerresolver adapts the ledger gRPC live reader to the engine's
// LedgerResolver contract (ADR-003). It is the bridge that keeps internal/ledger
// engine-free and internal/engine transport-free: it imports both and maps the
// engine-free ledger.Account onto engine.Account.
package ledgerresolver

import (
	"context"
	"encoding/json"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
)

// Resolver reads ledger sources live via a ledger.Reader, satisfying
// engine.LedgerResolver.
type Resolver struct {
	reader *ledger.Reader
}

// New builds a Resolver over the given reader.
func New(reader *ledger.Reader) *Resolver {
	return &Resolver{reader: reader}
}

// AggregateBalance passes through — the reader already returns the per-asset
// aggregate as map[string]*big.Int (no engine type to convert).
func (r *Resolver) AggregateBalance(ctx context.Context, ledgerName string, query json.RawMessage) (map[string]*big.Int, error) {
	return r.reader.AggregateBalance(ctx, ledgerName, query)
}

// ListAccounts reads each matched account live and maps the engine-free
// ledger.Account onto engine.Account. The budget (limit) is enforced mid-stream
// by the reader.
func (r *Resolver) ListAccounts(ctx context.Context, ledgerName string, query json.RawMessage, limit int) ([]engine.Account, error) {
	accts, err := r.reader.ListAccounts(ctx, ledgerName, query, limit)
	if err != nil {
		return nil, err
	}

	return toEngineAccounts(accts), nil
}

// ListHoldings reads the accounts that hold asset live and maps them onto
// engine.Holdings. The budget (limit) is enforced mid-stream by the reader.
func (r *Resolver) ListHoldings(ctx context.Context, ledgerName string, query json.RawMessage, asset string, limit int) (engine.Holdings, error) {
	read, err := r.reader.ListHoldings(ctx, ledgerName, query, asset, limit)
	if err != nil {
		return engine.Holdings{}, err
	}
	out := engine.Holdings{Filter: read.Filter, Accounts: make([]engine.Holding, len(read.Accounts))}
	for i, a := range read.Accounts {
		out.Accounts[i] = engine.Holding(a)
	}
	return out, nil
}

// ValidateHoldingsQuery is ValidateQuery for a source read by ListHoldings.
func (r *Resolver) ValidateHoldingsQuery(ctx context.Context, ledgerName string, query json.RawMessage, asset string) error {
	return r.reader.ValidateHoldingsQuery(ctx, ledgerName, query, asset)
}

// ValidateQuery passes through to the reader's create-time query guard. It is
// deliberately outside engine.LedgerResolver (the kernel's read contract) — the
// service type-asserts for it, so only the production resolver carries it and
// in-memory test fakes stay minimal.
func (r *Resolver) ValidateQuery(ctx context.Context, ledgerName string, query json.RawMessage) error {
	return r.reader.ValidateQuery(ctx, ledgerName, query)
}

// toEngineAccounts maps the engine-free ledger.Account view onto engine.Account.
func toEngineAccounts(accts []ledger.Account) []engine.Account {
	out := make([]engine.Account, len(accts))
	for i, a := range accts {
		out[i] = engine.Account{
			Address:  a.Address,
			Ledger:   a.Ledger,
			Metadata: a.Metadata,
		}
	}

	return out
}

// Compile-time proof the adapter satisfies the kernel's Tier-1 contract.
var _ engine.LedgerResolver = (*Resolver)(nil)
