package engine

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
)

// LedgerResolver is the kernel's contract for ledger-backed sources. Reads are
// live: a single aggregate is internally consistent (one server-side snapshot),
// so a rule whose universe is one ledger read is skew-free. Cross-ledger reads
// are per-source (skew absorbed by tolerance) — the atomic multi-ledger cut is a
// future ledger primitive (EN-1480). The observed state is recorded in an
// immutable _recon capture (ADR-003). The production impl is
// internal/ledgerresolver over the ledger gRPC client; tests inject in-memory fakes.
type LedgerResolver interface {
	// AggregateBalance returns per-asset aggregate balance(s) for accounts
	// matched by query, read live.
	AggregateBalance(ctx context.Context, ledger string, query json.RawMessage) (map[string]*big.Int, error)

	// ListAccounts returns the accounts matched by the query, read live. Used for
	// templates that read a source account by account (stale_holds). The
	// engine enforces a max-accounts-scanned budget (passed as limit); the
	// resolver errors rather than truncating past it.
	ListAccounts(ctx context.Context, ledger string, query json.RawMessage, limit int) ([]Account, error)
}

// SourceRead names one ledger aggregate of a snapshot read.
type SourceRead struct {
	Ledger string
	Query  json.RawMessage
}

// SnapshotLedgerResolver is the optional batched read (Ledger EN-1480): every
// source is aggregated against one ledger snapshot, so sources on distinct
// ledgers, or split by metadata on one ledger, are compared at one cut. A
// resolver that cannot serve it returns ErrSnapshotReadUnsupported and the
// caller reads source by source (ADR-003).
type SnapshotLedgerResolver interface {
	AggregateBalances(ctx context.Context, reads []SourceRead) (SnapshotRead, error)
}

// SnapshotRead is one snapshot read: the balances in source order, the ledger
// log sequence they all reflect and, when the ledger signs reads, its
// attestation (Ledger EN-1873).
type SnapshotRead struct {
	Balances    []map[string]*big.Int
	LogSequence uint64
	// Attestation is nil when the ledger has no response-signing key.
	Attestation *ReadAttestation
}

// ReadAttestation is the ledger's signature over a snapshot read: the sources
// asked, the results, the log sequence and the audit-chain head (Ledger
// EN-1873). The resolver has verified it against the ledger's Discovery key
// before it reaches the engine; Signature and Payload are kept so anyone with
// that public key can verify it again from the evidence.
type ReadAttestation struct {
	KeyID         string
	Signature     []byte
	Payload       []byte
	AuditSequence uint64
	AuditHash     []byte
}

// ErrSnapshotReadUnsupported reports a ledger that cannot serve a snapshot
// read; callers fall back to per-source reads.
var ErrSnapshotReadUnsupported = errors.New("ledger snapshot read unsupported")

// Resolvers groups the resolver impls injected into Engine at construction.
// Optional resolvers (e.g. a future ExternalGL for heterogeneous sources, see
// ADR-001 §7) can be added here without breaking existing engines — they
// default to nil and the relevant builtin rejects with a clear error.
type Resolvers struct {
	Ledger LedgerResolver
}
