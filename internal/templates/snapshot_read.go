package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
)

// snapshotCut is what a pinned snapshot read records in source evidence: the
// log sequence every pinned source reflects and, when the ledger signs reads,
// its attestation (EN-1873). The zero value means no snapshot was taken.
type snapshotCut struct {
	Sequence    uint64
	Attestation *engine.ReadAttestation
}

// pinLedgerSources reads every ledger-kind source of a rule in one snapshot
// read when the resolver supports it (Ledger EN-1480), so the comparison is
// made at one cut instead of N reads at N log sequences. It returns resolvers
// whose AggregateBalance answers those sources from the snapshot, and the cut
// they reflect.
//
// A rule with fewer than two ledger-kind sources is already read at one cut,
// so it keeps the per-source path. account_metadata sources list accounts and
// stay outside the snapshot: a rule mixing them is not read at one cut. When
// the ledger cannot serve the batched read, the rule falls back to per-source
// reads and its tolerance absorbs the skew, as before (ADR-003).
func pinLedgerSources(ctx context.Context, specs []SourceSpec, resolvers engine.Resolvers) (engine.Resolvers, snapshotCut, error) {
	snapshot, ok := resolvers.Ledger.(engine.SnapshotLedgerResolver)
	if !ok {
		return resolvers, snapshotCut{}, nil
	}

	reads := make([]engine.SourceRead, 0, len(specs))
	index := make(map[snapshotKey]int, len(specs))
	for _, spec := range specs {
		if spec.kind() != SourceLedger {
			continue
		}
		key := snapshotKey{ledger: spec.Ledger, query: string(spec.Query)}
		if _, seen := index[key]; seen {
			continue
		}
		index[key] = len(reads)
		reads = append(reads, engine.SourceRead{Ledger: spec.Ledger, Query: spec.Query})
	}
	if len(reads) < 2 {
		return resolvers, snapshotCut{}, nil
	}

	read, err := snapshot.AggregateBalances(ctx, reads)
	if errors.Is(err, engine.ErrSnapshotReadUnsupported) {
		return resolvers, snapshotCut{}, nil
	}
	if err != nil {
		return engine.Resolvers{}, snapshotCut{}, fmt.Errorf("snapshot read of %d sources: %w", len(reads), err)
	}
	if len(read.Balances) != len(reads) {
		return engine.Resolvers{}, snapshotCut{}, fmt.Errorf("invariant: snapshot read returned %d balances for %d sources", len(read.Balances), len(reads))
	}

	pinned := resolvers
	pinned.Ledger = &pinnedLedgerResolver{
		LedgerResolver: resolvers.Ledger,
		balances:       read.Balances,
		index:          index,
	}

	return pinned, snapshotCut{Sequence: read.LogSequence, Attestation: read.Attestation}, nil
}

type snapshotKey struct {
	ledger string
	query  string
}

// pinnedLedgerResolver answers the aggregates of one snapshot read and
// delegates everything else to the live resolver.
type pinnedLedgerResolver struct {
	engine.LedgerResolver
	balances []map[string]*big.Int
	index    map[snapshotKey]int
}

func (p *pinnedLedgerResolver) AggregateBalance(ctx context.Context, ledgerName string, query json.RawMessage) (map[string]*big.Int, error) {
	i, ok := p.index[snapshotKey{ledger: ledgerName, query: string(query)}]
	if !ok {
		// Every ledger-kind source of the rule was pinned; a miss means the
		// caller read a source it did not declare.
		return nil, fmt.Errorf("invariant: source %s %s was not part of the rule's snapshot read", ledgerName, query)
	}

	return p.balances[i], nil
}
