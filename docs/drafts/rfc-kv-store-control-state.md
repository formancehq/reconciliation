# RFC: A generic K/V store for reconciliation's control state (Ledger 3.1)

Status: ⏳ **Draft, forward-looking.** Tracked in [EN-1932](https://formance-team.atlassian.net/browse/EN-1932), blocked by the ledger story [EN-1426](https://formance-team.atlassian.net/browse/EN-1426). Reviewed on 2026-10-07 against `feat/reconciliation-ledger-v3` and the ledger `release/v3.0` branch at `e2d0f4713`. **Updated 2026-11-27** against Ledger `main` at `60ea68347` and the draft K/V pull request formancehq/ledger#2487 (`17c45525b`): see sections 3, 5, 6 and 8. **Updated 2026-12-02** against the spike branch `spike/control-ledger-layout` (`271a9220`): sections 2, 4 and 6. Companion to [rfc-ledger-native-storage.md](../archive/rfc-ledger-native-storage.md) and [audit-chain-v3.md](../technical/audit-chain-v3.md).

---

## 1. Context

Reconciliation on Ledger v3 keeps all of its control state on the control ledger (`recon-control` by default, `_recon` in design shorthand): rule definitions, the alert lifecycle, captures and the rule timeline, as accounts, typed metadata and transactions. A planned Ledger 3.1 generic key-value store could hold the mutable part of that state. The original driver is reconciliation 2.4.1 parity: rules are updatable, and safe concurrent updates need a compare-and-swap on a version.

This RFC records what the K/V store would change, what it would not change, and what the code must do now so that the switch stays cheap.

The decision: **reconciliation does not wait for the K/V store.** The defects found in the 2026-10-07 review are fixed with Ledger v3 primitives that exist today. The re-implementation hides every compare-and-swap behind one storage port, so that moving to the K/V store later replaces an adapter and leaves the service untouched.

## 2. The prototype model (historical)

> This section describes the prototype store of `feat/reconciliation-ledger-v3`. It was removed from the spike branch on 2026-12-01 (`internal/ledgerstore` and `internal/controlstate/tokenstate`). The service now runs on the `controlstate` port with the layout of section 6, rule 3. The section stays as the record of what the 2026-10-07 review found.

Two kinds of state shared the control ledger.

**Immutable records.** Captures (one per evaluation), alert transitions and the rule timeline were transactions. They belong on the ledger log and its audit chain, and they stay there in the current design.

**Mutable control state.** Rule definitions and the current alert status, acknowledgement, resolution and snooze change over their lifetime. The ledger has no mutable value with compare-and-swap, so the prototype built one:

- **Rules** were typed metadata on `rule:{id}`, set atomically by an `activity` transaction (`internal/ledgerstore/rule.go`). An update read the rule, then overwrote it. The idempotency key of an update carried a random UUID (`uniqueActionKey`), so it never conflicted: two concurrent `PATCH /rules/{id}` both committed and the last one won.
- **Alerts** kept their status in an EPHEMERAL marker account, `alert:st:{open|ack}:…`, that held one `ALERT` unit. A Numscript transition moved the marker with a bare source, so the transaction failed with insufficient funds when the marker was not where the writer expected (`moveMarker` in `internal/ledgerstore/alert_transition.go`). Readers used a `status` metadata mirror on the `alert:item:…` account.

The prototype already did compare-and-swap and atomic multi-key writes. It expressed them through balance guards because that is the only compare-and-swap the transaction model offers.

## 3. Premise check

The K/V store does not exist yet, and nobody has specified its properties.

- [EN-1426](https://formance-team.atlassian.net/browse/EN-1426) ("Add a generic KV Store to the ledger") is a Backlog story with no assignee and no fix version. Its description is two sentences: store ad hoc data, for example ledger-connect plugin cursors. It sits under [EN-1336](https://formance-team.atlassian.net/browse/EN-1336) (Ledger v3.1, Backlog, priority Low).
- The ledger has no K/V store code or branch on `release/v3.0` (`e2d0f4713`) or `main`. Its only key-value code is internal: Pebble and `internal/pkg/kv/sharded_map.go`.
- "Compare-and-swap" and "atomic batches" come from this RFC, not from a ledger specification. Section 8 lists what the ledger team must confirm.
- **2026-11-27:** a draft store exists, formancehq/ledger#2487 (open, draft, not on `main` at `60ea68347`). It offers `Get`, `Put` and `Delete` only: UTF-8 keys of 1 to 256 bytes, opaque values up to 1 MiB, no compare-and-swap, no listing or prefix scan, no expiration. `Put` and `Delete` run inside `Apply`, atomically with transactions, and are audited; their values are visible in ledger logs and audit records. Reads need `ledger:ReadKV`, writes `ledger:WriteKV`. Deploying it needs a stopped-cluster upgrade.

## 4. What Ledger v3 already provides

These checks ran on 2026-10-07 against a local ledger that speaks protocol 16 (`v3.0.0-beta.7`), with a control ledger built by the reconciliation provisioner and its stored Numscript library.

| Primitive | Observed behavior | Use |
|---|---|---|
| Self-posting guard | `send [ALERT 1] (source = $st_open destination = $st_open)` commits when `$st_open` holds the marker, and fails with `FailedPrecondition` (insufficient funds) when it does not | Guard a write that must not move the marker, such as the repeat-failure bump or a snooze |
| Atomic multi-transaction batch | An `ApplyBatch` that holds a capture and a failing guarded move commits nothing. A batch of two transactions commits both | Commit one evaluation, the capture and every alert transition, as one batch |
| Transaction `reference` as a durable unique constraint | A second transaction with the same `reference` fails with `AlreadyExists` ("transaction reference … already exists"), in any later batch. The ledger never deletes a reference | Let only one writer win the first open of an alert, and each reopen |
| Idempotency key as a short-lived unique constraint | The same key with different content fails with `AlreadyExists` ("idempotency key conflict"). An identical replay succeeds without a second write | Deduplicate retransmits. Not a durable constraint, see the next two rows |
| A rejected batch consumes its key | After a guard failure, the same key fails again with the same content, and with `AlreadyExists` with different content | A retry after a conflict must derive a new key from the state it re-read |
| Key lifetime | Keys expire after `--idempotency-ttl`, 24 hours by default (`cmd/server/server.go:207` at `e2d0f4713`) | A key is a uniqueness window, not a durable constraint |
| Metadata value limit | One metadata value above 16,384 bytes fails with `InvalidArgument` | The evidence must be bounded. Since 2026-12-01 the spike caps an outcome's evidence at 4 KiB and a capture at 12 KiB, and replaces larger evidence by a summary (`evidenceTruncated`, `evidenceDigest`, `evidenceBytes`), so a large evidence no longer makes the write fail |

A Numscript `kept` destination asserts that the source holds the funds without writing a posting, and `oneof {$open $ack}` closes from whichever state holds the marker. Both were checked in the Numscript interpreter the ledger pins, not yet against a running ledger.

## 5. Review findings and the K/V store

The 2026-10-07 review reproduced three defects against the same ledger.

1. **A repeat failure overwrites an acknowledgement.** `alert_bump` moves no marker, so an evaluation that read `OPEN` before an operator acknowledged the alert still commits. The mirror says `OPEN` while the marker sits on `st:ack`. Every later acknowledge, resolve and auto-resolve then fails with `FailedPrecondition`, and the alert can no longer close.
2. **Two evaluations of one rule open the same alert twice.** Both read "no alert" and both run `alert_open`, whose mint has no guard. The result is two `ALERT` markers, an alert ID that returns 404, and a live-alert count of 1 after the alert is resolved. Nothing serializes the evaluations of a rule: the scheduler does not skip a rule whose previous run is still going, and a manual `POST /rules/{id}/evaluate` can overlap a scheduled run.
3. **An accepted alert reopens on the next failing evaluation.** The code stores `ExpiresAt` and never reads it, so the acceptance window that the PRD promises does not exist.

| Finding | Does the K/V store fix it? | Fix with today's primitives |
|---|---|---|
| Bump after acknowledge | Only if every write uses compare-and-swap. The missing piece is the guard on that write, not the primitive | Self-posting guard on the bump and on snooze |
| Double open | Yes, with create-if-absent | Transaction `reference` on `(rule, period, fingerprint, generation)`, where the generation counts past closes |
| Concurrent rule `PATCH` | Yes, with a compare-and-swap on a version. This is the clearest gain | A version token per rule (section 6), or the key `(rule, version N)` inside the TTL |
| Evaluation not atomic (capture first, then one transaction per alert) | Only if one batch can hold K/V writes and ledger transactions. Otherwise atomicity gets worse | One `ApplyBatch` per evaluation |
| Acceptance window ignored | No. This is evaluation logic | Leave accepted, unexpired alerts out of the transition plan |
| Overlapping evaluations of one rule | Partly, with a lease | A per-rule evaluation token that each evaluation batch moves, as in the [EN-1941](https://formance-team.atlassian.net/browse/EN-1941) counter spike |
| List endpoints read the full history | Unknown until the K/V query surface is known | Ledger cursors, newest first |

A K/V store with compare-and-swap would remove mechanism: the marker accounts, the EPHEMERAL purge, the status mirror and one Numscript program per transition. It fixes none of the three defects on its own, and nobody has scheduled it.

**2026-11-27:** the draft store (#2487) has no compare-and-swap, so it removes none of the guards: a write still needs a ledger transaction that proves the version. The v3 design (RFC 0022 at `536fd9a`) already drops the markers and every `EPHEMERAL` account with today's primitives: one account per entity, whose next version is claimed by a transaction `reference`. With #2487, the K/V store would only hold values above the metadata limit of 16 KiB, such as full capture evidence or a large rule definition.

## 6. Requirement: design for the switch now

The re-implementation must keep the K/V store a drop-in change. Four rules apply.

1. **One storage port for mutable state.** The service builds a unit of work, and the adapter commits it in one atomic call:

   ```go
   // ControlState commits every write of a unit of work, with its record,
   // atomically, or none of them.
   type ControlState interface {
       // Load returns the current values and versions of the given keys.
       Load(ctx context.Context, keys ...Key) (Snapshot, error)
       // Commit lands every write or none of them, and returns the new
       // versions, or ErrConflict when any version read is no longer current.
       Commit(ctx context.Context, uow UnitOfWork) (Receipt, error)
   }

   // The content of a unit of work is its idempotency key.
   type UnitOfWork struct {
       Put   []Write
       Claim *Claim // the marker of an API Idempotency-Key
   }

   type Write struct {
       Key     Key
       Version Version           // the version read; Absent creates the entity
       Fields  map[string]string // the new values
       Move    map[string]int64  // status units
       Record  *Record           // the capture or activity record of this write
   }
   ```

   An occurrence, a repeat failure whose gap changed, is a `Write` like the others: it takes the alert's next version and adds to its counter. An action based on the previous gap conflicts, and a resolution written meanwhile makes the evaluation re-plan.

   The port, its in-memory reference adapter, the Ledger v3 adapter and the contract suite of rule 4 live in `internal/controlstate`, `internal/controlstate/memstate`, `internal/controlstate/ledgerstate` and `internal/controlstate/controlstatetest`. The Ledger v3 adapter passes the suite against a live ledger (`TestIntegration_ControlStateContract`).

   Listing with filters and pagination goes through a separate query port. In both worlds the ledger metadata index backs it, unless the K/V store offers scans.
2. **Versions are explicit integers.** Every mutable entity carries a monotonic version. A capture names the version of the rule it judged (the content hash `revision` was removed on 2026-12-23). The API exposes the version as an `ETag`. `PATCH /rules/{id}` and the alert actions accept `If-Match` and answer `409 Conflict` on a stale version. The spike does this since 2026-12-01: the service checks `If-Match` inside the write, and a write that lost the race answers `409 CONFLICT`, not `500`.
3. **Ledger details stay in the adapter.** Account addresses, assets, Numscript programs, markers and idempotency-key formats never reach the service. The Ledger v3 adapter maps a write to a transaction that posts one unit to the entity's single account under the reference `{kind}:{id}:v{n+1}` (an absent key takes `v1`), its fields to account metadata in that transaction, and its record to transaction metadata, all in one `ApplyBatch`. A stale writer gets `TRANSACTION_REFERENCE_CONFLICT`. This replaced the prototype's token moved across one account per version (`ver:{entity}:{n}` to `ver:{entity}:{n+1}`), which created an account on every write (RFC 0022, `536fd9a`). A K/V adapter keeps that reference guard, because the draft store has no compare-and-swap, and moves large values to K/V `Put` in the same `Apply`. Records stay ledger transactions.
4. **One contract test suite runs against every adapter.** It covers the three reproduced races, a conflict followed by a retry with a fresh key, a replay inside the TTL, and an evaluation batch that fails as a whole.

With these rules, the K/V migration changes the adapter and its tests. The service, the API and the evaluation planner stay as they are.

## 7. The split

The K/V store complements the ledger log. It does not replace it.

- **Mutable control state** (rule definitions and versions, the alert lifecycle, closures) moves to the K/V store when the store ships.
- **Immutable records** (captures, transition events, the audit chain) stay ledger transactions, as [audit-chain-v3.md](../technical/audit-chain-v3.md) describes.

Reconciliation on Ledger v3 is pre-GA, so the switch is a refactor of the storage adapter, not a data migration.

## 8. Questions for the ledger team (EN-1426)

1. **Atomicity across stores.** Can one `ApplyBatch` hold K/V compare-and-swap operations and ledger transactions? This question decides the design. Without it, every transition writes its state in one store and its audit record in another, and reconciliation needs an outbox to stay consistent. That is worse than today.
2. **Compare-and-swap semantics.** Does the store compare a version or the value? Does it offer create-if-absent and delete-if-version?
3. **Values.** What are the size limit and the typing? A rule definition is a JSON document of a few kilobytes. Alert state is a few scalars.
4. **Reads.** Are there prefix or range scans, secondary indexes and ordering? Without them, reconciliation keeps the ledger metadata index for lists.
5. **Audit.** Are K/V writes signed and covered by the audit chain like transactions? Reconciliation's audit story depends on the answer.
6. **Retention.** Do keys expire, or do they follow the ledger retention?

**Answers from the draft #2487 (2026-11-27, not merged):**

1. Yes. `Put` and `Delete` run inside `Apply`, atomically with transactions (this is EN-2772).
2. No compare-and-swap, no create-if-absent, no delete-if-version. `Put` replaces; deleting a missing key succeeds.
3. Opaque bytes up to 1 MiB, keys of 1 to 256 UTF-8 bytes, no typing.
4. Point reads only: no listing, no scan, no index. Lists stay on the ledger metadata index.
5. Yes: audited like other orders, and verified by `CheckStore`.
6. No expiration. Keys stay until deleted or until the ledger is deleted.
