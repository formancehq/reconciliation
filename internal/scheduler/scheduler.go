// Package scheduler runs cron-scheduled rule evaluations in-process.
//
// A goroutine wakes at the next cron firing of a rule it knows, or after the
// poll interval, whichever comes first. Each wake lists the rules that are not
// deleted, reopens their expired acceptances, and evaluates each rule that is
// on and whose cron expression came due since the previous wake, for the cron
// instant it came due at. Waking on the instant keeps the read close to it: a
// rule due at 09:00 reads at 09:00 plus the time of its reads, not up to a
// poll interval later. It is the automated counterpart to the on-demand
// POST /rules/{id}/evaluate.
//
// Several replicas are safe: alertlife.EvaluateTick lands one capture per rule and tick,
// whatever the number of schedulers. The event relay runs on the scheduler's
// replica, so run it on one replica to avoid duplicate messages; see
// docs/technical/scheduler.md.
package scheduler

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
)

// defaultShutdownGrace bounds how long a stopping scheduler waits for the
// evaluations already in flight.
//
// An evaluation commits its capture and every alert transition in one unit of
// work, so cancelling it leaves no partial state. It still loses the reads
// and delays the tick to the next start, where only the latest firing due runs.
//
// It sits inside the process's stop budget: go-libs bounds every OnStop hook
// together by --total-stop-timeout (25s by default, since v5.9.0), and
// Kubernetes kills the pod terminationGracePeriodSeconds after SIGTERM: 30s by
// default, which the Operator does not change. go-libs' GRACE_PERIOD wait runs
// before this hook, and the scheduler keeps ticking through it, so
// GRACE_PERIOD plus this grace plus the other OnStop hooks share those 25s.
// 10s fits after a five-second routing grace with room for the rest; a longer
// GRACE_PERIOD cuts the drain at the budget (the OnStop hook in module.go).
//
// It is a shutdown budget, not a bound derived from how long an evaluation may
// take, which is service.EvaluationTimeout. Past the grace the work context is
// cancelled, because the process is going down either way and an unbounded
// wait would hang shutdown.
const defaultShutdownGrace = 10 * time.Second

// runTimeout bounds each call the scheduler waits for: the list of rules, and
// the sweep and evaluation of one rule together. A rule still running is not
// started again, so a call that never answers would hold it back until a
// restart. Past the bound, the run is canceled, logged, and tried again at
// the next wake. It is above service.EvaluationTimeout, which bounds the
// source reads and records their failure, so only a control ledger that does
// not answer, or a run that starts over several times, reaches it.
const runTimeout = 2 * service.EvaluationTimeout

// Scheduler periodically fires due cron-scheduled rule evaluations.
type Scheduler struct {
	svc      TickService
	interval time.Duration
	logger   v5log.Logger
	now      func() time.Time // injectable for tests
	// after waits like time.After; injectable for tests.
	after func(time.Duration) <-chan time.Time

	// shutdownGrace bounds the drain; defaultShutdownGrace unless a test lowers it.
	shutdownGrace time.Duration

	// inFlight counts the evaluations started by tick and not yet finished, so a
	// stopping scheduler can wait for them instead of cancelling them mid-write.
	inFlight sync.WaitGroup

	// running holds the IDs of the rules whose goroutine has not finished, so a
	// wake does not start a second one beside it.
	running sync.Map
}

// New builds a Scheduler. interval is the poll interval: the longest the
// scheduler sleeps, so how late it sees a rule created, changed or turned on,
// and how often it sweeps expired acceptances. Cron firings of the rules it
// knows wake it on time whatever the interval.
func New(svc TickService, interval time.Duration, logger v5log.Logger) *Scheduler {
	if interval <= 0 {
		interval = time.Minute
	}
	return &Scheduler{svc: svc, interval: interval, logger: logger, now: time.Now, after: time.After, shutdownGrace: defaultShutdownGrace}
}

// Run loops until ctx is cancelled. It wakes at the next cron firing of the
// rules listed at the previous wake, or after the poll interval, whichever
// comes first. A rule created or changed since the previous wake is seen at the
// next poll, so its first firing can still run up to one interval late.
//
// Cancelling ctx stops the loop from starting new work; it does **not** cancel
// the evaluations already running. Those hold a separate, deliberately detached
// context so an evaluation already reading its sources can commit its capture
// and transitions. Run returns once they drain, or once
// the shutdown grace expires — so a caller that waits for Run to return has waited
// for the drain. See defaultShutdownGrace for why the two contexts are split.
func (s *Scheduler) Run(ctx context.Context) {
	workCtx, cancelWork := context.WithCancel(v5log.ContextWithLogger(context.WithoutCancel(ctx), s.logger))
	defer cancelWork()

	s.logger.Infof("reconciliation scheduler started (poll %s, wakes on each cron firing)", s.interval)
	last := s.now()
	rules, err := s.listRules(ctx)
	if err != nil {
		s.logger.Errorf("scheduler: list rules: %s", err)
	}
	for {
		if !s.sleepUntil(ctx, nextWake(rules, last, s.interval)) {
			s.drain()
			return
		}
		now := s.now()
		if listed, ok := s.tick(workCtx, now); ok {
			rules = listed
		}
		last = now
	}
}

// sleepUntil waits until the clock reads wake, and reports false when ctx is
// cancelled first. A timer that fires early on the wall clock sleeps the rest:
// waking before a cron instant would leave it outside the tick window until
// the next poll.
func (s *Scheduler) sleepUntil(ctx context.Context, wake time.Time) bool {
	for {
		d := max(wake.Sub(s.now()), 0)
		select {
		case <-ctx.Done():
			return false
		case <-s.after(d):
		}
		if !s.now().Before(wake) {
			return true
		}
	}
}

// nextWake is the earliest cron firing after last of a rule that is on, or
// last plus the poll interval when none comes before it.
func nextWake(rules []service.ScheduledRule, last time.Time, interval time.Duration) time.Time {
	wake := last.Add(interval)
	for _, r := range rules {
		if !r.Enabled || r.Cron == nil {
			continue
		}
		if next := r.Cron.Next(last); !next.IsZero() && next.Before(wake) {
			wake = next
		}
	}
	return wake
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
		s.logger.Errorf("reconciliation scheduler: evaluations still running after %s — cancelling them; their ticks run after the next start", s.shutdownGrace)
	}
}

// TickService is the scheduling surface of the service on the controlstate
// port (service.PortService): it commits each scheduled capture at most once
// per tick (alertlife.EvaluateTick), whatever the number of replicas, and sweeps expired
// acceptances.
type TickService interface {
	ActiveRules(ctx context.Context) ([]service.ScheduledRule, error)
	EvaluateScheduled(ctx context.Context, id uuid.UUID, at time.Time) (alertlife.TickOutcome, error)
	ExpireAcceptances(ctx context.Context, id uuid.UUID) (int, error)
}

// tick evaluates every rule with a cron instant due since its last captured
// tick, for that instant and not for the wall clock, so two replicas that run
// the same tick name the same one and only one capture lands. A scheduler that
// was down, or a rule still running from an earlier wake, thus runs the latest
// firing missed, once. Every rule that may hold one (MayExpire), on or off, has
// its expired acceptances reopened.
//
// It returns the rules it listed, and false when the list failed.
func (s *Scheduler) tick(ctx context.Context, now time.Time) ([]service.ScheduledRule, bool) {
	rules, err := s.listRules(ctx)
	if err != nil {
		s.logger.Errorf("scheduler: list rules: %s", err)
		return nil, false
	}
	for _, r := range rules {
		if _, busy := s.running.LoadOrStore(r.ID, struct{}{}); busy {
			s.logger.Debugf("scheduler: rule %s is still running from an earlier wake", r.ID)
			continue
		}
		s.inFlight.Add(1)
		go func() {
			defer s.inFlight.Done()
			defer s.running.Delete(r.ID)
			ctx, cancel := context.WithTimeout(ctx, runTimeout)
			defer cancel()
			s.run(ctx, r, now)
		}()
	}
	return rules, true
}

// run sweeps the expired acceptances of a rule, then evaluates it if it is due.
func (s *Scheduler) run(ctx context.Context, r service.ScheduledRule, now time.Time) {
	if r.MayExpire {
		if n, err := s.svc.ExpireAcceptances(ctx, r.ID); err != nil {
			s.logger.Errorf("scheduler: expire acceptances of rule %s: %s", r.ID, err)
		} else if n > 0 {
			s.logger.Infof("scheduler: rule %s: %d expired acceptances reopened", r.ID, n)
		}
	}
	if !r.Enabled {
		return
	}
	if r.Err != nil {
		s.logger.Errorf("scheduler: rule %s cannot be scheduled: %s", r.ID, r.Err)
		return
	}
	if r.Cron == nil {
		return
	}
	at := latestFiring(r.Cron, r.Since, now)
	if at.IsZero() {
		return
	}
	out, err := s.svc.EvaluateScheduled(ctx, r.ID, at)
	if err != nil {
		s.logger.Errorf("scheduler: evaluate rule %s for %s: %s", r.ID, at.UTC().Format(time.RFC3339), err)
		return
	}
	s.logger.Debugf("scheduler: rule %s tick %s: %s", r.ID, at.UTC().Format(time.RFC3339), out)
}

// listRules lists the rules within runTimeout: the loop waits for the answer.
func (s *Scheduler) listRules(ctx context.Context) ([]service.ScheduledRule, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	return s.svc.ActiveRules(ctx)
}

// latestFiring returns the latest firing of a cron in (since, now], or the zero
// time: a scheduler that slept does not replay the firings it missed. A cron
// with no firing, such as February 30th, is never due: robfig/cron answers the
// zero time for it.
//
// A rule turned back on after a year has missed 525,600 firings of a cron every
// minute, so the walk starts from the shortest window back from now, doubled
// each time, that holds one.
func latestFiring(c cron.Schedule, since, now time.Time) time.Time {
	due := func(t time.Time) bool { return !t.IsZero() && !t.After(now) }
	at := c.Next(since)
	if !due(at) {
		return time.Time{}
	}
	for back := time.Minute; back > 0 && now.Add(-back).After(at); back *= 2 { // it stops when a Duration overflows, past 200 years
		if next := c.Next(now.Add(-back)); due(next) {
			at = next
			break
		}
	}
	for next := c.Next(at); due(next); next = c.Next(at) {
		at = next
	}
	return at
}
