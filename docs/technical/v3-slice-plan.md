# Reconciliation v3: from the spike to the slices

This page maps the spike branch `spike/control-ledger-layout` (written 2026-12-01, checked against the code on 2026-12-22) to the slices S0 to S13 of epic EN-2746. Use it when `feat/reconciliation-v3` starts, after RFC 0022 is accepted: for each slice it names what to take from the spike, the tests that prove it, where the slice ticket predates a spike decision, and what the spike does not cover yet.

The spike is a reference, not a source to merge. Each slice is rewritten on `feat/reconciliation-v3` from `main`, with the spike's files as the starting point and its tests as the acceptance bar. Line counts below are the spike's, as an order of size.

## Do not port

The prototype store, its adapter, the Ledger events sink, the prototype chart, provisioner and scripts, and the prototype `Service` methods were removed from the spike on 2026-12-01 (see "Prototype removed" in `control-ledger-layout-spike.md`); they stay on `feat/reconciliation-ledger-v3`. What remains on the spike and is not to port:

| Spike code | Why |
|---|---|
| The `/audit*` and `/ledgers*` routes, the contract version stamp | Removed from the spike on 2026-12-04, last at `926ae329`. The audit API comes back with signing (P1, P6); a UI reads the data ledgers through the Ledger API with its own token |
| The local branch `parked/closing-run` | No closing run in `v3.0.0` (decision of 2026-12-01) |
| `frontend/` | The console is the UI phase (P5). It is useful as a demo of the API |

## Slices

### S0, EN-2750: delete the legacy product and Postgres

Nothing to take from the spike: it starts from the prototype branch, which had already removed Postgres. Apply the ticket on `main` as written. It is done when the branch builds without Postgres, bun or the payments SDK; `internal/models` still carries `bun.BaseModel` tags on the spike, which S4 removes.

### S1, EN-2751: Ledger v3 transport and client core

- **Take:** `internal/ledger/client.go` (Apply, `ApplyIdempotentReplay` with the `ledger-apply-replayed` trailer, signing hooks), `signing.go`, `pages.go` (paged accounts and transactions, oldest first), `transaction.go` (lookup by ID or reference); `internal/ledgerauth` (granular scopes, `RuntimeScopes`, `ProvisioningScopes`, no `god` claim); `internal/controlstate/ledgerstate/discovery.go` (protocol and limits at startup).
- **Tests:** `client_retry_test.go`, `client_protocol_test.go`, `bufconn_test.go`, `signing_test.go`, `ledgerauth/token_test.go`, `transaction_it_test.go`, `TestIntegration_LeastPrivilegeScopes` (needs a Ledger with auth and TLS), `TestIntegration_Discover`.
- **Ticket predates the spike:** the scope list. The runtime needs `ReadLedger`, `ReadAccount`, `ReadTransaction`, `WriteTransaction` and `ReadOps`, and no `ReadQuery` or `ReadAudit` (`ReadAudit` left with the audit API on 2026-12-04) (checked on Ledger `main` `d1f02f137`, RFC 0022 `e2fe0f8`). No `Barrier` before reads: they are linearizable.
- **Not in the spike:** the runtime holding only the runtime scopes by default (today it also claims the provisioning ones); dropping the `--ledger-auth-superuser` opt-in.

### S2, EN-2752: control-ledger chart and query translator

- **Take:** `ledgerstate/layout.go` (`Recon`: one account per entity, labelled segments, the gauge `pool:rule:{id}`, the `relay` cursor, projected and indexed fields, transaction indexes `cs_record_kind`, `period`, `verdict` and `notable`, `STRICT` account types); `internal/ledgerschema/filters.go` (exact, prefix, metadata, reference, transaction ID range) and `query.go`.
- **Tests:** `TestIntegration_ReconChart`, `ledgerschema/filters_test.go`, `query_test.go`.
- **Ticket predates the spike:** the indexes `activity_rule_id` and `activity_alert_id` and the prototype address layout. Freeze the RFC 0022 layout instead (`1ba7e0b`, `9959818`).

### S3, EN-2753: Numscript library and provisioner

- **Take:** `ledgerstate/scripts.go` (the programs `cs_write` and `cs_record`, saved at a pinned version and run by reference); `Store.Provision` (account types, metadata types, indexes, scripts, additive); `ledgerstate/ownership.go` (`Claim`: the ledger created `STRICT` with `reconciliation.control = rfc0022/v1` in the same command, a ledger without it refused).
- **Tests:** `scripts_test.go`, `TestIntegration_BenchEvaluations`, `ownership_test.go`, `TestIntegration_ClaimControlLedger`.
- **Ticket predates the spike:** the guards. Not `kept`, not `oneof`, not a per-rule token: a write claims the next version by transaction reference, a status move fails when the unit is missing, an occurrence is a write like the others, and nothing checks an entity the unit does not write. The ticket's "stamp the schema version in the initial metadata" is the ownership marker.
- **Not in the spike:** comparing a stored script's content when its version already exists (`SaveNumscript` ignores `AlreadyExists`).

### S4, EN-2754: domain contract and ControlState port

- **Take:** `internal/controlstate/controlstate.go` (`Load`, `Commit(UnitOfWork)`, `Receipt`, `Lister.ListPage`, `RecordReader`, `Feeder`, errors `ErrConflict`, `ErrInvalid`, `ErrInvalidCursor`, `ErrUnavailable`, `ErrRejected`); `memstate` (the reference adapter); `controlstatetest/suite.go` (43 scenarios); `internal/models`; `internal/engine` (resolvers and limits, no CEL since `897bed30`).
- **Tests:** the contract suite on memory (`memstate`) and on Ledger `main` (`TestIntegration_ControlStateContract`), `TestIntegration_RejectedBatchFreesItsReferences`.
- **Ticket predates the spike:** `ErrBusinessRule` (422). RFC 0022 has no 422: a business-rule breach is `VALIDATION`, a forbidden action `INVALID_TRANSITION` (409).

### S5, EN-2755, and S6, EN-2756 and EN-2767: templates

- **Take:** `internal/templates` (six templates registered, `account_differences` included; the exact-math core, signed integer gaps, strict ledger amounts). `stale_holds` was removed from the spike on 2026-12-04 and ports with P7 from [`f2456dc4`](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/internal/templates/stale_holds.go), `internal/engine`.
- **Tests:** the golden cases (`testdata/golden`), 150,000 property cases against a `math/big` reference (`d0e63d2d`), the ratio audit cases (`897bed30`), `asset_wildcard_test.go`.
- **Ticket predates the spike:** S5's "mandatory `defaultTolerance` in major units". RFC 0022 keeps per-asset integer tolerances in minor units and no default.

### S7, EN-2757: live data-ledger reads

- **Take:** `internal/ledger/resolver.go` (grouped aggregates, collapsed colors, an amount that is not a canonical integer fails the read), `internal/ledgerresolver`.
- **Tests:** `client_color_test.go`, `client_grouped_test.go`, `volume_balance_test.go`, `translate_query_test.go`, `resolver_it_test.go`, `ledgerresolver` tests.
- **Not in the spike:** per-RPC deadlines, the read time per source in the capture. An evaluation as a whole has five minutes to read its sources (`22a1703a`).
- **Not planned:** parallel source reads (decided 2026-12-04). With EN-1480, a rule's ledger sources are read in one call at one cut, so a parallel loop would only read values already in memory. It would still help `account_metadata` sources and a Ledger without the batched read, which does not justify the goroutines, cancellation and bursts of reads it adds. Sources stay read one by one as the fallback. Reopen only if EN-1480 misses Ledger 3.0.

### S8, EN-2758: rule store with versions

- **Take:** the `ledgerstate` adapter core (`Load` in one `ListAccounts`, `Commit` to one `Apply`, `List`, `ListPage`, `Records`, `Feed`, `Gauges`, error classification); `internal/controlstate/rulelife` (create, update, enable, delete with option B: a rule change claims the rule's sequence; paged sweep); `api/service/port_rule.go`.
- **Tests:** the contract scenarios on rule changes, deletion and on/off; `TestIntegration_ReconRuleDeletion`; `TestPortRuleLifecycle`, `TestPortPatchWithoutIfMatchDoesNotLoseAConcurrentChange`.
- **Ticket predates the spike:** "a guarded token move". The version is the `V` balance, claimed by transaction reference; a `PATCH` without `If-Match` expects the version it read.

### S9, EN-2759, and S10, EN-2760: alert store and captures

- **Take:** `internal/controlstate/alertlife` (`plan.go`: open, occurrence, reopen, auto-resolve, `not_reported`, meta-alerts; `actions.go`: ack, resolve, checked resolve, accept with ceiling, snooze, expiry sweep; `evidence.go`: truncation with `evidenceTruncated` and `evidenceDigest`); `api/service/port_alert.go`, `port_refs.go` (checked transaction references).
- **Tests:** `alertlife_test.go` (the reproduced races and the lifecycle audit), `race_test.go`, `TestIntegration_ReconAlertLifecycle`, `TestIntegration_ReconCheckedResolveAndExpiry`, `TestIntegration_ReconOversizedEvidenceCommits`, `TestPortResolveChecksTransactionRefs`.
- **Ticket predates the spike:** a reference on `(rule, period, fingerprint, generation)` and closes through `oneof`. Status is an asset on the alert account, moved by each transition; the alert's own version reference guards it.

### S11, EN-2761: one evaluation, one atomic batch

- **Take:** `alertlife.Evaluate` and `Plan` (capture and every transition in one unit of work, re-plan on conflict); `api/service/port_eval.go`.
- **Tests:** `TestConcurrentEvaluationsReplan`, `TestPortEvaluationAndAlertLifecycle`, `TestPortAcceptanceAndExpiry`.
- **Ticket predates the spike:** the key. It is the hash of the unit of work's content (`UnitOfWork.ContentKey`, `d82d8baa`). Two evaluations on the same versions carry their own IDs, so they conflict on the version reference and never share a key.

### S12, EN-2762: HTTP API and boot

- **Take:** `internal/api` (router, `If-Match`, `ETag` from the version, error mapping), `PortService` wiring and startup in `cmd/ledger.go` (Discovery, signing key, `Claim`, `Provision`, `Recover`), `openapi.yaml`; `POST /rules/preview` (`api/service/preview.go`, `api/evaluation.go`), in `v3.0.0` since 2026-12-04, with the capture's `verdict` and `failedStage` instead of `result` and `pit`.
- **Tests:** `handlers_test.go`, `preview_test.go`, `TestPortErrMapsLostRacesToConflict`, `TestPortRecoverFinishesCutDeletions`.
- **Ticket predates the spike:** the 422 row (no 422, see S4).
- **Not in the spike:** `VERSION_MISMATCH` instead of `CONFLICT`; `Retry-After` on 503. Both left `v3.0.0` (decided 2026-12-03). The `Idempotency-Key` header is in the spike since 2026-12-07: take `internal/api/idempotency.go`, `controlstate.Claiming` and the claim marker of the Ledger adapter (see `control-ledger-layout-spike.md`, Idempotency-Key).

### S13, EN-2763: scheduler, events, metrics

- **Take:** `internal/scheduler` (on `TickService`), `internal/controlstate/alertlife/tick.go` (a tick commits once, whatever the replicas); `api/service/port_events.go` (the event relay over `Feeder`, its cursor `relay:events` in the control ledger); `relayMode` in `cmd/ledger.go` (the relay runs where the scheduler runs, with a broker).
- **Tests:** the `EvaluateTick` tests of `alertlife`, `TestPortScheduledTickCommitsOnce`, `TestTick_*`, `TestEventRelay*`, `TestIntegration_EventRelayOnTheControlLedger`, `TestRelayRunsOnTheSchedulerReplicaWithABroker`.
- **Ticket predates the spike:** "the event ID is the transaction ID" (it is a UUIDv7 stored with the transition, RFC 0022 `8d32db6`); `last_slot` on the rule (the sequence's `lastTick`); "a closing evaluation missed past its cut-off" (no closing run in `v3.0.0`).
- **Not in the spike:** the OTel metrics; the scheduler election (RFC 0022 UQ8). Since 2026-12-02 a scheduler's window starts at the rule's last captured tick, so the last missed slot runs once after a downtime or a takeover.

## Documents and slices

Each slice updates the documents that own what it changes, as listed in [AGENTS.md](../../AGENTS.md#docs).

- **Kept, and updated with their slice:** the PRD, ADR-003, ADR-004 and ADR-006, and the pages under "Current behavior" in [README.md](./README.md). The drafts of the v3.0.0 contract and events, and the K/V RFC, which describes the storage port.
- **Back with a later slice:** [audit-chain-v3.md](./audit-chain-v3.md) and [audit-verification.md](./audit-verification.md) with signing and the audit API (P1, P6). The `stale_holds` template (P7): its [design](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md) and its [code](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/internal/templates/stale_holds.go) are kept at `f2456dc4`.
- **Outside this epic:** the lettering documents, which follow ADR-005.
- **Archived:** see [archive](../archive/README.md).

## Next steps

1. Update the slice tickets where they predate the spike, as listed above. Each slice keeps its scope; only the mechanisms change.
2. Done on 2026-12-09: the integration suite runs in CI on every push to `spike/*`, on the pinned Ledger (`ledger_it_image`). `feat/*` branches run it through their pull request.
