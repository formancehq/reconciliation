//go:build it

package ledgerstate_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// TestIntegration_BenchEvaluations measures the commit of an evaluation,
// twice: RECON_BENCH_WORKERS rules in parallel, each evaluation a sequence
// write, an alert transition (open/ack/resolve cycle) and K=20 occurrences.
func TestIntegration_BenchEvaluations(t *testing.T) {
	if os.Getenv("RECON_BENCH") == "" {
		t.Skip("set RECON_BENCH=1")
	}
	ctx := t.Context()
	workers, reps, k := envInt("RECON_BENCH_WORKERS", 16), envInt("RECON_BENCH_REPS", 30), 20
	for pass := range 2 {
		store, _, _ := newStore(t, Generic{NS: "sm"}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT)
		type rule struct {
			seq, moving controlstate.Key
			alerts      []controlstate.Key
		}
		rules := make([]*rule, workers)
		for w := range rules {
			r := &rule{seq: controlstate.Key{Kind: "eval", ID: uuid.NewString()}, moving: controlstate.Key{Kind: "alert", ID: uuid.NewString()}}
			setup := controlstate.UnitOfWork{IdempotencyKey: uuid.NewString(),
				Expect: []controlstate.Precondition{controlstate.ExpectAbsent(r.seq)},
				Put:    []controlstate.Write{{Key: r.seq, Fields: map[string]string{"n": "0"}}}}
			for range k {
				a := controlstate.Key{Kind: "alert", ID: uuid.NewString()}
				r.alerts = append(r.alerts, a)
				setup.Expect = append(setup.Expect, controlstate.ExpectAbsent(a))
				setup.Put = append(setup.Put, controlstate.Write{Key: a, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"OPEN": 1}})
			}
			_, err := store.Commit(ctx, setup)
			require.NoError(t, err)
			rules[w] = r
		}
		cycle := []map[string]int64{{"OPEN": 1, "OCC": 1}, {"OPEN": -1, "ACK": 1}, {"ACK": -1}}
		var lat latencies
		errs := make(chan error, workers)
		start := time.Now()
		for _, r := range rules {
			go func() {
				for i := range reps {
					v := controlstate.Version(i + 1)
					uow := controlstate.UnitOfWork{IdempotencyKey: uuid.NewString(),
						Expect: []controlstate.Precondition{{Key: r.seq, Version: v}, {Key: r.moving, Version: controlstate.Version(i)}},
						Put: []controlstate.Write{{Key: r.seq, Fields: map[string]string{"n": fmt.Sprint(v)}},
							{Key: r.moving, Fields: map[string]string{"step": fmt.Sprint(i)}, Move: cycle[i%3]}},
						Records: []controlstate.Record{{Kind: "capture", Subject: r.seq, Fields: map[string]string{"verdict": "fail"}},
							{Kind: "activity", Subject: r.moving, Fields: map[string]string{"action": "x"}}}}
					for _, a := range r.alerts {
						uow.Expect = append(uow.Expect, controlstate.Precondition{Key: a, Version: v})
						uow.Put = append(uow.Put, controlstate.Write{Key: a, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"OCC": 1}})
					}
					s := time.Now()
					if _, err := store.Commit(ctx, uow); err != nil {
						errs <- err
						return
					}
					lat.add(time.Since(s))
				}
				errs <- nil
			}()
		}
		for range workers {
			require.NoError(t, <-errs)
		}
		elapsed := time.Since(start)
		total := workers * reps
		t.Logf("pass %d %5.0f evaluations/s  p50 %6.1f ms  p95 %6.1f ms  (%d evaluations, %d tx each)", pass+1,
			float64(total)/elapsed.Seconds(), float64(lat.pct(0.50).Microseconds())/1000, float64(lat.pct(0.95).Microseconds())/1000, total, k+2)
	}
}
