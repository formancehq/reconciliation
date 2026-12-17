# Reconciliation — PRD

| Field          | Value                                  |
| -------------- | -------------------------------------- |
| Owner          | Arnaud                                 |
| Status         | Draft v0.5                             |
| Last updated   | 2026-12-02 (name, events, scheduler)   |
| Code module    | `reconciliation` (unchanged)           |
| Product name   | **Reconciliation** (decided 2026-10-21; *Ledger Clarity* was the working title) |
| Tier           | EE (V1) + EE+ "Finance Ops" pack (V2+) |
| Sub-pages      | [Decision index](./adr-index.md) · [ADR-001](./adr-001-cel-kernel.md) *(superseded)* · [ADR-002](../archive/adr-002-pit-consistency.md) *(archived)* · [ADR-003](./adr-003-checkpoint-anchor-and-crosscheck.md) · [ADR-004](./adr-004-multi-source-comparisons.md) · [ADR-005](./adr-005-transaction-level-reconciliation.md) *(proposed)* · [ADR-006](./adr-006-templates-without-cel.md) |

---

## 1. TL;DR

**Reconciliation** is Formance's continuous-controls product for ledger state. It observes financial invariants you define (drift, balance thresholds, account-set equality), produces **evidence** whenever an invariant breaks, raises a stable **alert** with a full transition history, and supports a documented **resolution** — either by **booking a corrective transaction** or by **formally accepting the discrepancy** with note, author, evidence, and audit trail.

The template engine that powers it (see [ADR-006](./adr-006-templates-without-cel.md)) is implementation detail. **Customers buy clarity over their ledger, not a rule engine.**

The product narrative is a five-stage business lifecycle:

> **Observe → Detect → Alert → Evidence → Resolve or Accept**

---

## 2. Context & opportunity

### Signal

Three clients have independently asked for the same shape — *"alert me when X happens to my ledger state."* All three accepted **headless delivery** (email / webhook), no UI required. The asks cluster into three primitives: sum-of-subsets equality, threshold guards, inactivity detectors.

### What ships today

*As written (2026-06-17), this described the pre-revamp module. That surface was removed in
`299b7a7d` — legacy `/policies`, the cash-pool comparison and `ledger_vs_pool_drift` — and the module
was rebuilt on the named-source model over Ledger V3. The gap analysis below is what drove that
rebuild, so it is kept as written; see [templates.md](../technical/templates.md) for what the
catalogue is now.*

Reconciliation v1 (`internal/api/service/reconciliation.go:43`, since removed) compares **one dynamic set of ledger accounts** (resolved at run-time from a metadata query) against **one dynamic payments pool** (membership resolved at run-time from the Payments module), on the same asset basis, on demand, synchronously, with no notification surface. The dynamic-set primitive already lives on both sides — it's hardcoded into a fixed *(ledger query, payments pool)* pair.

### What's actually missing

- **Symmetry of sources.** The two sides are hardcoded as "ledger query" and "payments pool" — no way to compose N sides, swap in a different source kind.
- **Operators beyond `drift == 0`.** Equality is the only predicate.
- **Time, repetition, delivery.** No scheduler, no alert lifecycle, no notification surface.
- **Resolution.** No way to mark "fixed by booking" or "accepted by business" — every break is just a recomputed comparison.

### Strategic vector

Generalizing source + predicate also opens a second product line: **continuous reconciliation against external corporate GLs** (NetSuite / Sage / Xero / SAP) — a high-WTP enterprise use case for any company using Formance as their financial backbone. Ledger v3 opens cross-ledger queries; the same engine extends to multi-ledger invariants (consolidated balance sheets, intercompany) with no shape changes.

### Transaction-level reconciliation — in scope (amended 2026-09-24)

*Until 2026-09-24 this section handed transaction-level reconciliation to a sibling project, and the
module asserted only aggregate correctness. The owner has since placed it **in this project's scope**
([ADR-005](./adr-005-transaction-level-reconciliation.md)).*

The shape is **lettering reconciliation**, per PSP payment reference, between the PSP ledger that
Connectivity feeds and the product ledger that pilots the business. It has two legs:

- **flow**: every payment the PSP finalised is applied by the product for the same amount, and every
  application points at a real payment;
- **stock**: the holds still open at the cut-off, aged.

It runs daily at a business cut-off. It reads the ledgers' transactions only, no logs, and takes no
query checkpoint. The complete break list is kept 90 days in the backup object storage. The rule
runs daily on the existing `periodType` (daily, weekly or monthly). Its alert carries the aggregate
comparison and points at each day's detail. The comparison is exact, with no tolerance, and refunds
and chargebacks are their own 1-to-1 pairs.

External statements reach the module *as a ledger*, through Connectivity. There is no separate
statement-file matching path.

Not in the first iteration, and not yet decided: fuzzy or tolerance-based matching of references,
match suggestions, and an unmatched-item workflow beyond the alert lifecycle.

---

## 3. Product framing

> Reconciliation is a **business process** product, not a generic rules engine. Customers don't pay for an expression language — they pay to know **when their financial state is wrong, why, since when, with what evidence, and how to handle it.**

The product surface centres on the five-stage lifecycle:

| Stage         | What the customer sees                                                                  | What the system does                                                                |
| ------------- | --------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| **Observe**   | A library of pre-built controls (templates) over their ledger state                     | Rule definitions, scheduled or on-demand                                            |
| **Detect**    | A break is identified at a known point in time                                          | Evaluator runs predicate; failure becomes a fingerprinted candidate alert            |
| **Alert**     | A stable, ack-able, severity-tagged record per (rule, fingerprint) they can operate against | Open / acknowledged / resolved lifecycle, in place; full append-only history per alert |
| **Evidence**  | The exact numbers and accounts that made the rule fail, frozen at break time            | Durable evidence on the alert and in the capture, from live reads (ADR-003)          |
| **Resolve or Accept** | Either *booked a correction* or *formally accepted the discrepancy*               | Two resolution paths, both audit-trailed                                            |

The engine internals (rules, expressions, kernel) exist to serve this lifecycle, not the other way around.

---

## 4. Goals / Non-goals

### Goals (V1 GA)

- Three template types: `source_parity`, `ledger_invariant`, `account_threshold`.
- Cron + on-demand evaluation.
- **Alert lifecycle including resolution** — auto-resolve on passing evaluation, manual *fixed by booking* (optional transaction refs), manual *accepted by business* (required note + author + evidence snapshot + optional expiry). Full append-only event log per alert (one row per evaluation + one per manual transition) — the audit substrate for `/alerts/{id}/events`.
- Event publication on the topic `reconciliation`: `OPENED_ALERT`, `UPDATED_ALERT`, `ACKNOWLEDGED_ALERT`, `RESOLVED_ALERT`, `ACCEPTED_ALERT`, `REOPENED_ALERT`, `SNOOZED_ALERT`, `UNSNOOZED_ALERT`.
- Webhook delivery via the existing Webhooks module + an email digest owned in-module.
- EE gating + usage metering.

### Non-goals (V1)

- **No raw-CEL public API.** Templates are the entire surface. No CEL in v3: raw CEL rules come back after GA only through a new ADR. See [ADR-006](./adr-006-templates-without-cel.md).
- **No vendor-specific integrations** (Jira, Asana, Monday, Linear, ServiceNow, PagerDuty, Slack). We publish clean events; Webhooks delivers; customer workflow handles ownership/routing.
- No UI.
- No cross-ledger queries (Ledger v3 GA).
- No external GL adapters (V2).
- No streaming / CDC ingestion.
- **No automated remediation via the Transaction Plane** — resolution stays human-first.

### Transaction-level reconciliation (amended 2026-09-24)

- **In scope:** exact lettering reconciliation per PSP payment reference, between the PSP ledger and
  the product ledger ([ADR-005](./adr-005-transaction-level-reconciliation.md), ⏳ planned).
- **Not in the first iteration:** fuzzy matching, posting suggestion, and an unmatched-item workflow
  beyond the alert lifecycle.

---

## 5. Users & jobs-to-be-done

| Persona                          | JTBD                                                                                          | Today's workaround                            |
| -------------------------------- | --------------------------------------------------------------------------------------------- | --------------------------------------------- |
| Treasury / Finance Ops           | "Tell me within an hour if my cash held ≠ obligations recorded"                              | Manual daily extract, spreadsheet diff        |
| Compliance / Risk                | "Prove that customer-funds accounts never go negative and never commingle"                   | Periodic audit query, no continuous check     |
| Platform engineer                | "Alert me if any sub-account stops moving — usually means an upstream stall"                 | Custom Prometheus rule on derived metric      |
| Implementation team              | "Ship the deal without building a sidecar alerting service"                                  | Bespoke schedulers per customer               |
| **Finance / Controller (V2+)**   | "Continuously prove that Formance matches the corporate GL — auditor-ready"                  | Manual month-end trial-balance reconciliation |

### Anchor scenarios

- **S1 — Trust account integrity** *(equality, V1)*
- **S2 — Threshold guard** *(threshold, V1)*
- **S3 — Inactivity** *(staleness, V1.1)*
- **S4 — Existing ledger-vs-pool drift** *(preserved as template, V1)*
- **S5 — GL trial-balance reconciliation** *(V2/V3 horizon, validates engine shape)*

---

## 6. Conceptual model

```text
Rule          → Evaluation → (on fail)  Alert     →  Resolution
                                          ↑
                                          └─ append-only AlertEvent log per transition
(definition)    (one run,    (stateful,   (audit-trailed
                always       dedup'd,      closure path)
                persisted)   ack-able)
                                            │
                                            ▼
                                       Event published
                                            │
                                            ▼
                                  Webhooks module / email digest
```

See [docs/technical/architecture.md](../technical/architecture.md) for the implementation view and [docs/technical/workflows.md](../technical/workflows.md) for the lifecycle diagrams.

### 6.1 V1 GA template catalog

*Revised 2026-09-18: the three positional templates this section originally listed —
`source_parity`, `ledger_invariant` and `account_threshold` — were **retired** once
`balance_bounds` gave the last of them a target. Their files no longer exist; every rule they
expressed has an equivalent below. Per-account fan-out went with them, deliberately
([ADR-004 amendment](./adr-004-multi-source-comparisons.md)). §7 below is left as the phasing
record it was written as, and still names them.*

| Template                | Semantic                                                 | Code |
| ----------------------- | -------------------------------------------------------- | ---- |
| `balance_equation`      | `abs(Σ cᵢ · balanceᵢ) ≤ tolerance` — control totals, sub-ledger against GL, multi-leg invariants; absorbs `ledger_invariant` and two-sided parity | ✅ [balance_equation.go](../../internal/templates/balance_equation.go) |
| `balance_bounds`        | `min ≤ balance ≤ max`, per asset, signed and inclusive; declares its asset universe rather than discovering it | ✅ [balance_bounds.go](../../internal/templates/balance_bounds.go) |
| `source_consensus`      | `max(bᵢ) − min(bᵢ) ≤ tolerance` across N sources, presence required | ✅ [source_consensus.go](../../internal/templates/source_consensus.go) |
| `coverage_ratio_bounds` | `minRatio ≤ Σnumerator / Σdenominator ≤ maxRatio`, exact rational arithmetic | ✅ [coverage_ratio_bounds.go](../../internal/templates/coverage_ratio_bounds.go) |
| `exchange_rate_bounds`  | quote/base ratio within bounds, by exact cross-multiplication accounting for both precisions | ✅ [exchange_rate_bounds.go](../../internal/templates/exchange_rate_bounds.go) |
| `account_differences`   | each account of one set is within its limit, checked alone and never netted; one outcome for the set | ✅ [account_differences.go](../../internal/templates/account_differences.go) |
| `stale_holds`           | held funds whose deadline has passed, or is approaching — the one time-based control | ⏳ phase 4 (P7), last version at [`f2456dc4`](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/internal/templates/stale_holds.go) |

All seven use the named-source model, and all but `account_differences` compare aggregates: every source has a stable `id` and one
declared `asset` (or `*` to fan out across assets), and operations refer to sources by ID rather
than positional left/right fields ([ADR-004](./adr-004-multi-source-comparisons.md)).

### 6.2 V1.1 fast-follow catalog

| Template                | Compiles to (internal)                                              |
| ----------------------- | ------------------------------------------------------------------- |
| `account_inactivity`    | `accounts(ledgerSet(q)).all(a, now() - a.lastActivity <= maxIdle)`  |
| `posting_rate`          | `postings(q, "1h").count <= maxPerHour`                             |
| `metadata_invariant`    | `accounts(ledgerSet(q)).all(a, has(a.metadata.kyc_level))`          |
| `cross_account_ratio`   | `accounts(pairs).all(p, p.a.balance >= k * p.b.balance)`            |

See [docs/technical/templates.md](../technical/templates.md) for the live reference (spec shapes, validation rules, what each compiles to).

---

## 7. Phasing

| Phase        | Scope                                                                                                                                                                                                                                          | Why                                                                                                |
| ------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| **V1 beta**  | `source_parity`, `ledger_invariant`, `account_threshold` (aggregate). **On-demand evaluation only.** Persisted evidence. Minimal alert lifecycle (open → resolved + acceptance) with append-only event log. Internal CEL kernel. No scheduler, notifications, fctl, or metering. | Validates rule → evaluation → alert → resolution model with design partners before scheduler/ops complexity lands |
| **V1 GA**    | Cron scheduler · webhook + email digest · full resolution model · fctl · EE gating · usage metering                                                                                                                                            | Production-ready for the three named clients                                                       |
| **V1.1**     | `account_inactivity`, posting-window rules, `metadata_invariant`, `cross_account_ratio` · snooze · flap suppression · richer resolution UX                                                                                                     | Catalog-only & lifecycle polish — no engine change                                                 |
| **V2**       | External GL adapters · cross-ledger on Ledger v3 · richer resolution workflows · raw-CEL design-partner GA                                                                                                                                     | Opens EE+ Finance-Ops product line                                                                 |

**Beta → GA gate:** design-partner sign-off that the lifecycle and evidence shape work, before we commit to the public scheduler/notification surface.

---

## 8. Open questions & risks

See the full v0.5 spec for §16 (open questions) and §17 (risks). Highlights:

- ~~**Product name.**~~ Decided 2026-10-21: **Reconciliation**.
- **Acceptance expiry behaviour.** Alert reopens **in place** (same id, status → OPEN) — the prior acceptance is preserved in the control-ledger log, the item's current `resolution` is cleared. Flapping stays visible via the event timeline.
- ~~**Scheduler host.**~~ Settled: in-process. Several replicas are safe, since one capture lands per tick (RFC 0022); see [scheduler.md](../technical/scheduler.md).
- **Notification fatigue** is the biggest product risk. Mitigation: stable alert per (rule, fingerprint), severity-aware delivery, digest mode default for low/medium.

---

## 9. What's already proven (status as of 2026-06-23)

*Left as the status record it was. Two entries have since been superseded by the Ledger V3
migration — the Postgres storage layer and the three template evaluators — and are marked inline.*

- ✅ Storage layer for `Rule` / `Evaluation` / `Alert` / `AlertEvent` / `Resolution` — Postgres
  migrations in `internal/storage/migrations/migrations.go`, **deleted in `31c5ca60`**; storage is
  now accounts and typed metadata on the control ledger ([ledger-v3-storage.md](../technical/ledger-v3-storage.md))
- ✅ Internal CEL kernel — **removed** by [ADR-006](./adr-006-templates-without-cel.md); templates evaluate in Go, and [internal/engine/](../../internal/engine/) keeps only resolvers and limits
- ✅ Three V1 GA template evaluators — `source_parity`, `ledger_invariant`, `account_threshold` — on a shared `Source` primitive ([internal/templates/](../../internal/templates/)). **All three since retired**; see §6.1 for the six that ship.
- ✅ Service layer — rule / evaluation / alert orchestration + resolution paths + append-only event log
- ✅ API endpoints + OpenAPI
- ✅ End-to-end demo UI (`formancehq/poc-reconciliation-demo`, a separate repo) — replaces the planned dockertest harness
- ✅ Period-scoped alert identity (rule `periodType`: continuous / daily / weekly / monthly) + event publication on alert transitions — **now** through Reconciliation's own relay to the broker, not the Ledger events sink
- ✅ In-process cron scheduler (single-instance MVP — **since** safe on several replicas, see [scheduler.md](../technical/scheduler.md))
- 🚧 Remaining V1 GA additions: email digest, fctl, EE gating, usage metering

---

## Cross-links

- [Architecture overview](../technical/architecture.md)
- [Template catalog reference](../technical/templates.md)
- [Workflows](../technical/workflows.md)
- [API reference](../technical/api.md)
- [ADR-001 — CEL kernel choice](./adr-001-cel-kernel.md) *(superseded by ADR-006)*
- [ADR-006 — Templates evaluate in Go, CEL leaves reconciliation v3](./adr-006-templates-without-cel.md)
- [ADR-002 — PIT consistency model](../archive/adr-002-pit-consistency.md) *(archived, superseded by ADR-003)*
