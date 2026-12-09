# Reconciliation documentation

Reconciliation is evolving from a one-shot drift check between Ledger and Payments into a **continuous-controls product for ledger state**. It observes financial invariants you define, produces evidence whenever an invariant breaks, raises a stable, dedup'd alert, and supports a documented resolution — either by booking a corrective transaction or by formally accepting the discrepancy with note, author, and audit trail.

Templates evaluate in typed Go ([ADR-006](./prd/adr-006-templates-without-cel.md)); that is implementation detail. Customers buy *clarity over their ledger*, not a rules engine.

> **State of the work.** This is an in-flight V1. Tasks ✅ and 🚧 mark what's landed, in progress, and planned.
> See the task index at the bottom of this page.

---

## Documentation

### [Product (`prd/`)](./prd/README.md)
The full PRD (v0.5), positioning, scope, phasing, and the architecture decision records that pin down the most expensive technical choices.

### [Technical (`technical/`)](./technical/README.md)
Architecture, the API reference, the lifecycle workflows, the template catalog, and how to run the stack locally.

### [Drafts (`drafts/`)](./drafts/README.md)
V1.1+ feature carve-outs and EE+ "Finance Ops" notes — not committed scope.

### [Archive (`archive/`)](./archive/README.md)
Historical documents, kept for the record and not maintained.

### Documents for the v3 re-implementation
The slices of epic EN-2746 copy these documents as they rewrite the code, as decided in section 7 of the 2026-10-08 review:

- **Kept and updated with their slice:** this page, the PRD and ADR-003, ADR-004 and ADR-006, and in `technical/` the architecture, Ledger v3 storage, API, workflows, templates, alert period model, scheduler and color-of-money documents. The spike that implements RFC 0022 on branch `spike/control-ledger-layout` is described in [control-ledger-layout-spike.md](./technical/control-ledger-layout-spike.md), and its slice-by-slice reuse in [v3-slice-plan.md](./technical/v3-slice-plan.md). The drafts of the v3.0.0 contract and events, and the K/V RFC, which describes the storage port.
- **Back with a later slice:** [audit-chain-v3.md](./technical/audit-chain-v3.md) and [audit-verification.md](./technical/audit-verification.md) with signing and the audit API (P1, P6), [stale-holds.md](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md) with the `stale_holds` template (P7), removed from the spike on 2026-12-04 and kept at `f2456dc4`.
- **Outside this epic:** the lettering documents, which follow ADR-005.
- **Archived:** see [archive](./archive/README.md).

---

## Quick links

| Topic | Link |
|-------|------|
| **PRD v0.5** | [prd/README.md](./prd/README.md) |
| **Decision index** — status and implementation of every ADR | [prd/adr-index.md](./prd/adr-index.md) |
| **API reference** | [technical/api.md](./technical/api.md) |
| **Lifecycle workflows** | [technical/workflows.md](./technical/workflows.md) |
| **Template catalog** | [technical/templates.md](./technical/templates.md) |
| **Architecture overview** | [technical/architecture.md](./technical/architecture.md) |
| **Ledger v3 storage model** | [technical/ledger-v3-storage.md](./technical/ledger-v3-storage.md) |
| **Console** | [`frontend/`](../frontend/) (standalone Next.js app); the earlier demo UI is the separate repo `formancehq/poc-reconciliation-demo` |
| **ADR-001 — CEL kernel choice** *(superseded by ADR-006)* | [prd/adr-001-cel-kernel.md](./prd/adr-001-cel-kernel.md) |
| **ADR-006 — Templates evaluate in Go, no CEL in v3** | [prd/adr-006-templates-without-cel.md](./prd/adr-006-templates-without-cel.md) |
| **ADR-002 — PIT consistency model** *(archived, superseded by ADR-003)* | [archive/adr-002-pit-consistency.md](./archive/adr-002-pit-consistency.md) |
| **ADR-004 — multi-source comparisons** | [prd/adr-004-multi-source-comparisons.md](./prd/adr-004-multi-source-comparisons.md) |
| **ADR-005 — transaction-level (lettering) reconciliation** *(proposed)* | [prd/adr-005-transaction-level-reconciliation.md](./prd/adr-005-transaction-level-reconciliation.md) · design, measurements and evidence in [technical/transaction-level-reconciliation.md](./technical/transaction-level-reconciliation.md) · result files and how to read them in [technical/transaction-level-results.md](./technical/transaction-level-results.md) · internal checks and queries in [technical/lettering-duckdb.md](./technical/lettering-duckdb.md) · feature inventory for the V1 scope in [prd/adr-005-feature-inventory.md](./prd/adr-005-feature-inventory.md) |

---

## V1 build status

| # | Scope | Status |
|---|-------|--------|
| 1 | Local docker stack isolated from `stack/` | ✅ shipped |
| 2 | Migrations + Go models for `Rule` / `Evaluation` / `Alert` / `AlertEvent` / `Resolution` | ✅ shipped |
| 3 | Internal CEL kernel (`internal/engine/`) — types, Source, builtins, resolvers, budget | ✅ shipped, then removed by ADR-006: `internal/engine/` keeps resolvers and limits |
| 4 | Template catalogue — six named-source templates | ✅ shipped (the three positional V1 templates were retired; per-account fan-out dropped with them, see the ADR-004 amendment) |
| 5 | Service layer — Rule / Evaluation / Alert orchestration + resolution paths + event-log append | ✅ shipped |
| 6 | API endpoints + OpenAPI | ✅ shipped |
| 7 | End-to-end demo UI (separate repo `formancehq/poc-reconciliation-demo`) — replaces the planned dockertest harness; the console is now [`frontend/`](../frontend/) | ✅ shipped |
| 8 | V1 GA additions — alert events published by Reconciliation's relay to the broker ✅ · in-process cron scheduler, one capture per tick whatever the replica count ✅ · email digest / fctl / EE gating / metering 🚧 | 🚧 in progress |
| 9 | V2 additive API — `balance_equation`, `exchange_rate_bounds`, `source_consensus`, and `coverage_ratio_bounds`, isolated from V1 persisted contracts | ✅ implemented |
| 10 | Transaction-level (lettering) reconciliation — PSP ledger ↔ product ledger per PSP payment reference: flow read with `ListTransactions` filtered on the reference, open holds rewound to the cut with the transactions written since, no query checkpoint; async detail in object storage ([ADR-005](./prd/adr-005-transaction-level-reconciliation.md)) | ⏳ proposed — evaluation done, tickets filed (epic EN-2315; the Ledger V3 migration itself is epic EN-2344) |

## V2 compatibility boundary

V2 was additive while both contracts ran: V1 rules stayed on the unprefixed `/rules` and `/alerts`
routes with their positional `source_parity.left` / `.right` fields and `leftSource` / `leftBalance`
/ `rightSource` / `rightBalance` evidence, while V2 resources lived under `/v2` with named
`sources[]` entries. V1 is now retired and the `/v2` prefix with it — `/rules` and `/alerts` serve
the named-source contract. The `contractVersion` stamp was removed on 2026-12-04.

Nothing was rewritten or backfilled. A persisted V1 rule still names a retired template kind and
evaluates to an ERROR rather than being translated, and historical captures, alerts and accepted
evidence snapshots keep the shape they were written with. See
[the API reference](./technical/api.md#one-contract) and
[ADR-004](./prd/adr-004-multi-source-comparisons.md).

> **Ledger-native migration.** The storage layer above was reshaped twice. First, on branch
> `feat/reconciliation-ledger-v3`, reconciliation became **Postgres-free** (the prototype store, see the
> [migration log](./archive/ledger-v3-migration-log.md)). Then, on `spike/control-ledger-layout`,
> it moved to the RFC 0022 layout: a STRICT control ledger (default `recon-control`) with one
> account per entity behind the `controlstate` port, live reads of the reconciled ledgers, an
> immutable capture for every evaluation, and alert events published by Reconciliation's own relay.
> See [architecture.md](./technical/architecture.md) and the
> [Ledger v3 storage model](./technical/ledger-v3-storage.md).

Recon reads data-ledgers live via gRPC `AggregateVolumes` / `ListAccounts` (ADR-003, superseding
ADR-002), not the REST `/aggregate/balances` PIT path — so [formancehq/ledger#1416](https://github.com/formancehq/ledger/issues/1416)
(PIT + metadata empty under `ACCOUNT_METADATA_HISTORY: DISABLED`) is off recon's read path.
