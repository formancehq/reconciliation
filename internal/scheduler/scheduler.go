// Package scheduler runs cron-scheduled rule evaluations in-process.
//
// A goroutine ticks once per interval, lists the rules that are not deleted,
// reopens their expired acceptances, and evaluates each rule that is on and
// whose cron expression came due in the last tick window, for the cron instant
// it came due at. It is the automated counterpart to the on-demand
// POST /rules/{id}/evaluate.
//
// Several replicas are safe: tick.Commit lands one capture per rule and tick,
// whatever the number of schedulers. The event relay runs on the scheduler's
// replica, so run it on one replica to avoid duplicate messages; see
// docs/technical/scheduler.md.
package scheduler

import (
	"context"
	"fmt"
	"sync"
	"time"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
)

// defaultShutdownGrace bounds how long a stopping scheduler waits for the
// evaluations already in flight.
//
// An evaluation commits its capture and every alert transition in one unit of
// work, so cancelling it leaves no partial state. It still loses the run: the
// control read the ledgers and recorded nothing for that tick, which is the
// silent-non-execution failure this product exists to catch.
//
// The value has to sit **below** fx's stop timeout, which is fx.DefaultTimeout
// (15s) since this app never overrides it. fx cancels the OnStop context at its
// own deadline, so a grace at or above that is unreachable: the drain would be
// cut short by fx and the specific warning below — the one naming the risk to
// the capture — would never print, leaving an operator with fx's generic
// timeout message instead. 10s leaves headroom for the rest of the graph's
// OnStop hooks.
//
// It is a shutdown budget, not a bound derived from how long an evaluation may
// take: there is no evaluation-level wall clock to match. engine.Limits
// .MaxWallClock is not applied by the templates, which compute in Go and read
// through resolvers.Ledger on the caller's context (ADR-006 removed the CEL
// kernel). Past the grace the work context is cancelled, because the process is
// going down either way and an unbounded wait would hang shutdown.
const defaultShutdownGrace = 10 * time.Second

// Scheduler periodically fires due cron-scheduled rule evaluations.
type Scheduler struct {
	svc      TickService
	interval time.Duration
	logger   v5log.Logger
	now      func() time.Time // injectable for tests

	// shutdownGrace bounds the drain; defaultShutdownGrace unless a test lowers it.
	shutdownGrace time.Duration

	// inFlight counts the evaluations started by tick and not yet finished, so a
	// stopping scheduler can wait for them instead of cancelling them mid-write.
	inFlight sync.WaitGroup
}

// New builds a Scheduler. interval is the tick granularity (cron is
// minute-granular, so 1m is the natural value).
func New(svc TickService, interval time.Duration, logger v5log.Logger) *Scheduler {
	if interval <= 0 {
		interval = time.Minute
	}
	return &Scheduler{svc: svc, interval: interval, logger: logger, now: time.Now, shutdownGrace: defaultShutdownGrace}
}

// Run loops until ctx is cancelled, ticking every interval. Each tick fires any
// rule whose cron expression came due in the window since the previous tick.
//
// Cancelling ctx stops the loop from starting new work; it does **not** cancel
// the evaluations already running. Those hold a separate, deliberately detached
// context so an evaluation already reading its sources can commit its capture
// and transitions. Run returns once they drain, or once
// the shutdown grace expires — so a caller that waits for Run to return has waited
// for the drain. See defaultShutdownGrace for why the two contexts are split.
func (s *Scheduler) Run(ctx context.Context) {
	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWork()

	s.logger.Infof("reconciliation scheduler started (tick %s)", s.interval)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	last := s.now()
	for {
		select {
		case <-ctx.Done():
			s.drain()
			return
		case <-ticker.C:
			now := s.now()
			s.tick(workCtx, last, now)
			last = now
		}
	}
}

// drain waits for the in-flight evaluations, bounded by s.shutdownGrace. On expiry
// it returns and lets Run's deferred cancel unwind whatever is left — logged as
// an error, because an evaluation cut off there records nothing for its tick.
//
// The waiter goroutine outlives drain in that case, until the cancelled
// evaluations unwind. That is bounded by how fast they honour cancellation, and
// the process is exiting regardless.
func (s *Scheduler) drain() {
	done := make(chan struct{})
	go func() {
		s.inFlight.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.logger.Infof("reconciliation scheduler stopped")
	case <-time.After(s.shutdownGrace):
		s.logger.Errorf("reconciliation scheduler: evaluations still running after %s — cancelling them; their ticks record nothing", s.shutdownGrace)
	}
}

// TickService is the scheduling surface of the service on the controlstate
// port (service.PortService): it commits each scheduled capture at most once
// per tick (tick.Commit), whatever the number of replicas, and sweeps expired
// acceptances.
type TickService interface {
	ActiveRules(ctx context.Context) ([]service.ScheduledRule, error)
	EvaluateScheduled(ctx context.Context, id uuid.UUID, at time.Time) (tick.Outcome, error)
	ExpireAcceptances(ctx context.Context, id uuid.UUID) (int, error)
}

// tick evaluates every rule that came due in (last, now], for the cron
// instant it came due at, not for the wall clock, so two replicas that run the
// same tick name the same one and only one capture lands. Every rule that is
// not deleted, on or off, has its expired acceptances reopened.
func (s *Scheduler) tick(ctx context.Context, last, now time.Time) {
	ts := s.svc
	rules, err := ts.ActiveRules(ctx)
	if err != nil {
		s.logger.Errorf("scheduler: list rules: %s", err)
		return
	}
	for _, r := range rules {
		s.inFlight.Add(1)
		go func() {
			defer s.inFlight.Done()
			if r.MayHoldAccepted {
				if n, err := ts.ExpireAcceptances(ctx, r.ID); err != nil {
					s.logger.Errorf("scheduler: expire acceptances of rule %s: %s", r.ID, err)
				} else if n > 0 {
					s.logger.Infof("scheduler: rule %s: %d expired acceptances reopened", r.ID, n)
				}
			}
			if !r.Enabled {
				return
			}
			if r.ScheduleErr != nil {
				s.logger.Errorf("scheduler: rule %s cannot be scheduled: %s", r.ID, r.ScheduleErr)
				return
			}
			// The window starts at the rule's last captured tick when it is
			// known, so a scheduler that was down runs the latest firing it
			// missed, once; tick.Commit drops it if another replica did.
			from := last
			if !r.Since.IsZero() && r.Since.Before(from) {
				from = r.Since
			}
			at, due, err := dueAt(r.Schedule, from, now)
			if err != nil {
				s.logger.Errorf("scheduler: rule %s has invalid cron %q: %s", r.ID, cronExpr(r.Schedule), err)
				return
			}
			if !due {
				return
			}
			out, err := ts.EvaluateScheduled(ctx, r.ID, at)
			if err != nil {
				s.logger.Errorf("scheduler: evaluate rule %s for %s: %s", r.ID, at.UTC().Format(time.RFC3339), err)
				return
			}
			s.logger.Debugf("scheduler: rule %s tick %s: %s", r.ID, at.UTC().Format(time.RFC3339), out)
		}()
	}
}

func cronExpr(sched *models.Schedule) string {
	if sched == nil {
		return ""
	}
	return sched.Expr
}

// dueAt returns the latest firing of a cron schedule in (last, now], and
// whether there is one. Firings missed in between collapse into the latest:
// a scheduler that slept does not replay them.
func dueAt(sched *models.Schedule, last, now time.Time) (time.Time, bool, error) {
	if sched == nil || sched.Kind != models.ScheduleCron || sched.Expr == "" {
		return time.Time{}, false, nil
	}
	tz := sched.TZ
	if tz == "" {
		tz = "UTC"
	}
	spec := fmt.Sprintf("CRON_TZ=%s %s", tz, sched.Expr)
	schedule, err := cron.ParseStandard(spec)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("parse cron %q (tz %s): %w", sched.Expr, tz, err)
	}
	next := schedule.Next(last)
	if next.After(now) {
		return time.Time{}, false, nil
	}
	for {
		after := schedule.Next(next)
		if after.After(now) || after.IsZero() {
			return next, true, nil
		}
		next = after
	}
}
