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
	"cmp"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/models"
)

// defaultShutdownGrace bounds how long a stopping scheduler waits for the
// evaluations already in flight.
//
// An evaluation commits its capture and every alert transition in one unit of
// work, so cancelling it leaves no partial state. It still loses the run: the
// control read the ledgers and recorded nothing for that tick, which is the
// silent-non-execution failure this product exists to catch.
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
// take, which is service.EvaluationTimeout. Past the grace the work context is cancelled, because the process is
// going down either way and an unbounded wait would hang shutdown.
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
// comes first, and ticks the window since the previous wake. A rule created
// or changed since the previous wake is seen at the next poll, so its first
// firing can still run up to one interval late.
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
		if listed, ok := s.tick(workCtx, last, now); ok {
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
		if !r.Enabled || r.ScheduleErr != nil {
			continue
		}
		schedule, err := parseSchedule(r.Schedule)
		if err != nil || schedule == nil {
			continue
		}
		if next := schedule.Next(last); !next.IsZero() && next.Before(wake) {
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
		s.logger.Errorf("reconciliation scheduler: evaluations still running after %s — cancelling them; their ticks record nothing", s.shutdownGrace)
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

// tick evaluates every rule that came due in (last, now], for the cron
// instant it came due at, not for the wall clock, so two replicas that run the
// same tick name the same one and only one capture lands. Every rule that is
// not deleted, on or off, has its expired acceptances reopened. A rule still
// running from an earlier wake is skipped: the window of a later wake starts at
// its last captured tick, so the latest firing it missed runs then.
//
// It returns the rules it listed, and false when the list failed.
func (s *Scheduler) tick(ctx context.Context, last, now time.Time) ([]service.ScheduledRule, bool) {
	ts := s.svc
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
			if r.MayExpire {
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
			// missed, once; alertlife.EvaluateTick drops it if another replica did.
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
	return rules, true
}

// listRules lists the rules within runTimeout: the loop waits for the answer.
func (s *Scheduler) listRules(ctx context.Context) ([]service.ScheduledRule, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	return s.svc.ActiveRules(ctx)
}

func cronExpr(sched *models.Schedule) string {
	if sched == nil {
		return ""
	}
	return sched.Expr
}

// dueAt returns the latest firing of a cron schedule in (last, now], and
// whether there is one. Firings missed in between collapse into the latest:
// a scheduler that slept does not replay them. A cron with no firing, such as
// February 30th, is never due: robfig/cron answers the zero time for it.
func dueAt(sched *models.Schedule, last, now time.Time) (time.Time, bool, error) {
	schedule, err := parseSchedule(sched)
	if err != nil || schedule == nil {
		return time.Time{}, false, err
	}
	at, due := latestFiring(schedule, last, now)
	return at, due, nil
}

// latestFiring returns the latest firing of s in (last, now], and whether
// there is one, in a few dozen Next calls whatever the gap: walking every
// firing from last cost one call per missed firing, 525,600 for a cron every
// minute paused a year, on every rule of the same tick.
//
// It looks back from now by a window that doubles until a firing lands in
// it, then narrows to the second between a start after which something fires
// by now (lo) and one after which nothing does (hi). Firings are whole
// minutes apart, so the first firing after lo is the latest one. It relies
// only on Next being monotonic, which TestLatestFiringMatchesTheWalk checks
// against the walk across time zones with clock changes.
func latestFiring(s cron.Schedule, last, now time.Time) (time.Time, bool) {
	fires := func(start time.Time) bool {
		f := s.Next(start)
		return !f.IsZero() && !f.After(now)
	}
	if !fires(last) {
		return time.Time{}, false
	}
	// A century bounds the window, below time.Duration's 292 years; past it,
	// or past last, the search starts at last.
	const maxWindow = 100 * 365 * 24 * time.Hour
	lo, hi := last, now
	for d := time.Minute; d < maxWindow; d *= 2 {
		start := now.Add(-d)
		if !start.After(last) {
			break
		}
		if fires(start) {
			lo = start
			break
		}
		hi = start
	}
	for hi.Sub(lo) > time.Second {
		mid := lo.Add(hi.Sub(lo) / 2)
		if fires(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return s.Next(lo), true
}

// parseSchedule returns the cron schedule of sched in its time zone (UTC by
// default), and nil when sched is not a cron schedule.
func parseSchedule(sched *models.Schedule) (cron.Schedule, error) {
	if sched == nil || sched.Kind != models.ScheduleCron || sched.Expr == "" {
		return nil, nil
	}
	schedule, err := service.ParseCron(sched.Expr, sched.TZ)
	if err != nil {
		return nil, fmt.Errorf("parse cron %q (tz %s): %w", sched.Expr, cmp.Or(sched.TZ, "UTC"), err)
	}
	return schedule, nil
}
