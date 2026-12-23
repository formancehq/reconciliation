package engine

import (
	"context"
	"encoding/json"
	"math/big"
)

// LedgerResolver is the kernel's contract for ledger-backed sources. Reads are
// live: a single aggregate is internally consistent (one server-side snapshot),
// so a rule whose universe is one ledger read is skew-free. Cross-ledger reads
// are per-source (skew absorbed by tolerance) — the atomic multi-ledger cut is a
// future ledger primitive (EN-1480). The observed state is recorded in an
// immutable control-ledger capture (ADR-003). ledger.Reader implements it over
// gRPC; tests inject in-memory fakes.
type LedgerResolver interface {
	// AggregateBalance returns per-asset aggregate balance(s) for accounts
	// matched by query, read live.
	AggregateBalance(ctx context.Context, ledger string, query json.RawMessage) (map[string]*big.Int, error)

	// ListAccounts returns the accounts matched by the query, read live. Used for
	// sources read account by account (account_metadata). Past limit, the
	// accounts budget of the evaluation, it errors and never truncates.
	ListAccounts(ctx context.Context, ledger string, query json.RawMessage, limit int) ([]Account, error)

	// ListHoldings returns the accounts matched by query that hold asset now,
	// in address order, each with its volumes in that asset. It is the read of
	// a template that checks each account alone. Over limit it errors, as
	// ListAccounts does. A large answer takes several pages, each read from
	// its own snapshot: one account's figures agree with each other, and two
	// accounts' figures can be a moment apart.
	ListHoldings(ctx context.Context, ledger string, query json.RawMessage, asset string, limit int) ([]Holding, error)
}
