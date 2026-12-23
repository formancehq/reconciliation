# Architecture

Where the pieces live and how they fit together. Reconciliation has no database of its own: its
state lives on a Ledger v3 **control ledger**, created by Reconciliation in STRICT mode and named by
`--ledger-control-v3-name` (default `recon-control`). It reads the ledgers it reconciles **live**,
and it records each evaluation as an immutable **capture**. The service writes through the
`controlstate` port (RFC 0022); the Ledger adapter is `internal/controlstate/ledgerstate`.

For why templates are typed Go, see [ADR-006](../prd/adr-006-templates-without-cel.md). For the read
model, see [ADR-003](../prd/adr-003-checkpoint-anchor-and-crosscheck.md), which supersedes
[ADR-002](../archive/adr-002-pit-consistency.md). For multi-source semantics, see
[ADR-004](../prd/adr-004-multi-source-comparisons.md). The exact accounts, assets and programs of
the control ledger are in [ledger-v3-storage.md](./ledger-v3-storage.md).

---

## Package layout

```text
internal/
├── models/           Go types: Rule, EvaluationResult, Capture, Alert, AlertEvent, Resolution, RuleActivity
├── store/            Contract types, list queries and sentinel errors shared by the service and the API
├── controlstate/     The port: Load, Commit (one unit of work), List, ListPage, Records, Feed
│   ├── ledgerstate/       Ledger v3 adapter: one account per entity, the reconciliation chart,
│   │                      stored Numscript programs, ownership marker, Discovery checks
│   ├── memstate/          In-memory adapter, the reference behavior for the contract suite
│   ├── controlstatetest/  The contract suite every adapter passes
│   ├── rulelife/          Rule creation, change, on/off, deletion and the sweep of a deleted rule's alerts
│   └── alertlife/         The evaluation planner, one capture per scheduled tick (EvaluateTick), the expiry
│                          of acceptances and the alert actions (ack, resolve, accept, snooze)
├── ledgerpb/         Generated Ledger v3 gRPC protos, only those called: common, bucket, audit,
│                     signature (`just sync-ledger-proto`; see proto/ledger/README.md)
│                     and grpcprotocol, the protocol revision declared on every RPC
├── ledger/           Ledger v3 gRPC client: signed batches, provisioning, accounts, transactions,
│                     aggregates; live Reader
│   └── ledgertest/        The Ledger calls only tests make (scratch ledgers, seeded metadata)
├── ledgerauth/       Ed25519 request signing and TLS; refuses an insecure transport by default
├── ledgerschema/     The record metadata keys, the query filter builders and the query translator
├── engine/           What a template reads through (LedgerResolver), the accounts budget, asset helpers
├── templates/        The template catalog, evaluated in Go
├── scheduler/        The in-process cron scheduler
└── api/
    ├── service/      PortService: rules, evaluations, alerts, captures, timeline, transaction
    │                 references, startup recovery and the alert event relay
    ├── backend/      Service, what the handlers and the scheduler call, and its generated mock
    ├── rule.go / evaluation.go / alert.go / capture.go / activity.go   HTTP handlers
    ├── idempotency.go  Idempotency-Key replay
    └── router.go
```

---

## Layer responsibilities

```mermaid
flowchart TB
    subgraph API
        HTTP[HTTP handlers] --> Svc[PortService]
    end
    Svc --> Reg[templates.Registry]
    Svc --> Life["rulelife / alertlife"]
    Life --> Port[controlstate.Store]
    Port --> Recon[("control ledger (gRPC)<br/>rules, alerts, captures, activity")]
    Reg --> LR["ledger.Reader<br/>(engine.LedgerResolver)"]
    LR --> Data[("data ledgers A/B/C/...<br/>(live)")]
    Svc --> Relay[EventRelay] --> Broker[(broker, topic reconciliation)]
```

| Layer | Responsibility | Key types |
|---|---|---|
| **HTTP** | Typed surface, auth scopes, cursor pagination, `If-Match` | handlers in [`internal/api/`](../../internal/api/), routes in [`router.go`](../../internal/api/router.go) |
| **Service** | Validation, evaluation orchestration, transaction-reference checks, recovery, events | `PortService` ([`port*.go`](../../internal/api/service/)) |
| **Lifecycle** | Plans every write as units of work: every alert transition of an evaluation, then its capture; or one action | `rulelife`, `alertlife` |
| **Port** | Versioned entities, status moves, counters, records; conflicts as `ErrConflict` | `controlstate.Store`, `ledgerstate.Store` |
| **Templates** | Typed specs; per-fingerprint outcomes; exact integer and rational arithmetic | `Evaluator`, `Outcome`, `Registry` |
| **Reads** | Ledger reads, live, strictly ledger to ledger, and their accounts budget | `engine.LedgerResolver`, `engine.MaxAccountsScanned`, `ledger.Reader` |

---

## Typed financial evaluation

Templates are typed Go ([ADR-006](../prd/adr-006-templates-without-cel.md)). At **rule creation**
and **rule change** the template validates its spec in Go. An evaluation reads each source once, live
(ADR-003). `account_differences` with one alert per account also reads again the accounts whose alert is
active and that the query no longer returned. Nothing parses, stores or evaluates an expression.
`engine.MaxAccountsScanned` (50,000) caps how many accounts one evaluation
may list, for its `account_metadata` sources or for `account_differences`. The service gives each attempt
five minutes to read its sources and compute (`EvaluationTimeout`, [scheduler.md](./scheduler.md#how-it-works)).

The templates use exact `big.Int` / `big.Rat` arithmetic on integers in minor units.
`balance_equation` evaluates a signed integer-coefficient sum; `source_consensus` evaluates the
max-minus-min spread; `exchange_rate_bounds` compares a quote/base ratio after accounting for both
asset precisions; and `coverage_ratio_bounds` compares two signed portfolio totals. No path converts
ledger values or decimal bounds to binary floating point. The catalog is in
[templates.md](./templates.md).

Reads (ADR-003): reconciliation is strictly **ledger to ledger**, and every read is **live** (see
[Reads](#reads-live-then-a-capture)).

Ledger v3 segregates balances by `(account, asset, color)`. Source contracts remain asset-based:
aggregate reads request `collapse_colors`, and account reads sum all returned color rows for the
same asset. So an observed `USD/2` balance is the total of its uncolored and colored buckets.
Selecting or comparing an individual color is not exposed by any template; see
[color-of-money.md](./color-of-money.md).

See [engine/resolvers.go](../../internal/engine/resolvers.go), the reads a template makes, and
[ledger/resolver.go](../../internal/ledger/resolver.go), which makes them.

## One contract

The API serves one contract, unversioned, at `/rules` and `/alerts`. Rules, alerts and captures carry
no contract version. A persisted rule that names a template kind this build does not have is not
rewritten: it evaluates to an ERROR with an `evaluation.failed` meta-alert.

---

## The control-ledger data model

Reconciliation stores everything on its control ledger. The data ledgers it reconciles are
external and read-only to it. The layout is one account per entity (RFC 0022):

| Account | Role |
|---|---|
| `rule:{id}` | The rule: its version, its configuration as metadata, `state` (`active` or `deleted`) |
| `eval:rule:{id}` | The rule's sequence: the last evaluation, `lastTick`, and the rule's `state` and `enabled`, which every evaluation checks here. A rule change (option B) and an expiry of acceptances claim it too |
| `alert:rule:{id}:per:{period}:fp:{fp}` | One alert: version, status unit, occurrence count, evidence and resolution as metadata |
| `pool:rule:{id}` | The rule's gauge: every unit posted to the rule's entities comes from it, so its balances count them |
| `relay:events`, `pool:relay` | The event relay's cursor and its gauge |

- **Version.** Each write posts `[V 1]` from the gauge to the entity under the transaction
  reference `<kind>:<id>:v<n+1>` (for example `rule:<id>:v3`). A writer that read an outdated version gets a reference conflict,
  returned as `ErrConflict`, and re-plans.
- **Rule changes.** A rule change writes the rule and claims the next version of its sequence in one
  transaction (option B of RFC 0022). An evaluation therefore needs no guard on the rule, and every
  capture sits after the configuration it used. The alternative, a guard on the rule in every
  evaluation, adds one transaction to each evaluation.
- **Status.** An alert holds one unit of `OPEN`, `ACK` or `ACCEPTED`; a transition moves it. A
  resolved alert holds none. Giving back a unit the alert does not hold fails the whole batch.
- **Occurrences.** An occurrence is a repeat failure whose evidence or amount changed. It is a write
  like the others: a new version, one more in `occurrences`, and the new evidence, amount and `lastSeenAt` among
  the alert's fields. If a person's action lands first, the evaluation conflicts and re-plans. If the
  occurrence lands first, an action based on the previous gap conflicts.
- **Gauges.** `−balance(pool:rule:{id}, OPEN)` counts the rule's open alerts, and so on for each
  status: the rules list reads its counts in one call.
- **Records.** A capture, a rule change and each alert transition are records, found by the
  account their transaction posts to. A record belongs to the write it describes
  and shares its transaction, so state and history commit together.
- **Units of work.** An evaluation commits every alert transition and its capture in one batch, or
  in several when hundreds of alerts move, the capture in the last
  ([workflows.md](./workflows.md#6b-what-one-evaluation-writes)).
  A batch's idempotency key hashes its content, versions read and evaluation ID included, so a
  retransmit is deduplicated and a concurrent writer loses on the version reference instead.

The programs (`cs_write`, `cs_record`) are stored Numscript,
in [`ledgerstate/scripts.go`](../../internal/controlstate/ledgerstate/scripts.go); the chart is in
[`layout.go`](../../internal/controlstate/ledgerstate/layout.go).

**Ownership.** At startup `ledgerstate.Store.Claim` creates the control ledger with the chart in
STRICT mode and the metadata `reconciliation.control = rfc0022/v2`. A ledger without that marker is
refused, and nothing is written to it.

---

## Reads: live, then a capture

An evaluation reads its data ledgers **live** (ADR-003), one source after the other. The Ledger has no
atomic multi-ledger read of live balances. What each read guarantees, where the skew comes from and
how a period is attested are in
[workflows.md](./workflows.md#7-read-consistency--live-reads--tolerance).

Every evaluation that commits is recorded as an **immutable capture** on the rule's sequence: verdict, trigger,
rule version, time of the reads and each outcome's evidence, passes included. The evidence holds the source values
of the verdict, so the decision can be checked after the ledgers move on. Above the
[evidence budget](./templates.md#evidence-size), the capture keeps a summary and the digest of the full
evidence instead. A rule preview, and a manual resolution refused by its check, record nothing.

---

## Event delivery

Alert events are published by Reconciliation's own relay, not by the Ledger events sink.
`service.EventRelay` reads the control ledger's `activity` records after the cursor `relay:events`,
publishes each alert transition on the topic `reconciliation` through go-libs messaging, then moves
the cursor, one write for up to 100 records. It never reads the captures, so an evaluation that moves
no alert costs the relay no write. A commit nudges it, and it also polls every 2 seconds. The message ID is the event's UUIDv7, stored with the transition, so it survives a
restore. The event types, the payload and the delivery guarantees are in
[api.md](./api.md#alert-events-on-the-broker).

The relay runs on the replica that runs the scheduler, and only with a broker configured.

An event the broker does not take waits in the control ledger, and the relay sends it at a later poll. The
service keeps running. NATS has one exception: when the server refuses the same login twice, its client gives
up and go-libs stops the process, so that a restart reads the current credentials. With NATS and
Kafka, the service also starts only if the broker answers.

### Why not the Ledger events sink

A Ledger events sink would deliver the control ledger's writes too, but as the wrong events and with
an identity that a restore breaks (checked on Ledger `main` `33b01bc66`):

- **Scope.** `SinkConfig` (`misc/proto/common.proto:707`) filters on `event_types` only. It has no
  ledger field, so a sink reads the audit entries of every ledger of the cluster.
- **Format.** A sink publishes one `AuditEvent` per committed proposal: the audit entry and its logs
  (`misc/proto/events.proto:28`). Every consumer would have to decode Reconciliation's metadata, and the control ledger's layout would become a
  public format.
- **Identity after a restore.** A sink event is identified by its audit sequence, which a restore takes
  back to the last entry restored (`docs/ops/backup-restore.md:743`). Entries written after it take sequences that the
  lost tail had already published, so a consumer that deduplicates on the sequence drops new events.
  The relay's event ID is stored with the transition, so a re-sent event keeps its ID and a new
  event gets a new one.

The sink remains the right tool to export a ledger's raw history.

---

## Concurrency and consistency

- **Engine** is concurrency-safe and holds no mutable state.
- **Writes** are guarded by version references on the control ledger, not by an application lock.
  A write that lost the race gets `ErrConflict`: the planner re-plans, and an alert
  action or a rule edit answers `409 CONFLICT` with the current `ETag`, with or without `If-Match`. Only the service checks `If-Match`,
  inside the write.
- **Ledger errors.** A gRPC `Internal` or `Unknown` with no `ErrorInfo` reason, such as a stream
  reset, may have landed: it is `ErrUnavailable`, retried with the same idempotency key (a landed
  batch replays), never a rejection. The gauges are read with the entities, in the same `Load`.
- **Replicas** share the control ledger and hold no local state. Several schedulers are safe:
  `alertlife.EvaluateTick` lands one capture per scheduled tick (see [scheduler.md](./scheduler.md)).
- **Recovery.** After startup `PortService.Recover` finishes, in the background, the rule deletions a
  crash cut short: it closes the alerts of the deleted rules that still have active ones. A failing
  rule does not stop the others. Expired acceptances are reopened by the scheduler only.
- **A capture names the version of the rule it judged.** Each rule change makes a version and records a
  snapshot of the rule under it, so an observation stays tied to the configuration evaluated.

---

## Dependencies

| Library | Why |
|---|---|
| `google.golang.org/grpc` + `internal/ledgerpb` | Ledger v3 gRPC transport (control ledger and data-ledger reads). |
| `github.com/go-jose/go-jose/v4` | Ed25519 request signing for the secure Ledger transport. |
| `github.com/formancehq/go-libs/v5` | Lifecycle, auth, health, telemetry, HTTP errors and pagination, and the messaging publisher of the relay. |

There is no Postgres, no migrations framework and no Formance SDK dependency.

---

## Current limits

- **No atomic multi-ledger read.** A capture records the observed numbers, not a cut that can be
  queried again.
- **No read at the cut-off.** A period is attested by its last capture before the cut-off, which
  records its read time.
- **No transaction-level (lettering) reconciliation.** The proposal is
  [ADR-005](../prd/adr-005-transaction-level-reconciliation.md).
