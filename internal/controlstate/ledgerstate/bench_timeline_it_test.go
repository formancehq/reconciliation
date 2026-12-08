//go:build it

package ledgerstate_test

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// TestIntegration_BenchTimelineWindow measures what a time bound costs a
// rule's timeline. The ledger materializes the timestamp index over the whole
// window, every rule's transactions included, before it keeps the rule's
// records: the cost grows with the control ledger's transactions in the
// window. RECON_BENCH_RULES rules (64) commit RECON_BENCH_RECORDS captures
// (20000) in all; one of them is read, first page of 15, with no bound, a
// window over everything, the last tenth, the first tenth, and an open start.
// One capture in RECON_BENCH_NOTABLE_EVERY (10) of each rule is a change
// (notable=true), which the changes view reads: a steady rule has few, so the
// first page of changes may have to go through every capture of the rule.
//
// Run with RECON_BENCH=1; RECON_BENCH_REPS sets the reads per point.
func TestIntegration_BenchTimelineWindow(t *testing.T) {
	if os.Getenv("RECON_BENCH") == "" {
		t.Skip("set RECON_BENCH=1")
	}
	store, _, _ := newStore(t, Generic{NS: "tw", ProjectRecords: map[string][]string{"capture": {"period"}, "": {"notable"}}}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT)
	ctx := t.Context()
	rules, records, reps := envInt("RECON_BENCH_RULES", 64), envInt("RECON_BENCH_RECORDS", 20000), envInt("RECON_BENCH_REPS", 20)
	every := envInt("RECON_BENCH_NOTABLE_EVERY", 10)
	keys := make([]controlstate.Key, rules)
	for i := range keys {
		keys[i] = controlstate.Key{Kind: "eval", ID: uuid.NewString()}
		_, err := store.Commit(ctx, controlstate.UnitOfWork{IdempotencyKey: uuid.NewString(),
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(keys[i])},
			Put:    []controlstate.Write{{Key: keys[i], Fields: map[string]string{"n": "0"}}}})
		require.NoError(t, err)
	}
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, rules)
	for i, k := range keys {
		wg.Go(func() {
			version := controlstate.Version(1)
			for n := i; n < records; n += rules {
				fields := map[string]string{"n": fmt.Sprint(n), "period": "p"}
				if (n/rules)%every == 0 {
					fields["notable"] = "true"
				}
				_, err := store.Commit(ctx, controlstate.UnitOfWork{IdempotencyKey: uuid.NewString(),
					Expect:  []controlstate.Precondition{{Key: k, Version: version}},
					Put:     []controlstate.Write{{Key: k, Fields: map[string]string{"n": fmt.Sprint(n)}}},
					Records: []controlstate.Record{{Kind: "capture", Subject: k, Fields: fields}}})
				if err != nil {
					errs <- err
					return
				}
				version++
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	end := time.Now()
	span := end.Sub(start)
	t.Logf("filled %d captures over %d rules in %s (%.0f commits/s), one change in %d captures of a rule",
		records, rules, span.Round(time.Millisecond), float64(records)/span.Seconds(), every)
	target := keys[0]
	for _, point := range []struct {
		name string
		q    controlstate.RecordQuery
	}{
		{"no bound", controlstate.RecordQuery{}},
		{"changes, no bound", controlstate.RecordQuery{Match: map[string]string{"notable": "true"}}},
		{"whole window", controlstate.RecordQuery{From: start, To: end.Add(time.Second)}},
		{"last tenth", controlstate.RecordQuery{From: end.Add(-span / 10)}},
		{"first tenth", controlstate.RecordQuery{From: start, To: start.Add(span / 10)}},
		{"open start, to the middle", controlstate.RecordQuery{To: start.Add(span / 2)}},
		{"changes, whole window", controlstate.RecordQuery{Match: map[string]string{"notable": "true"}, From: start, To: end.Add(time.Second)}},
	} {
		var lat latencies
		var got int
		for range reps {
			s := time.Now()
			page, _, err := store.Records(ctx, target, point.q, "", 15)
			lat.add(time.Since(s))
			require.NoError(t, err)
			got = len(page)
		}
		t.Logf("%-28s p50 %7.1f ms  p95 %7.1f ms  (%d records on the page)", point.name,
			float64(lat.pct(0.50).Microseconds())/1000, float64(lat.pct(0.95).Microseconds())/1000, got)
	}
}
