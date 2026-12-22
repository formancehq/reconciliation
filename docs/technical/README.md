# Technical documentation

Engineering reference for the Reconciliation service. Start with [architecture.md](./architecture.md), then open the page that matches your task.

## I want to...

| Goal | Document |
|------|----------|
| Understand the system and its packages | [architecture.md](./architecture.md) |
| Follow an evaluation, an alert or a resolution from end to end | [workflows.md](./workflows.md) |
| Call the API, or handle its errors and events | [api.md](./api.md) |
| Write a rule, or add a template | [templates.md](./templates.md) |
| Change an account, an asset, an index or a stored program | [ledger-v3-storage.md](./ledger-v3-storage.md) |
| Understand when a scheduled rule runs, and on which replica | [scheduler.md](./scheduler.md) |
| Configure the service, or find the default of a flag | [configuration.md](./configuration.md) |
| Understand why an alert belongs to a period | [alert-period-model.md](./alert-period-model.md) |
| Know what a balance means on a ledger with colors | [color-of-money.md](./color-of-money.md) |
| Check what is proven before the v3.0.0 release | [v3-handover.md](./v3-handover.md) |
| Find why a decision was taken | [../prd/adr-index.md](../prd/adr-index.md) |

## Current behavior

These pages are authoritative. They describe what the code does now, with no history.

| Document | Owns |
|---|---|
| [architecture.md](./architecture.md) | Packages, layers, the control-ledger data model, concurrency, event delivery |
| [ledger-v3-storage.md](./ledger-v3-storage.md) | Account types, assets, Numscript programs, metadata, indexes, queries, startup |
| [api.md](./api.md) | Routes, filters, ETags, `Idempotency-Key`, errors, alert events |
| [workflows.md](./workflows.md) | Rule and alert lifecycle, the meta-alert, what one evaluation writes, read consistency |
| [templates.md](./templates.md) | Specs, arithmetic, validation, fingerprints, evidence, tolerance and acceptance |
| [alert-period-model.md](./alert-period-model.md) | Period derivation and period status |
| [scheduler.md](./scheduler.md) | Cron firings, several replicas, shutdown |
| [color-of-money.md](./color-of-money.md) | Ledger colors in data-ledger reads |
| [configuration.md](./configuration.md) | The flags and environment variables of `serve`, and their defaults |

## Release records

Dated documents that support the v3.0.0 release. Their facts carry a date or a commit.

| Document | Content |
|---|---|
| [v3-handover.md](./v3-handover.md) | Each release claim with its evidence and status, the blockers, and the decisions left to Engineering |
| [v3-slice-plan.md](./v3-slice-plan.md) | What each slice of the re-implementation takes from the spike |
| [control-ledger-layout-spike.md](./control-ledger-layout-spike.md) | The log of the spike: tests, measurements, reviews, decisions |
| [ledger-grpc-audit.md](./ledger-grpc-audit.md) | The Ledger gRPC API checked against the spike |

## Designs not implemented

Non-authoritative. No code in this service does what these pages describe.

| Document | Content |
|---|---|
| [account-differences.md](./account-differences.md) | The decisions behind `account_differences`, and its second step: the list of accounts in a file per evaluation, and acceptance. The template itself is in [templates.md](./templates.md#6-account_differences) |
| [open-items.md](./open-items.md) | `open_items`: per-item accounts that still hold funds past a deadline |
| [color-scoped-sources.md](./color-scoped-sources.md) | Sources that select one Ledger color bucket |
| [transaction-level-reconciliation.md](./transaction-level-reconciliation.md) | Transaction-level (lettering) reconciliation: mechanism and measurements. Decisions are in [ADR-005](../prd/adr-005-transaction-level-reconciliation.md) |
| [transaction-level-results.md](./transaction-level-results.md) | The result files of that design, format `lettering/1` |
| [audit-chain-v3.md](./audit-chain-v3.md) | The audit journal: what the Ledger covers and what stays in Reconciliation |
| [audit-verification.md](./audit-verification.md) | How an external auditor verifies signed writes, once the audit API is served |
