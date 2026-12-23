# Lifecycle Workflows

The product surface is a **business lifecycle**, not a generic rules engine. This document is the visual reference for that lifecycle:

> **Observe → Detect → Alert → Evidence → Resolve or Accept**

Each diagram shows one flow. All state lives on the control ledger (`--ledger-control-v3-name`,
default `recon-control`), one account per entity; the layout, versions, status units and gauges are
in [architecture.md](./architecture.md#the-control-ledger-data-model). The ledgers being reconciled
are read **live** (no query checkpoints), and each evaluation writes an immutable **capture**
(see [ADR-003](../prd/adr-003-checkpoint-anchor-and-crosscheck.md)).

The service is `PortService` ([internal/api/service](../../internal/api/service/port.go)). The
lifecycle itself is in two packages under `internal/controlstate`:
[`rulelife`](../../internal/controlstate/rulelife/rulelife.go) (rule changes),
[`alertlife`](../../internal/controlstate/alertlife/plan.go) (the evaluation planner, one
capture per scheduled tick, and the alert actions).

> **Reference tests.** The planner's cases are in
> [`alertlife_test.go`](../../internal/controlstate/alertlife/alertlife_test.go) and
> [`race_test.go`](../../internal/controlstate/alertlife/race_test.go); the service's in
> [`port_test.go`](../../internal/api/service/port_test.go) and
> [`port_coverage_test.go`](../../internal/api/service/port_coverage_test.go). If the diagrams and
> the tests diverge, the tests win.

---

## 1. Rule creation

```mermaid
sequenceDiagram
    autonumber
    participant U   as Operator (API / console)
    participant Svc as PortService.CreateRule
    participant Reg as templates.Registry
    participant L   as Control ledger

    U->>Svc: POST /rules { templateKind, templateSpec, … }
    Svc->>Reg: Get(templateKind).Validate(spec)
    alt invalid spec
        Reg-->>Svc: ErrInvalidSpec
        Svc-->>U: 400 VALIDATION
    end
    Svc->>Reg: evaluator.Queries(spec) → validate each query against its ledger
    Svc->>L: rulelife.Create: rule:{id} + eval:rule:{id} + rule.created record (one unit of work)
    L-->>Svc: versions
    Svc-->>U: 201 Created { rule, version } + ETag
```

**Notes**

- The rule ID is a UUIDv7. The rule is the account `rule:{id}`, its configuration in metadata. Its sequence
  `eval:rule:{id}` is created with it, in one unit of work; both start with `state=active`.
- The `rule.created` record carries the rule's version, 1, and a snapshot. It starts the rule's timeline.
- Create and `PATCH` share the rule checks: `name` is not empty, `severity` is a known level,
  `labels` holds at most 32 entries and 1,024 bytes of JSON, and `schedule.kind` is `on_demand` or `cron`, with a valid cron expression.
- The template validates the spec in Go. Nothing parses or stores an expression
  ([ADR-006](../prd/adr-006-templates-without-cel.md)).
- Every later rule change (`PATCH`, `DELETE`) also claims the next version of the sequence
  (option B), so every capture follows the configuration it used, with no other change in between.

---

## 2. Rule evaluation

```mermaid
sequenceDiagram
    autonumber
    participant Trig as Trigger (scheduler tick / POST evaluate)
    participant Svc  as PortService
    participant AL   as alertlife
    participant Reg  as templates.Registry
    participant Data as Data ledgers
    participant L    as Control ledger

    Trig->>Svc: evaluate(rule) at the service's clock (a tick also names its cron instant)
    Svc->>AL: Evaluate (on demand) · EvaluateTick (scheduled)
    AL->>L: Load rule, sequence, meta-alert and alert counts; list the period's active alerts if it counts any
    Note over AL: rule deleted → 404 / RuleDeleted<br/>rule off → 409 / RuleDisabled
    AL->>Reg: Evaluate(spec, resolvers)
    loop Each named source
        Reg->>Data: AggregateVolumes / ListAccounts (live)
        Data-->>Reg: balance per asset
    end
    Reg-->>AL: []Outcome (one per fingerprint) or an error
    Note over AL: Plan (pure): every alert transition, then the capture
    AL->>L: Commit one unit of work, or several for hundreds of alerts (§6b)
    alt an alert moved
        L-->>AL: ErrConflict → load and plan again, on the same reading
    else the rule changed or another evaluation ran
        L-->>AL: ErrConflict → load, read the sources and plan again
    end
    L-->>AL: receipt (capture transaction ID)
    Svc-->>Trig: the capture { transactionID, verdict, transitionCount, notable, evidence, failedStage }
```

**Notes**

- **Live reads, no checkpoint** (ADR-003). Sources are read one after the other, so a rule with
  several sources has a read skew: see [§7](#7-read-consistency--live-reads--tolerance). Typed
  templates use **`big.Int` / `big.Rat` math**, without binary floating point.
- **The period.** `alertlife.Load` derives the period from the rule it reads and the
  evaluation instant (`PeriodType.PeriodID(at)`). That instant is the service's clock, which
  is the read time; a caller cannot set it (no `at` parameter, RFC 0022). Only that period's alerts move. See
  [alert-period-model.md](./alert-period-model.md).
- **What an evaluation loads.** One read brings the rule, its sequence, its meta-alert and its
  alert counts (`alertlife.Load`). When it counts no active alert, which is the usual case, that is the only read.
  Otherwise one list brings the period's alerts that are open,
  acknowledged or accepted, never the resolved history. The template gets the
  fingerprints of those alerts (`Evaluate`'s `active`). After the read, the alerts of the failing
  fingerprints that are not loaded yet, a resolved one to reopen, are loaded by their
  key (`alertlife.LoadFailing`). A rule with one alert per account keeps a short load however many
  accounts it ever flagged.
- **One reading, one capture.** `alertlife.Plan` is a pure function. From the state loaded before the
  sources were read and what the evaluation found, it builds every alert transition and the capture,
  which claims the next version of the sequence. Almost every evaluation is one unit of work. One that
  moves hundreds of alerts is several, and its capture comes with the last (§6b).
- **Conflicts re-plan.** Every transition, an occurrence included, expects the alert's version. When a
  person acted on an alert, the evaluation loads the state and plans again
  from the same reading: the sources did not change their answer. When the rule changed or another
  evaluation committed, it reads the sources again (5 attempts). The run then takes the time of the new
  reading (`Run.Now`), and the period of that time: with the time it started, an alert that the other evaluation
  opened could read as resolved before it opened. Every attempt reads the rule with its sequence or
  after it, so a rule changed meanwhile is judged on its new definition, never on the old one. The idempotency key hashes the
  whole commit: the versions read, so a re-plan never reuses a rejected key, and the evaluation ID, time
  and trigger, so two evaluations never share one.
- **The capture** is a record on the sequence: verdict, trigger, rule version, time of the reads, period, and
  each outcome's evidence, passes included. A rule with one alert per account keeps the evidence of its
  summary only. It lists up to 50 alert transitions
  (`transitionCount` gives the total). An outcome's evidence above 4 KiB is kept as a summary
  (`evidenceTruncated`, `evidenceDigest`, `evidenceBytes`). The capture's
  evidence above 12 KiB becomes a summary that keeps the result and the gap of each outcome
  ([templates.md](./templates.md#evidence-size)), and transitions above 12 KiB are cut from its list
  (`transitionsListed`).
- **Scheduled runs.** `alertlife.EvaluateTick` runs the same steps as an evaluation on
  demand and commits the capture of a cron instant at most once, whatever
  the number of schedulers: the sequence keeps `lastTick`, and a tick already captured writes
  nothing. The cron instant only names the tick: the capture is dated by its read time. The
  scheduler wakes at the cron instant, so the read follows it by the time of the reads, not by up
  to a poll interval. The first firing of a rule just created, changed or turned on can still be up
  to one interval late. Missed firings collapse into the latest. See [scheduler.md](./scheduler.md).
- **Errors.** A read or evaluation failure moves no data alert. The capture records the error and
  its `failedStage` (`read`, `evaluate` or `commit`), and the `evaluation.failed` meta-alert opens (§6).
- **Too many alerts.** More alerts to open or reopen than the rule allows is a failed evaluation
  too (§6b).
- **Who asked.** A rule change and an evaluation on demand record the subject of the caller's token
  (`actor`). A scheduled evaluation records none.

---

## 3. Alert lifecycle

An **Alert** is the stable, deduplicated entity for one `(rule, fingerprint, period)`: the account
`alert:rule:{id}:per:{period}:fp:{hash}`. There is exactly one alert per triple; a reopen flips the
status back to `OPEN` **in place**, with the same `id`.

```mermaid
stateDiagram-v2
    [*] --> OPEN: first failure (opened)
    OPEN --> OPEN: failure (occurrence)
    OPEN --> ACKNOWLEDGED: POST /ack
    ACKNOWLEDGED --> ACKNOWLEDGED: failure (occurrence)
    OPEN --> RESOLVED: run passes (auto) · not reported · POST /resolve · rule deleted
    ACKNOWLEDGED --> RESOLVED: run passes (auto) · not reported · POST /resolve · rule deleted
    OPEN --> ACCEPTED: POST /accept
    ACKNOWLEDGED --> ACCEPTED: POST /accept
    ACCEPTED --> ACCEPTED: failure within the acceptance (occurrence)
    ACCEPTED --> OPEN: amount_changed · rule_changed · acceptance_expired (reopen)
    ACCEPTED --> RESOLVED: run passes (auto) · not reported
    RESOLVED --> OPEN: fails again, failed_again (reopen)
```

The API serves these four statuses. An accepted alert also carries a `resolution`, of kind `accepted_by_business`, with
the terms of its acceptance.

**What the planner does** for each fingerprint of the evaluated period:

| Result \ alert | None | Open or acknowledged | Resolved | Accepted |
|---|---|---|---|---|
| Fail | Open (`OPEN +1`), `occurrences` = 1 | Occurrence: `occurrences` +1, `lastSeenAt`, latest evidence and amount. Nothing when the gap is the same | Reopen, reason `failed_again`, `occurrences` +1 | Occurrence while the rule checks the same thing, the amount stays within what was accepted and `expiresAt` is ahead, nothing when the gap is the same; otherwise reopen, `rule_changed`, `amount_changed` or `acceptance_expired` |
| Pass | Nothing | Resolve `auto`, the unit goes back | Nothing | Resolve `auto` |

**An unchanged failure writes nothing on the alert.** A failure that finds the gap the alert holds, for the same
check (`templates.CheckID`), records no occurrence, no version, no activity record and no event
(`alertlife.Unchanged`). The balances behind the gap do not count: on an active ledger they move at every run. A
failure without a gap gives a finding instead (`templates.Outcome.Finding`): why a ratio is undefined, or how
many accounts are above their limit and for how much. `evaluation.failed` compares its error and `failedStage`.

Every run still leaves its capture, with its time, its verdict and what it found, even when nothing changed: it proves
that the rule ran and what the result was. The capture counts these failures in `occurrencesUnchanged`. On the
alert, `lastSeenAt`, `occurrenceCount`, `lastEvaluationID` and `evidence` are those of the last change of the gap.

Since an unchanged failure writes nothing, a resolution or an acceptance written while the evaluation reads the
sources does not conflict with it: it lands, and the next failing run reopens a resolved alert.

An open, acknowledged or accepted alert of the period that the evaluation no longer reports is
resolved with `not_reported`: after a rule change that renamed its sources, the gap did not pass,
it left the result. Alerts of other periods never move.

**Invariants** (the account model is in
[architecture.md](./architecture.md#the-control-ledger-data-model)):

- **Status units.** An alert holds one unit of `OPEN`, `ACK` or `ACCEPTED`, posted from the rule's
  gauge `pool:rule:{id}`; a transition moves it, and a resolved alert holds none. Giving back a
  unit the alert does not hold fails the whole batch, so two transitions cannot both close it.
- **Versions.** Every transition, an occurrence included, expects the alert's version and takes the
  next one. A concurrent transition makes the commit conflict instead of being overwritten.
- **Occurrences** add one to the alert's `occurrences` field and replace the evidence, the amount, the evaluation and `lastSeenAt`.
  They keep what people wrote on the alert (acknowledgement, acceptance, snooze) and its severity and
  labels, written when it opened: a rule edit of its severity or labels reaches an alert when it next
  opens. A resolution or acceptance written while the evaluation read the sources makes the commit of an
  occurrence conflict, and the re-plan reopens the alert or applies the acceptance.
- **Records.** Every transition, occurrences included, writes an `activity` record on the alert in
  the same unit of work, with an event ID (UUIDv7). `GET /alerts/{id}/events` reads them, and the
  relay publishes them (§8).
- **A reopen** keeps the alert's identity (`id`, rule, period, fingerprint, `firstSeenAt`) and its
  occurrence count, to which the reopen adds one. Its `openedAt` becomes the time of the reopen. It drops the previous acknowledgement, resolution and acceptance, which stay in the records.
- **Snooze** is a write with no status move (§5).

---

## 4. Resolution paths

```mermaid
flowchart LR
    subgraph Closure
        A[Auto<br/>a run passes] --> R(RESOLVED)
        N[Not reported<br/>a run no longer reports it] --> R
        F[Fixed by booking<br/>POST /resolve + note + tx refs] --> R
        D[Rule deleted<br/>deletion sweep] --> R
        B[Accepted by business<br/>POST /accept + note] --> AC(ACCEPTED)
    end
    R -.fails again.-> Reopen(Same alert<br/>status → OPEN, reopened)
    AC -.amount outside it, or expired.-> Reopen
```

| Path | `resolution.kind` | Author | Note | Tx refs | Evidence snapshot |
|---|---|---|---|---|---|
| A run passes | `auto` | system | — | — | — |
| A run no longer reports it | `not_reported` | system | — | — | — |
| `POST /resolve` | `fixed_by_booking` | operator | optional; without the check, a note or a transaction is required | optional, checked | — |
| Rule deleted | `rule_deleted` | system | — | — | — |
| `POST /accept` | `accepted_by_business` | operator | **required** | — | frozen at acceptance |

- **A manual resolution on a continuous rule** is checked: `alertlife.ResolveChecked` runs an
  evaluation like any other, with the trigger `resolve`. If it closes the alert, the resolution is the
  person's. If the gap is still there (`409`) or the evaluation fails (`503`), the alert stays open and
  the capture says why. A periodic rule, a rule that is off,
  a deleted rule and the meta-alert are resolved without the check (`alertlife.Resolve`), with a note or a
  transaction reference (`400` otherwise), and so is
  a rule turned off or deleted while the check runs: its commit conflicts, and the retry finds it
  not evaluable.
- **Transaction references** are checked against the data ledgers before anything is written (see
  [api.md](./api.md#post-alertsidresolve)).
- **An acceptance** records the latest amount. It holds for that amount only or, with a `limit`, for
  every gap on the same side up to it, in the gap's unit (see
  [templates.md](./templates.md#tolerance-and-acceptance)). `expiresAt` is required on a
  continuous rule (90 days at most) and refused on a periodic one. An alert of a deleted rule cannot
  be accepted (`409`): the deletion sweep resolves it. Nor can the alert of an `account_differences` rule with one alert
  per rule, which has no list of accounts to accept ([templates.md](./templates.md#tolerance-and-acceptance)). The service reads the rule
  before it accepts and takes no lock on it: an acceptance that crosses a deletion lands, and the sweep
  closes the alert, as if the acceptance had come just before the deletion.
- **A rule edit ends the acceptance** when the rule then checks something else: nobody accepted the gap it
  finds. Each failure keeps on its alert which check found it (the field `check`), and the planner reopens
  an accepted alert whose failure comes from another one, reason `rule_changed`. The edit itself moves no
  alert: the next evaluation does.
- **Expiry waits for an evaluation.** The first evaluation after `expiresAt` that gives a verdict ends the
  acceptance: the alert reopens when the gap is still there, reason `acceptance_expired`, and resolves
  when it is gone. A reopened alert thus always carries evidence of now. Until that evaluation the
  alert stays accepted: up to the next firing of a scheduled rule, and for as long as the rule is off,
  has no schedule, or cannot read its sources. In the last case the `evaluation.failed` alert says so. A
  client compares `expiresAt` with the time to show an acceptance as expired.
- **A rule deletion** is a rule change, then a sweep (`rulelife.CloseAlerts`) that resolves the
  rule's open, acknowledged and accepted alerts in batches of 100. No run is left to end an acceptance:
  its terms stay in the alert's records. The sweep lists them through the `status` and `rule` indexes,
  so it never reads a resolved alert. A `DELETE` repeated after the sweep finds none and
  writes nothing. The rule is already deleted when the sweep starts, so a sweep cut short answers
  `503`; a second `DELETE` finishes it, and so does the next startup (`PortService.Recover`), which
  finds the rule through its gauge `pool:rule:{id}`.

The *current* closure is on the alert's account; every earlier closure across reopens is in the
alert's activity records.

---

## 5. Snooze & notification suppression

Once rules fire on a [schedule](./scheduler.md), a still-broken alert whose evidence changes takes
an occurrence on every tick, and each occurrence is published as `UPDATED_ALERT`. Reconciliation **records** what a
consumer needs to suppress noise, but **it does not gate delivery itself**: suppression is a
consumer concern (the Webhooks module, a future digest).

| | What Reconciliation records | Who suppresses |
|---|---|---|
| **Repeat** (a failure on an alert that is open, acknowledged or accepted) | when the gap changed, an occurrence with the latest evidence, and an `alert.occurred` record → `UPDATED_ALERT`; nothing when it is the same (§3) | Reconciliation for an unchanged repeat; the consumer for the others |
| **Snooze** | `snooze` fields (until, by, at, note) on the alert, and an `alert.snoozed` / `alert.unsnoozed` record | the consumer (honor `snooze.until`) |

```mermaid
flowchart LR
    S[POST /alerts/id/snooze<br/>until = T, note] --> M(snooze fields set<br/>+ alert.snoozed)
    M -- POST /alerts/id/unsnooze --> Lift[snooze cleared<br/>+ alert.unsnoozed]
    M -.resolve / auto / accept / deletion.-> Clr[snooze cleared in the closing write]
```

**Rules**

- **Snooze** needs an open or acknowledged alert (`409` otherwise) and a **future** `until`,
  90 days ahead at most (`400` otherwise). Re-snoozing overwrites the window. It takes the alert's version, so an action
  based on a read made before it conflicts.
- **Every closing transition clears the snooze** in the same write: a resolution by a person or by
  a run, an acceptance, and the deletion sweep. A reopened alert is never muted by an old snooze.
- **Unsnooze** lifts a snooze early. On an alert that is not snoozed it writes nothing.
- Snooze and unsnooze do not change the status (`prevStatus == newStatus`).

See [notification-suppression.md](../archive/notification-suppression.md) for why suppression
matters and what a consumer needs.

---

## 6. Evaluation-failure meta-alerts

```mermaid
flowchart TB
    Eval[Template evaluation] -- error --> Plan[alertlife.Plan]
    Plan --> Cap["Capture: verdict error + the error"]
    Plan --> Meta["Open evaluation.failed<br/>period meta · or an occurrence"]
    Plan -.no data alert moves.- Data[(period's alerts)]
```

A read or template failure (resolver timeout, accounts budget exceeded, a template kind this build
does not have) is not a *financial* break. It opens the meta-alert `evaluation.failed` instead of
moving a data alert. The meta-alert is an alert like the others: fingerprint `evaluation.failed`,
period `meta`, severity `high`, and in its fields the error, cut to 1 KiB (`alertlife.ErrorBytes`),
and `failedStage`: `read` when a ledger read failed, `commit` when the evaluation found too many alerts
to open (§6b) or the control ledger refused the plan for good, `evaluate` otherwise. The API returns the
error on the alert. A transport error is recorded as a sentence, such as `the Ledger is unavailable`
(`ledger.PublicError`): its text names internal addresses, and goes to the logs only. The same error on the next run changes nothing on the alert; another one is an occurrence. The evaluation returns the
verdict `error` and its capture records the error, in the same unit of work. The next run that
completes, whatever its verdict, resolves the meta-alert (`auto`).

`evaluation.failed` is the only meta-alert, one per rule. Outside any reconciliation period, it never
counts against a period's status, but the capture's `transitionCount` counts its transitions. It is
resolved by hand without the check.

---

## 6b. What one evaluation writes

```mermaid
flowchart TB
    Read["One reading of the sources"] --> Plan[alertlife.Plan]
    Plan --> Count{"alerts to open<br/>> the rule's maxAlerts?"}
    Count -- yes --> Fail["Failed evaluation<br/>evaluation.failed opens<br/>no data alert moves"]
    Count -- no --> Cut["Cut the transitions into batches<br/>that the Ledger accepts"]
    Cut --> First["Every batch but the last:<br/>alerts + runningEvaluation on the sequence"]
    First --> Last["Last batch: the rest of the alerts<br/>+ the capture"]
```

**The rule limits the alerts it opens.** `maxAlerts` counts the alerts that one evaluation opens, those that open
again after a resolution included. An alert whose acceptance ends does not count: the rule opened it within its limit. It is
200 by default (`alertlife.DefaultMaxAlerts`), and from 1 to 5,000 on an `account_differences` rule with one
alert per account ([templates.md](./templates.md#6-account_differences)). Past it the evaluation fails
(`ErrTooManyAlerts`, `failedStage=commit`): no data alert moves, the verdict is `error`, and
`evaluation.failed` says how many alerts there were, for example `too many alerts to open: 230, the maximum
is 200 per evaluation`. Hundreds of new breaks at once are usually one systemic failure, and each alert sends
an event. Opening the first 200 would look like the whole. Resolutions and occurrences have no limit.

**The Ledger limits a batch, and the evaluation hides it.** The Ledger refuses a batch above 1 MiB of metadata,
or above 4,096 entries in its execution plan (Ledger `main` `33b01bc66`, `--metadata-max-command-bytes` and
`--max-execution-plan-size`, checked before the write enters Raft). An alert that opens takes 17 or 18 entries, and an
accepted alert that reopens about 25: one per metadata field written or removed, and four more. `alertlife.Plan` cuts the transitions into batches under
`controlstate.MaxUnitBytes` (768 KiB) and `controlstate.MaxUnitEntries` (3,072), as `UnitOfWork.Bytes` and
`WriteEntries` measure them. About 170 alerts open in one batch.

- **One reading.** Every batch writes what one reading of the sources found. The sources are never read between
  two batches: the alerts would then come from two different instants.
- **The capture comes last**, with `transitionCount` for the whole evaluation. An evaluation that has a capture is
  complete. An evaluation that was cut short has none.
- **Each batch claims the next version of the rule's sequence.** When a person acts on an alert between two
  batches, the rest is planned again from the same reading; the alerts already written
  stay as they are. A rule change makes the evaluation read the sources again, at a new time. When another evaluation of the
  rule starts to write, this one stops (`ErrSuperseded`, `409 CONFLICT` on demand): the newer reading judges
  every alert, those already written included.
- **The rule says so.** The batches before the last set `runningEvaluation` on the sequence: the evaluation, the
  time of its reading and the number of alerts it writes. It informs and locks nothing. The capture removes it, and
  so does a rule change. Two minutes after the reading (`models.RunningTimeout`) the API answers
  `interrupted: true`. The scheduler runs an interrupted tick again, since no capture holds it. An evaluation on
  demand is not restarted.
- **A batch that the Ledger refuses for good** ends the evaluation with a failed capture, which removes
  `runningEvaluation`. The alerts already written stay.
- **Events** go out for each batch as it lands, before the capture.

A manual resolution lands in the batch that holds its alert, with the marker of its
`Idempotency-Key`: it stands whatever happens to the batches after it. When the evaluation has too many
alerts to open, no data alert moves and the resolution is refused (`503`).

The accounts budget (`MaxAccountsScanned`, 50 000) is another bound: it counts the accounts listed for
`account_metadata` sources and by `account_differences`, whose `maxAccountsScanned` can lower it. An aggregate
lists none, so the budget never limits a rule on asset `*`.

---

## 7. Read consistency — live reads + tolerance

```mermaid
flowchart LR
    Tick[Evaluate @ T] --> Read["Each source, one after the other →<br/>AggregateVolumes or ListAccounts (live)"]
    Read --> Math["Exact big.Int / big.Rat<br/>arithmetic"]
    Math --> Cap["Capture on the rule's sequence<br/>(with every alert transition)"]
```

Reconciliation reads its data ledgers **live**: there are **no query checkpoints** (ADR-003).

- A `ledger` source is one `AggregateVolumes`, an internally consistent server-side snapshot.
- An `account_metadata` source is a `ListAccounts` read page by page, with no common snapshot across
  its pages.
- The `accounts` of an `account_differences` rule are a `ListAccounts` read page by page too. Each account
  is checked alone, so the skew between pages moves no verdict.
- Sources are read one after the other, on the same ledger too. Only a rule with one `ledger` source
  is therefore free of skew.

A rule absorbs the skew between its reads with the tolerance of its template
([templates.md](./templates.md#tolerance-and-acceptance)), and a transient break resolves on the next
run. The evaluation instant only picks the reconciliation period and stamps the capture. It is the
service's clock when the run starts, never a caller's choice.

A period is attested by its last capture before the cut-off, which records its read time: "read at
T", not "as of the cut-off". There is no closing run. Reads are live, so a run just before the
cut-off would still leave the last minutes uncovered, and the Ledger cannot read balances at a date:
`AggregateVolumes` reads live or at a query checkpoint (Ledger `main` `5df003428`,
`misc/proto/bucket.proto:1414-1430`). A transaction dated before the cut-off but committed after the
last capture is not in that capture.

---

## 8. Combined rule history and delivery

There is no event table. History is records written in the same unit of work as the state they
describe:

- **On the rule's sequence** (`eval:rule:{id}`): rule changes (`rule.created`, `rule.updated`,
  `rule.deleted`) and captures. `GET /rules/{id}/timeline` reads them, newest first, and shows each
  capture followed by the alert transitions it lists. Every rule change, and every capture whose
  verdict differs from the previous capture's or that opened, reopened or resolved an alert,
  carries `notable=true`; the timeline's `changes` view keeps only those. A resolution in a capture reads as
  `alert.resolved` when it is a person's checked resolution, `alert.auto_resolved` otherwise.
- **On each alert**: one `activity` record per transition, occurrences and actions included.
  `GET /alerts/{id}/events` reads them. Every transition carries `notable=true`, whoever wrote it (an
  evaluation, an action, a rule deletion); an occurrence does not, so the
  events' `changes` view hides the occurrences.

Records are found through the account their transaction posts to and `cs_record_kind`, both indexed, so a
read never scans the ledger's global log.

**Delivery** is an outbox relay that reads these records and publishes each alert transition on the
broker. The event types, the payload and the guarantees are in
[api.md](./api.md#alert-events-on-the-broker); the mechanism is in
[architecture.md](./architecture.md#event-delivery).
