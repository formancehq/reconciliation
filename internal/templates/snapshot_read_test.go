package templates

import (
	"context"
	"encoding/json"
	"math/big"
	"sync"
	"testing"

	"github.com/formancehq/reconciliation/internal/engine"
)

// settlingLedger models the Stack V4 case behind Ledger EN-1480: every
// settlement lands on the PSP ledger and on the product ledger in one write,
// so at any consistent cut the two balances are equal. A settlement lands
// after every live read, which is the interleaving that makes two per-source
// reads disagree.
type settlingLedger struct {
	mu          sync.Mutex
	settled     int64
	liveReads   int
	batchReads  int
	unsupported bool
}

func (l *settlingLedger) AggregateBalance(_ context.Context, _ string, _ json.RawMessage) (map[string]*big.Int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.liveReads++
	balance := map[string]*big.Int{"USD/2": big.NewInt(l.settled)}
	l.settled++ // a settlement lands before the next read

	return balance, nil
}

func (l *settlingLedger) ListAccounts(context.Context, string, json.RawMessage, int) ([]engine.Account, error) {
	return nil, nil
}

// snapshotSettlingLedger also serves the batched read: every source is read at
// the same settlement count, and the count is the log sequence.
type snapshotSettlingLedger struct {
	*settlingLedger
}

func (l snapshotSettlingLedger) AggregateBalances(_ context.Context, reads []engine.SourceRead) ([]map[string]*big.Int, uint64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unsupported {
		return nil, 0, engine.ErrSnapshotReadUnsupported
	}
	l.batchReads++
	out := make([]map[string]*big.Int, len(reads))
	for i := range reads {
		out[i] = map[string]*big.Int{"USD/2": big.NewInt(l.settled)}
	}
	seq := uint64(l.settled) + 1000
	l.settled++

	return out, seq, nil
}

// pspVsProduct is a zero-tolerance consensus between the PSP ledger written by
// Connectivity and the product ledger.
func pspVsProduct(t *testing.T) json.RawMessage {
	t.Helper()

	return mustJSON(t, SourceConsensusSpec{
		Sources: []V2NamedSource{
			v2LedgerSource("psp", "psp", `{"$match":{"address":"psp:cash"}}`, "USD/2"),
			v2LedgerSource("product", "product", `{"$match":{"address":"product:cash"}}`, "USD/2"),
		},
		Tolerances: Tolerances{"USD/2": "0"},
	})
}

func evaluatePSPVsProduct(t *testing.T, resolver engine.LedgerResolver) Outcome {
	t.Helper()
	eng, resolvers := newTestEngine(t, resolver)
	outcomes, err := NewSourceConsensus().Evaluate(context.Background(), pspVsProduct(t), eng, resolvers, engine.EvalInput{})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(outcomes) != 1 {
		t.Fatalf("outcomes = %+v, want one", outcomes)
	}

	return outcomes[0]
}

func TestSnapshotRead_PerSourceReadsRaiseAFalseBreak(t *testing.T) {
	t.Parallel()
	ledger := &settlingLedger{}

	outcome := evaluatePSPVsProduct(t, ledger)

	if outcome.Passed {
		t.Fatalf("per-source reads straddle a settlement: want a (false) break at zero tolerance, got pass %+v", outcome.Evidence)
	}
	if ledger.liveReads != 2 {
		t.Fatalf("live reads = %d, want 2", ledger.liveReads)
	}
}

func TestSnapshotRead_OneSnapshotIsExactAtZeroTolerance(t *testing.T) {
	t.Parallel()
	ledger := &settlingLedger{}

	outcome := evaluatePSPVsProduct(t, snapshotSettlingLedger{ledger})

	if !outcome.Passed {
		t.Fatalf("one snapshot read: want pass at zero tolerance, got %+v", outcome.Evidence)
	}
	if ledger.batchReads != 1 || ledger.liveReads != 0 {
		t.Fatalf("batch reads = %d, live reads = %d; want 1 and 0", ledger.batchReads, ledger.liveReads)
	}
	sources, ok := outcome.Evidence["sources"].([]map[string]any)
	if !ok || len(sources) != 2 {
		t.Fatalf("evidence sources = %#v", outcome.Evidence["sources"])
	}
	for _, source := range sources {
		if source["readSequence"] != uint64(1000) {
			t.Fatalf("source %v readSequence = %v, want 1000 on every source", source["id"], source["readSequence"])
		}
	}
}

func TestSnapshotRead_FallsBackWhenTheLedgerPredatesIt(t *testing.T) {
	t.Parallel()
	ledger := &settlingLedger{unsupported: true}

	outcome := evaluatePSPVsProduct(t, snapshotSettlingLedger{ledger})

	if outcome.Passed {
		t.Fatalf("fallback reads per source: want the ADR-003 behaviour (a break at zero tolerance), got pass")
	}
	if ledger.liveReads != 2 {
		t.Fatalf("live reads = %d, want the per-source fallback (2)", ledger.liveReads)
	}
}

func TestSnapshotRead_SingleSourceKeepsTheLivePath(t *testing.T) {
	t.Parallel()
	ledger := &settlingLedger{}
	eng, resolvers := newTestEngine(t, snapshotSettlingLedger{ledger})
	spec := mustJSON(t, BalanceBoundsSpec{
		Source: v2LedgerSource("psp", "psp", `{"$match":{"address":"psp:cash"}}`, "USD/2"),
		Bounds: map[string]BalanceBound{"USD/2": {Min: "0"}},
	})

	if _, err := NewBalanceBounds().Evaluate(context.Background(), spec, eng, resolvers, engine.EvalInput{}); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if ledger.batchReads != 0 || ledger.liveReads != 1 {
		t.Fatalf("batch reads = %d, live reads = %d; a single source is already one cut", ledger.batchReads, ledger.liveReads)
	}
}
