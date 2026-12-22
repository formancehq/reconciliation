# Cron scheduler

The scheduler evaluates rules automatically, at the times each rule declares. It is the counterpart
of the on-demand `POST /rules/{id}/evaluate`.

## What it does

A rule can declare a **cron schedule** (`schedule.kind = "cron"`, with a cron
`expr` and optional `tz`). The `expr` has five fields, or is one of the
calendar descriptors `@yearly` (or `@annually`), `@monthly`, `@weekly`, `@daily`
(or `@midnight`) and `@hourly`.
`@every` is refused: it is a fixed delay with no floor but the second, so
`@every 1s` would wake the scheduler and write a capture every second. The
validation and the scheduler read the expression with one parser,
`service.ParseCron`, so a stored `@every` is never scheduled either. When the scheduler is enabled, it evaluates each such
rule at its scheduled times. A scheduled evaluation reads its data ledgers live
and commits every alert transition and its capture like a
manual one (ADR-003), so detection, the period model, the alert lifecycle and
event delivery behave the same.

The schedule is **validated at rule creation and on `PATCH`**: `schedule.kind`
is `on_demand` or `cron`, and a bad cron expression is rejected up front, not
discovered at run time. So is a cron that parses but never fires, such as
`0 0 30 2 *` (February 30th): it has no firing in the five years the cron
library searches.

## How it works

A goroutine ([internal/scheduler/](../../internal/scheduler/)) sleeps until
the next cron firing of the rules it listed at its previous wake, or until the
poll interval has passed, whichever comes first (`nextWake`). A rule due at
00:00 is evaluated when the clock reads 00:00, not at the scheduler's next
poll, which could fall up to an interval later. A timer that fires before the
wall clock reaches the instant sleeps the rest (`sleepUntil`). A rule created,
changed or turned on since the previous wake is seen at the next poll, so its
first firing can still run up to one interval late. On each wake, for each
rule that is not still running from an earlier one:

1. It lists the rules that are not deleted, on or off
   (`PortService.ActiveRules`, one list on `state=active`). The same call reads
   each rule's sequence and gauge: the last tick captured, and whether an
   acceptance of the rule can expire.
2. For a continuous rule whose gauge counts an accepted alert
   (`ScheduledRule.MayExpire`), it reopens the accepted alerts whose
   `expiresAt` has passed (`ExpireAcceptances`, reason `acceptance_expired`).
   This runs for rules that are off too, never for a deleted rule. Each
   batch claims the rule's sequence, so a deletion that lands first stops the
   sweep. A rule with no accepted
   alert costs no sweep, nor does a periodic rule: its acceptances have no
   `expiresAt`.
3. A rule that is on, and whose stored schedule does not decode or whose
   creation date or last captured tick does not read back, is reported in the
   logs on every wake and is not evaluated: a start read as year 1 would be a window of two thousand
   years.
4. For a rule that is on, it checks whether its cron expression came due in the
   window (`dueAt`). A stored cron that never fires is never due. The window starts at the rule's last captured tick, else
   at its creation, when that is earlier than the previous tick. So a scheduler
   that was down runs the latest missed firing once (RFC 0022, Failover).
   Missed firings collapse into the latest, which `latestFiring` finds by
   searching back from now, in a few dozen cron lookups whatever the gap: a
   rule turned back on after a year, or a scheduler back after a long outage,
   does not step through every firing it missed. If one came due, it runs
   `EvaluateScheduled`, which runs `alertlife.EvaluateTick`.

**One run at a time per rule.** A wake skips a rule whose sweep or evaluation
has not finished, so a read slower than the poll interval is not started again
on every wake. Nothing is lost: the window starts at the last captured tick, so
the first wake after the run ends evaluates the latest firing missed meanwhile.
The guard is in memory, so it covers one scheduler. Run now and a second
replica can still read beside it, and the sequence keeps one capture per tick
(`TestTick_DoesNotStartARuleStillRunning`).

**Time limits.** Each attempt of an evaluation has five minutes to read its sources and compute
(`service.EvaluationTimeout`). Past them it is a failed read: an `ERROR` capture
(`failedStage=read`) and the `evaluation.failed` meta-alert. The limit also
applies to Run now and to the check of a resolution. The scheduler gives ten
minutes to each call it waits for (`runTimeout`): the list of rules, and the
sweep and evaluation of one rule together. Only a control ledger that does not
answer, or a run that starts over several times, reaches it. The run is then
canceled and logged, and is tried again at the next wake. Its evaluation writes nothing; the expiry batches
already committed stay.
Without these limits, a call that never answers would hold its rule back until
a restart (`TestRun_GoesOnAfterACallThatHangs`,
`TestPortAnEvaluationThatHangsIsRecordedAsAFailedRead`).

**Tick name and read time.** The cron instant names the tick (`lastTick`), so
every scheduler names the same one. The evaluation itself is dated by the
service's clock, which is when the sources are read: its capture records that
read time and belongs to that time's period, even when a late tick runs after a
cut-off. Waking on the instant keeps that read close to it, but never at it: the
list of rules, the expiry sweep, the rule's reload and the reads themselves
come first, the Ledger reads are live, and a transient failure retries. A rule
due at `0 0 * * *` therefore reads just after midnight and its capture belongs
to the day that starts. A read at the exact cut-off needs a Ledger query
checkpoint.

Each rule runs in its own goroutine. A failure is logged and never stops the
loop. A failure that another attempt would not change is recorded under the
tick: a read or engine failure on the data ledgers, outcomes the planner cannot
use (a fingerprint reported twice, an amount that is not an integer), or a
result the control ledger refuses for good, such as one past its metadata
limits (`failedStage=commit`). Each of them
commits an `ERROR` capture for the tick and raises the `evaluation.failed`
meta-alert, so the next wake does not run the same tick again. Only a
transient failure (the control ledger unavailable, the sequence kept moving)
writes nothing. The next wake then tries the tick again, unless a newer firing
has come due: only the latest one runs.

**Timezone:** the rule's `schedule.tz` when set, else **UTC** (never the host's
local zone).

**Clock changes:** a cron at a fixed hour (its hour field is neither `*` nor
`*/n`, or `@daily`, `@weekly`, `@monthly`, `@yearly`) follows the wall clock of
its time zone, as Vixie cron does, so it fires once a day across a clock
change. A local time the clock skips fires at the first instant after the
jump: `30 2 * * *` in Europe/Paris fires at 03:00 CEST on the day the clock
jumps forward. A local time the clock repeats fires once, at its first
occurrence: 02:30 CEST on the day it falls back. A cron whose hour is a
wildcard (`*`, `*/n`, `@hourly`) fires on every real instant, the repeated hour
included. The tick is named by the real instant of the firing, so every
replica names it alike (`service.ParseCron`).

**Enabling it:** off by default. `--scheduler-enabled` turns it on;
`--scheduler-interval` (default `1m`) sets the poll interval: the longest the
scheduler sleeps, so how late it sees a new or changed rule and how often it
sweeps expired acceptances. Cron firings wake it on time whatever the interval.
The alert event
relay runs on the same replica (see [Event delivery](./architecture.md#event-delivery)).

## Several replicas

The scheduler can run on several replicas. `alertlife.EvaluateTick` keys each
scheduled evaluation on the rule's sequence and the cron instant (`lastTick`):

- two replicas that run the same tick both read the sources, one capture
  commits, and the other gets a conflict, re-reads the sequence, finds its tick
  and stops, with no error;
- a replica that wakes up after a newer tick was captured reads the rule's
  sequence and stops before it reads the sources.

So one capture lands per tick, whatever the number of schedulers. A scheduler
Lease (RFC 0022, Unresolved Question 8) would only save the duplicate reads;
correctness comes from the sequence. Tests: the contract scenarios
`TwoSchedulersCommitATickOnce` and `OlderTickStopsAfterANewerOne`,
the `EvaluateTick` tests of `alertlife`, and in `internal/scheduler`
`TestTick_RunsTheLatestMissedFiringOnce`,
`TestTick_SweepsOnlyRulesThatHoldAnAcceptance`,
`TestTick_SkipsARuleWhoseScheduleDoesNotDecode` and `TestTickOnTheService`.
The wake on the instant: `TestNextWake`, `TestRun_WakesAtTheCronInstant` and
`TestRun_SleepsTheRestWhenTheTimerFiresEarly`.

Run the scheduler, and so the event relay, on one replica anyway: every other
replica would publish the same events again
([Event delivery](./architecture.md#event-delivery)).

## Shutdown: evaluations drain, they are not canceled

Most evaluations are one unit of work on the control ledger, so a canceled
one leaves no partial state. One that moves hundreds of alerts is several
([workflows.md](./workflows.md#6b-what-one-evaluation-writes)): cut short, it leaves some of its
alerts written and no capture, and the scheduler runs the tick again. Canceling one still costs its reads, and
delays its tick to the next start: the control runs late, on a later read. If a newer firing has come due by
then, only that one runs. It would happen on every rolling deploy.

So the scheduler keeps two contexts apart:

- the **loop** context, canceled on stop, which stops *starting* new work;
- the **work** context, detached (`context.WithoutCancel`), so an evaluation
  already in flight runs to completion.

`Run` returns only once the in-flight evaluations drain, bounded by
`defaultShutdownGrace` (10 s). Past the grace the work context *is* canceled,
with an error logged; an unbounded wait would hang shutdown, and the process is
going down regardless.

The fx `OnStop` hook waits for `Run` to return. It never fails shutdown: by
then the loop is stopped either way.

**Why 10 s: the grace fits in the stop budget.** go-libs bounds every `OnStop`
hook together by `--total-stop-timeout`, 25 s by default
(`TestTheTotalStopTimeoutBoundsShutdown` in `cmd`). Kubernetes kills the pod
`terminationGracePeriodSeconds` after `SIGTERM`, 30 s by default, which the
Operator does not change. go-libs' `GRACE_PERIOD` wait (unset by default; the
Operator sets it only when configured) runs before the scheduler's hook, and
the scheduler keeps ticking through it. So `GRACE_PERIOD`, the 10 s drain and
the other `OnStop` hooks share the 25 s: a five-second routing grace and the
drain fit (`TestShutdownGraceFitsTheStopBudget`), and a longer `GRACE_PERIOD`
cuts the drain when the budget runs out; the hook logs it. An evaluation killed
past that runs late, after the restart, and leaves no partial state: its commit is all or nothing.

The grace is a *shutdown* budget, not a bound on how long an evaluation may run.
That bound is `EvaluationTimeout`.

## Current limits

- The time limits are constants, not settings.
- A tick starts one goroutine per rule with no concurrency limit, so N rules that share a midnight
  cron start N evaluations at once.
