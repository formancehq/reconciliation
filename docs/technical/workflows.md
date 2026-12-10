# Lifecycle Workflows

The product surface is a **business lifecycle**, not a generic rules engine. This document is the visual reference for that lifecycle:

> **Observe → Detect → Alert → Evidence → Resolve or Accept**

Each diagram shows one flow. All state lives on the control ledger (`--ledger-control-v3-name`,
default `recon-control`), one account per entity; the layout, versions, status units and gauges are
in [architecture.md](./architecture.md#the-control-ledger-data-model). The ledgers being reconciled
are read **live** (no query checkpoints), and each evaluation writes an immutable **capture**
(see [ADR-003](../prd/adr-003-checkpoint-anchor-and-crosscheck.md), which supersedes the checkpoint
model of [ADR-002](../archive/adr-002-pit-consistency.md)).

The service is `PortService` ([internal/api/service](../../internal/api/service/port.go)). The
lifecycle itself is in three packages under `internal/controlstate`:
[`rulelife`](../../internal/controlstate/rulelife/rulelife.go) (rule changes),
[`alertlife`](../../internal/controlstate/alertlife/plan.go) (the evaluation planner and the alert
actions) and [`tick`](../../internal/controlstate/tick/tick.go) (one capture per scheduled tick).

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
- Create and `PATCH` share the rule checks: `name` is not empty, `severity` is a known level, and
  `schedule.kind` is `on_demand` or `cron`, with a valid cron expression.
- The template validates the spec in Go. Nothing parses or stores an expression
  ([ADR-006](../prd/adr-006-templates-without-cel.md)).
- Every later rule change (`PATCH`, `DELETE`) also claims the next version of the sequence
  (option B), so every capture sits after the configuration it used.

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
    Svc->>AL: Evaluate (on demand) · tick.Commit + TickPlan (scheduled)
    AL->>L: Load sequence + 2 meta-alerts, list the period's alerts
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

- **Live reads, no checkpoint** (ADR-003). Each source is one `AggregateVolumes`, an internally
  consistent server-side snapshot, so a **single-ledger** rule is skew-free. **Cross-ledger** rules
  read each source separately; the template's per-asset `tolerances` absorb the skew. Typed templates use
  **`big.Int` / `big.Rat` math**, without binary floating point.
- **The period.** `PortService.run` derives the period from the rule's period type and the
  evaluation instant (`rule.PeriodType.PeriodID(at)`). That instant is the service's clock, which
  is the read time; a caller cannot set it (no `at` parameter, RFC 0022). Only that period's alerts move. See
  [alert-period-model.md](./alert-period-model.md).
- **One unit of work.** `alertlife.Plan` is a pure function. From the state loaded before the
  sources were read and what the evaluation found, it builds the capture, which claims the next
  version of the sequence, and every alert transition. They commit together, so there is no state
  where the capture exists and the alerts did not move, or the reverse.
- **Conflicts re-plan.** Every transition except an occurrence expects the alert's version. If the
  rule, its sequence or an alert moved meanwhile, the commit conflicts, and the evaluation loads,
  reads the sources and plans again (5 attempts). The idempotency key carries the evaluation ID,
  time and trigger, so a re-plan never reuses a rejected key.
- **The capture** is a record on the sequence: verdict, trigger, rule revision, PIT, period, and
  each outcome's evidence, passes included. It lists up to 50 alert transitions
  (`transitionCount` gives the total). An outcome's evidence above 4 KiB is kept as a summary
  (`evidenceTruncated`, `evidenceDigest`, `evidenceBytes`). A capture stays under 12 KiB: its
  evidence is summarised first, then it lists fewer transitions (`transitionsListed`).
- **Scheduled runs.** `tick.Commit` commits the capture of a cron instant at most once, whatever
  the number of schedulers: the sequence keeps `lastTick`, and a tick already captured writes
  nothing. The cron instant only names the tick: the capture is dated by its read time. The
  scheduler wakes at the cron instant, so the read follows it by the time of the reads, not by up
  to a poll interval. Missed firings collapse into the latest. See [scheduler.md](./scheduler.md).
- **Errors.** A read or evaluation failure moves no data alert. The capture records the error and
  its `failedStage` (`read` or `evaluate`), and the `evaluation.failed` meta-alert opens (§6).
- **The cap.** A plan with more alert transitions than the cap moves no data alert and opens the
  `alert.cap` meta-alert (§6b).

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
| Fail | Open (`OPEN +1`, `OCC +1`) | Occurrence: `OCC +1`, `lastSeenAt`, latest evidence; the version stays | Reopen, reason `failed_again` | Occurrence while the amount stays within what was accepted and `expiresAt` is ahead; otherwise reopen, `amount_changed` or `acceptance_expired` |
| Pass | Nothing | Resolve `auto`, the unit goes back | Nothing | Resolve `auto` |

An open, acknowledged or accepted alert of the period that the evaluation no longer reports is
resolved with `not_reported`: after a rule change that renamed its sources, the gap did not pass,
it left the result. Alerts of other periods never move.

**Invariants** (the account model is in
[architecture.md](./architecture.md#the-control-ledger-data-model)):

- **Status units.** An alert holds one unit of `OPEN`, `ACK` or `ACCEPTED`, posted from the rule's
  gauge `pool:rule:{id}`; a transition moves it, and a resolved alert holds none. Giving back a
  unit the alert does not hold fails the whole batch, so two transitions cannot both close it.
- **Versions.** Every transition except an occurrence expects the alert's version and takes the
  next one. A concurrent transition makes the commit conflict instead of being overwritten.
- **Occurrences** add `OCC` and set live fields without a new version, so an acknowledgement
  written meanwhile still lands. The live fields carry `episode`, the `openedAt` the occurrence counted
  on; they belong to the current episode only when it matches (`alertlife.LiveCurrent`). The API reads
  the evidence and the evaluation from them, but the severity and labels from the alert's fields,
  written when it opened: a rule edit of its severity or labels reaches an alert when it next opens,
  and the indexed `severity` filter agrees with what the alert shows. An occurrence also proves that the alert still holds its status
  unit: a resolution or acceptance written while the evaluation read the sources makes the commit
  conflict, and the re-plan reopens the alert.
- **Records.** Every transition, occurrences included, writes an `activity` record on the alert in
  the same unit of work, with an event ID (UUIDv7). `GET /alerts/{id}/events` reads them, and the
  relay publishes them (§8).
- **A reopen** keeps the alert's identity (`id`, rule, period, fingerprint, `firstSeenAt`) and
  drops the previous acknowledgement, resolution and acceptance, which stay in the records.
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
  evaluation first. If the gap is still there, nothing is written (`409`). Otherwise the capture of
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
  be accepted (`409`): the deletion sweep resolves it. The acceptance expects the rule at the
  version it read (`alertlife.Accept`), so a deletion that lands between the read and the commit
  refuses it too; otherwise the sweep, which leaves accepted alerts, would leave it accepted for good.
- **Expiry** does not wait for a failure. On every tick, the scheduler runs
  `alertlife.ExpireAcceptances` for every rule whose gauge counts an accepted alert: it reopens
  the accepted alerts past their `expiresAt`, reason `acceptance_expired`. The reopened alert keeps
  the fields of its episode: severity, labels, evidence and evaluation, the
  latest occurrence's when it wrote them. Startup recovery runs it too.
- **A rule deletion** is a rule change, then a sweep (`rulelife.CloseAlerts`) that resolves the
  rule's open and acknowledged alerts in batches of 100. The sweep lists the rule's `open` alerts,
  then its `ack` alerts, through the `status` and `rule` indexes, so it never reads a resolved or
  accepted alert. Accepted alerts stay accepted. Before the sweep, the `DELETE` reads the rule's
  gauge `pool:rule:{id}`: when it counts no open and no acknowledged alert, there is nothing to sweep,
  so a repeated `DELETE` reads no alert. A gauge the store cannot read fails the `DELETE`; a rule
  whose gauge was never written has no active alert. A sweep cut short answers `503`; a second
  `DELETE` finishes it, and so does the next startup (`PortService.Recover`), which finds the rule
  through its gauge.

The *current* closure is on the alert's account; every earlier closure across reopens is in the
alert's activity records.

---

## 5. Snooze & notification suppression

Once rules fire on a [schedule](./scheduler.md), a still-broken alert takes an occurrence on every
tick, and each occurrence is published as `UPDATED_ALERT`. Reconciliation **records** what a
consumer needs to suppress noise, but **it does not gate delivery itself**: suppression is a
consumer concern (the Webhooks module, a future digest).

| | What Reconciliation records | Who suppresses |
|---|---|---|
| **Repeat** (a failure on an alert that is already open) | an `OCC` bump with the latest evidence, and an `alert.occurred` record → `UPDATED_ALERT` | the consumer (for example, deduplicate on unchanged evidence) |
| **Snooze** | `snooze` fields (until, by, at, note) on the alert, and an `alert.snoozed` / `alert.unsnoozed` record | the consumer (honour `snooze.until`) |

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
and `failedStage`: `read` when a ledger read failed, `evaluate` otherwise. A repeat failure is an
occurrence. The
evaluation returns `ERROR` and its capture records the error, in the same unit of work. The next
successful run resolves the meta-alert (`auto`).

Each rule has two meta-alerts, both in the period `meta`: `evaluation.failed` and `alert.cap`
(§6b). Being outside any reconciliation period, they never count against a period's status, and
the evaluation's summary (opened, occurred) counts data alerts only. They are resolved by hand
without the check.

---

## 6b. The alert cap — withholding a runaway plan

```mermaid
flowchart TB
    Plan[alertlife.Plan] --> Count{"alert writes<br/>> MaxTransitions<br/>or > byte budget?"}
    Count -- no --> Drive[Commit capture + every transition<br/>resolve alert.cap if open]
    Count -- yes --> Hold["Commit capture only<br/>no data alert moves"]
    Hold --> Meta["Open alert.cap meta-alert<br/>period meta<br/>plannedTransitions, maxTransitions,<br/>plannedBytes, maxBytes"]
```

A fan-out rule — one whose sources declare asset `*`, so it emits an outcome per asset — turns
matched assets into alerts. The engine's accounts budget caps how much of the *ledger* one
evaluation may read (50 000); it says nothing about how many alerts that read becomes. A rule that
finds hundreds of new breaks at once is reporting one systemic failure; opening hundreds of tickets
buries it. One unit of work also has to fit in one ledger batch.

So the planner counts the alert writes of a plan: every open, reopen and resolution, and the
metadata they carry. A unit of work commits as one Ledger batch, and the Ledger refuses a batch
above 1 MiB of metadata by default, counted over the whole batch (Ledger `main` `f919af17d`,
`internal/domain/processing/processor.go:285-288`): 200 opens with 4 KiB of evidence and a few
labels each already carry 1.18 MB. The planner measures a plan with `UnitOfWork.Bytes`, an upper
bound of what the Ledger adapter writes, against `controlstate.MaxUnitBytes` (768 KiB), of which
it keeps 56 KiB for the capture, the sequence and the meta-alerts. If the writes exceed
`MaxTransitions` (`alertlife.DefaultMaxTransitions`, 200; 0 means the default) or that byte budget,
it moves **no** data alert and opens one `alert.cap` meta-alert with the planned count and size and
both bounds. A later run that fits resolves it.

Three properties are load-bearing:

- **All or nothing, never a subset.** Applying part of a plan would leave the skipped outcomes out
  of this evaluation, and an alert the evaluation does not report is resolved as `not_reported`:
  a truncated plan would resolve alerts *because* there were too many problems to report.
- **Occurrences do not count.** Until 2026-12-03 they did, so a period with more open alerts than
  the cap stayed capped for good: every run counted an occurrence per alert, and nothing opened or
  resolved in it again. Occurrences now have their own bound, `MaxOccurrences`
  (`alertlife.DefaultMaxOccurrences`, 200): past it, the alerts seen longest ago get theirs, the
  others wait for a later run, and the capture records `occurrencesSkipped`. The occurrences also
  take only what is left of the byte budget once the writes are planned: past it they wait in the
  same way. A skipped alert is not held during that run, so a resolution written meanwhile lands,
  and the next failing run reopens it. Until 2026-12-09 the budget did not exist: the Ledger
  refused a busy period's batch (`METADATA_LIMIT_EXCEEDED`) on every run, so every run recorded
  `evaluation.failed` and nothing moved in the period (`TestIntegration_ABusyPeriodFitsOneCommand`).
- **The evaluation is unaffected.** The capture is written with its real verdict (`fail`, not
  `error`), its evidence and `capped=true`.

A manual resolution whose checking evaluation plans more than the cap is refused (`503`): nothing
is written.

The accounts budget (`MaxAccountsScanned`) bounds a rule's *read*; this cap bounds the alert writes of
one evaluation. The two are independent layers.

---

## 7. Read consistency — live reads + tolerance

```mermaid
flowchart LR
    Tick[Evaluate @ T] --> Read["Each source →<br/>AggregateVolumes (live, per source)"]
    Read --> Math["Exact big.Int / big.Rat<br/>arithmetic"]
    Math --> Cap["Capture on the rule's sequence<br/>(with every alert transition)"]
```

Reconciliation reads its data ledgers **live** — there are **no query checkpoints** (ADR-003,
superseding the ADR-002 checkpoint anchor). Each source is one `AggregateVolumes`, an internally
consistent server-side snapshot, so a **single-ledger** rule is skew-free. **Cross-ledger** rules
read each source separately; the transient skew between the reads is absorbed by the template's
per-asset `tolerances`, and continuous monitoring corrects itself on the next tick. The evaluation instant
only picks the reconciliation period and stamps the capture. It is the read time, never a
caller's choice.

There is no closing run in `v3.0.0`: a period is attested by its last capture before the cut-off,
which records its read time. A monthly close read at a query checkpoint is planned for phase 4
(see [control-ledger-layout-spike.md](./control-ledger-layout-spike.md#closing-a-period-decision-of-2026-12-01)).
A certifiable atomic multi-ledger read is a future ledger primitive
([EN-1480](https://formance-team.atlassian.net/browse/EN-1480)).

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

Records are found through the indexed transaction metadata `cs_subject` and `cs_record_kind`, so a
read never scans the ledger's global log.

**Delivery** is an outbox relay, not the Ledger events sink
([architecture.md](./architecture.md#event-delivery)). `service.EventRelay` reads the control
ledger's record feed after its cursor `relay:events`, publishes each alert transition on the topic
`reconciliation`, then moves the cursor:

| Record | Event |
|---|---|
| `alert.opened` | `OPENED_ALERT` |
| `alert.occurred` | `UPDATED_ALERT` |
| `alert.reopened` | `REOPENED_ALERT` |
| `alert.acknowledged` | `ACKNOWLEDGED_ALERT` |
| `alert.resolved` | `RESOLVED_ALERT` |
| `alert.accepted` | `ACCEPTED_ALERT` |
| `alert.snoozed`, `alert.unsnoozed` | `SNOOZED_ALERT`, `UNSNOOZED_ALERT` |

The payload (version `v3`) is `{alert, alertVersion, event}`. The message UUID and its idempotency
key are the event ID stored with the transition, so delivery is at least once and a consumer
deduplicates on the UUID. An event whose alert cannot be read into the API model is skipped and
reported; it does not block later events. The relay runs on the replica that runs the scheduler, and only with a
broker configured. Details: [api.md](./api.md#alert-events-on-the-broker).

---

## 9. Transaction-level (lettering) reconciliation (⏳ planned) — one asynchronous job

```mermaid
flowchart LR
    Cut["Cut per ledger at the business cut-off<br/>transaction id T"] --> Flow["Flow: ListTransactions (T_prev, T]<br/>∧ key present (PSP: payment_ref or a psp.movementKeys field;<br/>product: payment_ref or business_ref)<br/>K id ranges per side (default 8) · a first run seeds its open items from backfillFrom (product side psp.grace earlier)"]
    Cut --> Stock["Stock: live ListAccounts of open holds<br/>rewound with the unfiltered ListTransactions (T, head_tx]<br/>(a first run: on to T_prev, for its starting stock and funds accounts)"]
    Flow --> Join["Join on the PSP payment reference<br/>+ carried and looked-up references<br/>+ continuity, funds book and open-items identities"]
    Stock --> Join
    Join --> Art["flow / carried / stock / breaks .ndjson.gz<br/>→ product ledger's backup storage, recon prefix, 90 days<br/>(incomplete run: no data file)"]
    Art --> Cap["Capture on _recon<br/>(verdict, T per ledger, the manifest's SHA-256) — Ed25519"]
    Cap --> Man["Manifest, written last (files' SHA-256)<br/>the run exists once it is written<br/>(incomplete run: reduced manifest)"]
    Man --> Alert["Alert per (rule, fingerprint, period), rebuilt each tick while the period is open<br/>structured evidence: the period's day list (verdict, counts, net, gross, link), its latest entry as headline<br/>+ the latest day's statement, books and funds book as JSON<br/>opens on an open break (never on the net alone) · breaks paged from the API"]
```

No query checkpoint is taken: the cut is a transaction id per ledger, which no later write moves,
and the rewind makes a live listing exact at the cut. A catch-up from a past day runs the daily
algorithm for every day since, after one rewind that records each day's open book. Aggregate
templates keep reading live (§7). Full design, booking conventions and measurements: [transaction-level-reconciliation.md](./transaction-level-reconciliation.md); the
result files and how to read them: [transaction-level-results.md](./transaction-level-results.md),
whose §5 defines [the alert's evidence](./transaction-level-results.md#the-alerts-evidence);
decision record: [ADR-005](../prd/adr-005-transaction-level-reconciliation.md).
