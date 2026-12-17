# Decision index

This page lists every architecture decision record (ADR) of Reconciliation, and the RFCs that shape them.

`Status` says whether a decision is in force. `Implementation` says whether the code on `spike/control-ledger-layout` does what the decision says. An accepted ADR does not prove that the code follows it.

## ADRs

| ADR | Status | Implementation | Pending |
|---|---|---|---|
| [ADR-001](./adr-001-cel-kernel.md): CEL over a typed object model | Superseded by ADR-006 (2026-10-08) | Removed: no CEL in the code since `897bed30` | — |
| [ADR-002](../archive/adr-002-pit-consistency.md): aligned checkpoint, per-source PIT | Superseded by ADR-003, archived | Obsolete | — |
| [ADR-003](./adr-003-checkpoint-anchor-and-crosscheck.md): live reads and an immutable capture | Accepted | Verified. The capture is a `capture` record on the rule's sequence account `eval:rule:{id}` on `recon-control`, not on `_recon` (amendment of 2026-12-02) | — |
| [ADR-004](./adr-004-multi-source-comparisons.md): versioned multi-source comparisons | Accepted | Partial. The five named-source templates and their golden cases are built. A sixth, `account_differences`, checks each account of one source alone and keeps one outcome per rule ([design](../technical/account-differences.md)). `stale_holds` left the spike on 2026-12-04 and comes back with slice P7 | `stale_holds` (P7) |
| [ADR-005](./adr-005-transaction-level-reconciliation.md): transaction-level (lettering) reconciliation | Proposed | Not implemented. Epic EN-2315, outside the v3 re-implementation (EN-2746). The [feature inventory](./adr-005-feature-inventory.md) records the V1 cuts | Decisions still open in its §10 |
| [ADR-006](./adr-006-templates-without-cel.md): templates evaluate in Go, no CEL | Accepted | Verified on the spike since 2026-12-01 (`897bed30`); slice S5 (EN-2755) carries it into the re-implementation | — |

## RFCs

| RFC | Status | Decisions it shapes |
|---|---|---|
| [RFC 0022](https://github.com/formancehq/internal-rfcs/pull/37): Reconciliation v3 on Ledger v3 | Open, changes requested; the spike implements it | The control ledger layout, the API, the events, the scheduler. It amends ADR-003 (capture location) and carries ADR-006. Its open points are in [v3-handover.md](../technical/v3-handover.md) |
| [Ledger-native storage](../archive/rfc-ledger-native-storage.md) | Draft, partially superseded, archived | Dropped Postgres; ADR-003 and RFC 0022 replaced the rest |
| [K/V store for the control state](../drafts/rfc-kv-store-control-state.md) | Draft, forward-looking (Ledger 3.1) | The `controlstate` port, so that a K/V adapter can replace the Ledger v3 adapter |

## Keeping this page true

A change that accepts, supersedes or amends an ADR updates its row here in the same change. A change that implements an ADR, or removes what it built, updates the `Implementation` column. One of these transitions does not imply the other.
