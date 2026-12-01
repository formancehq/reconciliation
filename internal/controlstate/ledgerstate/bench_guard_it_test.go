//go:build it

package ledgerstate_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestIntegration_BenchOccurrenceGuard measures what guarding an occurrence
// costs: the commit of one evaluation (its capture claims the sequence) with
// K failing fingerprints whose alerts are already open, so each is a bump.
//
//	none: the bump alone (the state before the guard)
//	hold: the bump proves the alert holds its OPEN unit, in its own transaction
//	guard: a TRANSIENT version guard per alert, one more transaction each
//
// Run with RECON_BENCH=1; RECON_BENCH_REPS sets the commits per point.
func TestIntegration_BenchOccurrenceGuard(t *testing.T) {
	if os.Getenv("RECON_BENCH") == "" {
		t.Skip("set RECON_BENCH=1")
	}
	store, _, _ := newStore(t, ledgerstate.Generic{NS: "gb"}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT)
	ctx := t.Context()
	reps := envInt("RECON_BENCH_REPS", 30)
	for _, k := range []int{1, 20, 100} {
		seq := controlstate.Key{Kind: "eval", ID: uuid.NewString()}
		alerts := make([]controlstate.Key, k)
		setup := controlstate.UnitOfWork{IdempotencyKey: uuid.NewString(),
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(seq)},
			Put:    []controlstate.Write{{Key: seq, Fields: map[string]string{"n": "0"}}}}
		for i := range alerts {
			alerts[i] = controlstate.Key{Kind: "alert", ID: uuid.NewString()}
			setup.Expect = append(setup.Expect, controlstate.ExpectAbsent(alerts[i]))
			setup.Put = append(setup.Put, controlstate.Write{Key: alerts[i], Fields: map[string]string{"status": "open"}, Move: map[string]int64{"OPEN": 1}})
		}
		_, err := store.Commit(ctx, setup)
		require.NoError(t, err)
		version := controlstate.Version(1)
		for _, mode := range []string{"none", "hold", "guard"} {
			var lat latencies
			for range reps {
				uow := controlstate.UnitOfWork{IdempotencyKey: uuid.NewString(),
					Expect:  []controlstate.Precondition{{Key: seq, Version: version}},
					Put:     []controlstate.Write{{Key: seq, Fields: map[string]string{"n": fmt.Sprint(version)}}},
					Records: []controlstate.Record{{Kind: "capture", Subject: seq, Fields: map[string]string{"verdict": "fail"}}}}
				for _, a := range alerts {
					b := controlstate.Bump{Key: a, Add: map[string]int64{"OCC": 1}, Live: map[string]string{"lastSeenAt": time.Now().String()}}
					switch mode {
					case "hold":
						b.Hold = "OPEN"
					case "guard":
						uow.Expect = append(uow.Expect, controlstate.Precondition{Key: a, Version: 1})
					}
					uow.Bumps = append(uow.Bumps, b)
				}
				start := time.Now()
				_, err := store.Commit(ctx, uow)
				lat.add(time.Since(start))
				require.NoError(t, err)
				version++
			}
			t.Logf("K=%3d %-5s p50 %6.1f ms  p95 %6.1f ms  (%d commits)", k, mode,
				float64(lat.pct(0.50).Microseconds())/1000, float64(lat.pct(0.95).Microseconds())/1000, reps)
		}
	}
}

// TestIntegration_BenchOccurrenceGuardLoad is the same comparison under load:
// RECON_BENCH_WORKERS rules (16) evaluated in parallel, each with K=20
// occurrences, RECON_BENCH_REPS commits per rule.
func TestIntegration_BenchOccurrenceGuardLoad(t *testing.T) {
	if os.Getenv("RECON_BENCH") == "" {
		t.Skip("set RECON_BENCH=1")
	}
	store, _, _ := newStore(t, ledgerstate.Generic{NS: "gl"}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT)
	ctx := t.Context()
	workers, reps, k := envInt("RECON_BENCH_WORKERS", 16), envInt("RECON_BENCH_REPS", 30), 20
	for _, mode := range []string{"none", "hold", "guard"} {
		type rule struct {
			seq     controlstate.Key
			alerts  []controlstate.Key
			version controlstate.Version
		}
		rules := make([]*rule, workers)
		for w := range rules {
			r := &rule{seq: controlstate.Key{Kind: "eval", ID: uuid.NewString()}, version: 1}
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
		var lat latencies
		errs := make(chan error, workers)
		start := time.Now()
		for _, r := range rules {
			go func() {
				for range reps {
					uow := controlstate.UnitOfWork{IdempotencyKey: uuid.NewString(),
						Expect:  []controlstate.Precondition{{Key: r.seq, Version: r.version}},
						Put:     []controlstate.Write{{Key: r.seq, Fields: map[string]string{"n": fmt.Sprint(r.version)}}},
						Records: []controlstate.Record{{Kind: "capture", Subject: r.seq, Fields: map[string]string{"verdict": "fail"}}}}
					for _, a := range r.alerts {
						b := controlstate.Bump{Key: a, Add: map[string]int64{"OCC": 1}}
						switch mode {
						case "hold":
							b.Hold = "OPEN"
						case "guard":
							uow.Expect = append(uow.Expect, controlstate.Precondition{Key: a, Version: 1})
						}
						uow.Bumps = append(uow.Bumps, b)
					}
					s := time.Now()
					if _, err := store.Commit(ctx, uow); err != nil {
						errs <- err
						return
					}
					lat.add(time.Since(s))
					r.version++
				}
				errs <- nil
			}()
		}
		for range workers {
			require.NoError(t, <-errs)
		}
		elapsed := time.Since(start)
		total := workers * reps
		t.Logf("%-5s %5.0f evaluations/s  p50 %6.1f ms  p95 %6.1f ms  (%d evaluations x %d occurrences, %d workers)", mode,
			float64(total)/elapsed.Seconds(), float64(lat.pct(0.50).Microseconds())/1000, float64(lat.pct(0.95).Microseconds())/1000, total, k, workers)
	}
}

// TestIntegration_BenchScriptModes compares the script modes under the same
// load: RECON_BENCH_WORKERS rules in parallel, each evaluation a sequence
// write, an alert transition (open/ack/resolve cycle) and K=20 occurrences
// with their hold.
func TestIntegration_BenchScriptModes(t *testing.T) {
	if os.Getenv("RECON_BENCH") == "" {
		t.Skip("set RECON_BENCH=1")
	}
	ctx := t.Context()
	workers, reps, k := envInt("RECON_BENCH_WORKERS", 16), envInt("RECON_BENCH_REPS", 30), 20
	for _, mode := range []string{"inline", "vars", "stored", "inline", "vars", "stored"} {
		m, err := ledgerstate.ParseScriptMode(mode)
		require.NoError(t, err)
		store, _, _ := newStore(t, ledgerstate.Generic{NS: "sm"}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT)
		store.SetScriptMode(m)
		require.NoError(t, store.Provision(ctx))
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
						uow.Bumps = append(uow.Bumps, controlstate.Bump{Key: a, Add: map[string]int64{"OCC": 1}, Hold: "OPEN"})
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
		t.Logf("%-6s %5.0f evaluations/s  p50 %6.1f ms  p95 %6.1f ms  (%d evaluations, %d tx each)", mode,
			float64(total)/elapsed.Seconds(), float64(lat.pct(0.50).Microseconds())/1000, float64(lat.pct(0.95).Microseconds())/1000, total, k+2)
	}
}
