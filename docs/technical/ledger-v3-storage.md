# Ledger v3 storage model

This page lists the accounts, assets, programs, metadata and queries that Reconciliation uses on
its control ledger. Why the layout looks like this is in RFC 0022, and its measurements are in the
[spike record](./control-ledger-layout-spike.md#benchmark). How the pieces fit together is in
[architecture.md](./architecture.md).

Reconciliation has no database of its own. It uses:

- one **control ledger** for its rules, evaluations, alerts and their history. Reconciliation
  creates it and names it with `--ledger-control-v3-name` (default `recon-control`);
- the **data ledgers** it reconciles. It reads them live and never writes to them.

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
| Account chart, addresses, gauges, references, indexed fields | [`ledgerstate/layout.go`](../../internal/controlstate/ledgerstate/layout.go) (`Recon`) |
| Writes, reads, idempotency keys, error mapping | [`ledgerstate/ledgerstate.go`](../../internal/controlstate/ledgerstate/ledgerstate.go) |
| Stored Numscript programs | [`ledgerstate/scripts.go`](../../internal/controlstate/ledgerstate/scripts.go) |
| Ownership marker | [`ledgerstate/ownership.go`](../../internal/controlstate/ledgerstate/ownership.go) |
| Protocol check and metadata limits | [`ledgerstate/discovery.go`](../../internal/controlstate/ledgerstate/discovery.go) |
| The port: keys, versions, units of work, records | [`controlstate/controlstate.go`](../../internal/controlstate/controlstate.go) |
| Alert statuses, assets and fields | [`alertlife/plan.go`](../../internal/controlstate/alertlife/plan.go), [`rulelife/rulelife.go`](../../internal/controlstate/rulelife/rulelife.go) |
| Startup order and flags | [`cmd/ledger.go`](../../cmd/ledger.go) |

## The chart

The chart is `ledgerstate.Recon`. Each entity of the port has one account for its whole life. A
key `{kind, id}` maps to an address:

| Account type | Pattern | Port key | Holds |
|---|---|---|---|
| `gauge` | `pool:rule:{rule}` | none | The overdraft source of every posting of the rule |
| `rule` | `rule:{rule}` | `{rule, <ruleId>}` | The rule: version and configuration |
| `eval` | `eval:rule:{rule}` | `{eval, <ruleId>}` | The rule's sequence: last evaluation (`lastVerdict`, `lastCaptureAt`, `lastEvaluationID`), `lastTick`, the evaluation that is writing in several batches (`runningEvaluation`, `runningSince`, `runningAlerts`), and `state` and `enabled`, copied from the rule and checked by every evaluation; captures and rule activity are recorded on it. An expiry of acceptances claims it too, without a record |
| `alert` | `alert:rule:{rule}:per:{period}:fp:{fp}` | `{alert, <ruleId>:<period>:<fpHash>}` | One alert: version, status unit, occurrences, fields |
| `relay` | `relay:{name}` | `{relay, <name>}` | A cursor of the event relay (`relay:events`) |
| `relay-gauge` | `pool:relay` | none | The overdraft source of the relay cursors |

**Segment constraints.** The ledger enforces them, and `Recon.Address` checks them first, so a
malformed key fails with `ErrInvalid` before anything reaches the Ledger:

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
| `CSR` | an `Idempotency-Key` marker | Nothing: it posts from the gauge to the gauge | None (the posting nets to zero) |

An alert holds one unit of `OPEN`, `ACK` or `ACCEPTED`. A resolved alert holds none. A transition
gives back the unit it leaves and takes the unit it enters, so giving back a unit the alert does not
hold fails the batch on insufficient funds. That is the status guard.

The number of occurrences is not an asset. It is the alert's `occurrences` field, written with the
amount: every occurrence takes the alert's version, so two writers never count from the same value.

`V` and `CSR` belong to the adapter: the port refuses a unit of work that moves them
(`controlstate.validAsset`). Other asset names follow the Ledger grammar `[A-Z][A-Z0-9]{0,16}`.

**Colors.** The adapter reads only the uncolored bucket of each volume (`entryOf` and `countsOf` skip
a volume with a color). Reconciliation never posts a colored unit to the control ledger. Data-ledger
reads are different: they sum colors (see [color-of-money.md](./color-of-money.md)).

## Writes

A unit of work (`controlstate.UnitOfWork`) becomes one atomic `ApplyBatch`. It holds
writes (`Put`): each names the entity, the version read, the new fields, the status move and, when the
change has a history entry, its record. Either every transaction commits or none does.

| Part | Transaction | Reference |
|---|---|---|
| Write | Posts `[V 1]` from the gauge to the entity, moves the status unit, sets the account metadata | `<kind>:<id>:v<n+1>` |
| Record | Metadata on the transaction of its write | The write's |

**Version references.** `Recon.Reference` builds the reference from the port key, not from the
address: `rule:<ruleId>:v3`, `eval:<ruleId>:v12`, `alert:<ruleId>:<period>:<fpHash>:v2`,
`relay:events:v40`. A reference is unique for the life of the ledger. A writer that read an
outdated version gets `TRANSACTION_REFERENCE_CONFLICT`, which the adapter returns as `ErrConflict`.

**No check without a write.** The version a write takes is the only version check, so a unit of work
cannot check an entity it does not write. A deletion that crosses an
acceptance or an expiry needs no lock on the rule either: see
[workflows.md](./workflows.md#3-alert-lifecycle).

**Idempotency keys.** The key sent to the Ledger is `cs2:` followed by the hex SHA-256 of the
control ledger's name, a zero byte and the hash of the unit of work's content
(`UnitOfWork.ContentKey`: the writes, with the versions they replace and their records, and the claim). No caller
builds a key. Two intents differ by content: an evaluation and an alert transition carry their own ID,
and a rule change carries its time. A re-plan expects newer versions. Ledger keys are global to the
cluster, so the ledger name keeps two control ledgers on one cluster apart. A retransmit inside the
Ledger's idempotency window (24 hours by default) returns the first outcome. After the window, the
references of the writes make the replay fail with `ErrConflict` instead of counting twice.

**Errors.** `mapError` classifies a refused batch by its Ledger `ErrorInfo` reason:
`ErrConflict` (re-load and re-plan), `ErrUnavailable` (retry the same unit of work), or
`ErrRejected` (never retried). A refusal with the gRPC code `Unavailable` is `ErrUnavailable`
whatever its reason, since the Ledger sends every reason of its unavailable kind with that code. A gRPC `Internal` or `Unknown` with no reason, such as a stream
reset, may have landed: it is `ErrUnavailable`, and a retry of the same unit of work replays a landed
batch. A read (`mapReadError`) classifies the same transport failure as `ErrUnavailable`, so the
API answers `503` for it whether it cuts a read or a commit; an `Internal` that carries a reason is the
Ledger's own error and stays `500`, except the reasons listed in `unavailableReasons`, such as
`STORAGE_OPERATION_FAILED`.

### Idempotency-Key markers

The API's `Idempotency-Key` header ([api.md](./api.md#idempotency-key)) is stored as a claim marker on
the control ledger (`controlstate/claim.go`, `ledgerstate/claim.go`).

- **The marker rides on the first commit.** `controlstate.Claiming` wraps the service's store, and the
  first unit of work a request commits carries the marker (`UnitOfWork.Claim`). It is the first
  transaction of the batch: reference `idem:{h}`, one unit of `CSR` from the subject's gauge back to
  itself, with the request's fingerprint and operation in its metadata. The marker exists if and only
  if the write landed, and it never changes afterwards. It carries no record kind, so `Records` and
  `Feed` skip it.
- **The fingerprint** hashes the operation, the path parameters, the query, `If-Match` and the body. A
  JSON body counts by its content, so key order and spacing do not matter.
- **No response is stored for a write.** A replay reads what the request acted on as it is now. For
  what the path does not name, the service annotates the marker before its commit
  (`controlstate.AnnotateClaim`): the ID of a created rule, or the evaluation ID of a manual run.
- **A success that wrote nothing** records a marker of its own. A refusal records nothing.
- **Concurrent requests** with one key both run. The one that commits second is refused on the
  marker (`ErrClaimed`, from `TRANSACTION_REFERENCE_CONFLICT` and its `existingTransactionId`),
  having written nothing, and answers as a replay of the first. The marker comes before the entity
  writes, so a replay that is also stale is refused on the marker. When the state refuses the second
  request before it writes (the first one just acknowledged the alert), the API looks the marker up
  again and answers as a replay too.
- **Bounds.** A claim holds at most 16 fields of at most 4 KiB, and 32 KiB in total, which is under
  the Ledger's metadata limits. `Claim.validate` refuses more before anything is sent.
- **Retention.** A reference is unique for the life of the control ledger, so a key replays for as
  long as that ledger lives.

### Stored programs

The programs are in `ledgerstate/scripts.go`, pinned at version `1.3.0`. A version is immutable in
the Ledger: changing a program means changing the version.

| Program | Effect |
|---|---|
| `cs_write` | Gives back the status unit the entity leaves, takes `[V 1]`, takes the status unit it enters |
| `cs_record` | Posts `[CSR 1]` from the gauge to itself, to carry the metadata of an `Idempotency-Key` marker |

`Provision` saves the programs in the ledger's Numscript library. Each transaction names a program
and its variables, so the batch carries no script text.

`cs_write` moves one asset each way; an unused side posts zero of `V`. `UnitOfWork.Validate` refuses a
write that gives back, or takes, more than one.

## Metadata

### Account metadata

| Key | Written by | Content |
|---|---|---|
| the field's name | a write that changes the field | Its value, or an empty value when the write removes the field |

Each field of an entity is one metadata key, with nothing copied beside it. A write sends only the
fields that differ from the version read (`Write.Changes`): the Ledger merges metadata, so the others
stay. An empty value is an absent field: a read leaves it out, and no list matches it. The entity's
key is its address (`Recon.KeyOf`).

The indexed fields (`Recon.Indexed`) are the fields lists filter on:

- rule: `template`, `enabled`, `state`;
- alert: `id`, `status`, `rule`, `period`, `fingerprint`, `severity`.

The account metadata indexes are `template`, `enabled`, `state`, `id`, `status`, `rule`, `period`,
`fingerprint` and `severity`. A list that filters on another field fails with `ErrInvalid`.

### Transaction metadata

| Key | Indexed | Content |
|---|---|---|
| `cs_record_kind` | yes | The record kind: `capture` or `activity` |
| the field's name | see below | One key per field of the record |
| `period`, `verdict` | yes | A capture's period and verdict, which the captures list filters on (`Recon.RecordIndexed`) |
| `notable` | yes | `true` on the records a rule's timeline keeps in its `changes` view: every rule change, and a capture whose verdict differs from the previous one or that moved an alert other than by an occurrence. On an alert's account, every transition record, which the alert's events keep in their `changes` view; an occurrence carries none. Absent otherwise. `Records` filters on it without a kind |
| `cs_claim.<field>` | no | The fields of an `Idempotency-Key` marker |

A record names no entity: its transaction posts `[V 1]` to the entity it is about, and the Ledger's
index on destination addresses finds an entity's records.

No transaction carries its rule ID under a key of its own: no read filters transactions on it, so neither the value nor
an index for it is kept. An alert keeps its rule on its account, under the `rule`
account index the alert list filters on.

A capture is a record of kind `capture` on `eval:rule:{rule}`. A failed evaluation's capture
carries `error`, cut to 1 KiB (`alertlife.ErrorBytes`), and `failedStage` (`read`, `evaluate`, or
`commit` when the plan opens too many alerts or the control ledger refused it for good);
the `evaluation.failed` meta-alert keeps the same two fields. A rule change is a record of kind
`activity` on the same account. An alert transition is a record of kind `activity` on the alert.

### Limits

The Ledger enforces metadata limits per command. `Discover` reads them from the cluster policy at
startup. The defaults are 128 entries per entity, 256 bytes per key, 16 KiB per value, 64 KiB per
entity and 1 MiB per command. A command is one batch: the Ledger adds up the metadata of every
transaction in it (Ledger `main` `33b01bc66`, `internal/domain/processing/processor.go:259-262`).
A limit that the policy leaves at 0 keeps the default. An idempotency retention of 0 means that the
Ledger never expires a key (Ledger `main` `33b01bc66`, `misc/proto/common.proto:546`), and the
startup log then says that keys are kept forever. The adapter
checks every batch against the metadata limits before it sends it, so a unit of work that breaks one fails with
`ErrInvalid` and keeps its idempotency key free. The Ledger also bounds the entries of a batch's execution
plan, 4,096 by default (`--max-execution-plan-size`, Ledger `main` `33b01bc66`), and Discovery does not
return that limit. The planners keep every unit of work under `controlstate.MaxUnitEntries` (3,072), and
under `controlstate.MaxUnitBytes` (768 KiB) as `UnitOfWork.Bytes` measures it, an upper bound of
what this adapter writes (`TestUnitBytesBoundTheLedgerBatch`).

Evidence is bounded before it reaches the adapter: above 4 KiB per outcome it becomes a summary,
and the evidence of a capture stays within 12 KiB, as does its list of transitions (see [templates.md](./templates.md#evidence-size)).

### Growth

Nothing on the control ledger is deleted, so it grows with the number of evaluations. An evaluation that finds nothing
wrong writes one transaction, about 1.4 KiB on disk per Ledger node once the Ledger has compacted its files (measured on
Ledger `main` `33b01bc66`: 46,400 evaluations of `balance_bounds` rules take 61 to 68 MB). So 1,000 rules evaluated every hour
take about 12 GiB a year. Before a compaction the files take several times more. The figure is a low
one: a rule with more sources or fingerprints writes more evidence, up to 12 KiB per capture, and so does an evaluation
that moves alerts. The schedule of the rules is the main lever.

## Reads

| Port call | Ledger call |
|---|---|
| `Load(keys...)` | One `ListAccounts` on an `or` of exact addresses, per 1,000 keys. A missing entity has version 0. The key `controlstate.CountsOf(rule)` reads the rule's gauge in the same call: each negative balance, negated |
| `List(kind, match)` | `ListAccounts` on the kind's prefix and, per indexed field, an exact match on one of the values asked, every page |
| `ListPage(kind, match, page)` | One `ListAccounts` page, in address order (100 by default) or, with `reverse`, the greatest address first. The API's alert list reads one per status it crosses. The rules list reads one, reversed: a rule's ID is a UUIDv7, so that is newest first |
| `Records(subject, query, cursor, limit)` | One `ListTransactions` page on the entity's address as destination, `cs_record_kind` (equal to the kind, or present when the query names none), an exact match per indexed record field, a range on the transaction timestamp when the query has a time bound, and a range on the transaction ID when it has a sequence bound (no index needed), newest first or, with `reverse`, oldest first. The API's captures, timelines and alert events read one such page per request |
| `Feed(kind, after, limit)` | One `ListTransactions` page of the records of that kind above a transaction ID, oldest first. The event relay reads the `activity` records with it |

The reads use no `Barrier`. Ledger v3 reads are linearizable, and a read through a metadata index
waits until the index has caught up.

<a id="counting-alerts-one-grouped-aggregate-not-a-scan"></a>

### Counting alerts

The rules list reads its alert counts from the gauges: `−balance(pool:rule:{id}, OPEN)` is the
rule's open alerts, and the same for `ACK` and `ACCEPTED`. A page of rules costs two `ListAccounts`
calls, the rules, then their sequences and gauges, with no scan of alerts. Startup recovery reads the gauges the same way, to find the deleted
rules whose alerts are not closed yet, and the scheduler to find the rules with accepted alerts.
An evaluation reads its rule's gauge with the rule and lists no alert when it counts none, and a repeated `DELETE` reads it
to know whether its sweep is finished.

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
   key with the Ledger, when the Ledger does not have it, and signs every write. The Ledger takes this
   registration only while it has no key at all: on a cluster that has others, the platform registers
   the key first, or startup fails. Without one, writes are unsigned, and startup fails
   when the cluster requires signatures. `--audit-signing-key-ephemeral` signs with a key
   generated at boot, for development only.
3. **`Claim`**: creates the control ledger when absent, with the chart in `STRICT` mode and the
   ledger metadata `reconciliation.control = rfc0022/v2`, in one command. It then reads the ledger
   back and accepts it only when it is live, normal, `STRICT` and carries that marker. A ledger
   without the marker is refused with `ErrNotOwned`, and nothing is written to it. A marker with
   another value names another layout version and needs a migration. Reconciliation never marks a
   ledger it did not create. The marker protects against a wrong name; it does not stop another
   service from writing to the control ledger.
4. **`Provision`**: adds the account types the ledger lacks, declares the indexed metadata fields
   as strings, creates the missing indexes, and saves the programs. The first
   three read first. The programs are sent at each start, and the Ledger refuses a version it already
   has. A restart therefore changes nothing. Besides the metadata indexes, it
   creates three builtin transaction indexes: `TX_BUILTIN_INDEX_REFERENCE`, for the
   `Idempotency-Key` lookup, `TX_BUILTIN_INDEX_DESTINATION_ADDRESS`, for the records of an entity, and
   `TX_BUILTIN_INDEX_TIMESTAMP`, for a timeline between two dates.
   An index created on an existing ledger backfills; until it is ready, a read through it answers
   `INDEX_BUILDING`, which the adapter returns as `ErrUnavailable` (503).

Adding an account type, a field or an index is additive. Removing or retyping one, or changing an
account type that already holds accounts, needs a migration plan.

## Accounts at zero stay

An alert keeps its account when it closes: it gives back its status unit and keeps its version, its
occurrences and its metadata. The Ledger keeps every account at zero, so nothing in the control ledger ever disappears.

## Verification

- `just tests` runs the unit tests and the contract suite on the in-memory adapter.
- `just tests-integration-ephemeral` starts a throwaway Ledger of the pinned image
  (`ledger_it_image` in the `Justfile`) and runs the `it` suite: the contract suite on `ledgerstate`
  (`TestIntegration_ControlStateContract`, generic layout), and one alert's life
  on the reconciliation chart in `STRICT` mode (`TestIntegration_ReconChart`).
  `just tests-integration` runs the suite against an existing Ledger.
  `TestIntegration_ProtocolVersionMatchesServer` fails when the vendored protocol does not match the
  server.
- `TestCheckOwner` and `TestIntegration_ClaimControlLedger` cover ownership.
