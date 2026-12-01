//go:build it

package ledgerstate_test

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"time"
)

// The benchmarks run with RECON_BENCH=1 and size themselves from the
// environment. The prototype-against-v3 layout benchmark of 2026-11-27 lived
// here; its results are in docs/technical/control-ledger-layout-spike.md and
// the prototype it compared with is on feat/reconciliation-ledger-v3.

func envInt(name string, def int) int {
	var v int
	if _, err := fmt.Sscan(os.Getenv(name), &v); err != nil || v <= 0 {
		return def
	}
	return v
}

type latencies struct {
	mu sync.Mutex
	d  []time.Duration
}

func (l *latencies) add(d time.Duration) { l.mu.Lock(); l.d = append(l.d, d); l.mu.Unlock() }
func (l *latencies) pct(p float64) time.Duration {
	if len(l.d) == 0 {
		return 0
	}
	s := slices.Clone(l.d)
	slices.Sort(s)
	return s[min(len(s)-1, int(float64(len(s))*p))]
}
func (l *latencies) String() string {
	return fmt.Sprintf("n=%d p50=%s p95=%s p99=%s", len(l.d), l.pct(.5).Round(10*time.Microsecond), l.pct(.95).Round(10*time.Microsecond), l.pct(.99).Round(10*time.Microsecond))
}
