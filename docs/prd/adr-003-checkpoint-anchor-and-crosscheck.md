# ADR-003 — Live reads + immutable `_recon` capture (query checkpoints removed)

**Status:** Accepted (implemented — see [migration log](../archive/ledger-v3-migration-log.md), "checkpoint alternative" workstream). Supersedes the Tier-1 aligned-checkpoint model of [ADR-002](../archive/adr-002-pit-consistency.md); narrows [ADR-001](./adr-001-cel-kernel.md) §11.
**Linked from:** [ADR-002](../archive/adr-002-pit-consistency.md), [RFC §4.4.2/§4.5](../archive/rfc-ledger-native-storage.md)
**Last updated:** 2026-09-14 (upstream-fact corrections: transaction receipts removed by ledger EN-1952; `min_log_sequence` removed by ledger EN-1946; EN-1480 split with EN-1873)

---

## 1. Decision in one sentence

Reconciliation reads its data ledgers **live** (no query checkpoints) and records each evaluation as an **immutable capture transaction** in the control ledger `_recon`; cross-ledger skew is absorbed by tolerance, and the runtime kernel/template cross-check is removed.

---

## 2. What prompted this

Since the ledger-native migration (ADR-002), an evaluation pinned **one query checkpoint** and read every ledger source at it — a globally consistent cross-ledger cut. In practice this was a poor fit for reconciliation:

- A query checkpoint is **cluster-wide** (`db.Checkpoint()` hard-links the SSTs of the entire bucket store — all ledgers, all accounts), yet a rule reads only 2–3 account sets. It cannot be scoped.
- It is **heavyweight**: two Raft ops per evaluation (create + delete), an async read-index materialization wait (~100–130 ms), SST pinning that blocks cluster compaction, and lifecycle/reaper machinery — paid on **every** evaluation, including continuous ones firing every *T* seconds.
- It was created and **destroyed per evaluation**, so the reproducibility it could offer was never realized.

Using a full cluster freeze to atomically read a handful of accounts is a large cost/benefit mismatch. The owner steered the design toward an **alternative to checkpoints** (no hybrid, no checkpoint fallback).

---

## 3. Consistency & atomicity — what a checkpoint actually bought (verified in the ledger source)

The only thing a checkpoint uniquely provided reconciliation is a **skew-free cross-*read* cut**. "Skew" = the temporal gap between two *separate* read RPCs; it never occurs inside one read. The landscape:

| Rule's account universe | Atomic without a checkpoint? | Mechanism |
|---|---|---|
| 1 ledger, 1 query (any number of accounts) | **Yes, natively** | one `AggregateVolumes` = one `readStore.NewSnapshot()` |
| 1 ledger, sub-sets by **address prefix** | **Yes, one call** | `AggregateVolumes` + `group_by_prefixes` (not yet used) |
| 1 ledger, sub-sets by **metadata** (2 queries) | No | two snapshots → possible skew |
| **Multiple ledgers** | **No — only a checkpoint** | ledgers share one log; only a checkpoint freezes them together |

So skew — hence any need for atomicity — arises **only** for multi-ledger rules and single-ledger multi-metadata-query rules. Everything else is atomic for free. For those two cases we accept **per-source reads + tolerance**: a period close reconciles settled state (stable regardless of read instant); continuous monitoring self-corrects on the next tick and tolerance absorbs the transient. No freshness knob is needed or available: the `min_log_sequence` floor was removed from the public read contract by ledger EN-1946, and a projection-backed read now aligns automatically to the fixed Raft horizon of the main-store snapshot it uses.

---

## 4. Decision A — remove the runtime kernel/template cross-check

The three aggregate templates (`source_parity`, `ledger_invariant`, `account_threshold`) re-ran their per-asset check through the CEL kernel and asserted it matched the direct `big.Int` math. Under any single anchored read both paths read identical state, so the check only re-verified arithmetic equivalence on identical inputs — at 2·N / T·N / N extra reads per evaluation — and it structurally blocked live reads (two live reads of the same expression can diverge under concurrent writes).

Direct math is now authoritative. The rendered CEL stays in `evidence.compiledCEL` (explainability) and `eng.Compile` stays at rule-create (validation). `eng.Evaluate` no longer runs built-in templates — it is reserved for the post-GA raw-CEL power mode (a documented narrowing of ADR-001 §11). The equivalence property moved to a golden test.

---

## 5. Decision B — live reads, no checkpoints

`EvaluateRule` no longer acquires a checkpoint. Ledger sources read live (`checkpointID = 0`, internally consistent per read). Consistency is per-source (§3), skew absorbed by `tolerance`. All checkpoint machinery is removed: create/delete, the readiness wait, the SST-pinning lifecycle, the crash-orphan reaper, and the `checkpointID` anchor across the engine, templates, resolver, and client read helpers.

**Findings closed:** F26 (checkpoint lifecycle/reaper) and F32 (checkpoint read-index race) are now without object.

---

## 6. Decision C — audit-grade capture in `_recon`

Every evaluation records an **immutable capture transaction** on the control ledger — the durable
"what reconciled and when", recorded independently of the alert lifecycle. Its evidence roster
retains every passing and failing outcome so the observed verdict can be reproduced later.

- **Chart**: `capture:rule:{ruleId}:per:{period}` (NORMAL) bucket + `capture:pool:rule:{ruleId}` (NORMAL) mint source; asset `CAPTURE` (precision 0); numscript `capture` mints one `CAPTURE` from the pool into the bucket. `−balance(bucket, CAPTURE)` counts captures for the (rule, period); **one evaluation = one transaction**, so the bucket's transaction log is the period's ordered series of captures.
- **Snapshot**: the observed state rides the **transaction metadata** (`COMMITTED_TRANSACTION`, self-describing: `type, rule_id, template_kind, period, evaluation_id, captured_at, verdict, trigger, evidence`). The transaction is immutable and append-only — the audit record; with a signing key configured it carries reconciliation's Ed25519 signature (EN-1930), verifiable from the public key alone. The address is a bucket; the transaction carries the distinguishing context (`evaluation_id`, `captured_at`, `trigger`). A mixed-verdict capture contains every fingerprint evaluated, independently of which outcomes mutate alerts.
- **Idempotent** per (rule, period, evaluation): a gRPC retransmit dedups; a genuinely new evaluation gets a fresh key.

This **revises the "evaluations non-durable" decision** (RFC §4.4.2): the durable record is the capture transaction (ledger-native, immutable), not a queryable Postgres evaluation table.

---

## 7. What we keep, what we lose

- **Kept**: exactness where it exists for free (single-ledger reads are atomic); tolerance-bounded consistency for continuous/heterogeneous (ADR-002 §5); durable audit — now **stronger** (immutable, append-only capture, Ed25519-signed when a signing key is configured) and covering passes, not just breaks.
- **Lost**: **replay by re-reading a past cut** — the checkpoint was the only thing that offered it, and it discarded it anyway (deleted per eval). The recorded capture (the numbers) is the audit substrate, per ADR-002 §8. **Provable simultaneous atomicity** for multi-ledger rules — replaced by per-source + tolerance.

---

## 8. Future / upstream (documented, not implemented)

- **EN-1480** ([atomic multi-ledger read](https://formance-team.atlassian.net/browse/EN-1480)) — a ledger RPC that aggregates N `(ledger, query)` items against **one** ephemeral snapshot, returning a certifiable cut. Since split in two: EN-1480 delivers the skew-free cut and `log_sequence`; [EN-1873](https://formance-team.atlassian.net/browse/EN-1873) adds the attestation (`audit_sequence`, `audit_hash`, a ledger-signed payload over `{items, results, log_sequence, audit_hash}`). This — not a "scoped checkpoint" — is the right primitive if provable multi-ledger atomicity becomes a hard requirement. Signing over the **item set** is what makes omission of a source detectable; N separately-signed reads at a shared checkpoint attest each leg but never the completeness of the set. It is server-side by construction (a client cannot hold a snapshot across RPCs, nor sign with the ledger key).
- **Transaction-level reconciliation ([ADR-005](./adr-005-transaction-level-reconciliation.md), proposed)** — the one read shape this ADR's reasoning did not cover. A per-key extraction spans about N/1000 `ListAccounts` pages, each its own snapshot, so a live read tears. ADR-005 evaluated reintroducing checkpoints for it and measured them at about ×20 slower than live reads. It **keeps this ADR's decision**: the cut is a transaction id, and a live listing is rewound to it through the transactions written since the cut-off. Checkpoints serve only as a test oracle (R10), which checks the rewind against a frozen listing.
- **`group_by_prefixes`** — make single-ledger, prefix-partitioned parity/invariant atomic in one call.
- **Log-fold projections** — maintain scoped running balances from the event stream (atomic cut without a checkpoint) — deferred: reintroduces durable state, high event volume, and a metadata-scope correctness trap.
- **Capture enhancements** — throttle continuous captures (on-change / heartbeat) if volume bites; store full pass-side observed balances (all outcomes, budget-bounded); attach a ledger-signed read proof (EN-1480).

---

## 9. Consequences

1. `EvaluateRule` acquires no checkpoint; ledger reads are live; the capture is written inside the evaluation.
2. Built-in template evaluation is typed Go over a single anchored read; CEL is authoring-surface + validation + explanation (ADR-001 §11 narrowed).
3. Reconciliation stays stateless in process; its durable state (rules, alerts, captures) lives entirely in `_recon`.
4. Customer language stays honest (ADR-002 §4): atomic-where-free + tolerance-bounded across sources; every evaluation leaves an immutable, append-only audit record, Ed25519-signed with reconciliation's registered key when one is configured (EN-1930).

---

## 10. Relationship to ADR-001 / ADR-002

- **ADR-001** (CEL kernel): unchanged as the authoring model; §11's "CEL is the runtime evaluator for built-ins" is narrowed — built-ins evaluate in typed Go, CEL runs only in the future power mode.
- **ADR-002** (consistency): its **Tier-1 aligned-checkpoint** anchor is **retired** by this ADR. Its Tier-2 (per-source PIT + tolerance) reasoning now applies uniformly to the cases that need a cut (multi-ledger); §7 (checkpoint period type) and the checkpoint lifecycle commitments are obsolete.

## Amendment (2026-12-02)

This record stays as decided. Three facts changed on `spike/control-ledger-layout`:

- **CEL is removed** ([ADR-006](./adr-006-templates-without-cel.md)). `compiledCEL` and `eng.Compile`
  no longer exist, so §4 and §9 item 2 no longer apply. Templates validate their spec in Go.
- **ADR-001 is superseded** by ADR-006. §10's line on ADR-001 is historical.
- **The capture layout changed** (§6). A capture is now a record of kind `capture` on the rule's
  sequence account `eval:rule:{id}`. There is no `capture:` account and no `CAPTURE` asset. The
  control ledger is named by `--ledger-control-v3-name` (default `recon-control`), not `_recon`.
  See [ledger-v3-storage.md](../technical/ledger-v3-storage.md).

The read model (§5) is unchanged: data ledgers are read live, without checkpoints.
