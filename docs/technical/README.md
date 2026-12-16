# Technical Documentation

Engineering reference for the reconciliation service. The product API is mounted unversioned
at `/rules` and `/alerts`. The audit and ledger introspection routes left `v3.0.0` on 2026-12-04. Start with the architecture doc if you're new to the
project; use the topical docs as reference once you have the shape.

## Documents

| Document | What it covers |
|---|---|
| [architecture.md](./architecture.md) | How the typed templates, the evaluation engine, the `controlstate` port on the control ledger, the service and the event relay fit together. |
| [ledger-v3-storage.md](./ledger-v3-storage.md) | Exact Ledger v3 account types, assets, Numscript programs, indexes, queries, provisioning, and timeline persistence. |
| [api.md](./api.md) | The API surface, rule/evaluation/alert contracts, and the alert events. |
| [workflows.md](./workflows.md) | Lifecycle flows: versioned rule create → live evaluation + capture → alert → resolve / accept, plus reopen, meta-alerts, the alert cap and event delivery. |
| [templates.md](./templates.md) | The template catalogue — spec shapes, exact arithmetic, validation, fingerprints, and evidence. |
| [alert-period-model.md](./alert-period-model.md) | Why alerts are scoped by reconciliation period (`periodType`), and how it's implemented. |
| [scheduler.md](./scheduler.md) | The in-process cron scheduler: how rules fire automatically, and why several replicas commit one capture per tick. |
| [control-ledger-layout-spike.md](./control-ledger-layout-spike.md) | The RFC 0022 control ledger layout as built on `spike/control-ledger-layout`: tests, measurements, the service on the port, events, and the decisions taken along the way. |
| [v3-handover.md](./v3-handover.md) | The Engineering handover for `v3.0.0`: each claim with its evidence and status, the release blockers, RFC 0022's open points, and the decisions left to Engineering. |
| [v3-slice-plan.md](./v3-slice-plan.md) | What each slice of epic EN-2746 takes from the spike, and the tests that come with it. |
| [ledger-grpc-audit.md](./ledger-grpc-audit.md) | The Ledger gRPC API checked against the spike and Connectivity v1, and the changes R1 to R7. |
| [audit-verification.md](./audit-verification.md) | ⏳ Back with the audit API (P1, P6). How an external auditor verifies the signed record of reconciliation's control-ledger writes from the public key alone, with [verify-audit.mjs](./verify-audit.mjs). |
| [audit-chain-v3.md](./audit-chain-v3.md) | ⏳ Planned. Reviews the abandoned Postgres audit journal (PR #94) against the Ledger V3-native architecture — what the ledger subsumes, what stays reconciliation's (external Ed25519 attestation + `/verify` + closures), and the proposed workstreams. |
| [color-of-money.md](./color-of-money.md) | Why every balance this module reads is the sum across Ledger `(account, asset, color)` buckets, which controls that makes inexpressible, and what a bucket-aware source would take. |
| [stale-holds.md](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md) (at `f2456dc4`, phase 4) | The `stale_holds` time-based control, removed from the spike on 2026-12-04: where an age signal can come from now that ledger reads are live-only, why the clock enters as a literal cutoff in the ledger query, and the hold-modelling assumptions the template rests on. |
| [open-items.md](./open-items.md) | ⏳ Design. `open_items`: one template for per-item accounts (typically EPHEMERAL) that still hold funds past a deadline, pushed down to the Ledger as an address prefix, a metadata range and `has asset`. Covers `stale_holds`, aging limits per clearing state and other per-item designs. |
| [account-differences.md](./account-differences.md) | ⏳ Design. `account_differences`: each selected account is within its limit (fixed bounds or basis points), no netting. One alert per rule, and the list of accounts in a file per run. Two delivery steps: without storage, then with files. Lists the options that were compared. |
| [transaction-level-reconciliation.md](./transaction-level-reconciliation.md) | ⏳ Planned. How transaction-level (lettering) reconciliation works, per PSP payment reference, and what each read costs. Decisions: [ADR-005](../prd/adr-005-transaction-level-reconciliation.md). |
| [transaction-level-results.md](./transaction-level-results.md) | ⏳ Planned. **Source of truth for the result files** of a transaction-level rule (`lettering/1`), with queries and a worked day. |
| [lettering-duckdb.md](./lettering-duckdb.md) | 🚧 Internal tool. `tools/lettering-duckdb`: the DuckDB checks and queries over the result files, and how to extend them. |
| [ADR-004](../prd/adr-004-multi-source-comparisons.md) | Why V2 is additive, how equations and exchange rates are defined, and why arithmetic never uses floating point. |

Archived documents, such as `notification-suppression.md`, are in [docs/archive](../archive/README.md). The documents that the v3 re-implementation keeps, defers or archives are listed in [docs/README.md](../README.md#documents-for-the-v3-re-implementation).

## Status legend used throughout

- ✅ **Shipped** — merged on main, exercised by tests
- 🚧 **In progress** — actively being written; subject to change before merge
- ⏳ **Planned** — design committed but not yet implemented; see the V1 build status in [docs/README.md](../README.md)
- ❌ **Not in V1** — explicit V1.1 / V2 carve-out

When a doc references a piece of code that doesn't exist yet, it's marked ⏳ inline.
