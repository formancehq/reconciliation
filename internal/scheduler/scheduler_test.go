package scheduler

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	libservice "github.com/formancehq/go-libs/v5/pkg/service"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/models"
)

func cronSched(expr string) *models.Schedule {
	return &models.Schedule{Kind: models.ScheduleCron, Expr: expr}
}

func testLogger() v5log.Logger { return v5log.NewDefaultLogger(io.Discard, false, false, false) }

func rule(enabled bool, sched *models.Schedule) service.ScheduledRule {
	return service.ScheduledRule{ID: uuid.New(), Enabled: enabled, Schedule: sched, MayExpire: true}
}

func TestDueAt(t *testing.T) {
	t.Parallel()
	last := time.Date(2026, 3, 15, 8, 59, 0, 0, time.UTC)
	now := time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		sched *models.Schedule
		due   bool
		isErr bool
	}{
		{"every minute → due", cronSched("* * * * *"), true, false},
		{"daily 09:00 UTC → due at the 09:00 window", cronSched("0 9 * * *"), true, false},
		{"daily 10:00 → not due at 09:00", cronSched("0 10 * * *"), false, false},
		{"nil schedule → not due", nil, false, false},
		{"on_demand → not due", &models.Schedule{Kind: models.ScheduleOnDemand, Expr: "* * * * *"}, false, false},
		{"empty expr → not due", &models.Schedule{Kind: models.ScheduleCron}, false, false},
		{"invalid expr → error", cronSched("not a cron"), false, true},
		// No February 30th: robfig/cron answers the zero time, which is not
		// a firing at year 1.
		{"a cron that never fires → not due", cronSched("0 0 30 2 *"), false, false},
		// @every is a fixed delay, not a calendar: refused like an unreadable cron.
		{"@every → error", cronSched("@every 1s"), false, true},
		{"@hourly → due on the hour", cronSched("@hourly"), true, false},
		{"with timezone parses", &models.Schedule{Kind: models.ScheduleCron, Expr: "0 9 * * *", TZ: "America/New_York"}, false, false}, // 9am NY ≠ 09:00 UTC
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at, due, err := dueAt(tc.sched, last, now)
			if tc.isErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.due, due)
			if due {
				require.Equal(t, now, at, "the firing in the window is 09:00")
			}
		})
	}
}

// Missed firings collapse into the latest: a scheduler that slept evaluates
// once, for the last instant that came due.
func TestDueAt_CollapsesMissedFirings(t *testing.T) {
	t.Parallel()

	last := time.Date(2026, 3, 15, 8, 0, 0, 0, time.UTC)
	now := time.Date(2026, 3, 15, 9, 30, 0, 0, time.UTC)
	at, due, err := dueAt(cronSched("*/15 * * * *"), last, now)
	require.NoError(t, err)
	require.True(t, due)
	require.Equal(t, time.Date(2026, 3, 15, 9, 30, 0, 0, time.UTC), at)
}

type scheduled struct {
	id uuid.UUID
	at time.Time
}

// fakeTickSvc records what a tick asks of the service.
type fakeTickSvc struct {
	rules   []service.ScheduledRule
	listErr error

	mu        sync.Mutex
	evaluated []scheduled
	swept     []uuid.UUID
}

func (f *fakeTickSvc) ActiveRules(context.Context) ([]service.ScheduledRule, error) {
	return f.rules, f.listErr
}

func (f *fakeTickSvc) EvaluateScheduled(_ context.Context, id uuid.UUID, at time.Time) (alertlife.TickOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evaluated = append(f.evaluated, scheduled{id, at})
	return alertlife.TickCommitted, nil
}

func (f *fakeTickSvc) ExpireAcceptances(_ context.Context, id uuid.UUID) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.swept = append(f.swept, id)
	return 0, nil
}

func (f *fakeTickSvc) evaluatedAt(id uuid.UUID) []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []time.Time
	for _, e := range f.evaluated {
		if e.id == id {
			out = append(out, e.at)
		}
	}
	return out
}

func (f *fakeTickSvc) sweptIDs() []uuid.UUID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uuid.UUID(nil), f.swept...)
}

// A tick evaluates only the rules that are on, cron-scheduled and due, and
// sweeps the expired acceptances of every listed rule, on or off.
func TestTick_EvaluatesDueRulesAndSweepsEveryRule(t *testing.T) {
	t.Parallel()

	due := rule(true, cronSched("* * * * *"))
	notDue := rule(true, cronSched("0 10 * * *"))
	onDemand := rule(true, &models.Schedule{Kind: models.ScheduleOnDemand})
	off := rule(false, cronSched("* * * * *"))

	svc := &fakeTickSvc{rules: []service.ScheduledRule{due, notDue, onDemand, off}}
	s := New(svc, time.Minute, testLogger())

	last := time.Date(2026, 3, 15, 8, 59, 0, 0, time.UTC)
	now := time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	s.tick(context.Background(), last, now)
	s.inFlight.Wait()

	require.Len(t, svc.evaluatedAt(due.ID), 1, "the due cron rule is evaluated")
	require.Empty(t, svc.evaluatedAt(notDue.ID), "not due this window")
	require.Empty(t, svc.evaluatedAt(onDemand.ID), "an on-demand rule is never scheduled")
	require.Empty(t, svc.evaluatedAt(off.ID), "a rule that is off is never scheduled")
	require.ElementsMatch(t, []uuid.UUID{due.ID, notDue.ID, onDemand.ID, off.ID}, svc.sweptIDs(),
		"an acceptance expires even on a rule that is off or not due")
}

// The evaluation names the cron instant, not the wall clock: two replicas
// whose ticks land at different seconds name the same tick, so alertlife.EvaluateTick
// lands one capture.
func TestTick_EvaluatesTheCronInstantNotTheWallClock(t *testing.T) {
	t.Parallel()

	r := rule(true, cronSched("0 9 * * *"))
	svc := &fakeTickSvc{rules: []service.ScheduledRule{r}}
	s := New(svc, time.Minute, testLogger())

	s.tick(context.Background(), time.Date(2026, 3, 15, 8, 59, 30, 0, time.UTC), time.Date(2026, 3, 15, 9, 0, 30, 0, time.UTC))
	s.inFlight.Wait()

	require.Equal(t, []time.Time{time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)}, svc.evaluatedAt(r.ID))
}

// A scheduler that was down runs the latest firing it missed, once: the
// window starts at the rule's last captured tick, not at the scheduler's start.
func TestTick_RunsTheLatestMissedFiringOnce(t *testing.T) {
	t.Parallel()

	r := rule(true, cronSched("0 * * * *")) // hourly
	r.Since = time.Date(2026, 3, 15, 6, 0, 0, 0, time.UTC)
	svc := &fakeTickSvc{rules: []service.ScheduledRule{r}}
	s := New(svc, time.Minute, testLogger())

	// The first tick after a restart at 09:30: 07:00, 08:00 and 09:00 were missed.
	s.tick(context.Background(), time.Date(2026, 3, 15, 9, 29, 0, 0, time.UTC), time.Date(2026, 3, 15, 9, 30, 0, 0, time.UTC))
	s.inFlight.Wait()

	require.Equal(t, []time.Time{time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)}, svc.evaluatedAt(r.ID))
}

// A rule stored with a cron that never fires is never evaluated: not at
// year 1 once, then re-read on every poll.
func TestTick_NeverEvaluatesACronThatNeverFires(t *testing.T) {
	t.Parallel()

	r := rule(true, cronSched("0 0 30 2 *"))
	svc := &fakeTickSvc{rules: []service.ScheduledRule{r}}
	s := New(svc, time.Minute, testLogger())

	now := time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	for range 3 {
		s.tick(context.Background(), now.Add(-time.Minute), now)
		now = now.Add(time.Minute)
	}
	s.inFlight.Wait()

	require.Empty(t, svc.evaluatedAt(r.ID))
}

// A daily rule in a time zone with a clock change runs once a day across
// it: polled every minute, it is not skipped on the day the clock jumps
// forward, nor run twice on the day it falls back.
func TestTick_ADailyRuleRunsOnceADayAcrossAClockChange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, expr, tz string
		from           time.Time
		want           []time.Time
	}{
		{"Paris, spring forward", "30 2 * * *", "Europe/Paris", time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC), []time.Time{
			time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC), time.Date(2026, 3, 30, 0, 30, 0, 0, time.UTC),
		}},
		{"Paris, fall back", "30 2 * * *", "Europe/Paris", time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC), []time.Time{
			time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC), time.Date(2026, 10, 26, 1, 30, 0, 0, time.UTC),
		}},
		{"Santiago, midnight skipped", "0 0 * * *", "America/Santiago", time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC), []time.Time{
			time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC), time.Date(2026, 9, 7, 3, 0, 0, 0, time.UTC),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rule(true, &models.Schedule{Kind: models.ScheduleCron, Expr: tc.expr, TZ: tc.tz})
			svc := &fakeTickSvc{rules: []service.ScheduledRule{r}}
			s := New(svc, time.Minute, testLogger())

			last := tc.from
			for now := last.Add(time.Minute); now.Before(tc.from.Add(48 * time.Hour)); now = now.Add(time.Minute) {
				s.tick(context.Background(), last, now)
				s.inFlight.Wait() // a rule still running would skip the wake
				last = now
			}
			s.inFlight.Wait()

			// Evaluations run concurrently: compare the instants in order.
			got := svc.evaluatedAt(r.ID)
			for i := range got {
				got[i] = got[i].UTC()
			}
			slices.SortFunc(got, time.Time.Compare)
			require.Equal(t, tc.want, got)
		})
	}
}

// A rule still running from an earlier wake is not started again, and the
// other rules are: a read slower than the poll interval used to start one
// more evaluation of the same tick on every wake. Once it ends, the next wake
// runs the latest firing missed meanwhile.
func TestTick_DoesNotStartARuleStillRunning(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	slow := rule(true, cronSched("*/5 * * * *"))
	slow.Since = start.Add(-5 * time.Minute) // nothing captured while it runs
	other := rule(true, cronSched("* * * * *"))
	svc := &slowRuleSvc{fakeTickSvc: fakeTickSvc{rules: []service.ScheduledRule{slow, other}}, slow: slow.ID, release: make(chan struct{})}
	s := New(svc, time.Minute, testLogger())

	now := start
	for range 7 { // 09:00 to 09:06
		s.tick(context.Background(), now.Add(-time.Minute), now)
		now = now.Add(time.Minute)
	}
	require.Eventually(t, func() bool { return len(svc.evaluatedAt(other.ID)) > 0 }, 5*time.Second, time.Millisecond, "the other rule goes on")
	close(svc.release)
	s.inFlight.Wait()
	require.Equal(t, []time.Time{start}, svc.evaluatedAt(slow.ID), "one evaluation while it runs")
	require.Len(t, svc.sweptOf(slow.ID), 1, "nor a second sweep")

	svc.rules[0].Since = start // its capture landed
	s.tick(context.Background(), now.Add(-time.Minute), now)
	s.inFlight.Wait()
	require.Equal(t, []time.Time{start, start.Add(5 * time.Minute)}, svc.evaluatedAt(slow.ID), "the firing missed meanwhile runs")
}

// slowRuleSvc holds the evaluations of one rule until release is closed.
type slowRuleSvc struct {
	fakeTickSvc
	slow    uuid.UUID
	release chan struct{}
}

func (f *slowRuleSvc) EvaluateScheduled(ctx context.Context, id uuid.UUID, at time.Time) (alertlife.TickOutcome, error) {
	if id == f.slow {
		<-f.release
	}
	return f.fakeTickSvc.EvaluateScheduled(ctx, id, at)
}

func (f *slowRuleSvc) sweptOf(id uuid.UUID) []uuid.UUID {
	return slices.DeleteFunc(f.sweptIDs(), func(s uuid.UUID) bool { return s != id })
}

// A call to the service that never answers ends after runTimeout: a hung run
// would otherwise hold its rule back, and a hung list the whole scheduler,
// until a restart.
func TestRun_GoesOnAfterACallThatHangs(t *testing.T) {
	t.Parallel()

	for _, hang := range []string{"list", "sweep", "evaluate"} {
		t.Run(hang, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := rule(true, cronSched("* * * * *"))
				svc := &hangingOnceSvc{fakeTickSvc: fakeTickSvc{rules: []service.ScheduledRule{r}}, hang: hang}
				s := New(svc, time.Minute, testLogger())
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() { defer close(done); s.Run(ctx) }()

				time.Sleep(runTimeout - time.Second)
				require.Empty(t, svc.evaluatedAt(r.ID), "the call still hangs")
				time.Sleep(3 * time.Minute)
				require.NotEmpty(t, svc.evaluatedAt(r.ID), "the rule runs again")
				cancel()
				<-done
			})
		})
	}
}

// hangingOnceSvc never answers the first call of one kind.
type hangingOnceSvc struct {
	fakeTickSvc
	hang string
	once sync.Once
}

func (f *hangingOnceSvc) call(ctx context.Context, kind string) (err error) {
	if kind == f.hang {
		f.once.Do(func() { <-ctx.Done(); err = ctx.Err() })
	}
	return err
}

func (f *hangingOnceSvc) ActiveRules(ctx context.Context) ([]service.ScheduledRule, error) {
	if err := f.call(ctx, "list"); err != nil {
		return nil, err
	}
	return f.fakeTickSvc.ActiveRules(ctx)
}

func (f *hangingOnceSvc) ExpireAcceptances(ctx context.Context, id uuid.UUID) (int, error) {
	if err := f.call(ctx, "sweep"); err != nil {
		return 0, err
	}
	return f.fakeTickSvc.ExpireAcceptances(ctx, id)
}

func (f *hangingOnceSvc) EvaluateScheduled(ctx context.Context, id uuid.UUID, at time.Time) (alertlife.TickOutcome, error) {
	if err := f.call(ctx, "evaluate"); err != nil {
		return 0, err
	}
	return f.fakeTickSvc.EvaluateScheduled(ctx, id, at)
}

// The expiry sweep runs only for a rule whose gauge counts an accepted alert.
func TestTick_SweepsOnlyRulesThatHoldAnAcceptance(t *testing.T) {
	t.Parallel()

	none := rule(true, cronSched("0 10 * * *"))
	none.MayExpire = false
	some := rule(true, cronSched("0 10 * * *"))
	svc := &fakeTickSvc{rules: []service.ScheduledRule{none, some}}
	s := New(svc, time.Minute, testLogger())

	s.tick(context.Background(), time.Date(2026, 3, 15, 8, 59, 0, 0, time.UTC), time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC))
	s.inFlight.Wait()

	require.Equal(t, []uuid.UUID{some.ID}, svc.sweptIDs())
}

// A schedule that does not decode is reported, and the rule is not evaluated.
func TestTick_SkipsARuleWhoseScheduleDoesNotDecode(t *testing.T) {
	t.Parallel()

	bad := rule(true, nil)
	bad.ScheduleErr = errors.New("decode the schedule: unexpected end of JSON input")
	svc := &fakeTickSvc{rules: []service.ScheduledRule{bad}}
	s := New(svc, time.Minute, testLogger())

	s.tick(context.Background(), time.Date(2026, 3, 15, 8, 59, 0, 0, time.UTC), time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC))
	s.inFlight.Wait()

	require.Empty(t, svc.evaluatedAt(bad.ID))
}

// A failed list starts nothing: no evaluation, no sweep.
func TestTick_ListErrorStartsNothing(t *testing.T) {
	t.Parallel()

	svc := &fakeTickSvc{rules: []service.ScheduledRule{rule(true, cronSched("* * * * *"))}, listErr: errors.New("ledger down")}
	s := New(svc, time.Minute, testLogger())

	s.tick(context.Background(), time.Date(2026, 3, 15, 8, 59, 0, 0, time.UTC), time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC))
	s.inFlight.Wait()

	require.Empty(t, svc.evaluated)
	require.Empty(t, svc.sweptIDs())
}

// A rule whose cron expression does not parse is logged and skipped; the rest of
// the tick still fires. cronExpr is the accessor that names it in that log line.
func TestTick_SkipsAnUnparseableCronWithoutPoisoningTheTick(t *testing.T) {
	t.Parallel()

	bad := rule(true, cronSched("not a cron"))
	good := rule(true, cronSched("* * * * *"))

	svc := &fakeTickSvc{rules: []service.ScheduledRule{bad, good}}
	s := New(svc, time.Minute, testLogger())

	s.tick(context.Background(), time.Date(2026, 3, 15, 8, 59, 0, 0, time.UTC), time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC))
	s.inFlight.Wait()

	require.Empty(t, svc.evaluatedAt(bad.ID), "an unparseable cron is skipped")
	require.Len(t, svc.evaluatedAt(good.ID), 1, "a bad neighbour must not poison the tick")
	require.Equal(t, "not a cron", cronExpr(bad.Schedule))
	require.Equal(t, "", cronExpr(nil))
}

// --- shutdown ----------------------------------------------------------------

// minuteSteppingClock advances a minute per call, so every tick window contains
// a firing of `* * * * *`. Run derives its window from s.now(), and on the wall
// clock a minute-granular cron is due only when a real minute boundary falls
// inside the window — which would make these tests wait up to 60s for their
// first evaluation.
func minuteSteppingClock() func() time.Time {
	var (
		mu  sync.Mutex
		now = time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	)
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Minute)
		return now
	}
}

// everyMillisecond waits a millisecond whatever the clock says: with
// minuteSteppingClock every wake is already due, and the loop would spin.
func everyMillisecond(time.Duration) <-chan time.Time { return time.After(time.Millisecond) }

// blockingTickSvc holds every evaluation open until release is closed, and
// records the state of the context each one was handed at the moment it
// finished. That recorded error is the whole assertion: if the scheduler passed
// its loop context to the evaluation, cancelling the loop would show up here as
// context.Canceled.
type blockingTickSvc struct {
	fakeTickSvc
	started chan struct{}
	release chan struct{}

	errMu   sync.Mutex
	ctxErrs []error
	once    sync.Once
}

func newBlockingTickSvc(rules ...service.ScheduledRule) *blockingTickSvc {
	return &blockingTickSvc{
		fakeTickSvc: fakeTickSvc{rules: rules},
		started:     make(chan struct{}),
		release:     make(chan struct{}),
	}
}

func (f *blockingTickSvc) EvaluateScheduled(ctx context.Context, _ uuid.UUID, _ time.Time) (alertlife.TickOutcome, error) {
	f.once.Do(func() { close(f.started) })
	<-f.release

	f.errMu.Lock()
	f.ctxErrs = append(f.ctxErrs, ctx.Err())
	f.errMu.Unlock()

	return alertlife.TickCommitted, nil
}

func (f *blockingTickSvc) contextErrors() []error {
	f.errMu.Lock()
	defer f.errMu.Unlock()

	return append([]error(nil), f.ctxErrs...)
}

// An evaluation already in flight when the loop is cancelled runs to completion
// on a live context, and Run does not return until it has. A cancelled
// evaluation would record nothing for its tick: the silent non-execution this
// product exists to catch, on every rolling deploy.
func TestRun_DrainsInFlightEvaluationOnCancel(t *testing.T) {
	t.Parallel()

	svc := newBlockingTickSvc(rule(true, cronSched("* * * * *")))
	s := New(svc, time.Millisecond, testLogger())
	s.now = minuteSteppingClock()
	s.after = everyMillisecond

	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		s.Run(ctx)
	}()

	<-svc.started // an evaluation is in flight
	cancel()      // ... and now the loop is told to stop

	select {
	case <-returned:
		t.Fatal("Run returned while an evaluation was still in flight")
	case <-time.After(50 * time.Millisecond):
	}

	close(svc.release)

	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the in-flight evaluation finished")
	}

	errs := svc.contextErrors()
	require.NotEmpty(t, errs, "the in-flight evaluation should have completed")
	for _, err := range errs {
		require.NoError(t, err, "a draining evaluation must not see a cancelled context")
	}
}

// Every OnStop hook, GRACE_PERIOD's wait included, shares go-libs'
// --total-stop-timeout (cmd.TestTheTotalStopTimeoutBoundsShutdown), and
// Kubernetes kills the pod terminationGracePeriodSeconds after SIGTERM: 30 s
// by default, and the Operator does not change it. The drain grace must fit
// in the stop budget after the five-second routing grace go-libs plans for,
// so an evaluation is not cut mid-commit on a rolling deploy, and the stop
// budget must end before the kill.
func TestShutdownGraceFitsTheStopBudget(t *testing.T) {
	t.Parallel()

	flags := pflag.NewFlagSet("serve", pflag.ContinueOnError)
	libservice.AddFlags(flags)
	stopBudget, err := flags.GetDuration(libservice.TotalStopTimeoutFlag)
	require.NoError(t, err)

	const routingGrace = 5 * time.Second
	const kubernetesTerminationGrace = 30 * time.Second
	require.LessOrEqual(t, routingGrace+defaultShutdownGrace, stopBudget,
		"the drain grace must fit in --total-stop-timeout after a routing GRACE_PERIOD")
	require.Less(t, stopBudget, kubernetesTerminationGrace,
		"the stop budget must end before Kubernetes kills the pod")
}

// Past the grace, a stuck evaluation stops holding shutdown open.
func TestRun_StopsWaitingAfterTheShutdownGrace(t *testing.T) {
	t.Parallel()

	svc := newBlockingTickSvc(rule(true, cronSched("* * * * *")))
	s := New(svc, time.Millisecond, testLogger())
	s.now = minuteSteppingClock()
	s.after = everyMillisecond
	s.shutdownGrace = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		s.Run(ctx)
	}()

	<-svc.started
	cancel()

	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept waiting past the shutdown grace")
	}

	close(svc.release) // let the stuck goroutine unwind so the test does not leak it
}

// --- waking on the cron instant ------------------------------------------------

// The next wake is the earliest cron firing after the last tick of a rule that
// is on, or the poll interval, whichever comes first. Rules that cannot fire
// never pull the wake forward.
func TestNextWake(t *testing.T) {
	t.Parallel()

	last := time.Date(2026, 3, 15, 8, 59, 59, 500_000_000, time.UTC)
	nine := time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	poll := last.Add(time.Minute)
	badSchedule := rule(true, nil)
	badSchedule.ScheduleErr = errors.New("decode the schedule")
	cases := []struct {
		name  string
		rules []service.ScheduledRule
		want  time.Time
	}{
		{"no rule → the poll", nil, poll},
		{"a firing before the poll → the firing", []service.ScheduledRule{rule(true, cronSched("0 10 * * *")), rule(true, cronSched("0 9 * * *"))}, nine},
		{"a firing after the poll → the poll", []service.ScheduledRule{rule(true, cronSched("0 10 * * *"))}, poll},
		{"a rule that is off → the poll", []service.ScheduledRule{rule(false, cronSched("0 9 * * *"))}, poll},
		{"on demand → the poll", []service.ScheduledRule{rule(true, &models.Schedule{Kind: models.ScheduleOnDemand})}, poll},
		{"an unparseable cron → the poll", []service.ScheduledRule{rule(true, cronSched("not a cron"))}, poll},
		{"@every → the poll", []service.ScheduledRule{rule(true, cronSched("@every 1s"))}, poll},
		{"a schedule that does not decode → the poll", []service.ScheduledRule{badSchedule}, poll},
		{"the cron's time zone counts", []service.ScheduledRule{rule(true, &models.Schedule{Kind: models.ScheduleCron, Expr: "0 10 * * *", TZ: "Europe/Paris"})}, nine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, nextWake(tc.rules, last, time.Minute))
		})
	}
}

// manualClock is a clock the test sets.
type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// manualTimer records each wait Run asks for and fires when the test says.
type manualTimer struct {
	waits chan time.Duration
	fire  chan time.Time
}

func newManualTimer() *manualTimer {
	return &manualTimer{waits: make(chan time.Duration, 8), fire: make(chan time.Time)}
}

func (m *manualTimer) after(d time.Duration) <-chan time.Time {
	m.waits <- d
	return m.fire
}

func (m *manualTimer) nextWait(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-m.waits:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("Run asked for no wait")
		return 0
	}
}

func runInBackground(t *testing.T, s *Scheduler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		s.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-returned
	})
}

// Run sleeps until the cron instant, not until its next poll: a rule due at
// 09:00 is evaluated when the clock reads 09:00, whenever the process started.
func TestRun_WakesAtTheCronInstant(t *testing.T) {
	t.Parallel()

	r := rule(true, cronSched("0 9 * * *"))
	svc := &fakeTickSvc{rules: []service.ScheduledRule{r}}
	s := New(svc, time.Minute, testLogger())
	clock := &manualClock{now: time.Date(2026, 3, 15, 8, 59, 59, 500_000_000, time.UTC)}
	timer := newManualTimer()
	s.now, s.after = clock.Now, timer.after
	runInBackground(t, s)

	require.Equal(t, 500*time.Millisecond, timer.nextWait(t), "the first wait ends at 09:00, not a minute after the start")

	clock.set(time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC))
	timer.fire <- time.Time{}
	require.Equal(t, time.Minute, timer.nextWait(t), "with no firing before it, the next wake is the poll")
	require.Eventually(t, func() bool { return len(svc.evaluatedAt(r.ID)) == 1 }, 5*time.Second, time.Millisecond)
	require.Equal(t, []time.Time{time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)}, svc.evaluatedAt(r.ID))
}

// A timer that fires before the wall clock reaches the instant does not tick:
// the instant would fall outside the window and wait for the next poll. Run
// sleeps the rest instead.
func TestRun_SleepsTheRestWhenTheTimerFiresEarly(t *testing.T) {
	t.Parallel()

	r := rule(true, cronSched("0 9 * * *"))
	svc := &fakeTickSvc{rules: []service.ScheduledRule{r}}
	s := New(svc, time.Minute, testLogger())
	clock := &manualClock{now: time.Date(2026, 3, 15, 8, 59, 59, 500_000_000, time.UTC)}
	timer := newManualTimer()
	s.now, s.after = clock.Now, timer.after
	runInBackground(t, s)

	require.Equal(t, 500*time.Millisecond, timer.nextWait(t))
	clock.set(time.Date(2026, 3, 15, 8, 59, 59, 999_000_000, time.UTC))
	timer.fire <- time.Time{}
	require.Equal(t, time.Millisecond, timer.nextWait(t), "Run sleeps the millisecond left")
	require.Empty(t, svc.evaluatedAt(r.ID), "nothing runs before 09:00")
}
