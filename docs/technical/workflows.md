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
- The `rule.created` record carries the rule's revision (a SHA-256 of its configuration) and a
  snapshot. It starts the rule's timeline.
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
    AL->>L: Load rule, sequence and 2 meta-alerts, then the gauge; list the period's alerts if it counts any
    Note over AL: rule deleted → 404 / RuleDeleted<br/>rule off → 409 / RuleDisabled
    AL->>Reg: Evaluate(spec, resolvers)
    loop Each named source
        Reg->>Data: AggregateVolumes / ListAccounts (live)
        Data-->>Reg: balance per asset
    end
    Reg-->>AL: []Outcome (one per fingerprint) or an error
    Note over AL: Plan (pure): capture + every alert transition
    AL->>L: Commit one unit of work
    alt a version moved (conflict)
        L-->>AL: ErrConflict → load, read the sources and plan again
    end
    L-->>AL: receipt (capture transaction ID)
    Svc-->>Trig: the capture { transactionID, verdict, transitionCount, notable, evidence, failedStage }
```

**Notes**

- **Live reads, no checkpoint** (ADR-003). Sources are read one after the other, so a rule with
  several sources has a read skew: see [§7](#7-read-consistency--live-reads--tolerance). Typed
  templates use **`big.Int` / `big.Rat` math**, without binary floating point.
- **The period.** `PortService.run` derives the period from the rule's period type and the
  evaluation instant (`rule.PeriodType.PeriodID(at)`). That instant is the service's clock, which
  is the read time; a caller cannot set it (no `at` parameter, RFC 0022). Only that period's alerts move. See
  [alert-period-model.md](./alert-period-model.md).
- **What an evaluation loads.** The rule, its sequence, and the alerts of the period that are open,
  acknowledged or accepted: one list per status, never the resolved history. The rule's gauge is read
  first. When it counts no active alert, which is the usual case, nothing is listed: the evaluation
  reads the control ledger three times before the sources (the rule, its state, its gauge) instead of
  six (`alertlife.loadActive`). The template gets the
  fingerprints of those alerts (`EvalInput.Active`). After the read, the alerts of the failing
  fingerprints that are not loaded yet, a resolved one to reopen, are loaded by their key, 200 at a
  time (`alertlife.LoadFailing`). A rule with one alert per account keeps a short load however many
  accounts it ever flagged.
- **One unit of work.** `alertlife.Plan` is a pure function. From the state loaded before the
  sources were read and what the evaluation found, it builds the capture, which claims the next
  version of the sequence, and every alert transition. They commit together, so there is no state
  where the capture exists and the alerts did not move, or the reverse.
- **Conflicts re-plan.** Every transition, an occurrence included, expects the alert's version. If the
  rule, its sequence or an alert moved meanwhile, the commit conflicts, and the evaluation loads,
  reads the sources and plans again (5 attempts). Every attempt reads the rule with its sequence or
  after it, so a rule changed meanwhile is judged on its new definition, never on the old one. The idempotency key hashes the
  whole commit: the versions read, so a re-plan never reuses a rejected key, and the evaluation ID, time
  and trigger, so two evaluations never share one.
- **The capture** is a record on the sequence: verdict, trigger, rule revision, PIT, period, and
  each outcome's evidence, passes included. A rule with one alert per account keeps the evidence of its
  summary only. It lists up to 50 alert transitions
  (`transitionCount` gives the total). An outcome's evidence above 4 KiB is kept as a summary
  (`evidenceTruncated`, `evidenceDigest`, `evidenceBytes`). The capture's
  evidence above 12 KiB becomes a summary, and transitions above 12 KiB are cut from its list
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
- **The cap.** A plan with more opens and reopens than the cap, or more metadata than the byte budget, moves
  no data alert and opens the `alert.cap` meta-alert. Resolutions past the cap wait for the next runs (§6b).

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
    ACCEPTED --> OPEN: amount_changed · acceptance_expired (reopen)
    ACCEPTED --> RESOLVED: run passes (auto) · not reported
    RESOLVED --> OPEN: fails again, failed_again (reopen)
```

The API shows `ACCEPTED` as `RESOLVED` with `resolution.kind = "accepted_by_business"`.

**What the planner does** for each fingerprint of the evaluated period:

| Result \ alert | None | Open or acknowledged | Resolved | Accepted |
|---|---|---|---|---|
| Fail | Open (`OPEN +1`), `occurrences` = 1 | Occurrence: `occurrences` +1, `lastSeenAt`, latest evidence and amount. Nothing when unchanged | Reopen, reason `failed_again`, `occurrences` +1 | Occurrence while the amount stays within what was accepted and `expiresAt` is ahead, nothing when unchanged; otherwise reopen, `amount_changed` or `acceptance_expired` |
| Pass | Nothing | Resolve `auto`, the unit goes back | Nothing | Resolve `auto` |

**An unchanged failure writes nothing.** A failure whose evidence and amount equal the ones the
alert holds records no occurrence, no version, no activity record and no event
(`alertlife.Unchanged`). The capture counts it in `occurrencesUnchanged`. `lastSeenAt` and `occurrenceCount` then say when the failure last changed,
and the captures say that it is still there. A template whose evidence moves on every run, a read
time for instance, still records an occurrence each time. A meta-alert carries no evidence to compare,
so every run that fails the same way records an occurrence on it.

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
  occurrence count, to which a failure adds one and an expiry nothing. It drops the previous acknowledgement, resolution and acceptance, which stay in the records.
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
| `POST /resolve` | `fixed_by_booking` | operator | optional | optional, checked | — |
| Rule deleted | `rule_deleted` | system | — | — | — |
| `POST /accept` | `accepted_by_business` | operator | **required** | — | frozen at acceptance |

- **A manual resolution on a continuous rule** is checked: `alertlife.ResolveCheckedRun` runs an
  evaluation first. If the gap is still there, nothing is written (`409`). If that evaluation fails
  or is capped, nothing is written either (`503`). Otherwise the capture of
  that evaluation and the resolution land in one unit of work. A periodic rule, a rule that is off,
  a deleted rule and the meta-alerts are resolved without the check (`alertlife.Resolve`), and so is
  a rule turned off or deleted while the check runs: its commit conflicts, and the retry finds it
  not evaluable.
- **Transaction references** are checked against the data ledgers before anything is written (see
  [api.md](./api.md#post-alertsidresolve)).
- **An acceptance** records the latest amount. In mode `exact` it holds for that amount; in mode
  `up_to` it holds up to a ceiling (`limit` or `marginBps`), in the gap's unit (see
  [templates.md](./templates.md#tolerance-and-acceptance)). `expiresAt` is required on a
  continuous rule (90 days at most) and refused on a periodic one. An alert of a deleted rule cannot
  be accepted (`409`): the deletion sweep resolves it. Nor can the alert of an `account_differences` rule with one alert
  per rule, which has no list of accounts to accept ([templates.md](./templates.md#tolerance-and-acceptance)). The service reads the rule
  before it accepts and takes no lock on it: an acceptance that crosses a deletion lands, and the alert
  stays accepted, as if the acceptance had come just before the deletion.
- **Expiry** does not wait for a failure. On every tick, the scheduler runs
  `alertlife.ExpireAcceptances` for every continuous rule whose gauge counts an accepted alert: it reopens
  the accepted alerts past their `expiresAt`, reason `acceptance_expired`. The reopened alert keeps
  the fields of its episode: severity, labels, evidence and evaluation. Nothing else runs it: with
  no scheduler enabled, an expired acceptance reopens only on a failing evaluation. Each batch (100 alerts at most) also claims
  the next version of the rule's sequence, like an evaluation and a deletion, so an expiry and a deletion
  of the rule never cross: the one that lands second reads again. An expiry behind a deletion stops, and the
  alert stays accepted. A deletion behind an expiry closes the alert (`rule_deleted`). An evaluation in
  progress starts over.
- **A rule deletion** is a rule change, then a sweep (`rulelife.CloseAlerts`) that resolves the
  rule's open and acknowledged alerts in batches of 100. The sweep lists the rule's `open` alerts,
  then its `ack` alerts, through the `status` and `rule` indexes, so it never reads a resolved or
  accepted alert. Accepted alerts stay accepted. Before the sweep, the `DELETE` reads the rule's
  gauge `pool:rule:{id}`: when it counts no open and no acknowledged alert, there is nothing to sweep,
  so a repeated `DELETE` reads no alert. A rule whose gauge was never
  written has no active alert. The rule is already deleted when the sweep starts, so a gauge that
  cannot be read and a sweep cut short both answer `503`; a second `DELETE` finishes the sweep, and so does the next startup (`PortService.Recover`), which finds the rule
  through its gauge.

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
| **Repeat** (a failure on an alert that is open, acknowledged or accepted) | when the evidence or the amount changed, an occurrence with the latest evidence, and an `alert.occurred` record → `UPDATED_ALERT`; nothing when unchanged (§3) | Reconciliation for an unchanged repeat; the consumer for the others |
| **Snooze** | `snooze` fields (until, by, at, note) on the alert, and an `alert.snoozed` / `alert.unsnoozed` record | the consumer (honor `snooze.until`) |

```mermaid
flowchart LR
    S[POST /alerts/id/snooze<br/>until = T, by, note] --> M(snooze fields set<br/>+ alert.snoozed)
    M -- POST /alerts/id/unsnooze --> Lift[snooze cleared<br/>+ alert.unsnoozed]
    M -.resolve / auto / accept / deletion.-> Clr[snooze cleared in the closing write]
```

**Rules**

- **Snooze** needs an open or acknowledged alert (`409` otherwise) and a **future** `until`
  (`400` otherwise). Re-snoozing overwrites the window. It takes the alert's version, so an action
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
and `failedStage`: `read` when a ledger read failed, `commit` when the control ledger refused the
plan for good, `evaluate` otherwise. A repeat failure is an occurrence. The evaluation returns the
verdict `error` and its capture records the error, in the same unit of work. The next run that
completes, whatever its verdict, resolves the meta-alert (`auto`).

Each rule has two meta-alerts, both in the period `meta`: `evaluation.failed` and `alert.cap`
(§6b). Being outside any reconciliation period, they never count against a period's status, and
the evaluation's summary (opened, occurred) counts data alerts only. They are resolved by hand
without the check.

---

## 6b. The alert cap — withholding a runaway plan

```mermaid
flowchart TB
    Plan[alertlife.Plan] --> Count{"opens and reopens<br/>> MaxTransitions<br/>or > byte budget?"}
    Count -- no --> Drive[Commit capture + every transition<br/>resolve alert.cap if open]
    Count -- yes --> Hold["Commit capture only<br/>no data alert moves"]
    Hold --> Meta["Open alert.cap meta-alert<br/>period meta<br/>plannedTransitions, maxTransitions,<br/>plannedBytes, maxBytes"]
```

A fan-out rule — one whose sources declare asset `*`, or `account_differences` with one alert per account —
turns matched assets or accounts into alerts, and only this cap bounds how many. A rule that
finds hundreds of new breaks at once is reporting one systemic failure; opening hundreds of tickets
buries it. One unit of work also has to fit in one ledger batch.

So the planner bounds the opens and reopens of a plan, and the metadata they carry. A unit of work commits as one Ledger batch, and the Ledger refuses a batch
above 1 MiB of metadata by default, counted over the whole batch (Ledger `main` `f919af17d`,
`internal/domain/processing/processor.go:285-288`): 200 opens with 4 KiB of evidence and 20
labels each carry 1.18 MB. The planner measures a plan with `UnitOfWork.Bytes`, an upper
bound of what the Ledger adapter writes, against `controlstate.MaxUnitBytes` (768 KiB), of which
it keeps 56 KiB for the capture, the sequence and the meta-alerts. If they exceed
`MaxTransitions` (`alertlife.DefaultMaxTransitions`, 200; 0 means the default) or that byte budget,
it moves **no** data alert and opens one `alert.cap` meta-alert with the planned count and size and
both bounds (the count includes the resolutions held back, the size does not), which the API returns as the alert's `cap`. Its `maxBytes` is the part of the budget
left to the alert writes, 712 KiB. A repeat updates the four figures, and a later run that fits
resolves the alert.

Four properties are load-bearing:

- **Opens and reopens are all or nothing, never a subset.** Applying part of them would leave the
  skipped outcomes out of this evaluation, and an alert the evaluation does not report is resolved
  as `not_reported`: a truncated plan would resolve alerts *because* there were too many problems
  to report.
- **Resolutions take what is left.** When the opens and reopens fit, the resolutions fill the rest
  of the cap and of the byte budget: first the alerts that pass, in fingerprint order, then the ones no longer
  reported. The others wait for the next runs, which
  resolve them in turn, and the capture records `resolutionsDeferred`. A deferred alert keeps its
  status during the run. A backlog of 1,000 alerts that pass at once closes in five runs, with no
  `alert.cap` (`TestALargeBacklogDrainsOverSeveralRuns`). A checked manual resolution is never
  deferred.
- **Occurrences do not count.** If they did, a period with more open alerts than the cap would stay
  capped for good: a run can record an occurrence on every open alert, so nothing would open or resolve in it
  again. Occurrences have their own bound, `MaxOccurrences`
  (`alertlife.DefaultMaxOccurrences`, 200): past it, the alerts seen longest ago get theirs, the
  others wait for a later run, and the capture records `occurrencesSkipped`. The occurrences also
  take only what is left of the byte budget once the writes are planned: past it they wait in the
  same way. A skipped alert is not held during that run, so a resolution written meanwhile lands,
  and the next failing run reopens it. Without the byte budget, the Ledger would refuse a busy
  period's batch (`METADATA_LIMIT_EXCEEDED`) on every run, and nothing would move in the period
  (`TestIntegration_ABusyPeriodFitsOneCommand`).
- **The evaluation is unaffected.** The capture is written with its real verdict (`fail`, not
  `error`), its evidence and `capped=true`.

A manual resolution whose checking evaluation plans more than the cap is refused (`503`): nothing
is written.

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
  evaluation, an action, the acceptance sweep, a rule deletion); an occurrence does not, so the
  events' `changes` view hides the occurrences.

Records are found through the account their transaction posts to and `cs_record_kind`, both indexed, so a
read never scans the ledger's global log.

**Delivery** is an outbox relay that reads these records and publishes each alert transition on the
broker. The event types, the payload and the guarantees are in
[api.md](./api.md#alert-events-on-the-broker); the mechanism is in
[architecture.md](./architecture.md#event-delivery).
