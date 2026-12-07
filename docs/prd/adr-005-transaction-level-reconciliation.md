# ADR-005 — Transaction-level (lettering) reconciliation: a transaction-id cut instead of query checkpoints

**Status:** Proposed. The design is under evaluation and nothing is implemented. The decisions
taken so far are in §10.
**Tracking:** epic [EN-2315](https://formance-team.atlassian.net/browse/EN-2315). Wave 1 is EN-2316
to EN-2323 (R1–R8). Wave 2 is EN-2333 (R9, the period alert's day list), EN-2334 (R10 rewind oracle test),
EN-2335 (R11 booking guide) and EN-2353 (R12, the DuckDB tool for the result files). EN-3402 (R13) carries decision 27, and EN-3403 holds its asks to Connectivity. EN-3404 (R14) carries decision 28, the break annotations, EN-3405 (R15) decision 29, the run's counts on the alert events, EN-3406 (R16) decision 30, the live lookup of one reference, EN-3407 (R17) decision 31, the preview of the day so far, and EN-3408 (R18) decision 33, a dedicated storage destination. EN-2324 reuses the result store for `stale_holds`. Ledger asks (§9):
L2 EN-2327 (done), L6 EN-2328, L7 EN-2329, L8 EN-2326, L9 EN-2356, L10 EN-2369, L5 EN-2331 (closed). EN-2336, the checkpoint read
penalty this design does not depend on, is fixed by formancehq/ledger#2165.
**Date:** 2026-09-28
**Decision owners:** Reconciliation maintainers
**Related:** [feature inventory](./adr-005-feature-inventory.md) (V1 scope review) · [ADR-002](../archive/adr-002-pit-consistency.md) · [ADR-003](./adr-003-checkpoint-anchor-and-crosscheck.md) · [ADR-004](./adr-004-multi-source-comparisons.md) · [design, measurements and evidence](../technical/transaction-level-reconciliation.md)
**Upstream facts verified at:** ledger `release/v3.0` @ `7dd615dba` (rewind source, date filters,
`And` order, `ListLogs`) and @ `03d8792b5` (index-building error), all re-checked @ `c56aeb98`
(2026-10-02). The EPHEMERAL purge, the account listing and the address filters are checked at the
tags `v3.0.0-beta.7` (`23ea97c7f`) and `v3.0.0-beta.6` (`118531bc7`), 2026-10-02 (§2.2), and the
address filters and the `has asset` filter again in the code of ledger `main` @ `30a8654e9`,
2026-12-07 (§2.2, §10); Connectivity
`formancehq/connectivity-plugins-poc` @ `016dcf41` and `formancehq/connectivity` @ `3119b24a`;
decision 27's connector facts at `connectivity-plugins-poc` @ `34be50e91` and `connectivity` @
`d39579f7` (2026-11-24). The measurements' own SHAs are in the design doc.

---

## 1. Decision in one sentence

A transaction-level control reconciles a **PSP ledger** against a **product ledger**, per **PSP
payment reference**. The payment is first seen on the PSP ledger. The product ledger later books a
transaction carrying the same reference, which letters a *business* hold (an invoice, an order…).

The control defines its cut as **one transaction id `T` per ledger: the last transaction inserted
at or before the business cut-off**. It reconciles two legs:

- the **flow**: what each ledger booked during the window, read with `ListTransactions` filtered
  server-side on the presence of the reference, and joined on it;
- the **stock**: what is still open at the cut, rebuilt exactly as of the cut by **rewinding a live
  listing with the transactions written since the cut-off**.

**Query checkpoints are not used.** The control reads filtered transactions for the flow, and live
listings corrected by the short window of transactions since the cut-off for the stock.

Each run is one asynchronous job. The per-key detail is stored in object storage, and its hash is
anchored in the signed `_recon` capture, which also carries the run's verdict and cut.

---

## 2. Context

### 2.1 The booking model we recommend: lettering

Every deployment has two ledgers:

- a **product ledger**, which pilots the business;
- a **PSP ledger**, which Connectivity feeds from the PSP (Stripe, Adyen, Formance Payments…).

On both, a lifecycle is booked as *lettering* (the Formance "Lettering" note). Each state becomes an
account, named after the id **of the thing it tracks on that ledger**:

| Step | What happens | Booked as |
|---|---|---|
| 1. First signal | An authorization or a pending payment arrives | A hold account opens with a non-zero balance, for example `…:hold:payment:processing:{id}`. The transaction carries `reference = {id}:hold`, `transition_kind = to_transitional` and `status = pending`. |
| 2. Finality | The payment is captured or succeeds | The confirming transaction drains the hold to exactly zero and books to the final accounts: `reference = {id}:done`, `to_final`. |
| 3. Failure | The payment fails | The hold unwinds to where it came from. |

**The two ledgers do not key their holds by the same id.**

- On the **PSP ledger**, the hold tracks the *external payment* and is keyed by the **PSP payment
  reference**. The payment is seen here first.
- On the **product ledger**, the hold tracks a *business object*: an invoice, an order, a
  subscription period. It is keyed by that object's id, for example
  `main:hold:invoice:{invoice_no}`. When the payment arrives, the product books a transaction that
  **carries the PSP payment reference** and letters that business hold. In the owner's model the
  invoice hold opens **negative** (−X against pending revenue), and the payment is one atomic batch:
  the application, which carries the reference and brings the hold to 0, and a revenue recognition
  that does not touch the hold ([design doc
  §2](../technical/transaction-level-reconciliation.md#2-the-booking-this-control-relies-on)).
- Authorization/capture, where both sides know the authorization number from the start, is the
  special case in which the two ids coincide.

**The join key is therefore the PSP payment reference, on transactions.** Hold addresses are not
the join key. The link from a payment to the invoice it settled exists only in the product
transaction: its postings name the business hold.

Hold accounts are **EPHEMERAL**, so a lettered hold is **purged** at zero: the ledger deletes its
zeroed volume (§2.2). Connectivity already books this way:

- the `formancepayments` profile uses `fpay:{conn}:payment:hold:pending:{payment_id}` (EPHEMERAL);
- its payment transactions carry `payments.formance.com/payment-id`,
  `formance.com/observation.event-type` and `formance.com/accounting.transition` metadata;
- the payment id and the event type are indexed
  (`plugins/formancepayments/profiles/formancepayments.yaml:64-73, 1155-1165` in
  `formancehq/connectivity-plugins-poc` @ `016dcf41`).

### 2.2 What a purged hold leaves behind (verified)

When a transaction brings an EPHEMERAL hold to zero, the ledger deletes its zeroed volume as that
transaction commits. What else goes with it depends on the ledger version:

- **`v3.0.0-beta.7`, and every build before `38c6eef55`:** only the zeroed (account, asset, color)
  volume cell is deleted. The account's metadata stays (`partitionVolumes` and
  `applyEphemeralPurge`, `internal/infra/state/write_set_ephemeral_purge.go:57-166` at
  `23ea97c7f`). `23ea97c7f` is formancehq/ledger#2169, which reverts EN-2036 in full, and it is the
  commit the `v3.0.0-beta.7` tag points at.
- **`v3.0.0-beta.6` only:** EN-2036 (formancehq/ledger#2058, squash `38c6eef55`) also deleted the
  account's metadata once all its volumes were zero (`PrepareEphemeralAccountPurge`,
  `write_set_ephemeral_purge.go:20` at `118531bc7`, the `v3.0.0-beta.6` tag) and named the account
  in `LedgerLog.purged_accounts`. EN-2036 is reopened for Ledger v3.1.
- **`v3.0.0-rc.4` and later, up to ledger `main` @ `30a8654e9`:** the purge is the beta.7 one,
  but the history search is repaired (formancehq/ledger#2358, EN-3009, `fe463ef1f`): the
  transactions of a purged hold are found by exact address again. A prefix still covers the
  current accounts only.

The second column was observed on a live throwaway ledger at `0b4676d97`, which predates
`38c6eef55`. The account type was `hold:{id}`, EPHEMERAL, the hold carried no account metadata, and
the address, source, destination and reference indexes were created up front. At `23ea97c7f` the
code of every path the table depends on is identical to `0b4676d97`: the volume purge, the account
listing, the address filters and the indexer's skip of a purged volume. So the observations hold on
`v3.0.0-beta.7` for a hold with no account metadata. It was not re-probed on beta.7. The last
column was read in the code of ledger `main` @ `30a8654e9` (2026-12-07) and was not probed.

| Question | `0b4676d97`, observed; `v3.0.0-beta.7`, same code | `v3.0.0-beta.6` | `v3.0.0-rc.4` and later, `main` @ `30a8654e9` |
|---|---|---|---|
| Is a lettered hold still listed by `ListAccounts` or `AggregateVolumes` under its prefix? | **No**, when the hold has no account metadata. A prefix listing returns the accounts that still have a volume or a metadata row (`NewPebbleAccountPrefixIterator`, `internal/storage/readstore/iterator_pebble.go:76-95` at `23ea97c7f`). A hold that carries account metadata stays listed, with no volume (below). | **No**, with or without account metadata: both are deleted. | **As on beta.7**: same listing (`NewPebbleAccountPrefixIterator`, `iterator_pebble.go:77`). From `30a8654e9` on, a `has asset` filter added to the prefix drops a lettered hold even when it carries account metadata (§10). |
| Are its transactions still found **by address** (any, source or destination role)? | **No, neither of them.** An address filter first checks that the account still has a volume or a metadata row (`compileAddressExact`, `internal/query/compile.go:1100-1111`; a prefix goes through the account listing, `:1069-1098`, at `23ea97c7f`). So the *opening* transaction, which was found while the hold was open, **stops being returned** once the hold is purged. The lettering transaction is never indexed under the purged volume (`indexPostingAddressMappings` and `isExcluded`, `internal/application/indexbuilder/process_logs.go:1149-1217` and `:1436-1444`). | **Yes, both.** The mappings skip only TRANSIENT volumes (`process_logs.go:1380-1381`), and an address filter reads them with no existence check (`compile.go:1104-1133`; a prefix walks the mapping keys, `NewAccountTxAddressPrefixIterator`, `internal/storage/readstore/iterator_address.go:64`, all at `118531bc7`). A prefix therefore covers every hold ever created. | **By exact address, yes, both** (formancehq/ledger#2358, `fe463ef1f`, first tagged `v3.0.0-rc.4`). The existence check applies to the account target only (`compileAddressExact`, `internal/query/compile.go:1045-1059`), and the mappings skip only TRANSIENT cells (`internal/application/indexbuilder/process_logs_indexing.go:398-403`). **By prefix, no**, as on beta.7: a prefix goes through the current account listing (`compileAddressPrefix`, `compile.go:1004-1043`). |
| Are they found by `reference`? | **Yes**: `reference == "dep_1:done"` returns the lettering transaction. | **Yes** (probed on `7dd615dba`, a build with the purge). | Not re-probed. |
| Does the lettering transaction still carry the hold's balance? | **Yes.** Its `post_commit_volumes` includes `hold:dep_1 = 100 − 100 = 0`. | **Yes.** | Not re-probed. |

**A hold that carries account metadata** keeps it on `v3.0.0-beta.7`. It then stays in the prefix
listing with no volume, and an address filter returns the transactions indexed while it was open,
but not the one that lettered it. This follows from the code above and was not probed. From
`v3.0.0-rc.4` on, an exact address returns the lettering transaction too.
Connectivity's `formancepayments` profile writes three account metadata keys on every pending hold
(`set_account_meta` at `formancepayments.yaml:154-156` and `:285-287`, `connectivity-plugins-poc`
@ `ae604968`, unchanged at `0bf72398`). On beta.7 its hold listing therefore grows with every
payment ever booked, not only with the open ones (§10, open).

So a lettered item is **reachable through its transactions, on every build**, through **indexed
transaction metadata or `reference`**. The address alone cannot be relied on: on beta.7 it finds
nothing once a hold without account metadata is purged, from rc.4 on only an exact address finds
it, and on beta.6 a prefix costs every hold ever created on each page ([design doc
§7.6](../technical/transaction-level-reconciliation.md#76-where-the-key-comes-from-transaction-metadata-not-the-hold-address)).
The control reads through the metadata; `reference`, being single-valued and exact-match, only
serves point lookups. None of it changes this design, which never reads the flow by address.

Ask **L5** keeps only what this design needs: the metadata and `reference` paths stay a tested
contract for purged accounts, pinned by recon's own it-tests (EN-2318, EN-2319; §9). Neither path
depends on whether the ledger purges the account.

**Consequence for the recommended booking.** Every lettering transaction, on both ledgers, must
carry the **PSP payment reference** as declared, indexed transaction metadata. On the product
ledger, it should also carry the **business id** of the hold it letters. Its postings name that
hold, but an exact-address filter reaches a purged hold only on `v3.0.0-beta.6` and from
`v3.0.0-rc.4` on, and only one hold at a time, while a metadata field makes "which payments settled invoice X" one indexed query on every build. On an application
the business id is recommended, not required: the PSP payment reference is the key. Every product
transaction that touches a business hold *without* the payment reference must carry it (§8 rule 3).

### 2.3 The need

- Cadence: **daily**, at a business cut-off.
- Volume: **100 to 1,000,000 items per run**.
- Output: the complete list of items and their gap. That is too large for an alert or a capture, so
  it has to be retrievable asynchronously.

Two legs:

| Leg | Question | Universe | Source of truth |
|---|---|---|---|
| **Flow** (per payment reference) | Is every payment the PSP finalised applied by the product with the same amount, and does every product application point at a payment the PSP really finalised? | The window's final and failed PSP transactions, the window's product applications, and the **references still open from earlier days** (drift ≠ 0) | `ListTransactions` over the window's id range, filtered on the reference's presence (the ledger is the permanent record, and a past day is re-read through its transactions), plus the previous run's carried items (seeded on a first run, §7 item 6) |
| **Stock** (per hold, on each side) | What is still open at the cut `T`, and for how long? PSP holds are pending payments; product holds are unpaid business objects | Open holds. Lettered holds leave the listing, so it stays bounded, except on `v3.0.0-beta.7` for holds that carry account metadata (§2.2) | Live listing **rewound** to the cut with the unfiltered transactions `(T, head_tx]` (§5) |
| **Continuity** (self-check) | `open(T) = open(T_prev) + opened(W) − lettered(W)`, per side, per hold prefix and per asset | Aggregates | `open(T)` from the rewind and `open(T_prev)` from the previous run's stored stock (rewound only when there is none); `opened(W)` and `lettered(W)` from the flow read, which on the product side must therefore also return hold openings (§5) |

The two stock books do not join to each other: an unpaid invoice has no PSP counterpart by design.
The cross-ledger signal is in the flow leg, and in particular in its carry-over: every reference
whose drift is not 0 yet. Mostly **unapplied payments**, payments the PSP finalised that no product
transaction references yet, but also under- and over-applications and applications the PSP has not
finalised yet, which a later booking or PSP event can still settle. That set is reconciliation's own
open-items book, carried from day to day in the run artifacts. A day can be recomputed from the
ledgers' transactions, but beyond the retention its carried items come from a seed, which misses an
item open for longer than the seed window unless the replay is given an earlier `backfillFrom` (§7
items 6 and 7).

The continuity identity is what makes the control **complete**. A window read that dropped an
event breaks the identity, so the loss is detected instead of silently shrinking the universe.

### 2.4 Why the shipped templates cannot express it

- **Aggregate only.** Every shipped template aggregates ([templates.md](../technical/templates.md)).
  A `balance_equation` over the two hold prefixes gives the **net open exposure**. But offsetting breaks cancel out, and settled items are not in any account set at all.
- **No per-item mode left.** Per-account fan-out was dropped for want of an alignment key,
  missing-row semantics and bounded evidence
  ([ADR-004 amendment](./adr-004-multi-source-comparisons.md)). This ADR supplies all three.
- **No history.** `stale_holds` ages open holds, which is part of the stock leg, but it has no flow
  leg and no counterparty side.

---

## 3. Why not query checkpoints (measured)

A checkpoint was the obvious first answer, because it freezes every ledger of a cluster at one Raft
index. We measured it on a throwaway single-node ledger holding two scopes of 1M accounts; the full
table is in the [design doc §7](../technical/transaction-level-reconciliation.md#7-measurements).

| | Live | At a query checkpoint |
|---|---|---|
| `AggregateVolumes`, 1M accounts | 2.9 s | **62 s** |
| `ListAccounts` scan, 1M accounts, one reader | 21 s | **5 min 10 s** |
| Keyed diff of two 1M scopes | 22 s | **10 min 25 s** (sequential at `0b4676d97`); **2 min 38 s** (parallel, on the tip) |
| Concurrent reads of one checkpoint | — | fail (`lock held by current process`, non-retryable `Unknown`) at `0b4676d97`; fixed by EN-2108 on the tip |

These figures predate formancehq/ledger#2165 (`7f57e98b5`, EN-2336). The cost was in opening, not
reading: every page reopens both checkpoint databases, and each open replayed the WAL the checkpoint
had inherited from the live store (finding F-b,
[design doc §7.3](../technical/transaction-level-reconciliation.md#73-what-the-numbers-say)). The
fix flushes the live store before the snapshot. By the Ledger's figures, the 1M-account aggregate
drops from about 62 s to about 3.4 s; reconciliation has not re-measured.

The structural limits hold whatever the speed:

- **At most 10 live checkpoints per cluster** by default, shared with every tenant and with the
  ledger's own cron (`processor_query_checkpoint.go:22-24`). The cap is a cluster-wide policy,
  `--query-checkpoint-limit` (`cmd/server/server.go:218` at `c56aeb98`); raising it does not
  remove the other limits below.
- **Each create and delete is a Raft order.** The create gates the apply loop, and since
  formancehq/ledger#2165 it flushes the live store while the loop is gated (about 1.4 s at 1M
  accounts, by the Ledger's figures).
- **Disk grows with write churn × lifetime, on every replica.** The measured 100k-account checkpoint
  kept its 169 MB alive after the live store moved on.
- **A checkpoint cannot be created in the past.** It freezes the *run* instant, not the business
  cut-off, so a run at 00:07 still has to explain the seven minutes after midnight.

Storing a checkpoint in S3/Azure through the backup subsystem does not help either. A backup is the
whole store, kept for disaster recovery. Reading it back means restoring a node, and "it does not
provide point-in-time queries" (ledger backup README).

---

## 4. Options considered

| # | Option | Verdict |
|---|---|---|
| **C** | **A cut at the business cut-off, plus a rewind.** The cut is `T`, the last transaction id with `inserted_at ≤ cut-off`, on each ledger. The flow comes from `ListTransactions` over `(T_prev, T]`, filtered server-side (§5). The stock comes from a live listing rewound with the unfiltered transactions `(T, head_tx]` | **Adopted.** No checkpoint and no ledger change. Exact at the business cut-off on each side. Reproducible from the ledgers' transactions (§7 item 7). Cost ∝ the day's payments plus the open items, plus the transactions written since the cut-off; no log is read (§5, decision 25). |
| A | Shared, short-lived query checkpoint per (cluster, run): extract, then delete | **Fallback and oracle only.** Used to validate the rewind in its oracle test (§5). Too slow and too scarce as the steady-state path (§3). |
| B | Ledger-side consistent export (Pebble `NewSnapshot()` at a Raft-ordered trigger, streamed or written through `backup.Storage`) | **Not needed for this use case.** Still the right primitive for a frozen listing of a large *non-lettered* universe (EN-1480 generalised). Passed on to the Ledger team for information, not asked (§9). |
| D | Store the checkpoint in S3/Azure through backup | **Rejected** (§3). |
| E | Pebble primitives: EFOS, `Checkpoint(WithRestrictToSpans)`, `RemoteStorage` | **Rejected**, evidence in the [design doc §6](../technical/transaction-level-reconciliation.md#6-could-pebble-do-better). Pebble is not the bottleneck; the ledger read API is. |
| F | Paginate live without correction | **Rejected.** A 1M listing spans about 1,000 snapshots and tears under writes (measured, [design doc §7.4](../technical/transaction-level-reconciliation.md#74-rewind-proof)). |

### Checkpoint reads are now about as fast as live reads

[EN-2336](https://formance-team.atlassian.net/browse/EN-2336) removed the ~20× read penalty at a
checkpoint (formancehq/ledger#2165, 2026-10-01). **Option A stays rejected**, for reasons that do
not depend on read speed:

- **The cap.** 10 live checkpoints per cluster by default (`--query-checkpoint-limit`), shared by
  every tenant and by the ledger's own checkpoint scheduler; eleven daily rules at midnight already
  exceed it (ADR-003).
- **The write path.** Each create and delete is a Raft order, and the create pauses the applier
  while it flushes the live store.
- **The wrong instant.** A checkpoint captures the run instant, so the stock would still need
  rewinding to `T`.
- **Past days.** A first run's starting stock, a replay and a catch-up need a cut where no
  checkpoint exists. Keeping checkpoints for 90 days is impossible under the cap, and would pin
  SSTs.
- **The flow needs no snapshot.** Transactions at or below `T` are immutable except for their
  metadata.
- **One read path.** Past days need the rewind anyway. A checkpoint would add a second path to
  build and test, and a fallback for when the cap is reached, which would be the rewind.

The fast read only makes the rewind's oracle test (R10) cheaper to run.

## 5. Decision A — the cut is a transaction id, and the stock is rewound to it

**Choosing the cut.** On each ledger, `T` is the last transaction whose `inserted_at` (the
ledger's HLC insertion date, which never decreases as the id grows) is at or before the cut-off.
The transactions of one Raft proposal share their `inserted_at` (`processor_transaction.go:287` at
`c56aeb98`), so they always fall on the same side of the cut.

- Both ledgers are cut at the **same business time**, whatever their cluster and whenever the run
  starts. This is better than a checkpoint's cross-cluster semantics.
- `T` goes into the capture, so the cut is identified exactly and can be re-derived later:
  transaction ids are never reused and `inserted_at` never changes. There is no hash of the cut
  (the former `logSha256`): it would hold for one ledger protocol version only.
- **Resolving `T`.** `T` is **(the first transaction with `inserted_at > cut-off`) − 1**: one page
  of size 1 on the `inserted_at` index, in id order (`reverse = true`).
- **No log-id cut.** A run reads no logs, so a log id at the cut would only label it, at the cost
  of its own read and of a second mandatory index.
- **The date filter is bounded** (decision 24): `cut-off < inserted_at ≤ cut-off + δ`, widening δ
  while the page comes back empty. The ledger materializes the whole range of a date filter before
  it pages it (`internal/query/compile.go:1382-1416` and `:1913` at `7dd615dba`), so an open
  `inserted_at > cut-off` costs a memory spike the size of the history for an old day's replay or a
  long backfill.
- **The `inserted_at` index is mandatory on both ledgers** (decision 12; §8 rule 8). The rule's
  validation rejects a ledger without it, and a run waits while it builds (§7 item 8), exactly as for the key's
  metadata index.
- **Bisection was considered and dropped.** Halving the contiguous id range would find the cut
  without the index, in about 20 reads for 1M rows. It is no faster, was never benched, and would
  be a second, rarely exercised code path. The rule already requires an index on its key, so one
  more does not change what onboarding asks for.

The reads, a worked example, and why the id range makes the metadata-filtered read cheap are in
the [design doc
§3](../technical/transaction-level-reconciliation.md#the-cut-from-a-business-time-to-id-ranges).

**Why `inserted_at`, not the transaction `timestamp`.**

- `inserted_at` is the insertion time, assigned by the ledger's HLC. It never moves, and it never
  decreases as the id grows. So "every transaction ≤ `T`" is a set that no later write can extend:
  a day's window is final the moment it is cut.
- A transaction's `timestamp` is set by the writer, so it can be **backdated**: a payment captured
  at 23:58 but ingested at 00:03 carries a `timestamp` from day D and an `inserted_at` from day D+1.
  `formancepayments` sets it from the Payments object's `createdAt`, the PSP's event time; when that
  value is empty (9 of its 15 mappings allow it), the ledger sets the `timestamp` at insertion
  (`formancepayments.yaml:129` and `internal/profile/engine.go:638-647` in
  `connectivity-plugins-poc` @ `016dcf41`).
- A cut on `timestamp` would let late ingestion rewrite a day that was already reconciled. The cut
  on `inserted_at` instead places that payment in D+1's window, visibly and without losing it.
- The `timestamp` still serves ageing and reporting.

**Flow leg: `ListTransactions` filtered server-side, not `ListLogs`.** Logs cannot be filtered
server-side on metadata (`QueryFilter` allows only `ledger`, `log_id` and log `date` on
`QUERY_TARGET_LOGS`), so a busy product ledger would have its whole traffic read.
`ListTransactions` is filterable: on 1M transactions of which 10 % are payments, the filtered read
took 0.8 s on 8 id ranges, against 15.1 s for the logs ([design doc
§7.2](../technical/transaction-level-reconciliation.md#72-log-and-transaction-reads)).

So the flow is read with `ListTransactions`, filtered on `And(<membership>, id ∈ (T_prev, T])` and
split into parallel id ranges. The membership comes first: the ledger drives an `And` from its first
term, and with the dense id range first the product `Or` read measured 2.7 to 3.4 times slower
(design doc §7.11).

- On the PSP ledger, membership is `payment_ref EXISTS`, plus one `EXISTS` term for the
  `psp.adjusts` field when it differs from the key (decision 27), and one per `psp.movementKeys`
  field when the rule declares them (decision 23): those last transactions feed the funds book
  only.
- On the product ledger it is **`Or(payment_ref EXISTS, business_ref EXISTS)`**, with one
  `business_ref` term per hold kind (each `holds` entry names its business-id field). A business
  hold's opening (an invoice issued) carries no payment reference yet, but continuity needs
  `opened(W)`, so every product transaction that touches a business hold without the payment
  reference carries its `business_ref`: the opening, a credit note, a write-off (§8 rule 3). An
  application is returned through its payment reference, so its `business_ref` is optional.
- **Membership is the key's presence, not a `kind` tag.** Any transaction that carries the payment
  reference belongs to the flow, including a manual correction.
- It costs O(payments in the window), whatever else the ledger books.

Three caveats come with this choice, and each has a counter-measure:

1. **Transaction metadata is mutable, and logs are not.** The key, state, business-id and
   merchant-reference fields are write-once by convention: a correction is a new transaction (§8
   rule 3). V1 has no metadata watch to monitor it, deferred until L8 (decision 25). A change on a
   transaction of a day already read moves no balance, so the holds, continuity, the
   funds book and the residual stay right, and that transaction is in no later window. A
   change made before the run, on a transaction of its window, is read at its latest value. What is
   lost is the monitoring of the convention and condition 4 of a byte-identical replay ([results
   reference §8](../technical/transaction-level-results.md#8-rules-a-reader-can-rely-on)).
   Immutable transaction labels (ask **L8**) enforce the convention by construction.
2. **The `payment_ref` index becomes mandatory.** While it builds, the read returns a retryable
   `Unavailable` with the reason `INDEX_BUILDING` (EN-2081, `f73eae1f3`), which recon matches on the reason, never on the message.
3. **No free count-based completeness check**, because a filtered range has gaps by design.
   Completeness rests on the index, aligned to the main-store horizon (ledger EN-1748), and on the
   continuity identity (§2.3).

**Stock leg (rewind).** The steps:

1. List the open holds under each of the side's hold prefixes (§6), live. The listing may tear.
2. When the listing ends, read the transactions `(T, head_tx]`, **unfiltered**, **newest first**
   (`ListTransactions`'s default order). The head is `GetLedgerStats.transaction_count`. For a daily
   run this window runs from the cut-off to the run, so it is short. It has the three properties the
   rewind needs:
   - it is **complete**: transaction ids are contiguous, so the count check `hi − lo` holds;
   - it is **immutable**: postings and `post_commit_volumes` never change;
   - it is **independent of any metadata convention**, because it is unfiltered. A hold touched by
     a transaction that forgot its key is still corrected.
3. For every hold touched in that window, discard the listed value and use its balance **just before
   its first touch after `T`**. That balance is the transaction's `post_commit_volumes` minus the
   transaction's own net posting on the hold, **per asset and color**: the listing and
   `post_commit_volumes` are per (account, asset, color), and a transaction's `post_commit_volumes`
   covers only the tuples its own postings touch, so a colored posting leaves the hold's other
   colors as they were. The colors are summed per asset once the fold is done ([design doc
   §4](../technical/transaction-level-reconciliation.md#4-the-rewind-an-exact-state-at-t-with-no-checkpoint)).
   Read newest first, each touch overwrites the hold's value, so the last one written is the right
   one, and a hold back at zero is dropped at once unless the listing holds it. The fold then holds
   only the open book, however long the window ([design doc
   §7.16](../technical/transaction-level-reconciliation.md#716-replaying-an-old-day-from-head)).
4. Holds touched but absent from the listing are added back if that balance is non-zero. Holds
   created after the cut have a pre-balance of 0 and drop out.

Why this is exact:

- Only created and reverted transactions move a balance. A revert is its own transaction, with its
  own id and its own `post_commit_volumes` (ledger
  `internal/domain/processing/processor_revert_transaction.go:188-207` at `7dd615dba`).
- A hold untouched in the window held one value throughout the listing.
- A hold touched in it is recomputed from its own transaction.
- **It does not depend on the purge.** A hold lettered after `T` is either missing from the
  listing (on `v3.0.0-beta.6`, and on `v3.0.0-beta.7` when it has no account metadata) or listed
  with no volume (on beta.7 when it has some). Either way it is touched in the window, so its
  balance at `T` comes from its first touch and is added back. Its volumes restart from zero when
  the address is re-funded, on both versions, so the rewind uses balances only (§2.2; [design doc
  §4](../technical/transaction-level-reconciliation.md#4-the-rewind-an-exact-state-at-t-with-no-checkpoint)).
- It needs no baseline and no stored state, and it works for NORMAL accounts too.

**Why the transactions and not the logs** (decision 22). The logs written since the cut have the
same three properties, but a read by transaction-id range takes the main-store path and never
waits for the index to align, so it is faster ([design doc
§7.8](../technical/transaction-level-reconciliation.md#78-window-source-for-balances-logs-or-unfiltered-transactions)).
The daily gain is small (about 2 s at 1M logs a day); it matters for replays and catch-ups (§7
item 7).
With no metadata watch (decision 25), no purge consistency check ([design doc
§4](../technical/transaction-level-reconciliation.md#4-the-rewind-an-exact-state-at-t-with-no-checkpoint))
and the cut resolved on `inserted_at`, a run reads no logs in V1.

**Validated** against a checkpoint taken at the cut, with concurrent writers and reverts: the rewind
was wrong on **0** of 1,000,000 rows ([design doc
§7.4](../technical/transaction-level-reconciliation.md#74-rewind-proof) and §7.8).

**The checkpoint's role shrinks to an oracle.** It serves the rewind's regression test (R10) only;
V1 runs no periodic proof against a checkpoint.

## 6. Decision B — matching semantics

- **Key: the PSP payment reference.** Each side names the declared, indexed transaction metadata
  field that carries it, for example `payment_id` on the PSP ledger and `psp_payment_ref` on the
  product ledger. The product side also names, per hold kind, the field that carries the **business
  id** of the hold (`invoice_no`…): the flow read needs it to return the transactions that touch a
  hold without the payment reference, such as its opening. The payment → invoice link is the
  application's posting on the hold, and its business id when it carries one. The key is **never taken from
  the hold address**, even on the PSP ledger where holds are named after the reference: with purged
  holds reachable by prefix, an address prefix costs O(history) per page, 47.8 s for a
  2k-transaction window on a 1M-payment history, while `payment_ref EXISTS` stays O(window) ([design
  doc
  §7.6](../technical/transaction-level-reconciliation.md#76-where-the-key-comes-from-transaction-metadata-not-the-hold-address)).
  The hold address keys the stock only.
- **The PSP side declares account roles; its events are read from the postings** (decision 27).
  Each connector names its events in its own words, and a fee, a refund or a settlement moves
  money across different accounts from one PSP to the next. The rule therefore declares **where the
  merchant's money sits**, not what the events are called:
  - **`funds`**: address patterns for the merchant's money at the PSP, the balance or payable
    account and every account the PSP moves it through before paying it out (Adyen's settlement
    batches);
  - **`fees`**: address patterns for what the PSP, or a platform, keeps out of the gross before it
    reaches `funds`;
  - **`adjusts`**: the metadata field that links an adjustment (refund, chargeback, chargeback
    reversed, fee refund) to its payment, `formance.com/accounting.adjusts-reference` by default,
    the Connectivity convention (source-modeling §8). A connector that puts the payment's own key on
    its adjustments needs nothing more.

  A pattern is `:`-separated segments, each a literal or `*` matching one segment. `funds` ∪
  `fees` is the **perimeter**. What a PSP transaction does to the declared accounts says what it is:

  | What the transaction does | Its role |
  |---|---|
  | Moves value into the perimeter, on a payment's own key | final: the payment is received |
  | Moves value out of the perimeter, or back in, and adjusts a payment (or carries its key after its final) | reversal: refund, chargeback, chargeback reversed |
  | Touches a PSP hold and not the perimeter | pending, or failed when it brings the hold back to zero |
  | Touches `fees` only | fee |
  | Touches nothing the rule declares | unclassified |

  A `state` block stays possible on the PSP side as an **override**, for a connector whose postings
  cannot tell, such as one that books a pending payment straight onto `funds`: a field
  (`formance.com/accounting.transition` by default, Connectivity's closed set `to_transitional`,
  `to_final`, `compensate`, `marker`) and its value sets for `pending`, `final`, `failed` and
  `reversal`. Under a `state` block the sets decide every role, a value in no set is unclassified,
  and the postings still give the amounts; `formancepayments`, which also books payouts and
  transfers under the payment's key, needs one. The
  product side declares its `final` set alone, the values that mark an application: every flow
  class reads the product's applications only, so a product `pending` or `failed` set would have
  no effect.

  ```json
  "psp": {"ledger": "psp", "key": "adyen.com/psp-reference",
          "adjusts": "formance.com/accounting.adjusts-reference",
          "funds": ["adyenpayments:*:payable:main", "adyenpayments:*:settlement:hold:*"],
          "fees":  ["adyenpayments:*:fee:*:main"],
          "holds": [{"prefix": "adyenpayments:MyMerchant:payment:", "openSign": "positive"}],
          "grace": "7d", "merchantRef": "merchant_ref"},
  "product": {"ledger": "main", "key": "psp_payment_ref", "grace": "1d",
          "state": {"field": "transition_kind", "final": ["to_final"]},
          "holds": [{"prefix": "main:hold:invoice:", "openSign": "negative", "businessId": "invoice_no"},
                    {"prefix": "main:hold:dispute:", "openSign": "negative", "businessId": "dispute_no"},
                    {"prefix": "main:hold:refund:",  "openSign": "positive", "businessId": "refund_no", "settles": "out"}]}
  ```

  - **The values come from a preset that ships with the connector.** `key`, `adjusts`, `funds`,
    `fees` and `holds` follow the connector's chart of accounts (`{conn}:{conn_id}:{position}:main`
    and `:hold:{id}`, Connectivity source-modeling §2.2), so each connector publishes them as a
    **lettering preset** next to its profile, with `{conn}` and `{conn_id}` as parameters. A rule
    names a preset and its connection (`"psp": {"preset": "adyenpayments", "conn": "…"}`) and may
    override any value. Recon carries no connector knowledge: a connector becomes reconcilable when
    its mapping meets the requirements of §8 and publishes its preset.

  A transaction the rule cannot classify takes no part in matching, but it is **never dropped
  silently**: it is counted as `unclassified` in the statement, per side (and state value, under a
  `state` block), with a warning, and the ledger lists its transactions ([results
  reference](../technical/transaction-level-results.md#unclassified-transactions)). The rule's
  validation rejects overlapping sets.
- **Hold prefixes and their signs are parameters too.** Each side lists its hold kinds in `holds`,
  one entry per prefix, each with the sign of an **open** hold under it (`openSign`, `positive` by
  default). On the product side each entry also names its `businessId` field (`invoice_no`,
  `refund_no`…), since each kind of business object has its own id.
  - The sign depends on the integration, not on the side. A hold that is the destination of its
    opening posting opens positive (the `formancepayments` PSP hold); a hold that is its source
    opens negative (the owner's invoice hold, opened against pending revenue).
  - One side can mix signs. A refund hold (money owed to the customer) often opens with the sign
    opposite the invoice hold, so each kind gets its own entry.
  - The sign cannot be inferred: a hold may have been opened before the window, and the stock sees
    only its balance, where −500 could be an open invoice or an over-application.
  - Validation rejects overlapping prefixes on one side, so every hold has exactly one sign.
  - **PSP holds are recommended, not required** (decision 27). One EPHEMERAL account per payment,
    named after its reference, is the clearest signal a connector can give: at zero the payment is
    settled, non-zero it is an open item, and its postings say why (a fee, a partial refund, a
    chargeback), read from the data rather than reconstructed (Connectivity review, 2026-11-24).
    Without them the rule still matches every final, refund and chargeback, through the
    transactions; it loses the PSP stock and the `in_progress` and `failed` classes, and the
    manifest says so. The Stripe plugin of `connectivity` books settled balance transactions only,
    with no hold. Listing the open holds between two runs is not possible on Ledger v3.0, which
    has no balance predicate on account queries, so the holds give the stock, and the transactions
    keep the discovery.
- **`psp.movementKeys`** (optional, decision 23, §8 rule 10) names the declared,
  indexed metadata fields that key the perimeter's other movements, such as payouts, bulk fees and
  conversions. The PSP flow read adds one `EXISTS` term per field; those transactions feed the
  funds book only, never matching.
- **`psp.merchantRef`** (optional) names the PSP metadata field holding the merchant's reference.
  When set, an unapplied payment whose merchant reference names an open hold is paired with it
  ("invoice X is paid: apply it"), on the flow row (`pairedHold`) and the hold's stock row
  (`pairedRef`).
- **What the rule's validation rejects** at create time:
  - overlapping state value sets, a `pending` or `failed` set on the product side, or an empty
    `holds` list on the product side (PSP holds are optional);
  - a hold `prefix` that is not a literal address prefix, or two prefixes of one side where one is
    a prefix of the other;
  - an `openSign` other than `positive` or `negative`, a `settles` other than `in` or `out`, a
    product `holds` entry without `businessId`, or a PSP entry with `businessId` or `settles`;
  - an empty `psp.funds`, a `funds` or `fees` pattern that is not `:`-separated segments, each a
    literal or `*`, or a `funds` pattern, a `fees` pattern and a PSP hold prefix that can match the
    same address;
  - a `preset` unknown to the connector catalogue, or a `conn` missing when a preset names one;
  - a negative `grace` (`0` is valid) or an unknown `periodType`;
  - a `key`, `adjusts`, `businessId`, `merchantRef` or `movementKeys` field that is not declared
    as transaction metadata on its ledger, or a `key`, `adjusts`, `businessId` or `movementKeys`
    field without an index, and a `movementKeys` field equal to the `key`, to `adjusts` or to
    `state.field`;
  - a ledger without the `inserted_at` index (§5).

  An index that is still building is accepted, and the first run waits for it. Contract versions
  are isolated as for the other V2 templates.
- **An application's amount is its net posting on the accounts under the side's hold prefixes**,
  signed as cash for the payment (decision 27). A movement that brings a hold towards zero counts
  +, one that takes it away from zero counts −, both multiplied by the hold kind's `settles`:
  `in` (the default) for a hold that money paid by the customer settles, such as an invoice, an
  order or a dispute, and `out` for a hold that money paid back to the customer settles, such as a
  refund. So an invoice hold that opens at −X is settled by +X; a chargeback booked with the
  payment's reference, reopening the invoice or opening a dispute hold, counts −; and a refund hold
  lettered with the payment's reference when the PSP executes the refund counts −. Each lowers the
  payment's product amount as the PSP's falls. The `settles` direction cannot be inferred from
  `openSign`: an invoice and a refund hold open with opposite signs in one integration and with the
  same sign in another. A refund hold is opened with its `business_ref` alone: opened with the
  payment's reference, its opening and its lettering would cancel out.
  A transaction that carries the key but moves no hold, such as a revenue recognition booked in the
  same batch as the application, therefore adds nothing to any amount. When its state is in none of
  the rule's sets it is still counted as unclassified, so the booking keeps the key off it (§8).
- **A PSP payment's amount is the signed net inflow into the perimeter**, per asset, summed over
  **the payment's transactions**: those whose `adjusts` field names it, and, when the field is
  absent, those whose `key` names it.
  - A posting from outside the perimeter into it counts +, one from inside to outside counts −,
    and one between two perimeter accounts counts 0. Adyen's drain of the Payable account into a
    settlement batch cancels out, and a fee taken in the payment's transaction, or in a separate
    one under the same key, adds back to the gross.
  - The compared amount is the gross the payer paid less what was given back: `pspNet`, the inflow
    that lands in `funds`, plus `pspFees`, the inflow that lands in `fees`. The product applies the
    invoice amount, and a fee charged per payment opens no break.
  - A refund or a chargeback leaves the perimeter and counts −; a chargeback reversed, a returned
    fee or a refund reversed counts as its postings say. Several partial refunds sum. A pending or
    failed event moves a hold outside the perimeter and counts 0; it shows as `holdAmount` in the
    flow rows, never as `amount`.
  - **The amount is a sum over the payment's transactions, never an account balance.** The
    perimeter's accounts are aggregates of every payment; their balances, and fees charged per
    batch or per month with no payment behind them, are balance reconciliation's job, a
    `balance_equation` rule next to this one. The funds book below only checks that every
    movement across the perimeter is keyed.
  - The hold cannot give the amount. `formancepayments`' `payin.succeeded` takes the payment amount
    from the hold first and from the provider mirror `account:{acct}` for any shortfall, so the net
    on the hold is 0 for a final event that no `pending` preceded, and the `pending` amount, not the
    paid one, when the two differ (`formancepayments.yaml:462-465` @ `016dcf41`). The hold still
    gives the PSP stock and its continuity.
  - The postings are immutable, and the flow read already returns them, so this adds no read, no
    connector change beyond §8 and no amount metadata.
  - **The funds book covers every account the `funds` and `fees` patterns match**, not only the
    ones the flow's postings name: an account that only an unkeyed movement credits appears in no
    flow posting, and it is the case the book exists for. Every posting that crosses the perimeter
    carries the payment key, the `adjusts` field or a `movementKeys` field; a crossing with none is
    `unkeyed_payment_movement`, P1 (decision 23). The ledger filters an address by prefix or exact
    value only (`common.proto:1701-1709` at `c56aeb98`), so recon lists each pattern's literal
    prefix live, with the hold prefixes, and matches the other segments in memory. An account the
    previous run listed stays listed.
- **No tolerance.** The comparison is exact: a difference on a payment is a break, never an
  accepted gap. A fee the PSP keeps is counted through `fees`, as a posting the connector books; an
  FX difference or a discount must be booked explicitly on the side that bears it.
- **Refunds and chargebacks land on their payment's row**, signed, on both sides (decision 7). On
  the PSP ledger they are the payment's transactions through `adjusts` or its key; on the product
  ledger they are booked **with the original payment's reference**, the one the PSP's notification
  names, so a PSP-initiated chargeback needs no id of the customer's own. The product reopens the
  invoice hold or opens a refund or dispute hold (its own `holds` entry): a dispute won letters it,
  a dispute lost is written off with its `business_ref` and no payment reference, which changes no
  amount. A connector that gives each refund its own reference and no link to the payment keeps
  the old behaviour: the refund is its own 1-to-1 pair.
- **Cardinality.** The join is on transactions, per payment reference. One payment may be applied by
  several product transactions: split across invoices, or applied in parts. Their amounts are
  **summed per reference** before comparison. One invoice settled by several payments is a
  stock-side fact (the business hold only letters to zero once), not a flow break.
- **References missing from the window are looked up by key**, on the PSP ledger up to `T` and,
  when that finds a final state, on the product ledger too; a window reference with a `failed`
  event that is not carried is looked up on both ledgers, even when the product books on it the same
  day. A window transaction that adjusts a reference neither matched in the window nor carried,
  a chargeback weeks after its payment, triggers a lookup of that reference on both ledgers, by
  `key` and by `adjusts`; the ledger keeps every transaction, so the 90-day file retention does not
  limit it. So `over_applied`, `reversed_after_application` and `unapplied_reversal` are caught
  across days. The cost is
  O(looked-up references), counted in the run's metrics ([design doc
  §5](../technical/transaction-level-reconciliation.md#5-matching-semantics)).
- **Classes.** The flow classes (`matched`, `under_applied` / `over_applied`, `unapplied_payment`,
  `in_progress`, `failed`, `applied_before_final`, `orphan_application`,
  `reversed_after_application`, `unapplied_reversal`) and the stock classes (`open` with its age bucket, `wrong_sign`,
  `cleared`), with their outcomes and priorities, are defined in the [results
  reference](../technical/transaction-level-results.md#flowndjsongz). `orphan_application` and
  `reversed_after_application` are priority 1; `wrong_sign` is priority 4. `unapplied_reversal`
  (the PSP refunded or charged back a payment, the product has not booked it yet) is pending within
  `product.grace`, then priority 2. Classes read signed lifetime amounts: `matched` means the
  payment's net is equal on both sides after every refund and chargeback. The two stock books are
  aged, never joined to each other.
- **Each side has its own `grace`: how long it may lag behind the other.** `product.grace` is how
  long the product has to apply a payment the PSP finalised (`unapplied_payment`); `psp.grace` is
  how long the PSP has to finalise a reference the product already applied
  (`applied_before_final`, unknown references included, which then becomes `orphan_application`).
  An unknown reference gets the same delay because the PSP's `pending` event can land after the
  cut (product at 23:58, PSP at 00:02). A `breakOn` is `firstSeen` plus the lagging side's `grace`.
  At 0, the side may not lag at all: `psp.grace: 0` is the integration where the product applies
  only on the PSP's final state, so an early application is a priority-1 break at once, including
  that cross-cut race, which then resolves the next day.
- **Grace and ageing: proposed defaults, to calibrate with the design partner.**
  - `product.grace` = **1 calendar day**: the product applies a payment as soon as the PSP
    finalises it, so the day of grace only absorbs a payment finalised before midnight and applied
    after it. A team that letters by hand raises it to its usual delay.
  - `psp.grace` = **7 calendar days**: a direct debit (SEPA, ACH) final at D+5 business days spans a
    weekend, and applying at `pending` is common with those debits.
  - Age buckets `0–1 d`, `2–7 d`, `8–30 d`, `> 30 d`, a constant of the engine (§7 item 8). A
    reader who wants other buckets computes them from `ageDays` in the stock file.
  - Both graces are rule parameters.
  - A hold's age counts from its opening transaction's `timestamp`, the business date (§5), seen
    in a window recon read (a day's flow, or a first run's seed, §7 item 6) and then kept in the
    stock file from run to run. A hold opened before `backfillFrom`, on either ledger, has a
    null `openedAt` and an age counted from `backfillFrom`, a lower bound, even when the product
    seed, `psp.grace` earlier, read its opening, so that ages keep the order of the openings
    (§7 item 6). The ledger's
    account `first_usage` and `insertion_date` fields are not populated, so they cannot help.
  - An open hold is never a break for its age: the buckets show it, and holds held too long are
    the [`stale_holds`](../technical/stale-holds.md) template's job. The rule has no age limit.
- **`breakId`.** Ageing compares with the previous run's artifact, matched by a `breakId` that
  hashes the rule, leg, key (`ref`, or `side` + `hold`, or `side` + `account` + `direction` for a
  book break) and asset, not the class: a break that changes class stays the same break, with its
  comments, and its earlier class is on the previous run's row with the same `breakId`. Lifecycle
  and reopening are in the [results reference
  §7](../technical/transaction-level-results.md#7-how-rows-move-from-day-to-day).
- **Break annotations** (decision 28). A break can be assigned, commented, explained (a reason
  and a text) and accepted, by `breakId`, in recon's control state through the ControlState port
  of EN-1932 (versions, ETag, 409 on a stale write). The result files never carry annotations: a
  run writes the same bytes for a given cut whatever they are (decision 15), and the API and the
  UI join them by `breakId` at read time.
  - An **accepted** break stays in the files with outcome `break`. It no longer opens or keeps
    open the period's alert, and the UI's statement shows it apart as accepted. The acceptance
    records the break's amount and holds while the break's current amount equals it: when the
    amount changes, the acceptance lapses and the break counts again.
  - Accepting a **priority-1** break needs a second person when the deployment enables the dual
    approval of P8 (EN-2852); until approved, it counts. Priorities 2 to 4 need one person and a
    reason.
  - A resolved break keeps its annotations as history. Every write is audited.
- **Looking up one reference, live** (decision 30). `GET /v3/rules/{id}/lookup` takes a payment
  reference or a business id and answers "where does it stand?" in one call. It reads both ledgers
  up to head by indexed equality (the PSP key or `adjusts`, the product key, or a business id
  and then each reference it carries, capped at 50), through the code of the run's lookups by
  key, and returns the flow row as it would be now, the hold's live balance, the `breakId` and its
  annotations, and the latest current run's row when that run carried it or broke on it. It is
  provisional: unsigned, no file, no alert. It works for any reference, whatever its age, since
  the ledgers keep every transaction and the metadata reaches a purged hold's (§2.2).
- **A preview of the day so far** (decision 31). `GET /v3/rules/{id}/preview` reads the flow from
  the latest current run's cut to head on both ledgers, filtered on the key as a run reads it,
  joins it with that run's carried items and the lookups by key, and returns flow rows with the
  run's classes, mostly pending, each with the `breakId` the next run will use. No stock, no
  rewind, no capture, no file, no alert: it is provisional, cached five minutes per rule, and
  shares the read slots with the jobs. The daily run stays the only record.
- **Arithmetic.** Exact integer minor units, colors summed per asset once the rewind, which folds
  per color, is done (§5), and multi-asset through `asset: "*"` as in ADR-004.
- **Schedule and alerts reuse the existing model.**
  - The rule runs on a **daily schedule by default**. It takes the existing `periodType` (`daily`,
    `weekly` or `monthly`), and the alert identity is `(rule, fingerprint, period)` exactly as in
    [alert-period-model.md](../technical/alert-period-model.md). With `monthly`, the month's alert
    is opened by the first failing daily run and updated by the following ones.
  - **The alert carries a reconciliation statement as structured data**, never a bare drift. Its
    evidence lists each day of the period that has a current run, with its verdict, its counts,
    per asset its net and gross, and the link to its files; the latest entry is the alert's
    headline. For that latest day it also holds the manifest's `statement`, `books` and
    `fundsBook` blocks as JSON (a bridge whose unexplained residual must be 0, the open
    items, the open books, the funds book, the gross next to the net and the fees), so the statement
    renders from the evidence alone ([results reference
    §4](../technical/transaction-level-results.md#4-the-verdict) and
    [§5](../technical/transaction-level-results.md#the-alerts-evidence)). It carries no list of
    breaks. The UI renders the statement from it and shows the breaks by paging them from the API
    (§7 item 9); the engine renders no text.
  - An `incomplete` run is never green. The funds book's residual is a P1 break, not an
    `incomplete` run (decision 23); a run that fails every day is decision 26.
  - **What opens the alert:** at least one open break that is not accepted at its current amount
    (decision 28). A known break stays one until it is booked or accepted; the controller still
    acknowledges or accepts the alert itself, as for any rule
    ([alert-period-model.md](../technical/alert-period-model.md)). The net alone never
    opens it, since pending items move it and offsetting breaks cancel in it. An `incomplete` run
    opens the engine-error alert instead.
  - **The run's counts ride on the alert events** (decision 29). The first tick that sees a new
    current run for a day of the open period emits the alert's transition (`opened`, `occurred`
    or `reopened`) with a run summary: the day, the `runId`, and counts only, the new and the open
    breaks by priority (open ones not counting those accepted at their current amount), the
    resolved and the accepted. Once per run, never a list of breaks, and no event per break: a
    consumer reads the list from the breaks API, filtered on the `runId`, the priority and
    `lifecycle = new`.
  - **The engine-error alert** is the existing `engine.error` meta-alert, in the continuous scope
    ([alert-period-model.md
    §3](../technical/alert-period-model.md#3-engine-health-alerts-stay-continuous)). Every tick
    derives it from the rule's latest run, as it rebuilds the period's alert (§7 item 2): it is
    open while that run is `incomplete`, with the run's day, `runId`, `incomplete.reason` and
    `incomplete.detail` as evidence, and it is resolved by the tick that finds a later complete
    run. A job that stops after an incomplete run's manifest therefore loses no alert.
  - There is never one alert per payment (the reasoning of the ADR-004 2026-09-08 amendment).

## 7. Decision C — one asynchronous job, detail kept 90 days in the backup storage

1. **The scheduler tick only enqueues the run.** There is no synchronous capture: an aggregate
   read live at the tick would give the exposure at the run instant, not at the cut, and the job
   computes the exact aggregates at the cut anyway, as sums over the rewound rows.
2. **The run is one asynchronous job**, idempotent per (rule, period, cut).
   1. Resolve `T` on each ledger, then read the flow window and join, including the
      previous run's carried items and a key lookup of the references missing from both.
   2. Stock rewind and ageing. There is no metadata watch step (decision 25), so the run reads
      no logs.
   3. Write the data files.
   4. Write the run's **capture**: the verdict, `T` per ledger, and the artifact URI and the SHA-256
      of the manifest, computed before it is written, signed with Ed25519 (EN-1930). It carries no
      counts: they are in the manifest, which its hash signs. Like every `_recon` write it is
      committed as a signed batch, and its signature verifies with the public key alone. Every run's
      status comes from its capture (item 9).
   5. Write the **manifest**, last of the run's files.
   6. Update the alert.

   **An `incomplete` run writes in the same order, minus the data files.** Its capture holds the
   verdict `incomplete`, `incomplete.reason`, `T` on each ledger where it was resolved, and the
   SHA-256 of the manifest, computed before it is written, signed with Ed25519. Its manifest,
   written last, is reduced: no counts, statement, books, funds book or file list, and cuts
   only for the ledgers where `T` was resolved ([results reference
   §6](../technical/transaction-level-results.md#manifestjson)). It raises the engine-error alert,
   and it is not a link in the chain: the next run chains on the last complete one.

   The writes follow that order, and **a run exists once its manifest is written**: a job that
   stops earlier leaves files and perhaps a capture that no reader counts, and the day's current
   run is unchanged. A write the storage refuses stops the job there, like a read that fails five
   times (item 8). A run that did not finish is started again from the beginning, with a new
   `runId`, when the process restarts or at the next tick; nothing records its progress, since the
   reads of a daily run take about 20 s at 1M payments ([design doc
   §7.15](../technical/transaction-level-reconciliation.md#715-one-days-run-end-to-end)) and the
   same cut gives the same result. Its leftover files expire under the
   prefix's lifecycle rule.

   **V1 runs on a single recon instance**, as the scheduler already assumes
   (`docs/technical/scheduler.md`). With a rule running one job at a time, that is what keeps a
   `runId`, the job's start instant to the second, unique: two instances could start two jobs of
   one rule in the same second and write into the same run directory. Running several instances
   waits for the scheduler's planned lease.

   The alert is derived from the manifests, never stored beside them: **every tick rebuilds the
   alert of the rule's open period from the current run of each of its days** (item 5), and the
   rebuild is idempotent: the same manifests give the same alert. A period stays open until the
   next period's first day has a current run, so a job that stops after its manifest and before
   the alert loses nothing, even on the period's last day: the next tick includes that day. A
   closed period's alert is never rebuilt.
3. **Where the files go: the backup object storage, under a recon prefix, or a dedicated
   destination.**
   - By default, recon writes to the S3 or Azure destination the rule's **product ledger** backs
     up to, under `{bucketID}/reconciliation/rule={ruleId}/day={YYYY-MM-DD}/run={runId}/`. A
     deployment may set a **dedicated destination** instead (decision 33), `--lettering-destination`
     with its credentials, on the same drivers: every rule then writes under
     `{destination}/reconciliation/rule={ruleId}/…`, the layout below the prefix unchanged, and the
     lifecycle rule of item 4 is required and checked there. Files and paths:
     [results reference
     §2](../technical/transaction-level-results.md#2-where-the-files-are-and-which-run-counts).
   - **The customer is the first reader.** They analyse the files with their own tools (jq, DuckDB,
     pandas); recon's API and UI read them too. So the format stays simple: gzipped NDJSON, a JSON
     Schema per file and a `schemaVersion`, self-contained break rows with a stable `breakId`, and a
     manifest that carries aggregates only: the statement's figures render from the manifest
     alone; lists of items come from the files, through the API (item 9). The [results
     reference](../technical/transaction-level-results.md) is the source of truth for every file
     and field, and for the [rules a reader can rely
     on](../technical/transaction-level-results.md#8-rules-a-reader-can-rely-on) (byte-identical
     files for a given cut, `incomplete` runs, the current run of a day).
   - The prefix **must stay outside `{bucketID}/backups/`**: the ledger's orphan prune deletes every
     unreferenced object under `backups/data/` and `backups/exports/`, and never touches a sibling
     prefix.
   - Recon brings its own credentials for that destination, and the same drivers (`s3`, `azure`).
     It also accepts `file` for local development.
   - The manifest's hash sits in the signed capture, so the signature covers the files transitively.
     Readers find runs by their manifests, never by their data files.
4. **Retention: a deployment setting, applied by one storage lifecycle rule.**
   - Recon deletes no file. One lifecycle rule of the storage on `{bucketID}/reconciliation/` (S3
     lifecycle, Azure lifecycle management) deletes the files once they are older than the
     retention. The operator sets it at installation, and it is **required**: without it the files
     are never deleted. How to set it: [design doc
     §5](../technical/transaction-level-reconciliation.md#result-artifacts-and-retention).
   - **Recon checks the lifecycle rule.** A lettering rule is rejected at creation when its product
     ledger's destination has no lifecycle rule on `{bucketID}/reconciliation/` that deletes files
     at the retention's age, and on a versioned S3 bucket also expires noncurrent versions. Each job
     checks it again before writing; when it is missing or differs, the job logs it and counts it in
     a metric, and the run goes on, since its files are still right. The check reads the bucket's
     lifecycle configuration, a permission recon needs besides writing (design doc §5). The `file`
     driver has no lifecycle rule and is not checked.
   - The retention is the `serve` flag `--lettering-retention`, 90 days by default (item 8), and the
     lifecycle rule carries the same age. It is a whole number of days, **at least 32**: the longest
     period, 31 days, plus the one-day margin, so that no day of the open period loses its manifest
     before the period closes (item 5). It is not a rule parameter: it applies to every rule under
     the product ledger's prefix. The lifecycle rule counts from each file's creation, so the
     manifest's `expiresAt` is the run's start (its `startedAt`, the instant in its `runId`) plus
     the retention: a replayed or caught-up day's files expire a retention after that run, not after
     the day.
   - **A previous run is used while its `expiresAt` is more than one day away** when the job
     starts. The lifecycle rule deletes expired files later and one by one, so around `expiresAt`
     some may be gone and others still there. Past that margin the run counts as expired even if
     its files remain, and the run that would chain on it is a first run (item 6). Before it, a
     missing or altered file is `stored_file_mismatch`. This tells recon up to when a replay
     reproduces a day's files byte for byte (item 7); a daily chain meets the margin only after
     `incomplete` days as long as the retention.
   - After expiry, a day can still be recomputed from the ledgers' transactions, at the cut its
     signed capture keeps (item 7). Its carried items then come from a seed (item 6), which misses
     an item open for longer than the seed window unless the replay is given an earlier
     `backfillFrom`. A customer bound to a longer legal retention raises the flag and the lifecycle
     rule together.
   - The `file` driver has no expiry, which is fine for local development.
5. **A period points at each day's diffs.**
   - The period is the rule's `periodType`, calendar-based in the rule's timezone. There is no
     separate accounting-period model.
   - The period's alert, built from the period's **daily manifests** rather than from the ledgers,
     lists each day that has a current run, with its verdict, counts, net and gross, and the link
     to its files. The latest listed day is its headline, and it also carries that day's
     statement, books and funds book ([results reference
     §5](../technical/transaction-level-results.md#the-alerts-evidence)). A closed period's alert is
     never rewritten.
   - A period is **closed** once the next period's first day has a current run. Until then it is
     the open period, and every tick rebuilds its alert, its last day included. A catch-up writes
     its days' files and leaves a closed period's alert as it is; when it runs through the latest
     day, it changes the current runs of its days, so the next tick's rebuild of the open period
     shows them. A verification run (item 7) changes no current run and no alert. With a `daily`
     period, the open period is the latest day that has a current run,
     and it closes when the next day's run completes.
   - A day with no complete run is simply not listed: the next complete run's window covers it
     ("window since …"), and each `incomplete` run already raises the engine-error alert
     (decision 26). There is no gap state.
   - **No period file.** Any other view of a period is a query over its daily manifests, which are
     kept for as long ([results reference
     §9](../technical/transaction-level-results.md#9-queries)).
   - The 90-day default retention covers a monthly period plus a review margin, and the retention
     cannot go below 32 days (item 4). A closed period's alert keeps its own figures; its links to
     the days' files stop working once those files expire.
6. **First run: one day, like every run, with its open items seeded.** A first run (a new rule, a
   restart per decision 26, or a replay whose previous run has expired, item 4) has no previous
   run: no carried items, no stored stock and no funds-account volumes at `T_prev`. Left alone,
   a payment the PSP finalised before the rule existed, and that the product never applied, would
   never be seen: on the PSP side its hold is already lettered, and it is in no later window. And
   started from zero, the funds book would show a false P1 residual and the books would
   fail continuity.
   - **It compares one day**, like every run: its window is `(T_prev, T]`, where `T_prev` is the
     cut of the day before, resolved like `T`.
   - **Its starting values are rewound**: the stock at `T_prev` (the books' `openPrev`) and the
     funds accounts' `input(T_prev)` and `output(T_prev)`. The same newest-first rewind that
     gives the stock at `T` reads one day further, the unfiltered transactions `(T_prev, head_tx]`
     instead of `(T, head_tx]`: on passing `T` the fold holds the state at `T`, and continuing to
     `T_prev` gives the state at `T_prev`.
   - **The backfill only seeds the open items.** It reads the flow, filtered on the key, over the
     days from **`backfillFrom`** up to `T_prev`, the cut before the compared day, and joins it.
     `backfillFrom` is a rule parameter, a date in the rule's timezone, that defaults to
     **cut-off − max(`psp.grace`, `product.grace`) − 1 day**; one on or after the compared day
     means no seed. The references still open at `T_prev`, with a drift ≠ 0, are the seeded
     carried items: the first run's `openPrev` and `countPrev` in the open-items identity. The
     seed window's transactions count in none of the day's figures: not in the bridge, the books or
     the funds book.
   - On the product ledger, the seed starts `psp.grace` earlier than on the PSP ledger (decision
     19). An application may precede its payment's final state by up to `psp.grace`, so a payment
     finalised early in the seed still finds its application, with no lookup by key. An
     application older than that waited past `psp.grace` and is a break anyway; it shows as an
     unapplied payment.
   - Everything older than the seed is out of scope. The first statement says so explicitly ("open
     items seeded since …"), so it cannot be misread as covering all history.
   - **Ages.** A hold opened on or after `backfillFrom` gets its opening time. A hold opened
     before it has a null `openedAt` and an age counted from `backfillFrom`, a lower bound (§6),
     on both ledgers, even when the product seed, which starts `psp.grace` earlier, read its
     opening: every hold opened before `backfillFrom` then ages from the same date, so a hold
     opened earlier never shows a lower age than one opened later. An invoice unpaid for 60 days
     is aged exactly only if `backfillFrom` precedes its opening.
   - The same `backfillFrom` and cut give the same result. An earlier `backfillFrom` can find more
     open items, and its run records a different `rule.backfillFrom`.
   - The same first run restarts a rule whose chain is stuck on a cause that cannot be fixed inside
     its window; `backfillFrom` then defaults to the earlier of the first-run default above and the
     oldest `firstSeen` of the last complete run's carried items, which is the first-run default
     when nothing was carried (decision 26). The restart takes an optional `backfillFrom`,
     rejected when it is later than the next run's cut. When the carried file failed its signed
     check (`stored_file_mismatch`), the default cannot be computed from it, so a restart without
     `backfillFrom` is refused; a mismatch on the stock or breaks file alone keeps the default.
   - The manifest's `cuts[].txFrom` is `T_prev`, as on every run, and its `rule.backfillFrom`
     records where the seed started.
7. **Replaying a past day, or catching up from one.** Any past day can be replayed: the ledger
   keeps every transaction, and the day's cut (`T` on each ledger) is in the signed capture. A
   replay runs the daily algorithm as of that day, and no stock is stored for it.
   - The flow costs the same at any age, one day's id range `(T_prev, T]`.
   - The stock at the cut is always the live listing rewound from head: about 6 min at the end of
     the default 90-day retention and 26 min a year later, at 1M transactions a day, in the memory
     of the open book (extrapolated from 20M measured, [design doc
     §7.16](../technical/transaction-level-reconciliation.md#716-replaying-an-old-day-from-head)).
   - While the previous day's run is usable (item 4), its carried, stock and breaks files give
     the replay's carried items, `openPrev`, the `cleared` holds, each hold's `openedAt` and the
     lifecycle, and the replay reproduces the day's files byte for byte. Beyond that, the replay
     is a first run: its carried items are rebuilt by the same seed (item 6), which misses an item
     open for longer than the seed window unless the replay is given an earlier `backfillFrom`,
     and the statement says so.
     Mechanics: [design doc](../technical/transaction-level-reconciliation.md#replaying-an-old-day).
   - **A replay is requested as a catch-up of one day.** The catch-up action takes an optional
     last day `to`, yesterday by default, and a catch-up from X with `to` = X replays day X alone.
     There is no separate replay action.
   - **A catch-up that stops before the latest day writes verification runs.** When its `to` is
     earlier than the latest day that has a current run as it starts, a replay of an earlier day
     included, its manifests say `verification`: the next day's current run did not chain on
     them, so they never become current, raise no alert and change nothing a later run chains
     on. They are read by their `runId`, for instance to compare their files with the current
     run's. A catch-up through the latest day, and a retry or a replay of that day, replace the
     current runs of their days ([results reference
     §2](../technical/transaction-level-results.md#2-where-the-files-are-and-which-run-counts)).
   - **Catching up from day X** is an explicit API action on a rule. It writes a normal run for
     every day from X to its last day `to`, as if the rule had run since X, in two passes ([design
     doc](../technical/transaction-level-reconciliation.md#catching-up-from-a-past-day)):
     - **backward**, one newest-first rewind from the live state down to the earliest cut a day
       needs: `T_{X−1}`, the cut before X, when day X is a first run, or `T_X` when day X chains on
       the current run of day X−1, whose stored stock and funds book give its starting
       values. It reads the unfiltered transactions from that cut to `head_tx`. As it crosses each
       day's cut it records that day's open holds' balances and the funds accounts' volumes:
       one small snapshot per day, in memory or in a local temporary file, never in the bucket.
       The file is deleted when the job ends, and recon empties its temporary directory at
       startup, so a catch-up that crashed leaves nothing behind;
     - **forward**, the days in order, X to `to`, each a normal run: the day's filtered flow,
       the join, lifecycle against the day before, then data files, capture, manifest last, and
       the alert. Day X is a first run (item 6) unless day X−1 already has a current run that is
       still usable (item 4), which it then chains on; each later day chains on the one before.
   - A catch-up that stops leaves the days it wrote as complete runs; the interrupted day has no
     manifest and is ignored. The operator starts a new catch-up from that day, which chains on the
     previous day's current run. Nothing is resumed and nothing is stored.
   - An `incomplete` day stops the catch-up and raises the engine-error alert naming the day; after
     the fix, the catch-up restarts from that day.
   - Caught-up runs raise no alert for a closed period: their files are read through the API and
     DuckDB. The open period's alert is built as usual from its days, caught-up days included.
   - A rule runs one job at a time: its scheduled run waits while a catch-up runs, then chains, as
     every run does, on the last day that has a current run (the catch-up's last day when `to` is
     yesterday), and a catch-up asked for while a job runs is refused.
   - X ≤ `to` ≤ yesterday. Day X, as a first run, seeds from its own default `backfillFrom`
     (X's cut-off − max(`psp.grace`, `product.grace`) − 1 day) unless the action gives one.
   - There is no depth limit, and the cost is documented: at 1M transactions a day, the backward
     pass costs about 4 s per day of distance in all, and each forward day about the 20 s of a
     daily run, so about 40 min for 90 days and 2.5 h for a year (estimates).
8. **Execution and retention settings are operator settings, not rule parameters.** They are
   `serve` flags (with the matching environment variables), like `scheduler-interval`, absent from
   the rule contract and the API. The team running the deployment tunes them through Helm or the
   Operator:
   - `--lettering-read-ranges` (default 8): the number of id ranges read concurrently, for the
     flow and the rewind window;
   - `--lettering-max-concurrent-reads` (default 16): caps the readers across every run
     of the process; a read that would exceed it waits for a slot;
   - `--lettering-retention` (default 90 days): how long a run's files are kept. It sets the
     manifest's `expiresAt` and bounds the byte-identical replays (item 7); the storage's lifecycle
     rule, set to the same age, deletes the files (item 4).

   The process validates them at startup and refuses to start, with an error that names the flag,
   unless both read flags are positive integers, `--lettering-read-ranges` is at most
   `--lettering-max-concurrent-reads`, and the retention is a whole number of days, at least 32
   (item 4).

   Three more values are **constants of the engine**, not settings: the age buckets `0–1 d`,
   `2–7 d`, `8–30 d` and `> 30 d` (§6), key lookups by groups of **100** references (§6), and a
   failed read is tried **5 times**, waiting 1, 2, 4 and 8 s between tries. Past the fifth
   failure the job stops without writing its manifest, so the run is unfinished and starts again
   from the beginning at the next tick (item 2). An index still
   building (`INDEX_BUILDING`) is therefore waited for from tick to tick. These tries stack on the
   gRPC client's own retry of `UNAVAILABLE` (`GRPCRetryPolicy`: 5 attempts, 3 to 4.5 s of waits):
   a read that stays `UNAVAILABLE` reaches the ledger 25 times over 30 to 38 s before the job
   stops. Other errors, and an `UNAVAILABLE` after a stream has delivered its first result, are
   tried 5 times by this retry alone.

   K, the per-step durations and the read counts are exported as metrics and logs, not written to
   the manifest. How K was chosen: [design doc
   §7.7](../technical/transaction-level-reconciliation.md#77-concurrent-readers-choosing-k).
9. **Reads.** Every run's status comes from its capture, an `incomplete` run's included (item 2),
   for a run whose manifest is written.
   The API pages the breaks from the run's breaks file, with filters on class, priority and
   lifecycle; the UI shows them this way. The API also lists every file of a run with a pre-signed
   URL, so a customer reads them without access to the bucket.

## 8. Booking conventions: what the rule requires, and what we recommend

The full table, the reasons and the connector checklist are in the design doc ([recommended booking
design](../technical/transaction-level-reconciliation.md#recommended-booking-design-adr-005-8)). Each
rule below is marked **required**, when the engine's correctness or efficiency depends on it, or
**recommended**, when it is good practice that the engine never reads (owner, 2026-10-02). The
booking guide (EN-2335) keeps the two apart, so that onboarding asks only for what the rule needs.

1. *Required on the product ledger, recommended on the PSP ledger* (decision 27). **EPHEMERAL
   holds, one prefix per kind**: one hold per **business object** (not per state) on the product
   ledger, and one per external payment, named after its reference, on the PSP ledger; each prefix
   declared in `holds` with its sign (§6). Without PSP holds the rule has no PSP stock. On `v3.0.0-beta.7` a lettered hold leaves the listing only if it
   carries no account metadata (§2.2, §10).
2. *Required.* **One transaction = one event of one payment reference.**
3. *Required, except `kind`, the `merchant_ref` index and `business_ref` on applications.*
   **Declared transaction metadata**: `payment_ref`, `merchant_ref`, `state`, `kind` on the PSP
   ledger; `payment_ref`, a `business_ref` per hold kind and `kind` on the product ledger. The PSP
   payment reference is the key: every application carries it. **Every** product transaction that
   touches a business hold *without* the payment reference carries the hold's `business_ref`: the
   one that opens it, a credit note, a write-off. On an application `business_ref` is recommended,
   since it makes "which payments settled invoice X" a query. `payment_ref` **must be declared and
   indexed on both ledgers** and `business_ref` **must be indexed** on the product ledger, since
   the flow read filters on them (§5). `kind` is
   recommended, for people reading the ledger; the engine never reads it. `merchant_ref` is read
   only when the rule names it as `psp.merchantRef`, and its index, for investigation, is
   recommended. **These fields are write-once** (§5, caveat 1).
4. *Required.* **Strict amounts, explicit fees and FX** (decision 6): `send [$asset $amount]`,
   never `*`. On the PSP ledger, **funds and fees on distinct accounts**, each fee its own posting,
   in the payment's transaction or in one carrying its key, so the rule reads the gross (decision
   27). On the product ledger, an application moves the invoice amount, and a refund or a
   chargeback is booked with the original payment's reference.
5. *Recommended.* **Clearing account** `main:clearing:{conn}` on the product side, as an aggregate
   control total.
6. *Recommended.* **`reference = {payment_ref}:{state}`** on the PSP side and `{payment_ref}:{business_ref}` on the
   product side: idempotent on re-delivery.
7. *Required.* **`timestamp` = event time; `inserted_at` is the cut.** A hold's age counts from its
   opening transaction's `timestamp` (§6).
8. *Required.* **The `inserted_at` index on both ledgers: mandatory** (§5).
9. *A consequence, not a rule.* **Traffic unrelated to payments costs nothing on the flow leg.** Only the rewind window reads
   all traffic, from the cut-off to the run. A metadata-only write costs recon nothing; on the
   fields of rule 3 it breaks the write-once convention.
10. *Required.* **Every movement across the perimeter is keyed, and every adjustment names its
    payment** (decisions 23 and 27). The `funds` and `fees` accounts receive nothing else: every
    posting that crosses the perimeter carries the payment key, the `adjusts` field (a refund, a
    chargeback, a fee refund) or a declared `psp.movementKeys` field (a payout, a bulk fee, a
    conversion). The `funds` balance accounts stay NORMAL: an account-type change that made them
    EPHEMERAL would let a zero balance purge their cumulative volumes. The funds book is then a
    strict check, the only one that sees a final with no `pending` and no reference; recon checks
    it (decision 23, [design doc
    §7.9](../technical/transaction-level-reconciliation.md#79-a-final-with-no-pending-and-no-key-the-funds-book)).

On the PSP ledger, these conventions come from the **connector mapping**
([checklist](../technical/transaction-level-reconciliation.md#mapping-a-connector-for-reconciliation)),
and the rule's values from the connector's preset (§6). Each connector keeps its own chart of
accounts: the rule adapts to it, and asks only that the payment's transactions be findable and its
funds told from its fees. Where the mappings stand, and what is asked of Connectivity, is in §10.

## 9. Upstream asks

| Ask | Why | Size |
|---|---|---|
| **L2** ([EN-2327](https://formance-team.atlassian.net/browse/EN-2327)): drop the per-account INFO line `scanAccount complete` on list paths. **Done** in formancehq/ledger#2128 (`199bee364`): logged at TRACE | A listing of 1M accounts wrote 1M log lines | XS |
| **L5** ([EN-2331](https://formance-team.atlassian.net/browse/EN-2331)): a tested contract that **a purged EPHEMERAL account's transactions stay reachable through indexed transaction metadata and `reference`**. **Closed** with formancehq/ledger#2058 (`38c6eef55`) without such a test; the paths behave correctly (probed on `7dd615dba`), so **recon pins the contract itself**: EN-2318 for the flow, EN-2319 for the rewind's transactions. `v3.0.0-beta.7` reverts #2058 (`23ea97c7f`): the metadata and `reference` paths do not change, but address filters miss a purged hold again, as they did before #2058 (§2.2; design doc §8, F-d). From `v3.0.0-rc.4` on (formancehq/ledger#2358, EN-3009), an exact address finds a purged hold's transactions again; a prefix still does not | The flow leg finds lettered items through indexed transaction metadata, and investigations use `reference`. Nothing in this design reads by address. Not blocking | S |
| **L6** ([EN-2328](https://formance-team.atlassian.net/browse/EN-2328)): `ListLogs` throughput. On the same 1M transactions it is 5–9× slower than `ListTransactions` (13.8k/s against 94.5k/s on one stream). At `7dd615dba` the gap holds (×5.4 on 8 ranges, ×9 on one stream), except in one session of the node where the same reads ran 4 to 9 times faster; that variance is part of the ask (design doc §7.13) | No longer on recon's path in V1: the cut and the rewind read the transactions (§5) and there is no metadata watch (decision 25), so a run reads no logs. The gap still deserves an explanation for the ledger's other log readers, and for a watch after V1 | S–M |
| **L8** ([EN-2326](https://formance-team.atlassian.net/browse/EN-2326)): **immutable transaction labels**. Key/value pairs set when a transaction is created, never changed by `SavedMetadata` or `DeletedMetadata`. They are declared and typed like metadata, indexed as **add-only** (like `reference` or `timestamp`, with no old-value history to resolve at a pin), and filterable with equality, `EXISTS` and prefix on `ListTransactions`. Because they never change, they can also be filterable on `ListLogs`. | Removes caveat 1 of §5 by construction instead of by convention: a filtered re-read of a past window becomes as reproducible as the logs. V1 does not monitor the write-once convention (decision 25), so L8 is the condition to bring that guarantee back. Cheaper to index than mutable metadata. Gives the payment key an immutable, auditable home. `reference` comes close (immutable, indexed) but is single-valued, unique and exact-match only, so it cannot drive a window filter | M |
| **L9** ([EN-2356](https://formance-team.atlassian.net/browse/EN-2356), epic EN-1336, Ledger v3.1): make a read's cost independent of the order of an `And`'s terms. Led by a dense id range, the `And` seeks its membership once per row, and seeking an `Or` seeks every term (`internal/query/compile.go:299-346`, `internal/storage/readstore/combinator_or.go:69-85` at `7dd615dba`) | The product `Or` of three keys read 2.7 to 3.4 times slower id range first (design doc §7.11). Recon writes the membership first, so not blocking; other clients pay it unknowingly | S |
| **L10** ([EN-2369](https://formance-team.atlassian.net/browse/EN-2369), epic EN-1336, Ledger v3.1): a `ListLogs` filter on the logs a metadata watch needs, the `SavedMetadata` and `DeletedMetadata` that target a transaction. Today `QueryFilter` allows only `ledger`, `log_id` and the log date, with `And`, `Or` and `Not`, on `QUERY_TARGET_LOGS` (`misc/proto/common.proto` at `7dd615dba`) | No longer needed by recon in V1, which runs no metadata watch and reads no logs (decision 25). Unfiltered, the watch read every log of the ledger to find a few: 4.1M logs in 134–158 s for a 1M-payment product ledger, about 95 % of a run (design doc §7.15). L10 would make a watch cheap if one came back before L8 | M |
| **L7** ([EN-2329](https://formance-team.atlassian.net/browse/EN-2329)): return the snapshot horizon on `AggregateVolumes` and `ListAccounts`: the last transaction id the read reflects, per ledger | Lets the rewind read `(T, horizon]` instead of `(T, head_tx]`: the listing reflects nothing after its horizon, so those transactions need no undoing; it could be done alongside EN-1480, which plans a `log_sequence` | S |

Only these are asked, because only these serve this design. L2 is done and L5 is closed; L6 and
L10 are off V1's path, which reads no logs.

**Findings passed on for information, not asked.** Reconciliation takes no query checkpoint in an
evaluation, so it does not ask for any of the following. The measurements stay in the design doc
([§8](../technical/transaction-level-reconciliation.md#8-ledger-findings-and-asks), F-b, F-g, F-h)
for the Ledger team to weigh against its own users:

- **Checkpoint reads were about ×20 slower than live reads**: each open replayed the WAL the
  checkpoint had inherited. Filed at the Ledger team's request as
  [EN-2336](https://formance-team.atlassian.net/browse/EN-2336) (ex-L1), fixed by
  formancehq/ledger#2165, which flushes the live store before the snapshot.
- **No consistent export**, meaning no single-snapshot multi-page listing, and **checkpoints have
  no owner and no TTL**. These served options A and B only.

## 10. Decisions taken and what remains open

| # | Question | Decision |
|---|---|---|
| 1 | The shared key | The **PSP payment reference**, carried by the transactions on both ledgers. Authorization/capture, where both sides share the authorization number, is the special case (§2.1, §6). |
| 2 | The state vocabulary | **None on the PSP side by default**: the events are read from the postings on the declared accounts (decision 27). A `state` block stays an optional override, `formance.com/accounting.transition` by default. The product side declares its `final` set only, since no class reads a product `pending` or `failed` state (§6). |
| 3 | Grace and ageing | `grace` is per side: `product.grace` 1 day and `psp.grace` 7 days by default (decisions 16, 20). Both graces are rule parameters, to calibrate (§6). The age buckets 0–1, 2–7, 8–30 and > 30 days are a constant of the engine, not a rule parameter (owner, 2026-10-01). |
| 4 | Results storage | The **backup object storage** by default, or a dedicated destination (decision 33), under a recon prefix outside `backups/`, kept **90 days** by default. The retention is a deployment setting (`--lettering-retention`), not a rule parameter, and one storage lifecycle rule on `{bucketID}/reconciliation/`, required at installation, deletes the files; recon deletes none. A longer legal retention raises both. No longer-kept monthly anchors (§7). |
| 5 | Scope | Transaction-level reconciliation is **in the reconciliation project's scope**. The PRD is amended accordingly. |
| 6 | Tolerance per payment (fees, FX) | **None.** The comparison is exact, and any difference is a break. A fee the PSP keeps is not a difference: it is counted through `fees` (decision 27, §6). |
| 7 | Refunds and chargebacks | **On the payment's row, signed**, on both sides, when the PSP links them to the payment (`adjusts` or its key) and the product books them with its reference (decision 27). A refund under a reference of its own, with no link, stays its own 1-to-1 pair (§6). |
| 8 | Schedule, period and alert | A **daily schedule** by default and the existing `periodType`; no accounting-period model. The alert carries structured evidence (the period's days with their verdict, counts, net, gross and link, the latest one as headline, and the latest day's statement, books and funds book as JSON), no list of breaks and no rendered text; the detail sits in the backup storage (§6, §7). |
| 9 | First run | A first run **compares one day**, `(T_prev, T]`, like every run. Its starting stock and funds-account volumes are rewound to `T_prev`, one day further than the daily rewind, and the **backfill only seeds its open items**: a flow read from `backfillFrom` (default: cut-off − the longer `grace` − 1 day) up to `T_prev`, whose join gives the references still open at `T_prev`, and whose transactions count in none of the day's figures. The first statement says "open items seeded since …"; a hold opened before `backfillFrom` has a null `openedAt` and an age counted from it, a lower bound, on both ledgers (§6, §7). |
| 10 | Read path of the flow | **`ListTransactions` filtered on the key's presence** (product side: `payment_ref` or `business_ref`), membership before the id range, over parallel id ranges: O(payments). The logs stay the immutable record; a run reads none of them (§5, decision 25). |
| 11 | Hold signs | Each side declares **`holds: [{prefix, openSign}]`**, since the sign cannot be inferred. `wrong_sign` is the sign opposite `openSign`, and continuity runs per prefix (§5, §6). |
| 12 | The cut's indexes | The **`inserted_at` index is mandatory** on both ledgers, and bisection is dropped. The cut is one transaction id `T` per ledger: there is no log-id cut, so no log-date index. An index missing at run time is an engine error (§5). |
| 13 | Concurrent readers | K is an **operator setting** (`--lettering-read-ranges`, default 8, capped by `--lettering-max-concurrent-reads`, default 16), absent from the rule and the API (§7). |
| 14 | Replaying an old day, or catching up from one | A replay is the **daily algorithm as of that day**: the live listing rewound from head, newest first, with no stored stock or anchor (26 min a year later at 1M transactions a day, extrapolated from 20M measured). Once the previous day's run has expired, or expires within a day, the replay is a first run and its carried items are seeded (decision 9). A **catch-up from day X**, an API action, writes a normal run for every day from X to its last day `to`, yesterday by default: **one backward pass**, a single rewind down to the cut before X (to X's own cut when X chains on day X−1's current run) that records each day's open book and funds accounts, then **the days forward**, each chained on the one before. It resumes nothing, stops on an `incomplete` day, raises no alert for a closed period and has no depth limit: about 40 min for 90 days and 2.5 h for a year at 1M transactions a day, estimated (§7 item 7). **A replay is requested as a catch-up of one day** (`to` = X): there is no separate replay action. A catch-up that stops before the latest day that has a current run, a replay of an earlier day included, writes **verification runs**, which never become current. |
| 15 | Result files | For the customer first: gzipped NDJSON under `rule=/day=/run=`, a stable `breakId`, drifts carried to the next run, byte-identical files for a given cut ([results reference](../technical/transaction-level-results.md)). |
| 16 | Application before the PSP's final state | A **legitimate booking choice**, not a break: `applied_before_final` stays pending within `psp.grace`, unknown references included, then becomes `orphan_application` (P1). Missing references are looked up by key, and the alert opens on a break, never on the net alone (§6). |
| 17 | The PSP payment's amount | The **signed net inflow into `psp.funds` ∪ `psp.fees`** over the payment's transactions (decision 27), not the net on the hold, which a final event with no `pending` before it moves by 0, and never an account balance (§6). |
| 18 | Cases across days | A PSP `failed` never applied is `failed` (ok), and window references with a `failed` event that are not carried are looked up on both ledgers every run, so `reversed_after_application` is caught. The rest (a `businessId` per `holds` entry, `psp.merchantRef`, the previous stock read from storage) is in §5 and §6. |
| 19 | Simplifications | Flow rows carry no `firstSide`: which side came first follows from `firstSeen` and the row's `psp` and `product` events. A first run's seed does no product-side lookup: its product side starts `psp.grace` before `backfillFrom` (§6, §7). |
| 20 | Default `product.grace` and deferred application | `product.grace` defaults to **1 day**; a business that applies later or by hand raises it. A payment-to-apply hold is an option outside the V1 rule contract ([design doc](../technical/transaction-level-reconciliation.md#when-application-is-deferred-or-manual-a-payment-to-apply-hold)). |
| 21 | Result files and statement | Every check in the statement ties two independent computations, and a flow class reads net amounts (an application undone counts as none). The manifest carries aggregates only: the statement's figures render from it alone, and lists of items (breaks, pending items, resolved breaks) come from the files, through the API. The rest is as the [results reference](../technical/transaction-level-results.md), the source of truth for the format, specifies. Deliberately left out: a triage in the manifest and its `topK` parameter, a write-off state, a flat transactions file, a separate alert threshold, a break's `previousClass` (the previous run's row with the same `breakId` has it), an `offsetting` flag next to `flowGross`, and a `stuck` stock class with its `maxAge` (`stale_holds` covers holds held too long). |
| 22 | Window source of the stock rewind | The rewind reads the **unfiltered transactions `(T, head_tx]`** (`(T_prev, head_tx]` on a first run), newest first, not the logs, and so do replays and catch-ups. With no metadata watch (decision 25) and the cut resolved on `inserted_at` (decision 12), a run reads no logs (§5, §7). |
| 23 | The funds book | A booking convention (§8, rule 10), with the keys of the perimeter's other movements in `psp.movementKeys`. **A residual of its book is a P1 break**, `unkeyed_payment_movement` on the leg `book`, not an `incomplete` run, so that one keyless final cannot hide the rest of the day ([results reference §5](../technical/transaction-level-results.md#5-the-statement)). |
| 24 | Bounded date filters in the cut | `T` is resolved with an upper-bounded filter on `inserted_at`, widened while empty, because the ledger materializes a date range before paging it (§5). |
| 25 | The metadata watch | **No metadata watch in V1, deferred until L8** ([EN-2326](https://formance-team.atlassian.net/browse/EN-2326), §9). Reading every log since the previous run for changes to a transaction's key, state, business-id or merchant-reference field was about 95 % of a run: 134–158 s for 4.1M logs at 1M payments a day, against 15–25 s for all the other steps. A change on a transaction of a day already read moves no balance, and that transaction is in no later window; a change before the run, on a transaction of its window, is read at its latest value. Lost: the monitoring of the write-once convention (§8 rule 3), the `key_metadata_mutated` warning, and the watch behind condition 4 of a byte-identical replay (§5 caveat 1). The incremental watch in slices goes with it ([design doc §3](../technical/transaction-level-reconciliation.md#the-cut-from-a-business-time-to-id-ranges)). |
| 26 | A run that fails every day | Some `incomplete` causes repeat on every run while each window grows, until they are fixed. `incomplete.detail` names the first 20 items at fault, and the engine-error alert says whether the next run retries (`missing_index`, `short_range`) or an operator must act. When the fix cannot enter the window, the operator **restarts the rule**: its next run is a first run (decision 9), with its stock and funds book rewound and its open items seeded from `backfillFrom`, which defaults to the earlier of the first-run default and the oldest `firstSeen` of the last complete run's carried items, so nothing stored is trusted and the open items are found again (results doc §2). The restart takes an optional `backfillFrom`, rejected when it is later than the next run's cut. When the carried file failed its signed check (`stored_file_mismatch`), the default cannot be computed from it, so a restart without `backfillFrom` is refused; a mismatch on the stock or breaks file alone keeps the default. No re-seed run type, no `diagnostic.json`, no `incomplete.kind`. |
| 27 | Fees, refunds and chargebacks, for every connector | **The PSP side declares account roles, and the amounts are read from the postings** (2026-11-24, after the design partner's feedback of 2026-11-17 and a review of seven connector mappings). `psp.funds` and `psp.fees` (address patterns) form the perimeter; a payment's PSP amount is the signed net inflow into it over the payment's transactions, linked through `psp.adjusts` (`formance.com/accounting.adjusts-reference` by default) or the payment's key; the events are inferred from the postings, with `state` as an optional override; PSP holds become recommended; the product side counts signed hold movements, oriented by each hold kind's `settles` (`in` or `out`), and books a refund or a chargeback with the payment's reference; one class is added, `unapplied_reversal`; late reversals are looked up by key and by `adjusts`. The values ship as a **preset per connector**. Each connector keeps its own accounts and vocabulary, with no normalisation; what it must give is G1–G4 of the [connector checklist](../technical/transaction-level-reconciliation.md#mapping-a-connector-for-reconciliation). Replaces decisions 2, 6, 7, 17 and 23 where they differ (§6, §8). Size M, [EN-3402](https://formance-team.atlassian.net/browse/EN-3402); the asks to Connectivity are [EN-3403](https://formance-team.atlassian.net/browse/EN-3403). The reasoning and the review of the mappings are in the [draft](../drafts/lettering-fees-reversals-and-results.md) §1. |
| 28 | Annotating and accepting a break | **Annotations by `breakId` in the control state, never in the files** (owner, 2026-11-24, after the review of the result files). Assign, comment, explain, accept with a reason. An accepted break stays a break in the files but leaves the alert's trigger while its amount is unchanged; a changed amount lapses the acceptance. A P1 acceptance takes two people when P8 (EN-2852) is enabled. In V1: it brings back the per-break acceptance removed on 2026-10-02 (feature inventory D9), now that its store is designed (the ControlState port, EN-1932). Size M, [EN-3404](https://formance-team.atlassian.net/browse/EN-3404) (§6). |
| 29 | Telling automations about a run | **Counts on the existing alert events, once per run** (owner, 2026-11-24). No event per break: a daily run produces its breaks at once, so per-break events gain no time, cost a control-ledger write and a POST each (thousands on a day a mapping breaks) and would need their own rules for acceptance. No list of `breakId` either: the consumer calls the breaks API for details anyway, and the event's size stays fixed. Size S, [EN-3405](https://formance-team.atlassian.net/browse/EN-3405) (§6). |
| 30 | "Where does this payment or invoice stand?" | **A live join of one reference, in V1** (owner, 2026-11-24). Both ledgers read by indexed equality up to head, through the run's lookup code; the official row of the latest current run shown next to it. Not a per-run index file, which needs up to 90 file reads and stops at the retention; not the open items only, which says nothing of a lettered payment. Size S–M, [EN-3406](https://formance-team.atlassian.net/browse/EN-3406) (§6). |
| 31 | Open items between two runs | **A provisional preview of the day so far, in V1** (owner, 2026-11-24): the flow since the latest cut, joined with the carried items, cached five minutes, no record and no alert. Intraday runs rejected: each would be a signed record. Size M, [EN-3407](https://formance-team.atlassian.net/browse/EN-3407) (§6). |
| 32 | Output format | **Gzipped NDJSON only in V1** (owner, 2026-11-24). Parquet beside it, if a customer needs it, after V1: a second format doubles the files kept byte-identical (decision 15), and DuckDB, a warehouse or a script read the NDJSON already. |
| 33 | Where the files go | **The backup destination by default, or a dedicated destination per deployment, in V1** (owner, 2026-11-24): decouples recon from the ledger's backup operations and lets a customer receive the files in their own bucket. A deployment setting, not a rule parameter. Size S, [EN-3408](https://formance-team.atlassian.net/browse/EN-3408) (§7 item 3). |

**Open, to review with the Connectivity team (no decision):** decision 23 assumes that the `funds`
accounts are credited only by payment finals and their adjustments. `formancepayments` also credits it from pending
outflows, payouts, transfers, outflow compensations, reversed refunds, refunded payouts, refunded
transfers and their reversals (`OUTFLOW_PENDING`, `PAYOUT_SUCCEEDED`, `TRANSFER_SUCCEEDED`,
`OUTFLOW_COMPENSATE`, `PAYIN_REFUND_REVERSED`, `PAYOUT_REFUNDED`, `TRANSFER_REFUNDED` and
`TRANSFER_REFUND_REVERSED`). These carry the payment key, so the book closes on
them, but they are `unclassified` every day. Its conversions and order fills post on the account
under ids of their own, which only `psp.movementKeys` would bring into the book. The facts, the
options and what they mean for the debit book are in the [design doc
§2](../technical/transaction-level-reconciliation.md#mapping-a-connector-for-reconciliation).

**Open, for the owner (no decision): the `formancepayments` hold listing on `v3.0.0-beta.7`.** The
profile writes three account metadata keys on every pending hold, and beta.7 keeps them when the
hold is lettered (§2.2). Its prefix listing then returns every hold ever booked, each lettered one
with no volume. The rewind stays exact: a hold listed with no volume has a balance of zero, and its
first touch after `T` overrides it. The cost is the listing's: at the 48k accounts/s measured on a
cold cache ([design doc
§7.10](../technical/transaction-level-reconciliation.md#710-daily-stock-list-and-rewind-or-forward-from-the-stored-stock)),
each million lettered holds adds about 21 s to the PSP side of every run, which grows with the
ledger's history (an extrapolation, not measured). The product holds of the recommended booking
carry no account metadata, so they are not affected. Three ways out, none chosen: the connector
mapping stops writing account metadata on holds, or deletes it in the same request as the
transaction that letters the hold; or the purge returns with EN-2036, now planned for Ledger v3.1.
A fourth one comes with ledger `main` @ `30a8654e9` (formancehq/ledger#2710, EN-3436, 2026-12-07,
not in `v3.0.0-rc.5`): `has asset` now lists the accounts that **hold** a volume cell of the asset,
in any color, where it listed every account that ever held one. An EPHEMERAL hold stops matching
once its cells are purged, so the prefix `and` an `or` of `has asset` terms, one per asset of the
rule, lists only the holds still open, account metadata or not. It needs no connector change. The rewind stays exact on
any build: on an older one the filter only lets lettered holds through, which the listing already
tolerates. Two things are not settled: its cost (the `and` of the prefix and the asset index is not
measured), and the `account-asset` index it requires (one more mandatory index, `INDEX_BUILDING`
while a replica rebuilds it after the upgrade). Not chosen either.

**Decided (decision 27): fees, refunds and chargebacks.** The design partner's feedback
(2026-11-17) says they match exactly, "but sometimes we need to accumulate some fees
together/partial refunds/other edge cases", and that they cannot pass ids for PSP-initiated
movements such as chargebacks. Under decisions 7 and 17 as first written, every payment with a fee
was `over_applied`: all seven mappings reviewed book the payment net on the merchant's balance and
the fee apart, and Adyen drains the Payable account into settlement batches under the payment's
key. The two extensions first listed here (`psp.feeAccounts`, size S, and a `refunded` state set,
size S–M) are replaced by one method that needs no event vocabulary. Fees charged **in bulk** (per
settlement batch or per month) carry no payment reference, so they stay outside lettering: the
funds book checks that each such movement is keyed, and a `balance_equation` between the PSP's fee
account and the product's checks the amount, with a tolerance if needed. Tolerance-based or
many-to-many matching is not considered (decision 6, and it would break the byte-identical result
files of decision 15).

**Open, with the Connectivity team: what the mappings must still give for decision 27.** Where the
mappings stand against G1–G4 (at the SHAs of the header):

| Mapping | Payment key (G1) | Adjustments linked (G2) | Funds and fees apart (G3) | Other movements keyed (G4) |
|---|---|---|---|---|
| Stripe, `connectivity` | the charge `ch_…`, no index declared; the product usually knows the PaymentIntent | ✗ | ✓, but a dispute's fee looks dropped (`Amount` booked, not `Net`; to confirm) | ✓ |
| `stripecore` | ✓ `stripe-charge-id`, indexed | ✗ refunds and disputes go through `GENERIC_BALANCE_*` without the charge | ✓ | ✓ |
| `adyenpayments` | ✓ `psp-reference`, indexed | ✓ own key, to confirm on a real report | ✓ | ✓ `batch-number` |
| `formancepayments` | ✓ `payment-id` | ✓ own key | ✗ the fees account is declared, not posted | open (below) |
| `paypal` | ✓ | ✓ `adjusts-reference` | ✓ | ✓ |
| `braintree`, `worldpayexpress` | ✓ | ✓ | fees not observable on their surface | ✓ / n/a |

Asked in #product-reconciliation (2026-11-24), no answer yet on the specifics: a link from Stripe
refunds and disputes to their charge (and per-payment holds in `stripecore`), the original PSP
reference on Adyen chargeback rows, the PaymentIntent id on Stripe charges, and posted fees in
`formancepayments`. The Connectivity team's position (2026-11-24): no normalisation, each provider
keeps its own accounts, the metadata of the observed object goes on every transaction that
contributes to its balance, and per-payment ephemeral accounts keyed by the transaction's
identifier carry the intermediate state. Decision 27 follows it: presets instead of a shared
vocabulary, PSP holds recommended, amounts from the payment's transactions and balances left to
balance reconciliation.

**Open, for the owner (no decision): what Fragment's 1:1 reconciliation does that this design does
not.** Read on 2026-11-24 from [reconcile-payments](https://fragment.dev/docs/reconcile-payments),
[sync-payments](https://fragment.dev/docs/sync-payments.md) and
[query-data](https://fragment.dev/docs/query-data.md); the groups and balances pages were not read.

- **How it works.** External transactions (bank, PSP) are synced into Fragment as `Tx` objects of a
  *Link*: pulled for the native Links (Stripe, Increase, Unit), pushed with `syncCustomTxs`
  otherwise, settled transactions only, amount and date immutable. Reconciliation happens **at
  write time**: `reconcileTx` replaces `addLedgerEntry`, and the line on a linked account names the
  `Tx` it reconciles, 1:1. The entry takes the `Tx`'s `posted` date and its `externalId` as
  idempotency key, and a reconciled `Tx` cannot be deleted. The docs do not say that the amounts
  must be equal. `unreconciledTxs` lists the synced transactions with no entry, at any time. A
  *clearing account* (schema flag) is `pending` while non-zero and `cleared` at zero, like our
  holds. A `reconciliationReport` counts pending clearing accounts and unreconciled transactions per
  age bucket (hourly, daily or monthly, 1 to 7 intervals). Stripe fees: each balance transaction
  becomes two `Tx`, `_gross` and `_fee`, reconciled in one entry.
- **What it lacks, against this design.** No pending lifecycle (settled only), no business object
  on the other side, no cut-off or period, counts but no amounts, no statement or continuity
  identity, no break classes and no alerting; its unreconciled lists and counts are eventually
  consistent.
- **What it has that this design does not**, and what we could take:
  1. **Per-payment fees, gross and fee reconciled together.** Taken, in V1, as decision 27, for
     every connector rather than Stripe alone.
  2. **Open items visible between two runs.** This design only answers once a day. Two ways, none
     chosen: an intraday run (the cut on `inserted_at` does not depend on the cadence, but the
     rewind's cost per run has to be measured at that cadence), or a live, unsigned API listing of
     the references seen since the last cut with no counterpart, with no statement and no alert.
  3. **Preventing an unmatched application at write time** is the ledger's job, not
     reconciliation's: a Numscript or product-side guard that applies only a payment the PSP
     finalised. The booking guide (EN-2335) can recommend it; `orphan_application` stays the
     detective check.

  Not taken: configurable age buckets. Ours stay a constant of the engine (decision 3), and the
  DuckDB queries regroup `ageDays` as a reader wants.

**Nothing blocks the tickets.** An accounting-period model (fiscal calendars) can come later as a
new `periodType` without changing this design.

## 11. Consequences

- **Recon gains object storage** (the backup destination, under its own prefix) as its first durable
  dependency outside the ledger. It stays stateless in process. The artifacts are outputs, plus the
  previous run's carried items and ageing. A day can be recomputed from the ledgers' transactions,
  but beyond the retention its carried items come from a seed, which misses an item open for longer
  than the seed window unless the replay is given an earlier `backfillFrom` (§7 item 7).
- **Installing recon includes a lifecycle rule on the storage.** Recon deletes no file: the
  operator sets one lifecycle rule on `{bucketID}/reconciliation/` for each product ledger's
  destination, with the age of `--lettering-retention` (§7 item 4). Without it the files are never
  deleted.
- **The result store is built for lettering first.** Its first other consumer would be
  `stale_holds`, which should keep its flagged holds as an artifact instead of only a query to re-run
  ([stale-holds.md
  §9](../technical/stale-holds.md#9-revisit-after-adr-005--keep-the-flagged-holds-as-a-result-artifact-),
  [EN-2324](https://formance-team.atlassian.net/browse/EN-2324)). EN-2324 generalises it when it
  starts; the parts it would reuse are the layout, the manifest, the hash in the capture and the
  lifecycle rule on the whole prefix.
- **ADR-003 stands.** Evaluations never take query checkpoints; one is used only as a test oracle
  (R10).
- **A new template kind, with its own async execution path**; a job that stops is started again
  from the beginning. A catch-up (§7 item 7) is one job over many days: the days it wrote stay
  complete runs when it stops, and a new catch-up starts from the interrupted day. The scheduler's
  10 s drain grace does not apply to them ([scheduler.md](../technical/scheduler.md)).
- **Recon starts reading `ListTransactions` in bulk.**
  - From the transactions, it reads every one that moves a balance: created transactions and revert
    transactions, which carry their own id. The flow reads them filtered, in id order
    (`reverse = true`, since the API lists newest first); the rewind and the replays read them
    unfiltered, newest first.
  - Recon reads no logs: the cut is resolved on `inserted_at` (§5), and V1 has no metadata watch
    (decision 25).
