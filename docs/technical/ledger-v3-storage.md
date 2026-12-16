# Ledger v3 storage model

This page lists the accounts, assets, programs, metadata and queries that Reconciliation uses on
its control ledger. It describes the code on `spike/control-ledger-layout`. Why the layout looks
like this, and what it costs, is in [control-ledger-layout-spike.md](./control-ledger-layout-spike.md)
and RFC 0022. How the pieces fit together is in [architecture.md](./architecture.md).

Reconciliation has no database of its own. It uses:

- one **control ledger** for its rules, evaluations, alerts and their history. Reconciliation
  creates it and names it with `--ledger-control-v3-name` (default `recon-control`);
- the **data ledgers** it reconciles. It reads them live and never writes to them.

The prototype's `--ledger-control-name` flag was removed on 2026-12-02.

```mermaid
flowchart LR
    API["HTTP API"] --> Service["PortService"]
    Service --> Port["controlstate port"]
    Port --> Adapter["ledgerstate.Store"]
    Adapter --> Control["control ledger (default: recon-control)"]
    Service --> Templates["templates"]
    Templates --> Resolver["live Ledger resolver"]
    Resolver --> Data["data ledgers A, B, C, ..."]
```

## Sources of truth

When this page and the code disagree, the code is right.

| Concern | Code |
|---|---|
| Account chart, addresses, gauges, references, projected fields, indexes | [`ledgerstate/layout.go`](../../internal/controlstate/ledgerstate/layout.go) (`Recon`) |
| Writes, reads, idempotency keys, error mapping | [`ledgerstate/ledgerstate.go`](../../internal/controlstate/ledgerstate/ledgerstate.go) |
| Stored Numscript programs and script modes | [`ledgerstate/scripts.go`](../../internal/controlstate/ledgerstate/scripts.go) |
| Ownership marker | [`ledgerstate/ownership.go`](../../internal/controlstate/ledgerstate/ownership.go) |
| Protocol check and metadata limits | [`ledgerstate/discovery.go`](../../internal/controlstate/ledgerstate/discovery.go) |
| The port: keys, versions, units of work, records | [`controlstate/controlstate.go`](../../internal/controlstate/controlstate.go) |
| Alert statuses, assets and fields | [`alertlife/plan.go`](../../internal/controlstate/alertlife/plan.go), [`rulelife/rulelife.go`](../../internal/controlstate/rulelife/rulelife.go) |
| Startup order and flags | [`cmd/ledger.go`](../../cmd/ledger.go) |

## The chart

The chart is `ledgerstate.Recon`. Each entity of the port has one account for its whole life. A
key `{kind, id}` maps to an address:

| Account type | Pattern | Persistence | Port key | Holds |
|---|---|---|---|---|
| `gauge` | `pool:rule:{rule}` | NORMAL | none | The overdraft source of every posting of the rule |
| `rule` | `rule:{rule}` | NORMAL | `{rule, <ruleId>}` | The rule: version and configuration |
| `eval` | `eval:rule:{rule}` | NORMAL | `{eval, <ruleId>}` | The rule's sequence: last evaluation (`lastVerdict`, `lastCaptureAt`, `lastEvaluationID`), `lastTick`; captures and rule activity are recorded on it |
| `alert` | `alert:rule:{rule}:per:{period}:fp:{fp}` | NORMAL | `{alert, <ruleId>:<period>:<fpHash>}` | One alert: version, status unit, occurrences, fields |
| `relay` | `relay:{name}` | NORMAL | `{relay, <name>}` | A cursor of the event relay (`relay:events`) |
| `relay-gauge` | `pool:relay` | NORMAL | none | The overdraft source of the relay cursors |
| `guard-a` | `guard:a` | TRANSIENT | none | Guard account, empty at the end of every batch |
| `guard-b` | `guard:b` | TRANSIENT | none | Guard account, empty at the end of every batch |

**Segment constraints.** The ledger enforces them, and `Recon.Address` checks them first, so a
malformed key fails with `ErrInvalid` and does not consume an idempotency key:

- `{rule}` is a UUID (lower-case, `8-4-4-4-12`);
- `{period}` matches `^[0-9A-Za-z-]+$`. The meta-alerts use the period `meta`;
- `{fp}` is hex bytes (`^([0-9a-f]{2})+$`), the hash of the fingerprint;
- `{name}` matches `^[a-z]+$`.

**Address rules.** The kind comes first, and each prefix belongs to one kind only (`Recon.Prefix`:
`rule:`, `eval:rule:`, `alert:rule:`, `relay:`). Each variable segment has a label (`rule:`, `per:`,
`fp:`). The rule comes before the period, so the alerts of one rule, or of one `(rule, period)`,
share an address prefix.

**Enforcement.** The control ledger is created with chart enforcement `STRICT`. A posting to an
address outside the chart is rejected by the Ledger.

## Assets

Every asset has precision zero. A unit counts something; it is never money.

| Asset | Posted by | Meaning on the entity | Meaning on the gauge (negated) |
|---|---|---|---|
| `V` | every write | The entity's version: the number of writes | Writes to the rule's entities |
| `OPEN` | an alert transition | The alert is open | Open alerts of the rule |
| `ACK` | an alert transition | The alert is acknowledged | Acknowledged alerts |
| `ACCEPTED` | an alert transition | The alert is accepted | Accepted alerts |
| `OCC` | an occurrence (a bump) | Failing runs of this alert | Occurrences of the rule |
| `CSR` | a record on a transaction of its own | Nothing: it posts from the gauge to the gauge | None (the posting nets to zero) |

An alert holds one unit of `OPEN`, `ACK` or `ACCEPTED`. A resolved alert holds none. A transition
gives back the unit it leaves and takes the unit it enters, so giving back a unit the alert does not
hold fails the batch on insufficient funds. That is the status guard.

`V` and `CSR` belong to the adapter: the port refuses a unit of work that moves or bumps them
(`controlstate.validAsset`). Other asset names follow the Ledger grammar `[A-Z][A-Z0-9]{0,16}`.

**Colors.** The adapter reads only the uncolored bucket of each volume (`entryOf` and `Gauges` skip
a volume with a color). Reconciliation never posts a colored unit to the control ledger. Data-ledger
reads are different: they sum colors (see [color-of-money.md](./color-of-money.md)).

## Writes

A unit of work (`controlstate.UnitOfWork`) becomes one atomic `ApplyBatch`. It holds preconditions,
writes (`Put`), bumps and records. Either every transaction commits or none does.

| Part | Transaction | Reference |
|---|---|---|
| Write | Posts `[V 1]` from the gauge to the entity, moves status units, sets the account metadata | `<kind>:<id>:v<n+1>` |
| Precondition without a write | Proves that `V` still equals the version read (program `cs_guard`) | none |
| Bump | Adds `OCC` and sets `live.*` metadata, without a new version | `<idempotency key>:<n>` |
| Bump with a hold | Same, and first proves that the alert still holds its status unit | `<idempotency key>:<n>` |
| Record | Transaction metadata on its subject's write or bump, otherwise a transaction of its own | `<idempotency key>:<n>` |

**Version references.** `Recon.Reference` builds the reference from the port key, not from the
address: `rule:<ruleId>:v3`, `eval:<ruleId>:v12`, `alert:<ruleId>:<period>:<fpHash>:v2`,
`relay:events:v40`. A reference is unique for the life of the ledger. A writer that read an
outdated version gets `TRANSACTION_REFERENCE_CONFLICT`, which the adapter returns as `ErrConflict`.

**The guard without a write.** `cs_guard` moves the `n` expected units of `V` to `guard:a`, the
rest of `V` to `guard:b`, and the `n` units back. A TRANSIENT account must be empty at the end of
the batch, so a later version leaves units on `guard:b` and the batch fails with
`TRANSIENT_ACCOUNT_NON_ZERO` (`ErrConflict`). The hold of a bump (`cs_bump_hold`) moves one status
unit to `guard:a` and back.

**Idempotency keys.** The key sent to the Ledger is `cs2:` followed by the hex SHA-256 of the
control ledger's name, a zero byte and the unit of work's key. Ledger keys are global to the
cluster, so the ledger name keeps two control ledgers on one cluster apart. A retransmit inside the
Ledger's idempotency window (24 hours by default) returns the first outcome. After the window, the
references of bumps and records make the replay fail with `ErrConflict` instead of counting twice.

**Errors.** `mapError` classifies a refused batch by its Ledger `ErrorInfo` reason:
`ErrConflict` (re-load and re-plan), `ErrUnavailable` (retry with the same key), `ErrKeyReused`, or
`ErrRejected` (never retried). A refusal with the gRPC code `Unavailable` is `ErrUnavailable`
whatever its reason, since the Ledger sends every reason of its unavailable kind with that code. A gRPC `Internal` or `Unknown` with no reason, such as a stream
reset, may have landed: it is `ErrUnavailable`, and a retry with the same key replays a landed
batch. A read (`mapReadError`) classifies the same transport failure as `ErrUnavailable`, so the
API answers `503` for it whether it cuts a read or a commit; an `Internal` that carries a reason is the
Ledger's own error and stays `500`. A failed `Gauges` read is classified like the other reads.

**Invalid units.** `UnitOfWork.Validate` refuses, with `ErrInvalid`, a unit that holds a bump on a
key it also writes: the adapters would order the hold and the write differently.

### Stored programs

The programs are in `ledgerstate/scripts.go`, pinned at version `1.0.0`. A version is immutable in
the Ledger: changing a program means changing the version.

| Program | Effect |
|---|---|
| `cs_write` | Gives back up to two status units, takes `[V 1]`, takes up to two status units |
| `cs_bump` | Adds up to two counters (`OCC`) from the gauge |
| `cs_bump_hold` | Moves one status unit to `guard:a` and back, then adds the counters |
| `cs_guard` | Proves that `V` equals the expected version, without changing it |
| `cs_record` | Posts `[CSR 1]` from the gauge to itself, to carry a record's metadata |

`--control-scripts` chooses how the adapter sends them:

- `stored` (default): `Provision` saves the programs in the ledger's Numscript library, and each
  transaction names a program and its variables. The batch carries no script text.
- `vars`: each transaction carries the constant program text and its variables.
- `inline`: each transaction carries a script with its addresses and amounts written in.

A write that moves more than two assets out or in does not fit the program slots. It falls back to
an inline script in every mode.

## Metadata

### Account metadata

| Key | Written by | Content |
|---|---|---|
| `cs_fields` | every write | Every field of the entity, as one JSON value |
| `cs_key` | every write | The port key, `kind/id`, so a list can name the entity it finds |
| projected fields | every write | One key per projected field, empty when the field is absent |
| `live.<name>` | bumps | Live values of an occurrence (`lastSeenAt`, `lastAmount`, `lastEvent`, `lastEvaluation`, and the fields it carries, such as evidence) and `episode`: the `openedAt` it counted on |

Live fields belong to the current episode only when their `episode` equals the alert's `openedAt`
(`alertlife.LiveCurrent`). A reopen writes fresh fields and leaves the old live fields, which then
no longer count. Comparing times instead would be wrong when an evaluation's instant is earlier than
a reopen committed before it.

The projected fields (`Recon.Projected`) are the fields lists filter on:

- rule: `template`, `enabled`, `state`;
- alert: `id`, `status`, `rule`, `period`, `fingerprint`, `severity`.

The account metadata indexes are `template`, `enabled`, `state`, `id`, `status`, `rule`, `period`,
`fingerprint` and `severity`. A list that filters on a field that is not projected fails with `ErrInvalid`.

### Transaction metadata

| Key | Indexed | Content |
|---|---|---|
| `cs_subject` | yes | The port key the transaction is about, `kind/id` |
| `cs_record_kind` | yes | The record kind: `capture` or `activity` |
| `cs_record_fields` | no | The record's fields, as one JSON value |
| `period`, `verdict` | yes | A capture's period and verdict, also in `cs_record_fields`, projected so the captures list filters on the ledger (`Recon.RecordProjected`) |
| `notable` | yes | `true` on the records a rule's timeline keeps in its `changes` view, also in `cs_record_fields`: every rule change, and a capture whose verdict differs from the previous one or that moved an alert other than by an occurrence. On an alert's account, every transition record, which the alert's events keep in their `changes` view; an occurrence carries none. Absent otherwise. Projected for every record kind, so `Records` filters on it without a kind |

No transaction carries its rule ID: no read filters transactions on it, so neither the value nor
an index for it is kept (2026-12-09). An alert keeps its rule on its account, under the `rule`
account index the alert list filters on.

A capture is a record of kind `capture` on `eval:rule:{rule}`. A failed evaluation's capture
carries `error`, cut to 1 KiB (`alertlife.ErrorBytes`), and `failedStage` (`read` or `evaluate`);
the `evaluation.failed` meta-alert keeps the same two fields. A rule change is a record of kind
`activity` on the same account. An alert transition is a record of kind `activity` on the alert.

### Limits

The Ledger enforces metadata limits per command. `Discover` reads them from the cluster policy at
startup. The defaults are 128 entries per entity, 256 bytes per key, 16 KiB per value, 64 KiB per
entity and 1 MiB per command. A command is one batch: the Ledger adds up the metadata of every
transaction in it (Ledger `main` `f919af17d`, `internal/domain/processing/processor.go:285-288`).
A policy that leaves a limit, or the idempotency retention, at 0 keeps the default. The adapter
checks every batch against them before it sends it, so a unit of work that breaks one fails with
`ErrInvalid` and keeps its idempotency key free. The planners keep an evaluation's unit of work
under `controlstate.MaxUnitBytes` (768 KiB) as `UnitOfWork.Bytes` measures it, an upper bound of
what this adapter writes (`TestUnitBytesBoundTheLedgerBatch`).

Evidence is bounded before it reaches the adapter: above 4 KiB per outcome it becomes a summary,
and a capture stays within 12 KiB (see [templates.md](./templates.md#evidence-size)).

## Reads

| Port call | Ledger call |
|---|---|
| `Load(keys...)` | One `ListAccounts` on an `or` of exact addresses. A missing entity has version 0 |
| `List(kind, match)` | `ListAccounts` on the kind's prefix and an exact match per projected field, every page |
| `ListPage(kind, match, cursor, limit)` | One `ListAccounts` page, in address order (100 by default). The API's alert list reads one per status it crosses |
| `Records(subject, query, cursor, limit)` | One `ListTransactions` page on `cs_subject`, `cs_record_kind` when the query names a kind, an exact match per projected record field, a range on the transaction timestamp when the query has a time bound, and a range on the transaction ID when it has a sequence bound (no index needed), newest first or, with `reverse`, oldest first. The API's captures, timelines and alert events read one such page per request |
| `Feed(after, limit)` | `ListTransactions` on transactions above an ID that carry `cs_record_kind`, oldest first. The event relay reads it |
| `Gauges(keys...)` | One `ListAccounts` on an `or` of exact gauge addresses. Returns each negative balance, negated |

The reads use no `Barrier`. Ledger v3 reads are linearizable, and a read through a metadata index
waits until the index has caught up.

<a id="counting-alerts-one-grouped-aggregate-not-a-scan"></a>

### Counting alerts

The rules list reads its alert counts from the gauges: `−balance(pool:rule:{id}, OPEN)` is the
rule's open alerts, and the same for `ACK` and `ACCEPTED`. A page of rules costs one `ListAccounts`
call, with no scan of alerts. Startup recovery reads the gauges the same way, to find the deleted
rules whose alerts are not closed yet and the rules with accepted alerts.

Do not count alerts with `AggregateVolumes` over alert accounts without a `status` filter: it sums
every asset of every account, resolved history included.

## Startup

`provisionV3` in `cmd/ledger.go` runs in this order, before any other write:

1. **`Discover`**: calls the Ledger's `Discovery`. A protocol other than the vendored
   `grpcprotocol.Version` fails startup with a clear message. It also reads the cluster's metadata
   limits and idempotency retention.
2. **Signing key**: signing is optional (RFC 0022, M1). Startup reads the cluster's signing
   policy (`GetSigningConfig`, scope `ledger:ReadOps`). With a seed (`AUDIT_SIGNING_KEY_SEED`,
   `--audit-signing-key-seed` or `--audit-signing-key-seed-file`) it registers the audit signing
   key with the Ledger and signs every write. Without one, writes are unsigned, and startup fails
   when the cluster requires signatures. `--audit-signing-key-ephemeral` signs with a key
   generated at boot, for development only.
3. **`Claim`**: creates the control ledger when absent, with the chart in `STRICT` mode and the
   ledger metadata `reconciliation.control = rfc0022/v1`, in one command. It then reads the ledger
   back and accepts it only when it is live, normal, `STRICT` and carries that marker. A ledger
   without the marker is refused with `ErrNotOwned`, and nothing is written to it. A marker with
   another value names another layout version and needs a migration.
4. **`Provision`**: adds the account types the ledger lacks, declares the indexed metadata fields
   as strings, creates the missing indexes, and in `stored` mode saves the programs. Each step reads
   first, so a restart writes nothing new. It is idempotent. Besides the metadata indexes, it
   creates two builtin transaction indexes: `TX_BUILTIN_INDEX_REFERENCE`, for the
   `Idempotency-Key` lookup, and `TX_BUILTIN_INDEX_TIMESTAMP`, for a timeline between two dates.
   An index created on an existing ledger backfills; until it is ready, a read through it answers
   `INDEX_BUILDING`, which the adapter returns as `ErrUnavailable` (503).

Adding an account type, a field or an index is additive. Removing or retyping one, or changing an
account type that already holds accounts, needs a migration plan.

## No EPHEMERAL account

The chart has no EPHEMERAL account type. An alert keeps its account when it closes: it gives back
its status unit and keeps its version, its occurrences and its metadata. Ledger
[EN-2036](https://formance-team.atlassian.net/browse/EN-2036) changes what an EPHEMERAL purge
removes (formancehq/ledger#2779, on Ledger main from `6ac1a6178`, after rc.6), so it does not affect the
control ledger. The TRANSIENT guard accounts are empty at the end of every batch by construction.

Making the alert accounts EPHEMERAL was tried on 2026-12-16, on the rc.6 binary and on a native build of
Ledger main `78fa59de3`, with a scratch test that is not committed:

- **The type alone changes nothing.** A resolved alert still holds `V` and `OCC`, so it never reaches
  zero. No other entity does either: `V` counts writes.
- **Returning those units purges the alert, and the rule then stops.** The alert reads as absent, so the
  next failure opens it again as version 1. The reference `alert:…:v1` is taken for the life of the
  ledger, so the batch is refused, and every evaluation fails while that account fails.
- **The alert leaves the API on main.** It is in no list, and `GetAccount` answers `NotFound`. On rc.6 the
  metadata stays: the alert is still listed, with version 0 and no fields. Its transactions and their
  records stay on both, but the API finds an alert, and its events, through its account.

Disk per entity on main `78fa59de3`, one node, after compaction, with about 0.5 KB of evidence. The Raft
log is not included. The figures are totals divided by 2,000 alerts, 2,000 occurrences or 200 captures:

| Entity | Disk | Of which a purge could free |
|---|---|---|
| Alert, opened then resolved | about 6.5 KB | about 1.7 KB (26 %): volumes, metadata, index entries |
| Repeat occurrence | about 2 KB | nothing: it is history |
| Capture of a passing run | about 1.6 KB | nothing: a capture is transaction metadata, not an account |
| Capture of 12 KiB that does not compress | about 36 KB | nothing |

## Verification

- `just tests` runs the unit tests and the contract suite on the in-memory adapter.
- `just tests-integration-ephemeral` starts a throwaway Ledger of the pinned image
  (`ledger_it_image` in the `Justfile`) and runs the `it` suite: the contract suite on `ledgerstate`
  in each script mode (`TestIntegration_ControlStateContract`, generic layout), and one alert's life
  on the reconciliation chart in `STRICT` mode (`TestIntegration_ReconChart`).
  `just tests-integration` runs the suite against an existing Ledger.
  `TestIntegration_ProtocolVersionMatchesServer` fails when the vendored protocol does not match the
  server.
- `TestCheckOwner` and `TestIntegration_ClaimControlLedger` cover ownership.

## The prototype store

Until 2026-12-01 this branch also had a prototype store (`internal/ledgerstore`). It used a
different chart: `alert:item:` accounts, EPHEMERAL `alert:st:{open|ack}:` markers, three pools per
rule, `capture:` and `activity:` accounts, chart enforcement `AUDIT`, and the control ledger
`reconciliation`. It was removed from this branch. It stays, frozen, on
`feat/reconciliation-ledger-v3`.
