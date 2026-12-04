# Ledger-native migration — development log

Traceability record for the Reconciliation → Ledger v3 storage migration. One row per
phase/step/workstream with status + commit; SDLC reviews and tracked follow-ups below. Design lives
in the [RFC](./rfc-ledger-native-storage.md) and the ADRs
([001](../prd/adr-001-cel-kernel.md) · [002](adr-002-pit-consistency.md) ·
[003](../prd/adr-003-checkpoint-anchor-and-crosscheck.md) ·
[004](../prd/adr-004-multi-source-comparisons.md)).

**Branch:** `feat/reconciliation-ledger-v3`. Forked from `feat/ledger-clarity-v1` at `5868ce01`
(2026-06-24). PR #83 (Ledger Clarity V1) landed on `main` 2026-07-23 (`3b61a0f7`); `main` was merged
into this branch 2026-09-08 (`a5f6e051`), so the original "rebase after #83" instruction is
discharged. Dedicated PR still to open.

---

## 👋 Handoff — resume here

> **How to read this file.** It is a chronological development log: the *review* and *workstream*
> sections below intentionally preserve decisions that were later superseded, and are not edited
> after the fact. The two sections above them — this handoff and the phase tables — are *status*
> artifacts and are kept current. When the two disagree, the status sections win.

**Last updated:** 2026-10-02, for the EN-2036 revert and EN-2644 only: ledger `v3.0.0-beta.7`
reverts the purge (`23ea97c7f`), recon's vendored protos are re-synced to protocol 16 (`342268d1`),
the list filter docs match the handlers (`37e3e76a`), and list endpoints reject unknown parameters
(`7d51a12c`). The rest
of this handoff was last reviewed 2026-09-26 (Jira tracking: epic [EN-2344](https://formance-team.atlassian.net/browse/EN-2344) for this migration; code status then unchanged since `400578da`).

**Tracking.** This migration is epic [EN-2344](https://formance-team.atlassian.net/browse/EN-2344):
its description carries the done table (Phase 1, W-1 to W-14, head commits), and its children are
the open follow-ups. The audit work stays under [EN-1930](https://formance-team.atlassian.net/browse/EN-1930),
the K/V control state under [EN-1932](https://formance-team.atlassian.net/browse/EN-1932) (blocked by
Ledger v3.1 [EN-1426](https://formance-team.atlassian.net/browse/EN-1426)), and ADR-005 under
[EN-2315](https://formance-team.atlassian.net/browse/EN-2315).

### State in one paragraph

Reconciliation is Postgres-free and stateless, running entirely on a Ledger v3 control-ledger
(default `reconciliation`, `_recon` in design shorthand). It reads its data ledgers **live** — query
checkpoints are gone (ADR-003) — and records every evaluation as an immutable, Ed25519-signed
capture transaction. Every `_recon` write commits as a `SignedApplyBatch`, so the control ledger's
own audit chain covers reconciliation's history and an external auditor can verify it from a public
key alone (EN-1930 Phase 1, complete). The template catalogue has converged on a **single**
named-source contract: six templates, no positional V1 shapes, no `/v2` route prefix, aggregate-only
(no per-account fan-out anywhere).

`just tests` is green — 24 packages, **73.9%** coverage on hand-written code (the 12 generated
`internal/ledgerpb/*pb` packages are excluded; see the recipe's comment and `codecov.yml`).

> ℹ️ **`just tests` passes `-count=1`.** Go's test cache replays a cached package without
> re-emitting its full coverage profile, so a warm-cache run understated the total and the figure
> drifted between runs on an unchanged tree — 64.6% against the same tree that reports a stable
> 73.9% cold. The recipe now defeats the cache so a local run measures what CI (always cold)
> measures. Every package really re-runs; use plain `go test ./...` for a fast inner loop.

> ⚠️ **Prefix `PATH` with the toolchain bin.** `/opt/homebrew/bin/go` resolves the go1.26.0
> toolchain via `GOTOOLCHAIN=auto`, but a 1.25.6 `compile` on `PATH` shadows it and `just tests`
> exits 1 with `compile: version "go1.26.0" does not match go tool version "go1.25.6"`. Fix:
> `export PATH="$(go env GOROOT)/bin:$PATH"`.

### What is done

| Area | State |
|---|---|
| Storage | `LedgerStore` is the sole `service.Store`; no Postgres, no `internal/storage`, no `internal/events` |
| Reads | live `AggregateVolumes` / `ListAccounts` per source; **no checkpoints** (ADR-003) |
| Consistency | cross-ledger skew absorbed by tolerance; upstream atomic-read gap tracked as EN-1480 |
| Audit | every `_recon` write is a `SignedApplyBatch`; entries + signing keys + tx→audit-entry resolution served over HTTP; verification recipe + zero-dep reference verifier published |
| Attribution | `subjectMiddleware` binds the verified token subject into the signed payload for ack/resolve/accept **and** snooze/unsnooze |
| Events | ledger-native events sink provisioned at boot (`--events-sink-url`) |
| Alert history | `GET /alerts/{id}/events` **implemented** as a projection over the `_recon` activity stream |
| Catalogue | 6 templates, one contract: `balance_equation`, `exchange_rate_bounds`, `source_consensus`, `coverage_ratio_bounds`, `balance_bounds`, `stale_holds` |
| Scheduler | in-process cron, single-instance; `enabled` filtered server-side and every page drained ([EN-2239](https://formance-team.atlassian.net/browse/EN-2239), `27bf3d88`); in-flight evaluations drained on shutdown (`cc86d99f`, `41d14305`) |
| Chart hygiene | per-rule alert tally on `GET /rules` ([EN-2240](https://formance-team.atlassian.net/browse/EN-2240), `4e0bec4f`); unexecuted prepared queries dropped ([EN-2241](https://formance-team.atlassian.net/browse/EN-2241), `01965140`); address conventions and pool split written down ([EN-2242](https://formance-team.atlassian.net/browse/EN-2242), `2f86c20e`) |
| List parameters | list filters documented as the handlers read them: the `query` parameter and the real keys of `GET /rules` and `GET /alerts`, in `api.md` and `openapi.yaml` (`37e3e76a`); every list endpoint returns `400 VALIDATION` for a parameter it does not read or a malformed query string (`7d51a12c`) ([EN-2644](https://formance-team.atlassian.net/browse/EN-2644)) |

### What is NOT done

- **`GET /rules/{id}/revisions`** ([EN-2350](https://formance-team.atlassian.net/browse/EN-2350)) —
  the remaining half of EN-1930 W6. Never built; absent from `openapi.yaml`. (`/alerts/{id}/events`,
  the other half, shipped.)
- **Signing-key rotation** ([EN-2352](https://formance-team.atlassian.net/browse/EN-2352)) — the
  first key self-bootstraps; a second one needs the ledger's signed `RegisterSigningKey` path, which
  is not wired. The `require_signatures` decision is open with it.
- **EN-1930 Phase 2 (signed closures)** ([EN-2351](https://formance-team.atlassian.net/browse/EN-2351)) — ⚠️ **the design needs re-specifying before it can be
  estimated.** [`audit-chain-v3.md`](../technical/audit-chain-v3.md) §P2.1 anchors a closure on the
  ledger's *chapter* head, and cites `internal/infra/state/sealer.go` for the sealing hash. Ledger
  removed chapters and cold storage in `d095a8b0` ("remove chapters and cold storage (EN-1945)",
  #1884): `CloseChapter` is gone from `misc/proto/`, `sealer.go` is deleted, and this repo's own
  [`proto/ledger/README.md`](../../proto/ledger/README.md) records the removal (it freed tags 9–15).
  The open question at §109 — *is a recon closure a ledger `CloseChapter` on `_recon`, or a recon
  artefact citing the chapter boundary?* — is therefore settled by elimination in favour of the
  latter, and P2.1 needs a new anchor. `audit_sequence` plus the P1 `SignedApplyBatch` are the
  candidates already in hand.
- **Scheduler fan-out** — the page cap and the shutdown drain are fixed (see "What is done"); a tick
  still starts one goroutine per due rule, with no concurrency bound.
- **`contractVersion` is a degenerate abstraction** ([EN-2346](https://formance-team.atlassian.net/browse/EN-2346)). Nothing on this branch can write a V1 stamp
  (Postgres-free, no data migration), so the middleware, `internal/contractversion`,
  `requireContractVersion`, `validateTemplateContract` and the `RulesFilters.ContractVersion`
  threading all resolve to one value. The persisted field and the `models` constant must stay — they
  are written into signed metadata that cannot be rewritten — but the live plumbing need not.
- **`internal/templates` still speaks "V2"** (EN-2346; `V2NamedSource`, `v2_source.go`, `validateV2Sources`,
  `resolveV2Sources`, `resolvedV2Source`, `maxV2Sources`, `v2Queries`) although the API and the UI
  dropped the suffix. `SourceSpec` and `V2NamedSource` are two types for one concept with three
  resolution paths between them (`SourceSpec.resolve`, `resolveV2Source`,
  `resolveV2SourceBalances`) and the `account_metadata` branch written twice.
- **Frontend has no CI job** ([EN-2347](https://formance-team.atlassian.net/browse/EN-2347), with F1
  and the W-12 codecov wiring). `frontend/` is a standalone Next app (~16.8k LOC) with no typecheck,
  lint or test step in `.github/workflows/main.yml`.

### Upstream dependencies

| Ticket | State | Bearing on this branch |
|---|---|---|
| [EN-2036](https://formance-team.atlassian.net/browse/EN-2036) | reverted; reopened and moved to Ledger v3.1 (2026-10-02). Merged as [ledger#2058](https://github.com/formancehq/ledger/pull/2058) (squash `38c6eef55` on `release/v3.0`, 2026-09-25) and shipped in `v3.0.0-beta.6` only. `v3.0.0-beta.7` reverts it in full ([ledger#2169](https://github.com/formancehq/ledger/pull/2169), `23ea97c7f`) and drops `LedgerLog.purged_accounts` (tag 7) from the protos; recon re-synced to protocol 16 in `342268d1` and never read the field | Would purge `EPHEMERAL` accounts fully at zero. On beta.7 a zeroed `EPHEMERAL` account keeps its row and metadata again; only the zeroed volume cell goes. **Keep** the released-hold post-filter at `stale_holds.go:294` and the `holdsReleased` evidence key: V3.0 ledgers return released holds, `NORMAL` holds are never purged, and existing captures carry the key. Validated in [EN-2345](https://formance-team.atlassian.net/browse/EN-2345): the it suite passes on builds with (`7dd615dba`) and without (`9e1e10aac`) the purge, and on beta.7 (561 tests, 2026-10-02), where `TestIntegration_StaleHolds_EphemeralPurge` logs `ledger purges released EPHEMERAL accounts: false`. |
| [EN-1480](https://formance-team.atlassian.net/browse/EN-1480) | backlog, v3.1 | Batched multi-ledger aggregate on one snapshot. **Not blocking** — ADR-003 is per-source reads + tolerance. |
| [EN-1873](https://formance-team.atlassian.net/browse/EN-1873) | backlog, gated on EN-1480 | Ledger-signed attestation of a read result. The value of a completeness proof is gated with it. |
| [EN-1351](https://formance-team.atlassian.net/browse/EN-1351) | backlog, v3.1 | `order_by` on list results. Server-side ordering for F23 ([EN-2348](https://formance-team.atlassian.net/browse/EN-2348)). |
| [EN-1932](https://formance-team.atlassian.net/browse/EN-1932) | backlog, blocked by Ledger v3.1 [EN-1426](https://formance-team.atlassian.net/browse/EN-1426) (generic K/V store) | K/V store for mutable control state. Until it ships, the marker/EPHEMERAL/Numscript model is the correct V3-native approach. Worth re-checking the epic's premise against EN-1941's bare-source CAS before estimating. |
| [EN-1930](https://formance-team.atlassian.net/browse/EN-1930) | Phase 1 done; Phase 2 needs re-spec | See "What is NOT done". |

### Planned next (design only, nothing implemented)

[ADR-005](../prd/adr-005-transaction-level-reconciliation.md), still proposed, adds transaction-level
(lettering) reconciliation between a PSP ledger and a product ledger.

- **Tracking:** epic [EN-2315](https://formance-team.atlassian.net/browse/EN-2315); wave 1 is EN-2316
  to EN-2323, and EN-2324 moves `stale_holds` onto the same result store
  ([stale-holds.md §9](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md#9-revisit-after-adr-005--keep-the-flagged-holds-as-a-result-artifact-)).
- **Reads:** it keeps ADR-003's no-checkpoint stance. The flow is read with filtered
  `ListTransactions`, and the stock by rewinding a live listing through the log window.
- **New dependency:** object storage for the results.
- **This branch carries** the design ([transaction-level-reconciliation.md](../technical/transaction-level-reconciliation.md))
  and its bench (`tools/bench-txlevel`) only.
- **Reconciliation wave 2 filed** (epic [EN-2315](https://formance-team.atlassian.net/browse/EN-2315)): R9 [EN-2333](https://formance-team.atlassian.net/browse/EN-2333) (period summary, blocked by EN-2322), R10 [EN-2334](https://formance-team.atlassian.net/browse/EN-2334) (rewind oracle test, blocked by EN-2319), R11 [EN-2335](https://formance-team.atlassian.net/browse/EN-2335) (booking guide). Connectivity C1 is **not a ticket**: the PSP-side conventions are a per-customer connector mapping, listed as an implementer checklist in the design doc §2.
- **Ledger asks filed:** L2 [EN-2327](https://formance-team.atlassian.net/browse/EN-2327), L6 [EN-2328](https://formance-team.atlassian.net/browse/EN-2328), L7 [EN-2329](https://formance-team.atlassian.net/browse/EN-2329) (relates to EN-1480), L8 [EN-2326](https://formance-team.atlassian.net/browse/EN-2326), L5 [EN-2331](https://formance-team.atlassian.net/browse/EN-2331) (closed 2026-09-26 on the #2058 merge; relates to EN-2036; beta.7 reverts the fix with the purge, and the case arises there again: a drained `EPHEMERAL` hold with no account metadata keeps no row, and address filters check that the account exists again (`compile.go:1100-1111` at `23ea97c7f`; ADR-005 §2.2). Recon reads no hold by address; review comment on [ledger#2058](https://github.com/formancehq/ledger/pull/2058#issuecomment-5813203857)).
- **Checkpoint findings, information only** (read ×20 slower, no consistent export, no owner or TTL): evaluations take no checkpoint, so recon asks nothing. The read penalty was posted as a [comment on EN-2108](https://formance-team.atlassian.net/browse/EN-2108?focusedCommentId=25936), then filed at gfyrag's request as [EN-2336](https://formance-team.atlassian.net/browse/EN-2336) (ex-L1, Ledger v3.1).

### Open findings

Still open / deferred: **F1** (CI proto regeneration + pinned gen plugins; EN-2347), **F17** (content-sensitive
ledger idempotency — latent, no evaluation retry today; EN-2349), **F22** (CAS loser gets a raw
`FailedPrecondition`; EN-2349), **F23** (`ListRules`/`ListAlerts` collect-all then sort client-side; EN-2348),
**F25** (metadata read index is eventually consistent; operator path only; EN-2349), **F27** (noted),
**F31** (noted), **F34** (mitigated in-recon; upstream `SetMetadataFieldType` no-op guard).

Resolved: F2 @ 6a-5a · F16/F29/F30 @ 6a-5b · F33 @ metadata-type-audit · F8 @
idempotent-schema-provisioning · F26 + F32 **without object** (checkpoints removed).

### Build / test

```
just tests               # hermetic, race, coverage → coverage.out
just tests-integration   # -tags it, -p 1, against a live Ledger v3 on localhost:8888
just lint                # golangci-lint --fix --build-tags it
just sync-ledger-proto   # re-vendor protos AND diff the protocol revision (see appendix)
```

`-p 1` on the integration suite is required: the `internal/ledgerstore` and `internal/api/service`
suites share one hardcoded control ledger, **`recon-it6`**. The newer `internal/ledger` and
`internal/ledgerresolver` tests provision their own per-run ledger instead
(`recon-it-<case>-<uuid>`) and are not affected by it.

Since F8 closed, `Provision` reconciles account types and metadata fields **additively** on an
existing ledger, so an additive chart change no longer needs a fresh it-ledger. A **destructive**
change still does — removing or retyping a metadata field, or changing an account type that already
has accounts — and that means bumping the hardcoded `recon-it6` to `recon-it7` in all three call
sites (`ledgerstore/store_it_test.go`, `ledgerstore/transition_event_it_test.go`,
`api/service/evaluation_it_test.go`).

**Conventions:** conventional commits; update this log per workstream; stamp commit refs. Never
amend + force-push after a human review — the repo squash-merges with `COMMIT_MESSAGES`, so branch
messages land on `main`.

---

## Phase status

### Phase 1 — ledger-native storage (2026-07-03 → 07-06) — ✅ complete

> **⛔ marks a step whose mechanism was later removed.** Steps 5a and 6b built the query-checkpoint
> read path; ADR-003 deleted it two days after 6b closed. The steps are recorded as done because they
> were done — but nothing they built survives in the code: `grep -ri checkpoint internal/` (minus the
> vendored `ledgerpb`) now returns two stray comments and no identifier. Read the "checkpoint alternative" workstream for what replaced them.

| Phase | Step | Scope | Status | Commit |
|---|---|---|---|---|
| 0 | — | Reads first: point "pool" at a ledger, PIT → checkpoints | ⬜ never started (absorbed by 6a) | — |
| **1** | **0** | **Ledger v3 gRPC transport** (proto + BucketService client) | ✅ done · reviewed | `5583a69` |
| 1 | 1 | Chart-of-accounts / schema definition (`internal/ledgerschema`) | ✅ done | `c51be9a` |
| 1 | 2 | Bootstrap provisioner (CreateLedger + account-types AUDIT + typed metadata + prepared queries) | ✅ done | `bd95a35` |
| 1 | 3 | `LedgerStore` behind the `Store` interface (rules/alerts as Numscript batches) | ✅ **done** (all sub-steps closed) | `2f3ffc3` |
| 1 | 3a | ↳ store skeleton + rule serialization + CreateRule/GetRule | ✅ done | `8e75db4` |
| 1 | 3b | ↳ PatchRule/DeleteRule (+ `ParseRuleAccount`, `DeleteAccountMetadata`) | ✅ done | `d023826` |
| 1 | 3c | ↳ alert lifecycle | ✅ done | — |
| 1 | 3c-1 | ↳ address reorder (per→fp), `MetaID`, `Alert↔metadata` serialization (OCC from balance, status mirror) | ✅ done | `f959ea1` |
| 1 | 3c-2 | ↳ `OpenOrUpdateAlert` (mint from pool → st:open, OCC, mirror, idempotency) | ✅ done · reviewed | `66b64e2` |
| 1 | 3c-2b | ↳ chart merge (`alert:issued`+`alert:occ` → `alert:pool`, 5→4 types) + Numscript **library** | ✅ done | `739efe7` |
| 1 | 3c-3 | ↳ alert lifecycle: reads + guarded transitions + snooze | ✅ done | — |
| 1 | 3c-3a | ↳ id→address resolution (`QueryAccounts` stream + `findAlertItem`, `id` metadata index) + `GetAlert` | ✅ done | `59e4d7b` |
| 1 | 3c-3b | ↳ guarded transitions (Ack/Resolve/Accept/AutoResolve) + `ListActiveAlertFingerprints` + `alert_move` script | ✅ done | `9cc6025` |
| 1 | 3c-3c | ↳ Snooze/UnsnoozeAlert (metadata-only) | ✅ done | `32603fa` |
| 1 | 3c-4 | ↳ burn-on-close (resolve burns the marker → pool → EPHEMERAL purge; reopen re-mints) | ✅ done | `2f3ffc3` |
| 1 | 4 | Filter translator (`query.Builder`→filter) + `ListRules`/`ListAlerts` | ✅ done · reviewed | `916fee3` |
| 1 | 5a | ↳ checkpoint mechanism: client + `Checkpoint` lifecycle + `CheckpointReader` | ✅ done · **⛔ removed @ ADR-003** | `6a7e110` |
| 1 | 5b | ↳ engine interface flip | ✅ folded into 6b | — |
| 1 | **6a** | **Ledger-only `Store`** (transport + simplification + wiring; Postgres removed) | ✅ **done** | `31c5ca6` |
| 1 | 6a-1 | ↳ secure transport (`internal/ledgerauth`: Ed25519 signing + TLS + F2 insecure guard) | ✅ done · reviewed | `5f4ab4b` |
| 1 | 6a-2 | ↳ drop legacy `/policies`+`/reconciliations` + `ledger_vs_pool_drift` template (+ openapi) | ✅ done · reviewed | `299b7a7` |
| 1 | 6a-2b | ↳ sync product docs to the ledger-only surface | ✅ done | `7acda74` |
| 1 | 6a-3 | ↳ evaluations non-durable — drop the read surface | ✅ done · reviewed | `e282f78` |
| 1 | 6a-4 | ↳ `ListAlertEvents` → empty + TODO | ✅ done (folded into 6a-5a) · **later implemented, see W-7** | `03d3a84` |
| 1 | 6a-5a | ↳ bind `LedgerStore` as sole `Store` + fx/flags + provision at boot + DB-less boot | ✅ done · reviewed | `03d3a84` |
| 1 | 6a-5b | ↳ delete dead Postgres code + extract shared types to `internal/store` (F16/F29/F30) | ✅ done · reviewed | `31c5ca6` |
| 1 | **6b** | **engine flip** to checkpoint-anchored reads (Option C) | ✅ done · **⛔ removed @ ADR-003** | `4fb1ad0` |
| 1 | 6b-1 | ↳ `CheckpointReader.ListAccounts` + streaming `Client.QueryAccountsFunc` | ✅ done · ⛔ partially removed (the streaming reader survives) | `32e6bb0` |
| 1 | 6b-2 | ↳ interface flip `pit`→`checkpointID` + `internal/ledgerresolver` adapter + F32 readiness wait | ✅ done · **⛔ removed @ ADR-003** (the adapter survives, now live) | `15639d8` |
| 1 | 6b-2b | ↳ remove inert `SafetyMargin` from request/schedule/API + OpenAPI | ✅ done · reviewed | `4bc73be` |
| 1 | 6b-3 | ↳ checkpoint reaper for crash orphans (F26) | ✅ done · **⛔ removed @ ADR-003** (F26 without object) | `4fb1ad0` |
| 2/3 | — | ~~Flip reads / Postgres shadow / drop Postgres~~ — absorbed by the 6a pivot | ✅ absorbed | — |
| **ED** | — | **Event delivery** (RFC §4.4) — "delivery now, history deferred" | ✅ **done** | `c769e17` |
| ED | ED-1 | ↳ self-describing `last_transition` envelope + `Client.ApplyMetadata` | ✅ done · reviewed | `07a0bd5` |
| ED | ED-2 | ↳ provision the ledger `AddEventsSink` at boot | ✅ done · reviewed | `c769e17` |
| 4 | — | ~~`ListAlertEvents` via a ClickHouse/Databricks sink~~ — **superseded**: delivered as an activity-stream projection instead, no external sink required | ✅ **done, differently** | `3344546` |

### Post-Phase-1 workstreams (2026-07-08 → 09-18)

Each has a section below. `!` marks a breaking public-surface change.

| # | Workstream | Scope | Status | Head commit |
|---|---|---|---|---|
| W-1 | Checkpoint alternative (ADR-003) | remove cross-check → drop checkpoints, live reads → audit-grade `_recon` capture → docs | ✅ done · 4 steps reviewed | `0eb4839` |
| W-2 | Metadata type audit | typed schema round-trip; `MetadataToMap` lossless (F33) | ✅ done | `96dc949` |
| W-3 | Idempotent schema provisioning | `Provision` reconciles additively on an existing ledger (F8; upstream note F34) | ✅ done | `c9efdfc` |
| W-4 | Capture history endpoint | `GET /rules/{id}/captures` over capture transactions | ✅ done | `9abcbfb` |
| W-5 | Ledger-only reconciliation | drop Payments / Tier-2; strictly ledger↔ledger | ✅ done | `1891f19` |
| W-6 | `account_metadata` source | reconcile a balance synced into account metadata; per-asset mode; unified on the prefix shape | ✅ done | `452519c` |
| W-7 | **EN-1930 Phase 1 — audit chain** | sign every `_recon` write; end-user attribution; serve entries + signing keys + tx→audit-entry resolution; `GET /alerts/{id}/events`; verification recipe + reference verifier | ✅ **done** (P1.1–P1.4) | `3094b08` |
| W-8 | **`stale_holds`** | the catalogue's only time-based control; deadline pushed into the ledger query as a literal cutoff; new-alert cap; generalised beyond card authorizations; made aggregate-only | ✅ **done** | `f95eaf8` |
| W-9 | **Catalogue convergence** `!` | `balance_bounds` + the `*` asset wildcard close the last V1 gaps → retire the V1 template catalogue, unmount the V1 API surface, drop the `/v2` route prefix and the V2 suffix from the spec | ✅ **done** | `e430c00` |
| W-10 | `cadence` → `periodType` `!` | rename across API, docs and frontend | ✅ done | `a57b21e` |
| W-11 | Upstream-fact corrections | three stale Ledger v3 facts corrected; EN-2036 recorded as superseding EN-1972; protos re-synced + service protocol revision declared | ✅ done | `5facf76` |
| W-12 | Coverage & CI | exclude generated bindings from the coverage figure; cover `Queries()` and the signed-batch write path; codecov wiring | 🚧 codecov wiring uncommitted ([EN-2347](https://formance-team.atlassian.net/browse/EN-2347)) | `36f8f8a` |
| W-13 | Docs consolidation | one catalogue / one API surface; retire `per_account` from the reference; record the colour-segregation cost; repoint PRD §2/§9 at code that still exists | ✅ done | `3aec083` |
| W-14 | **Scheduler correctness** | EN-2239: filter `enabled` server-side and drain every page. Plus: stop cancelling in-flight evaluations on shutdown | ✅ done (EN-2239 in review, unmerged) | `41d14305` |

Docs baseline commit: `c54dc4d` (RFC + ADR-002 rewrite).

**✅ Integration-validated (2026-07-03)** against a live Ledger v3.0.0-alpha.3 (local, insecure
`127.0.0.1:8888`): `store_it_test.go` (`-tags it`) provisions the control-ledger and runs the
full rule CRUD (create → get → patch+label-prune → delete → not-found). Proves the gRPC transport,
provisioner, and typed metadata round-trip end-to-end. The suite has grown since; see
`just tests-integration`.

---

## Reviews

### Phase 1 step 0 — SDLC review (2026-07-03)

**Scope:** `5583a69` — non-generated files (`internal/infra/ledger/client.go`, `justfile`,
`proto/ledger/*`, `go.mod`); generated `internal/ledgerpb/*` inspected for handling only.
**Checks:** `go build ./...` ✅ · `go vet ./internal/infra/ledger/...` ✅ · `golangci-lint` 0
issues ✅ · conventional commit ✅ · not on `main` ✅ · additive only (no existing code changed
→ no regression to the Postgres path) ✅ · no OpenAPI change (internal transport) ✅.

**Findings** (severity · status):

| # | Sev | Finding | Action | Status |
|---|---|---|---|---|
| F1 | HIGH | CI must regenerate proto: `just generate` now depends on `generate-ledger-proto` (needs `protoc` + `protoc-gen-go`/`-grpc`/`-vtproto` in the Nix env). Without pinned plugins the dirty-check can fail or drift. | Add protoc + pinned gen plugins to the Nix flake; pin versions matching ledger-connect. | ⬜ open |
| F2 | HIGH | Transport defaults to `insecure.NewCredentials()`. Reconciliation writes financial-control data → prod must enforce **TLS + Ed25519 request signing**; insecure must not be a silent prod default. | Wire TLS + signing in config (step 6); refuse insecure outside local/dev. | ⬜ open |
| F3 | MED | No unit tests on the wrapper (Formance: tests mandatory, 80% target). | **Integration-tested** — `store_it_test.go` (`-tags it`) exercises Apply/CreateLedger/SaveAccountMetadataValues/GetAccount/DeleteAccountMetadata against a real ledger. bufconn unit test still nice-to-have. | 🟡 partially (it-test) |
| F4 | MED | Confirm golangci excludes generated `internal/ledgerpb/*` (files carry `// Code generated by protoc` headers → auto-skipped by default, but verify CI config). | Verify/adjust lint config for generated dirs. | ⬜ open |
| F5 | MED | Proto re-sync procedure undocumented (manual copy from ledger-connect @ ledger version). | Document "how to update the ledger proto" (see below). | ✅ documented here |
| F6 | LOW | `internal/infra/ledger/` deviates from recon's flat `internal/<domain>` layout (recon has no `infra/`). Mirrors ledger-connect, but inconsistent with host repo. | Moved to `internal/ledger/` (flat layout). | ✅ resolved (`git mv`) |
| F7 | LOW | `GetAccount` returned the raw gRPC error (unwrapped) vs wrapping elsewhere. | Wrapped: `fmt.Errorf("get account %s@%s: %w", …)`. | ✅ resolved |

**Verdict:** solid scaffolding step, safe to build on. No CRITICAL. The two HIGH items (F1 CI
toolchain, F2 secure transport) must be closed before this leaves POC / before a shared
environment; both are deferred to later steps (CI setup / step 6 config), not blockers for
steps 1–5.

---

### Phase 1 step 2 — provisioner (notes)

`internal/ledger/provisioner.go` — idempotent bootstrap: `CreateLedger` (metadata schema +
account types + **AUDIT** enforcement) then registers the fixed prepared queries. QueryFilter
protos built by hand (`ledgerschema.Filter*`, option (a)) since the ledger's filterexpr text
parser is server-side. Unit-tested with gomock (`provisionAPI` interface + generated mock) and
the filter builders/prepared-queries proto shapes. build/vet/lint/gofmt clean.

Tracked follow-ups:

| # | Sev | Finding | Status |
|---|---|---|---|
| F8 | MED | Schema **evolution** on an already-created ledger is not handled: `CreateLedger` applies the full schema only on first boot; adding a metadata field / account type later needs idempotent `SetMetadataFieldType` / `AddAccountType` passes in `Provision`. | ✅ resolved @ idempotent-schema-provisioning (additive reconcile in `Provision`; destructive evolution still out of scope) |
| F9 | LOW | Provisioner has no integration test against a real ledger (only gomock unit tests). | ✅ resolved — `store_it_test.go` provisions the control-ledger against a live ledger. |

Step 2 SDLC review (2026-07-03) — coverage: `ledgerschema` 93.5%, provisioner 83–100% (the
`ledger` package's 39.3% is the untested gRPC wrapper, = F3); lint/vet/gofmt clean; conventional
commit; not on main; no OpenAPI change; `CreateLedger` sig change has no external callers.

| # | Sev | Finding | Status |
|---|---|---|---|
| F10 | MED | No compile-time proof that `*Client` satisfies `provisionAPI`. | ✅ resolved — `var _ provisionAPI = (*Client)(nil)` |
| F11 | MED | Provisioner happy-path test matched schema args with `gomock.Any()` → would pass on an empty/wrong chart. | ✅ resolved — `DoAndReturn` asserts `alert-state`=EPHEMERAL + non-empty schema + both PQ names |
| F12 | LOW | Two exported helpers are unused until step 4 (`FilterMetadataString`, `IssuedByRulePrefix`) — speculative surface; keep only if step 4 consumes them, else drop (YAGNI). | ⬜ open |

---

### Phase 1 step 3a — LedgerStore rules (SDLC review, 2026-07-03)

Coverage `ledgerstore` 88.3% (>80%); lint/vet/gofmt/-race clean; conventional commit; not on
main; no OpenAPI change; typed round-trip + gomock create/get/not-found tests. Solid — no
CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F13 | MED | `CreateRule` is an LWW **upsert** vs Postgres create-fails-on-duplicate. | ✅ resolved (documented) — doc comment states the upsert semantics; guarding would cost a read per create and IDs are generated UUIDs. |
| F14 | MED | Address **parse** logic duplicated the `rule:{id}` format. | ✅ resolved — `schema.ParseRuleAccount` (inverse of `RuleAccount`), used by `ruleFromAccount`. |
| F15 | LOW | `ruleToMetadata` swallowed `json.Marshal` errors. | ✅ resolved — now returns `(map, error)`; callers propagate. |
| F16 | LOW | `ledgerstore` imports `internal/storage` only for `ErrNotFound` → heavy dep for one sentinel. Consider a leaf errors package shared by both stores. | ⬜ open |

---

### Phase 1 step 3c-2 — OpenOrUpdateAlert (SDLC review, 2026-07-03)

**Checks:** `go build ./...` ✅ · `go vet` ✅ · `golangci-lint run --build-tags it` 0 issues ✅ ·
`gofmt` clean ✅ · `go test -race` (unit) ✅ · it-test green against live ledger ✅ · `go mod
tidy` clean ✅ · conventional commit `feat(ledger-v3)` ✅ · not on `main` ✅ · no OpenAPI change
(internal storage) ✅ · `OpenAlertResult`/`OpenAlertInput` signatures unchanged → no regression
to the Postgres path or the `Store` interface ✅ · mock regenerated (`go generate`) ✅. Coverage
`ledgerstore` 84.7%, `ledgerschema` 84.6% (both >80%). No CRITICAL/HIGH.

`internal/ledgerstore/alert.go` — the dedup-aware failing-outcome write, ported from the
Postgres three-path model. Client gains `CreateTransaction` (Numscript + atomic
`account_metadata` set/delete under an idempotency key); the guarded/overdraft Numscript
fragments live in `internal/ledgerschema/scripts.go` (shared with 3c-3's ack/resolve).

Flow: read the item account → branch. **new-open** mints the ALERT marker from the issuance
pool (overdraft) into `st:open` + the first OCC unit, sets the descriptive metadata + `status`
mirror (`Created`). **repeat** (marker already at `st:open`) mints one OCC unit + refreshes
`last_seen`/evidence. **reopen** (`st:resolved`) / **resurface** (`st:ack`) do a *guarded*
marker move `st:{from}→st:open` (bare source = CAS, fails the batch if the marker moved),
+OCC, mirror back to OPEN; a reopen also deletes the prior `resolution`/`ack` keys (only those
present — the ledger rejects deleting an absent key). Marker (guarded source-of-truth) +
`status` mirror land in one atomic batch, so they never diverge. Idempotency key =
`sha256(len-prefixed rule|fingerprint|period|evaluationID)`.

Tests: gomock unit tests for all four branches (new/repeat/reopen/resurface) + key
determinism; `scripts_test.go` golden-tests the Numscript; it-test opens an alert against the
live ledger and asserts marker `st:open`=1, OCC counter, `status`/`id` mirror, issuance pool
gauge=−1, a real repeat (OCC→2, still one marker), and client-level idempotent replay.
Coverage: `ledgerstore` 84.7%, `ledgerschema` 84.6%. build/vet/lint(0)/gofmt/-race clean.

| # | Sev | Finding | Status |
|---|---|---|---|
| F17 | MED | Ledger idempotency is **content-sensitive**: same key + *different* batch content → `AlreadyExists` ("key used with different request content"), not a replay. Safe in the current flow — `LedgerStore` has no `RunInTx`, so `Service.inTx` runs one attempt and each `OpenOrUpdateAlert(rule,fp,period,eval)` is submitted once; only gRPC retransmits (identical batch) replay, and those dedup cleanly. **But** if a full-evaluation retry is ever introduced, a re-call that re-reads advanced state builds a *different* batch under the same key → spurious error. Then `OpenOrUpdateAlert` must catch `codes.AlreadyExists` and return the committed state as an idempotent success. | ⬜ open (deferred; no retry today) |
| F18 | LOW | On an idempotent-replay of the *same* evaluation (only reachable via the retry in F17), the returned `Alert.ID` (new UUID) / `OccurrenceCount` (read+1) would not match the deduped ledger state. Callers (`driveAlerts`) discard the result; `openEngineErrorAlert` uses only `Alert`. Resolve together with F17 (re-read on conflict). | ⬜ open (deferred) |
| F19 | LOW | Marker↔mirror consistency is a **recon-level invariant** (both written atomically here), not ledger-checker-verified — the ledger checker does not validate recon's projections. A future recon self-check could compare `status` mirror vs marker position. | ⬜ open (POC accepts) |

### Phase 1 step 3c-2b — chart merge + Numscript library (2026-07-03)

Two refinements requested before 3c-3, done together (both touch the scripts + chart).

**Chart merge (5 → 4 account types).** `alert:issued` (ALERT source) and `alert:occ` (OCC
source) collapse into a single `alert:pool:rule:{id}:per:{period}` (NORMAL) that mints **both**
assets. Rationale: the isolation was neither EPHEMERAL-driven (both pools were NORMAL — only the
`alert:st:*` markers are EPHEMERAL) nor required by multi-asset limits (an account holds ALERT
and OCC with independent balances). Both free gauges survive: `−balance(pool, ALERT)` = live
alerts, `−balance(pool, OCC)` = total occurrences (the latter also derivable by aggregating item
OCC). Chose merge over dropping the pool entirely (mint from `@world`) to keep the per-
(rule,period) scoped gauges and avoid depending on `@world`'s STRICT treatment.

**Numscript library.** The three transition programs are now registered in the ledger's
numscript library at provisioning (`SaveNumscript`, validated at save time, pinned `v1.0.0`,
immutable) and referenced by name + account `vars` (`ScriptReference`) instead of inlining the
source per `CreateTransaction`. Programs: `alert_open` (mint marker + OCC), `alert_bump` (OCC
only), `alert_reopen` (guarded move + OCC). One `script_reference` resolves ONE program, so the
fragment-composition (`joinScripts`) is gone; each operation is a complete parameterised script.
Bump the semver + the reference in lockstep when a program changes.

Touched: `ledgerschema` (addresses `PoolAccount`/`PoolByRulePrefix`; schema `AccountTypeAlertPool`;
`scripts.go` → `Numscripts()` library defs + var-name consts), `ledger` (`CreateTransactionInput`
→ ScriptReference; provisioner registers numscripts, `SaveNumscript` added to `provisionAPI` +
mock), `ledgerstore` (alert.go uses ScriptName+Vars). Tests updated (unit + golden numscript +
provisioner SaveNumscript ×3); it-test on a fresh `recon-it2` ledger validates the 4-type chart,
the 3 registered numscripts, and the full lifecycle. build/vet/lint(0, `--build-tags it`)/gofmt/
-race clean. Verified via `ledgerctl account-types list` (4 types incl. `alert-pool`) and
`numscripts list`/`get` (3 programs @ v1.0.0). RFC §4.1.2/§4.1.3 updated.

Finding F12 (unused exported helpers) update: `IssuedByRulePrefix` → `PoolByRulePrefix` (still
unused until step 4's filter/list work; `FilterMetadataString` idem). Keep pending step 4; drop
if unconsumed.

### Chart finalized (2026-07-03) — item / state kept separate

Reviewed whether `alert:item:*` (canonical, NORMAL) and `alert:st:{state}:*` (marker, EPHEMERAL)
should merge. **Decision: keep separate.** They resolve a genuine addressing conflict: a
Numscript CAS guard keys off address+asset, so the state must sit at an address that *changes*
per transition (open→ack→resolved) — while metadata needs a *stable* address (permanent record +
O(1) point-read). One address can't be both moving and fixed → two accounts. Bonus: EPHEMERAL
auto-purges drained state accounts, and it matches the Payments-plugin idiom (value moves between
state accounts). Unlike the pool merge (which removed a *redundant* account), this separation is
*structural* and stays.

**Considered & rejected — Option G (state-as-asset, one account):** encode state as a burnable
asset (`S_OPEN`/`S_ACK`/`S_RESOLVED`) on the item; guard via burn instead of move; counts via
`−balance(pool, S_state)`. It would cut to 3 account types (drop `alert:st:*`), ~halve live
accounts, and remove EPHEMERAL — preserving guards + counts. Rejected because at recon's low
control-plane write volume those wins are marginal, while it loses the self-describing chart
(§4.1.3) and diverges from the platform idiom, and adds a posting per transition. Revisit only if
minimising account count / removing EPHEMERAL becomes a goal. Metadata-only (no marker) stays
rejected (loses the atomic guard, §4.1.1).

**Final chart — 4 account types:** `rule:{id}` (NORMAL) · `alert:item:rule:{id}:per:{p}:fp:{h}`
(NORMAL, metadata + OCC + status mirror) · `alert:st:{state}:rule:{id}:per:{p}:fp:{h}` (EPHEMERAL,
ALERT marker) · `alert:pool:rule:{id}:per:{p}` (NORMAL, sources ALERT + OCC). Assets: `ALERT`,
`OCC` (both precision 0). This is the baseline for 3c-3.

### Phase 1 step 3c-3a — id resolution + GetAlert (2026-07-03)

The Store addresses alerts by UUID (`GetAlert`/`AckAlert`/… take an `id`), but the ledger keys
items by `rule/period/fp`. The only id→address path is a metadata lookup on the indexed `id`
field. Added: client `QueryAccounts` (streams `ListAccounts` with a `QueryFilter`, collects — for
bounded sets; step 4 adds the cursor-paginated public lists), schema `FilterAny`/`ItemPrefix`/
`ItemByRulePeriodPrefix`, store `findAlertItem`+`GetAlert`. `ledgerClient` gains `QueryAccounts`
(mock regenerated). Tested: gomock (found / not-found) + it-test resolves the opened alert by id.

| # | Sev | Finding | Status |
|---|---|---|---|
| F20 | MED | `SetMetadataFieldType` declares a field's TYPE but does **not** make it queryable — a `metadata[k]==v` filter needs an explicit `CreateIndex` (else `FailedPrecondition: index not found`). The RFC §4.3.1 wording ("SetMetadataFieldType … builds its forward index") is misleading. Fixed: the provisioner now creates the `id` account-metadata index (`schema.MetadataIndexes()`); it builds async and a query gets `codes.Unavailable` (INDEX_BUILDING) until ready — absorbed by the client retry policy. **Step 4 must add indexes for every field its lists filter on** (status, severity, rule_id, period, enabled) before executing those queries. | 🟡 id done; step-4 fields pending |
| F21 | LOW | `QueryAccounts` collects the whole stream in memory — fine for id lookup (≤1) and the per-(rule,period) sweep, but the public `ListAlerts`/`ListRules` (step 4) MUST stream with the opaque `x-next-cursor` trailer instead. | ⬜ open (step 4) |

### Phase 1 step 3c-3b — guarded transitions + active-fingerprint sweep (2026-07-03)

`internal/ledgerstore/alert_transition.go` — the guarded {ack, resolve, accept, auto-resolve}
transitions, all built on a new `alert_move` library script (a pure guarded marker move
`st:{from}→st:{to}`, no OCC — the bare source is the CAS). Each runs as one atomic, idempotent
`CreateTransaction`: the marker move + the `status` mirror / resolution / ack metadata set (and a
live snooze deleted on close) land together.

Semantics ported from the Postgres store: **Ack** OPEN→ACK (idempotent no-op on already-ACK,
`ErrNotFound` on RESOLVED); **Resolve/Accept** {OPEN,ACK}→RESOLVED (`ErrNotFound` if already
resolved; Accept requires a note); **AutoResolve** structural by (rule,fp,period), no-op `(nil,
nil)` when nothing active. `ListActiveAlertFingerprints` scans the (rule,period) item accounts by
address prefix (builtin index) and filters status client-side — the raw fingerprint lives on the
item, not the hash-only marker address, so no status index is needed.

Idempotency keys now carry an **action discriminator** (`alertActionKey("ack"|"resolve"|
"accept"|"autoresolve"|"openorupdate", …)`) so distinct operations on the same entity never share
a key (which, under the content-sensitive idempotency of F17, would conflict). Operator actions
key on the action timestamp (ack.At / resolution.At) — a gRPC retransmit dedups; a genuinely new
action (e.g. after reopen) gets a fresh key. The guard is the retransmit backstop: without the
key, a re-sent committed move would fail its CAS and surface a spurious error.

Tests: gomock for every branch (ack open→ack / no-op / not-found; resolve incl. snooze-clear +
wrong-kind + already-resolved; accept note-required; auto-resolve open→resolved / no-account /
already-resolved; active-fingerprint filter) + it-test (`TestIntegration_AlertTransitions`) driving
the ack→resolve marker moves, the re-resolve guard, auto-resolve, and the sweep against the live
ledger. Coverage `ledgerstore` 83.7%. build/vet/lint(0)/gofmt/-race clean.

### Phase 1 step 3c-3c — snooze / unsnooze (2026-07-03)

`internal/ledgerstore/alert_snooze.go` — status-neutral notification mute, metadata-only (no
marker move). **Snooze** rejects a non-future `until` and a RESOLVED alert; sets the `snooze`
metadata key on the item (a targeted LWW write, naturally retransmit-safe); re-snooze overwrites.
**Unsnooze** is idempotent: no snooze → unchanged no-op; else deletes the `snooze` key, swallowing
NotFound (already-gone = done, and gRPC-retransmit-safe). `by` is accepted but not persisted —
DELETED_METADATA has no actor field; actor attribution waits for the semantic event-log (RFC §4.4).

Tests: gomock (snooze set / past-until reject / resolved not-found; unsnooze delete / no-op) +
the it-test now drives snooze→unsnooze on the live ledger (metadata appears/clears, status stays
OPEN, second unsnooze is a no-op). Coverage `ledgerstore` 83.6%. build/vet/lint(0)/gofmt/-race clean.

**Step 3c-3 (alert lifecycle) complete.** The `LedgerStore` now covers the full alert surface
except the paginated lists (`ListAlerts`/`ListAlertEvents`) and evaluations, which are step 4 /
the deliberate no-durable-evaluations decision (RFC §4.4.2). No `var _ Store = (*LedgerStore)(nil)`
assertion yet — the interface is intentionally not fully implemented until step 4.

### Phase 1 step 3c-3 — SDLC review (consolidated, 2026-07-03)

**Scope:** `59e4d7b` + `9cc6025` + `32603fa` (3c-3a/b/c). **Checks:** `go build ./...` ✅ · `go
vet` ✅ · `golangci-lint --build-tags it` 0 issues ✅ · `gofmt` clean ✅ · `go test -race` (unit) ✅
· full it-suite green vs live ledger ✅ · `go mod tidy` clean ✅ · conventional commits ✅ · not on
`main` ✅ · no OpenAPI change (internal storage) ✅. Coverage `ledgerstore` 83.6% (>80%).

**Regression:** the whole diff is **additive** — new files + additive methods on the `ledgerClient`
/ `provisionAPI` interfaces (ledger-store-only). `internal/storage` (Postgres) is untouched → no
regression to the live path. `OpenAlertResult`/`Store` shapes unchanged. No CRITICAL/HIGH.

**Functionality:** transitions match the Postgres store's observable semantics (verified
method-by-method against `internal/storage/alert.go`): ack no-op/not-found, resolve/accept
active-only + snooze-clear, auto-resolve structural no-op, snooze future-only, unsnooze idempotent.

| # | Sev | Finding | Status |
|---|---|---|---|
| F22 | LOW | On **concurrent** transitions the ledger CAS loser gets a raw `FailedPrecondition` (guard miss), where Postgres (SELECT FOR UPDATE) yields a clean no-op / `ErrNotFound`. The store pre-checks status, so this only bites a genuine race; operator actions are low-concurrency and evaluation-driven auto-resolve is serialized per rule (RFC §5.1). Future: on a guard-miss, re-read and map to no-op/`ErrNotFound`. | ⬜ open (rare; deferred) |

**Verdict:** step 3c-3 is complete and solid. Open follow-ups are all deferred/non-blocking:
F20 (step-4 query indexes), F21 (cursor pagination for public lists), F22 (concurrent-CAS error
shape). Next: step 4 (filter translator + `ListRules`/`ListAlerts` with cursor pagination).

### Phase 1 step 4 — filter translator + ListRules/ListAlerts (SDLC review, 2026-07-03)

`internal/ledgerstore/filter.go` — translates recon's `go-libs/query.Builder` to a
`commonpb.QueryFilter`. The Builder's node types are unexported and `Walk()` flattens the tree, so
we go through its JSON form (Builder marshals to the `{$and|$or|$not|$match|…}` shape) and recurse,
preserving the boolean structure. Per-resource leaf mappers: alert keys → metadata (id/status/
severity/fingerprint/rule_id/period) or datetime `IntCondition` range (first/last seen); rule
`id` → address, others → metadata/bool/datetime. Unsupported key/operator/type combinations
return `storage.ErrInvalidQuery` (no silent mis-mapping). Datetime values are RFC3339 strings →
int64 micros (matches how the ledger stores + range-queries datetime metadata).

`internal/ledgerstore/pagination.go` + `ListRules`/`ListAlerts` — the ledger lists by address with
an opaque cursor; recon's Store is offset-paginated and time-ordered. We fetch the full matching
set (`QueryAccounts`, now cursor-following — see F below), decode, sort (rules created_at DESC,
alerts last_seen_at DESC), then offset-slice, emitting `bunpaginate.Cursor` with previous/next
encoded exactly like `bunpaginate.usingOffset` so recon's HTTP layer round-trips them unchanged.

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt/-race clean; coverage `ledgerstore`
81.6%, `ledgerschema` 85.5% (>80%); conventional commit; not on `main`; no OpenAPI change; additive
(Postgres path untouched). it-test `TestIntegration_Lists` validates filter translation + indexes
+ sort + offset paging + combined AND filters (ruleID + status) against the live ledger. No
CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F20 | — | **Resolved.** The provisioner now creates the account-metadata index for every filtered field (id, status, severity, rule_id, period, fingerprint, first/last_seen_at, name, template_kind, enabled, created/updated_at). Note: right after provisioning *new* indexes the first filtered query can briefly exceed the retry budget while the index builds (INDEX_BUILDING→Unavailable); it self-heals on retry (observed once, then stable). | ✅ resolved |
| F12 | — | **Resolved.** `FilterMetadataString` is now consumed by the filter translator; `PoolByRulePrefix` remains the only speculative helper (drop if unused by GA). | 🟡 mostly |
| F23 | MED | `ListRules`/`ListAlerts` fetch the **whole matching set** to sort + offset-slice client-side (the ledger streams address-ordered, no server-side time sort or offset). Cheap for filtered lists, O(matches) for an unfiltered one. A cursor-based Store interface + server-side ordering (or an ordered read index) removes it. Supersedes F21. | ⬜ open (deferred) |
| F24 | LOW | Datetime filters accept only RFC3339 **string** values (numeric epoch values are rejected). Matches how clients send timestamps; revisit if a caller sends epoch numbers. | ⬜ open (POC) |

### Post-step-4 — per-rule source pool + read-after-write finding (2026-07-03)

**Chart refinement — pool keyed by rule, not rule+period** (`alert:pool:rule:{ruleId}`). The pool
is only a mint source (+ an optional, currently-unread gauge); the period scoping added
O(#rules×#periods) NORMAL accounts (never purged) for a gauge already derivable by aggregating the
EPHEMERAL `st:` markers (live count — how `PQOpenCount` works) or item OCC (occurrences). Source
footprint drops to **O(#rules)**. Considered `@world` (STRICT-exempt, verified — drops the pool
type entirely) but kept a declared per-rule pool for a self-describing chart. Scripts unchanged
(only the `$pool` address the store passes changes); `PoolByRulePrefix` dropped (a rule now has one
pool, nothing to aggregate). Chart stays 4 types. RFC §4.1.2 updated.

| # | Sev | Finding | Status |
|---|---|---|---|
| F25 | MED | The ledger's read-side **metadata index is eventually consistent** with writes: a metadata-filtered read (GetAlert-by-id, ListRules/ListAlerts) right after the write may briefly not see it. The **machine path is unaffected** — `AutoResolveAlert` + the sweep read by structural address (`GetAccount`), which is consistent; only the **operator path** (id-resolution) uses the index, and it is human-paced (ms lag ≪ operator reaction). Surfaced as an it-test flake (immediate GetAlert after open); fixed with `require.EventuallyWithT`. A strict production fix would bounded-retry `findAlertItem` on miss. (This entry originally proposed threading `ReadOptions.min_log_sequence` from the write into the read; that field was removed from the read contract by ledger EN-1946 — reads now self-align to the fixed Raft horizon of their main-store snapshot, so the knob no longer exists.) | ⬜ open (deferred; POC-safe) |

### Phase 1 step 5a — checkpoint mechanism (SDLC review, 2026-07-03)

The ADR-002 core (read A and B at one globally-consistent cut) built as a standalone, tested
component — **without** touching the engine or Postgres (scope: "mechanism first"). The engine
`LedgerResolver` interface flip + `Evaluation` anchor + service acquisition move to step 6, done
behind the dual-run flag (step 5b).

- **Client**: `AggregateVolumes(ledger, filter, checkpointID)` (per-asset input−output),
  `CreateQueryCheckpoint` (returns id + pinned max_sequence, read from the `CreatedQueryCheckpointLog`
  in the Apply response), `DeleteQueryCheckpoint` (NotFound-tolerant).
- **`Checkpoint` lifecycle** (`checkpoint.go`): `AcquireCheckpoint` → `Release` (create → use →
  delete; checkpoints aren't auto-cleaned and pin SSTs, so the caller owns the lifecycle).
- **`CheckpointReader`** (`resolver.go`): `AggregateBalance(ctx, ledger, query, checkpointID)` —
  signature mirrors the future `engine.LedgerResolver` with checkpointID replacing pit, so it drops
  into the engine at step 5b. Translates the data-ledger source query (`{$match:{address|metadata[k]}}`)
  via the shared `schema.TranslateQuery`.
- **Query translator factored to `ledgerschema`** (`query.go`: `TranslateQuery` + the and/or/not
  walker), shared by the recon Store (`alertLeaf`/`ruleLeaf`) and the data-ledger reader
  (`dataLedgerLeaf`) — DRY; `FilterAddressExact` added for exact-account matches.

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt/-race clean; coverage `ledgerschema`
82.1%, `ledgerstore` 82.2% (>80%); `ledger` 32.7% is the it-tested gRPC wrapper (F3). it-test
`TestIntegration_CheckpointConsistentReads` proves the consistent cut end-to-end: two ledgers read
equal at one checkpoint; a later write to A leaves the checkpoint read frozen (100) while the live
read diverges (150). No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F26 | MED | Checkpoint **lifecycle ownership** is the caller's: an evaluation must `Release` its checkpoint or it leaks (pins SSTs → disk growth). Step 5b/6 must `defer Release` with a cancellation-surviving context, and add a bounded reaper/ring for crash-orphaned checkpoints (ADR-002 §7). | ⬜ open (step 5b/6) |
| F27 | LOW | `AggregateVolumes` reads are eventually consistent live (same class as F25); the it-test waits via `require.EventuallyWithT` before pinning the checkpoint so the snapshot includes the writes. Checkpoint reads themselves are deterministic (frozen snapshot). | ⬜ noted |

### Step 6 — scope decisions (2026-07-04)

The owner steered step 6 away from the handoff's "composite store + dual-run flag" framing. Decisions
(these reshape the whole step — recorded here as the source of truth):

1. **Postgres-free goal.** The ledger becomes the **sole `Store`**; there is no composite (Postgres
   for some domains + ledger for others) and no dual-run/bascule flag. Reconciliation becomes
   stateless. This collapses the RFC's phased "Phase 3 = drop Postgres" into step 6a.
2. **Drop legacy `/policies` + cash-pool.** The V0 policy = "ledger accounts vs a Payments pool"
   (`models.Policy` = `{LedgerName, LedgerQuery}` vs `{PaymentsPoolID}`). Now that Payments sync lives
   in a ledger (ledger-connect), reconciliation is **Ledger↔Ledger**, so the standalone policy/cash-pool
   concept no longer holds — it is a `source_parity(ledgerA, ledgerB)` **rule**, not a storage surface.
   Confirmed in code: `source_parity`'s doc already states it "expresses ledger↔pool (today's
   `ledger_vs_pool_drift` use case), ledger↔ledger, and pool↔pool". → remove routes, handlers,
   `Policy`/`Reconciliation` models, the 7 legacy Store methods, and the `ledger_vs_pool_drift`
   template (subsumed). Retiring the `/policies` API ≠ losing pool comparison: `source_parity` keeps
   `SourcePaymentsPool` as a Tier-2 side for the transition.
3. **Templates kept:** `source_parity` (the Ledger↔Ledger reconciliation core), `ledger_invariant`
   (single-ledger net-to-zero), `account_threshold` (single-ledger threshold). Dropped:
   `ledger_vs_pool_drift`.
4. **Evaluations non-durable (RFC §4.4.2, option A+D).** Drop `Create/Get/List Evaluation` + the
   `/evaluations` routes; `EvaluateRule` records `last_evaluation` (result/pit/evidence/cost) onto the
   alert (and/or `rule:{id}`), not a durable table. Queryable run-history → a sink later (Phase 3+).
   **Side effect:** removes the cross-store `inTx` problem — there is no separate evaluation write to
   keep atomic with the alert transitions; correctness rests on idempotency + guards (RFC §5.1).
5. **`ListAlertEvents` deferred** — returns empty + a documented TODO; history rides the `_recon`
   `SAVED_METADATA` stream / a sink in Phase 3-4 (§4.4). Machine + operator paths don't depend on it.
6. **6b loses its Postgres migration.** With no `evaluation` table, the `checkpointID` anchor lands on
   `alert:item` (`last_evaluation` metadata), not a new column — migration #10 evaporates; 6b is purely
   an engine change.
7. **Sequencing:** 6a (non-invasive: transport → simplification/interface-shrink → ledger-only wiring +
   Postgres removal) as its own reviewed increments, then 6b (engine flip) separately, with the
   resolver-interface design fork (split interfaces vs `ReadAnchor` union) settled at that point.

### Phase 1 step 6a-1 — secure ledger transport (SDLC review, 2026-07-04)

`internal/ledgerauth` — Ed25519/EdDSA JWT request signing (`TokenProvider` as gRPC
`PerRPCCredentials`) + `TLSConfig.Build` + `Config.Build` (assembles creds + per-RPC dial options and
enforces **F2**: refuse a plaintext transport unless `AllowInsecure` is explicitly set). Ported from
ledger-connect's `internal/auth`; named `ledgerauth` to avoid colliding with `go-libs/auth`. **Not
yet wired** — the fx provider + flags land in 6a-5 when the `LedgerStore` consumes the client (mirrors
5a's mechanism-first split). `ledger.NewClient(address, creds, dialOpts...)` is already the matching
signature.

**Checks:** build/vet/`golangci-lint` (0)/gofmt/-race clean; coverage `ledgerauth` **94.0%** (>80%);
conventional commit `feat(ledger-v3)`; not on `main`; additive (no existing code touched → no
regression to the Postgres path); no OpenAPI change (internal transport); `go mod tidy` clean
(`go-jose/go-jose/v4` promoted to a direct dep). Unit tests cover token sign/verify/god-claim/expiry/
metadata/seed-parsing (raw+hex+invalid), TLS build/CA/mTLS/errors, and the F2 guard
(refuse-by-default / opt-in / TLS / signing-over-TLS / signing-over-insecure / key XOR / malformed key).
No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F2 | HIGH | Secure transport (TLS + Ed25519 signing) + refuse-insecure-outside-dev. **Enforcement half done here** (`Config.Build` + `ErrInsecureTransport`, tested). Wiring half (serve.go flags + fx provider constructing the client from config) lands in **6a-5**. | 🟡 enforcement done; wiring in 6a-5 |
| F2-a | LOW | `RequireTransportSecurity()=false` + `god=true` claim inherited from ledger-connect → tokens are full-privilege and usable over plaintext; mitigated by the F2 guard (plaintext needs explicit `AllowInsecure`) + 5-min TTL. The signing key is a high-value secret (deployment concern). | ⬜ noted |
| F2-b | LOW | `TLSConfig.InsecureSkipVerify` = encrypted-but-unauthenticated TLS (MITM risk); its own explicit flag, dev-only. Flag in ops docs. | ⬜ noted |
| F2-c | LOW | No bufconn integration test proving the dial options attach to a live gRPC conn (ledger-connect has `grpc_test.go`); exercised by the 6a-5 wiring instead. Mirrors F3. | ⬜ deferred (6a-5) |

### Phase 1 step 6a-2 — drop legacy pool/policy surface + ledger_vs_pool_drift (SDLC review, 2026-07-04)

Removes the entire legacy vertical (see "Step 6 — scope decisions" #2/#3): API routes (`/policies*`,
`/reconciliations*`) + handlers; `CreatePolicy…ListReconciliations` from the `Store` and `backend.Service`
interfaces; `Policy`/`Reconciliation` models + Postgres stores + tests; the now-dead `service/utils.go`
balance helpers and `storageError`; and the `ledger_vs_pool_drift` template (subsumed by `source_parity`,
whose own doc already names the ledger↔pool case). Registry: `source_parity` + `ledger_invariant` +
`account_threshold`. `openapi.yaml` legacy paths + components removed (re-validated: YAML parses, no
dangling `$ref`s). Interface shrinks 28 → 21 methods.

**Orchestration tests converted drift → `source_parity(ledger, pool)`.** These test the service's
evaluate→alert lifecycle (open/update/auto-resolve/reopen/period-scoping), with the template incidental.
`source_parity` checks `abs(left − right)` vs drift's `abs(ledgerSign·ledger + pool)` (ledgerSign +1), so
the pool fixtures are negated: `abs(ledger − (−pool)) == abs(ledger + pool)` preserves **every** PASS/FAIL
and the `asset:USD/2` fingerprints (verified: `source_parity` aggregate unions assets, missing→0, tol
default 0, `<=`, `fingerprintFor("asset",asset)`). Negating the pool is also the natural parity framing
(the magnitude the ledger should match). `service_test.go` deleted (its `mockStore` only served the
removed legacy tests; `v1_orchestration_test.go` has its own `fakeV1Store`).

**Checks:** build/vet/`golangci-lint --build-tags it` (0 issues)/gofmt clean (the 4 pre-existing
gofmt-dirty files — `engine/{budget,source,types}.go`, `templates/ledger_invariant.go` — are untouched
by this step); `-race` unit tests green for `api`/`service`/`templates`/`models`; `storage` unit tests
need Docker (env-unavailable, unaffected by this change); conventional commit; not on `main`; **OpenAPI
updated** to match the removed routes; mock regenerated (`go generate ./internal/api/backend/`). No
CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F28 | — | **Resolved (6a-2b, `7acda74`).** Deleted `v1-vs-legacy.md` + purged the legacy `/policies`/`ledger_vs_pool_drift` references across README/prd/technical docs (incl. the POLICY/RECONCILIATION ER entities in architecture.md). Historical records (ADR-001, RFC, this log's history, v1-stories drafts) keep their references intentionally. | ✅ resolved |

### Phase 1 step 6a-3 — evaluations non-durable (SDLC review, 2026-07-04)

Evaluations are a deterministic projection, not a durable queryable entity (RFC §4.4.2). Removed the
**read surface**: `GET /evaluations` + `GET /evaluations/{id}` routes/handlers, the dead
`getPaginatedQueryOptionsEvaluations` helper, the two endpoint tests, and `GetEvaluation`/
`ListEvaluations` from both the `Store` and `backend.Service` interfaces (+ service passthroughs +
`fakeV1Store` stubs). `openapi.yaml`: `/evaluations` paths + `Evaluations` response +
`EvaluationsCursorResponse` schema + `EvaluationID` param removed; `Evaluation` + `EvaluationResponse`
kept (`POST /rules/{id}/evaluate` still returns them). Store interface 21 → 18.

**Key call — `CreateEvaluation` kept (not removed).** The FK `alert_last_eval_fk`
(`alert.last_evaluation_id NOT NULL → evaluation.id`) means dropping the evaluation *insert* while
Postgres is still the live store would break every alert insert. So `CreateEvaluation` stays in the
interface: Postgres keeps persisting the row (FK satisfied, `EvaluateRule` unchanged) until the
ledger-native store no-ops it in 6a-5 — no broken interim. "last_evaluation on the alert" (the RFC
default) is already satisfied by `driveAlerts` writing `Evidence` + `LastEvaluationID`. This refines
the handoff's "drop Create/Get/List + EvaluateRule writes last_evaluation" — the Create drop + the
EvaluateRule change land in 6a-5 with the Postgres removal, not here.

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit tests green
(api/service/templates/models + all ledger* packages); conventional commit; not on `main`; OpenAPI
updated (re-validated: parses, no dangling `$ref`s); mock regenerated. `storage` untouched (Docker-
gated). No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F29 | LOW | `internal/storage/evaluation.go`'s read methods (`GetEvaluation`/`ListEvaluations` + `evaluationQueryContext`/`buildEvaluationListQuery` + `GetEvaluationsQuery`/`EvaluationsFilters`) are now unreferenced by the interface — dead but self-consistent (their own `evaluation_test.go` still exercises them, and `rule_test.go` uses `GetEvaluation`). Swept wholesale with the Postgres package in **6a-5**. | ⬜ open (6a-5) |

### Phase 1 step 6a-5a — wire LedgerStore as sole Store, DB-less boot (SDLC review, 2026-07-05)

The flip: the ledger-native code (additive-but-unwired since step 0) becomes the live storage; the
server boots with **no database**.

- **`LedgerStore` completes `service.Store`** (`adapters.go`): `Ping` (bounded read of the
  control-ledger `world` account), `CreateEvaluation` (no-op — non-durable, 6a-3), `ListAlertEvents`
  (empty + TODO for the Phase-3 SAVED_METADATA sink — **this is 6a-4**, folded in here). The
  `var _ service.Store = (*ledgerstore.LedgerStore)(nil)` assertion lives in `cmd/ledger.go` (wiring
  seam) so the storage layer doesn't depend on the service layer.
- **`cmd/ledger.go`** — `ledgerClientModule`: builds the `ledger.Client` via `ledgerauth.Config.Build`
  (**closes the wiring half of F2** — TLS + Ed25519 signing, refuses insecure unless
  `--ledger-insecure`), binds `LedgerStore` as `service.Store`, provisions the control-ledger at
  startup (idempotent OnStart hook). New `--ledger-*` flags; control-ledger name defaults to
  `ledgerschema.DefaultControlLedger` ("reconciliation").
- **`cmd/serve.go`** drops `bunconnect`/`storage.Module` → DB-less. **`api/module.go`** takes the
  Store from the ledger module and drops the alert-event publisher (delivery → ledger sink in Phase 3,
  per the owner's decision — interim webhook-event gap accepted).

**Verified end-to-end** against a live Ledger v3 (`127.0.0.1:8888`): (1) boot **without**
`--ledger-insecure` is refused with `ErrInsecureTransport` through the full fx graph (F2); (2) **with**
it, the server boots DB-less, the OnStart hook provisions the control-ledger, and `/_healthcheck`
returns `{"default":"OK"}`; (3) `ledgerctl account-types list` on the freshly-provisioned ledger shows
the finalized **4-type chart** (alert-item/alert-pool NORMAL, alert-state EPHEMERAL, rule NORMAL).

**Checks:** build/vet/`golangci-lint --build-tags it` (0, incl. `cmd/`)/gofmt clean; `-race` unit
tests green across all wired packages; conventional commit; not on `main`; no OpenAPI change (wiring
only). No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F2 | — | **Resolved.** Enforcement (6a-1) + wiring (6a-5a): the server refuses an insecure ledger transport unless `--ledger-insecure` is set; TLS + Ed25519 signing wired from `--ledger-tls-*` / `--ledger-auth-*`. Proven end-to-end (boot-refusal + secure-path smoke). | ✅ resolved |
| F30 | LOW | `internal/events` (watermill alert-event publisher) is now unimported dead code (its only consumer, `provideAlertEventPublisher`, was removed). Swept with the Postgres deletion in 6a-5b, or when the Phase-3 ledger sink replaces it. | ⬜ open (6a-5b) |
| F31 | LOW | `Ping` reads `world` with `context.Background()`+5s; `Store.Ping()` is currently uncalled (the `/_healthcheck` uses a static check), so it's a latent contract impl. If wired to health later, confirm `world` reads cleanly on a fresh ledger. | ⬜ noted |

### Phase 1 step 6a-5b — delete Postgres, extract internal/store (SDLC review, 2026-07-05)

Removes the now-dead Postgres layer (server already boots DB-less since 6a-5a). **Reconciliation is
Postgres-free and stateless.**

- **New leaf package `internal/store`** (4 files, no ORM deps — bunpaginate + go-libs/query only):
  the storage-agnostic contract types the `Store` interface + `LedgerStore` share —
  `PaginatedQueryOptions`+`NewPaginatedQueryOptions`, `{Rules,Alerts,AlertEvents}Filters` +
  `Get*Query` + `New*Query`, `OpenAlertInput`/`OpenAlertResult`, `RulePatch`, and the
  `ErrNotFound`/`ErrInvalidQuery` sentinels. **Resolves F16.**
- **Deleted:** all of `internal/storage` (bun impl + migrations + `Storage`/`RunInTx`/
  `AlertEventPublisher` + tests — **resolves F29**), `internal/events` (dead after 6a-5a —
  **resolves F30**), and the DB/migrate plumbing in `cmd` (`migrate.go`, `--auto-migrate`,
  `newMigrate`). `Service.inTx` simplified to `fn(ctx, s.store)` (idempotent store, no cross-store tx).
- Swept `storage.` → `store.` across **29 files** (incl. the `scheduler` package, which also consumed
  the moved types). One name-collision handled: files with a local `store` var (the `inTx`/`driveAlerts`
  param → renamed `st`; ledgerstore tests → aliased `recstore`).

**Checks (re-verified independently):** build/vet/`golangci-lint --build-tags it` (0, incl. `cmd/`)/
gofmt clean (only the 4 pre-existing dirty engine/template files remain, untouched); `-race` unit tests
green across api/service/ledgerstore/ledger/ledgerschema/ledgerauth/store/scheduler; **fresh** ledger
it-tests (`-p 1 -count=1`) pass against the live ledger; **DB-less boot smoke** re-run — server
provisions the control-ledger and serves `/_healthcheck` `{"default":"OK"}`. Net **−3522 lines**.
Conventional commit; not on `main`; no OpenAPI change. No CRITICAL/HIGH.

**Step 6a is complete.** The server runs entirely on the control-ledger (`_recon`): rules + alert
lifecycle on the ledger, evaluations non-durable, alert-events deferred to a Phase-3 sink, secure
transport (F2). `CheckpointReader` still stands ready for the 6b engine flip.

### Step 6b — resolver design fork DECIDED (2026-07-06): Option C

The fork deferred at 6a (A: two resolver interfaces + per-source dispatch vs B: `ReadAnchor` union) was
put to the owner with a third option surfaced on a close re-read of ADR-002 §6. **Owner chose C.**

- **What §6 literally says:** *"Interface change: `LedgerResolver.AggregateBalance(…, pit)` →
  `(…, checkpointID)`; same for `ListAccounts`. Tier-2 resolvers keep their PIT/latest semantics."* —
  i.e. flip **the single** ledger interface; the concrete Tier-2 resolver is the payments **pool**
  (`PoolBalanceLatest`, already its own interface).
- **Why A/B were dropped:** both exist to preserve a Tier-2 **ledger** path (`SDKLedgerResolver` + pit).
  Phase 1 constructs **no such source** — a `ledger` source is just `{ledger, query}` with no
  cross-cluster marker, and cross-cluster ledger recon is ADR-002 §11 "revisit" (future). A's second
  interface + B's union both encode a distinction nothing uses. The prior handoff cited A as "matches
  §6"; the precise reading is that **C** matches §6, and A generalises beyond it. Re-introduce A at §11.
- **What C means concretely:** the Tier-1/Tier-2 split is the **existing `SourceKind` switch**
  (`resolveBalances` / `SourceSpec.resolve`): `ledger` → checkpoint (`CheckpointReader`), `pool` →
  latest (`SDKPaymentsResolver`, unchanged). No tier flag on `Source`. `SDKLedgerResolver` retired.
  Live read path today is still SDK+pit (`provideResolvers` wires both resolvers off the SDK) — 6b-2
  swaps the ledger side to the gRPC `CheckpointReader` via the `internal/ledgerresolver` adapter.

### Phase 1 step 6b-1 — CheckpointReader.ListAccounts + streaming QueryAccountsFunc (SDLC review, 2026-07-06)

The per-account read side of the checkpoint reader — the last mechanism piece before the engine flip
(mirrors the 5a / 6a-1 "mechanism-first, not yet wired" split).

- **`Client.QueryAccountsFunc`** streams matched accounts and invokes a callback per account; a non-nil
  callback error aborts the stream verbatim. `QueryAccounts` is now a thin collect-all wrapper over it
  (signature + behaviour unchanged → `ledgerstore` untouched). This is also the streaming seam that
  could later close **F23** for the public lists.
- **`CheckpointReader.ListAccounts(ledger, query, checkpointID, limit)`** reads each matched account's
  per-asset balance frozen at a checkpoint, enforcing the accounts budget **mid-stream** (errors at
  `limit+1`, never truncates — no fetch-all; strictly better than the retired SDK path). Returns the
  engine-free **`ledger.Account`** `{Address, Ledger, Metadata, Balances}` so `internal/ledger` stays a
  leaf; the engine adapter (6b-2) maps it to `engine.Account`. `volumeBalance` prefers the ledger-
  provided `Balance` else `input − output` (mirrors the SDK resolver); metadata via `commonpb.MetadataToMap`.

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit + fresh it-suite
(`-p 1`) green; conventional commit; not on `main`; no OpenAPI change; `internal/ledger` confirmed
engine-free. Coverage `ledger` 34.1% (↑ from 32.7%) — the package is the it-tested gRPC wrapper (F3);
the pure logic added (`volumeBalance`/`accountFromProto`/`decimalBig`) is unit-tested, the streaming/
budget path is it-tested (`TestIntegration_CheckpointListAccounts`: frozen per-account snapshot, budget
abort, write-after-checkpoint invisibility). No CRITICAL/HIGH/MEDIUM.

| # | Sev | Finding | Status |
|---|---|---|---|
| — | LOW | `MetadataToMap` keeps only `StringValue`-typed metadata (bool/datetime dropped). Matches the SDK path + existing `ledgerstore` usage; data-ledger metadata filtering is server-side so the returned `Metadata` map is informational. | ✅ acceptable, noted |
| F23 | — | **Partially mitigated** for the resolver read path (`ListAccounts` bounds memory to `limit+1` via `QueryAccountsFunc`). Public `ListRules`/`ListAlerts` still collect-all via `QueryAccounts` → F23 stays open there, but the streaming seam to fix it now exists. | ⬜ open (lists) |

### Phase 1 step 6b-2 — engine flip to checkpoint-anchored reads (SDLC review, 2026-07-06)

The invasive kernel flip (Option C). Data-ledger reads move from SDK+pit to the gRPC control-plane at a
query checkpoint (ADR-002 §6): one checkpoint pinned per evaluation is a globally consistent cross-ledger
cut, so a ledger↔ledger rule reads both sides skew-free.

- **Engine:** `LedgerResolver.AggregateBalance`/`ListAccounts` `pit time.Time` → `checkpointID uint64`.
  `EvalInput` is now `{CheckpointID, PIT}`; the SafetyMargin *subtraction* is gone (a checkpoint is an
  atomic cut and pools read latest, so the PIT-race guard has no consumer left). `pitPerSource` is
  **Tier-2-only** — ledger sources are anchored by the shared checkpoint, so a ledger↔ledger evaluation
  records an empty map; only pool sources record a PIT (§10.1). `Source.PIT` removed (dead after flip).
  `SDKLedgerResolver` retired; `engine.SDKClient` trimmed to the pool read (`SDKPaymentsResolver` stays).
- **Adapter + wiring:** new leaf-bridge `internal/ledgerresolver` wraps `ledger.CheckpointReader` and
  maps `ledger.Account`→`engine.Account`, keeping `internal/ledger` engine-free AND `internal/api/service`
  ledger-free. `provideResolvers` backs `Ledger` with the checkpoint reader over `*ledger.Client`.
  `EvaluateRule` pins ONE checkpoint per eval (Acquire→Evaluate→Release; Release on a
  cancellation-surviving ctx so a cancelled/expired eval still frees the SST-pinning checkpoint — **F26**).
  `service.Checkpointer` (acquire→release-func) abstracts it; the impl is wired in `cmd` (probe ledger =
  control-ledger flag) so the service layer takes no `internal/ledger` dependency.
- **Checks:** build/vet(+`-tags it`)/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit green
  (engine/templates/api/service/ledgerresolver/ledger/ledgerstore/scheduler); full it-suite +
  **end-to-end** `TestIntegration_EvaluateAtCheckpoint` (CreateRule → write two live data ledgers →
  EvaluateRule at a real pinned checkpoint → PASS/no-alert, then imbalance → FAIL/alert; stable ×3);
  DB-less boot smoke. Conventional commit; not on `main`; no OpenAPI change. Net −48 LOC. No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| F32 | MED | **Checkpoint read-index materializes asynchronously.** `CreateQueryCheckpoint` commits the id via Raft immediately, but the ledger's index-builder builds the checkpoint's (global) read index afterwards; a read in that ~100–130ms window fails with a **non-retryable gRPC `Unknown`** — the server logs "opening checkpoint read index … does not exist" but returns only "unknown server error", so the client cannot match+retry at the read site. Older it-tests passed on timing luck; the control-ledger's concurrent index backfill widens the window. **Fixed in recon:** `AcquireCheckpoint(ctx, probeLedger)` now probes the control ledger at the new checkpoint (bounded ~5s) until readable, then returns a usable snapshot (deletes it on timeout — no leak). Also observed server-side: "creating read index checkpoint N: link …sst: no such file" (SST compacted between snapshot+link) → index-builder retries and succeeds. **Proper fix is upstream** (ledger should return a retryable code, or block create until materialized) — recommend filing a ledger issue. | 🟡 mitigated in-recon; upstream follow-up |
| — | LOW | `EvaluateRuleRequest.SafetyMargin` now inert (checkpoint atomic; pool latest) but still populated by API/scheduler. Accepted-but-ignored interim; wire/API/OpenAPI removal → **6b-2b**. | ⬜ 6b-2b |
| — | LOW | Checkpoint **anchor not persisted**: fresh-per-eval + immediate Release ⇒ the `checkpointID` points at a deleted checkpoint, so recording it has little value; the durable break evidence (the numbers) is the audit (§8). Replay-reproducibility needs retained/scheduled checkpoints (§7) — Phase-2+/6b-3. | ⬜ noted |

### Phase 1 step 6b-2b — remove inert SafetyMargin (SDLC review, 2026-07-06)

`SafetyMargin` was the ledger-PIT in-flight-commit guard; checkpoint reads (6b-2) are an atomic cut and
pools read latest, so nothing consumes it. Removed end-to-end: `models.Schedule` field (+ the custom
`Marshal/UnmarshalJSON` + `scheduleWire` that existed only to translate it — `Schedule` now uses the
default encoder), `EvaluateRuleRequest` field, the API request field + `defaultEvaluateSafetyMargin` +
its parse/validate, the scheduler passthrough, and the `openapi.yaml` field on `Schedule` +
`EvaluateRuleRequest`. Persisted rules with a stale `safetyMargin` in their serialized schedule decode
cleanly (unknown JSON field ignored) — no migration (Postgres is gone). **Checks:** build/vet/lint(0)/
gofmt clean; `-race` unit green (models/api/service/scheduler/ledgerstore); OpenAPI leaf-removed (siblings
intact); conventional commit; not on `main`. Net −139 LOC. Obsolete tests removed (schedule wire test
rewritten to the plain shape; the two `safetyMargin` 400-validation handler tests deleted). No findings.

### Phase 1 step 6b-3 — checkpoint reaper for crash orphans (SDLC review, 2026-07-06)

Closes the remaining **F26** gap. The deferred cancellation-surviving Release (6b-2) covers ctx
cancel/timeout; a hard crash between Acquire and Release still leaks a checkpoint (not auto-cleaned, pins
SSTs). Recon can't enumerate cluster checkpoints (`ListQueryCheckpoints` is `ClusterService`; the client
wraps `BucketService`) and the cluster is shared, so it reaps only checkpoints it created:

- **Registry** on the control ledger (`internal:checkpoints`, one `cp:<id>` = unix-seconds metadata key;
  undeclared dynamic keys, stored as-is, permitted under AUDIT). `AcquireCheckpoint` records; `Release`
  forgets (only after the checkpoint delete succeeds — a failed delete keeps the entry for retry). Both
  best-effort at the call site (a missed record risks only one un-reaped orphan; never fails an eval).
- **`ReapOrphanedCheckpoints(ledger, olderThan, now)`** deletes registered checkpoints older than
  `olderThan` and clears their entries. **Age-thresholded (15m ≫ 30s MaxWallClock)** so a live
  evaluation's checkpoint — even another instance's, on the shared control ledger — is never reaped. Run
  at startup, folded into the provisioner OnStart (after the control ledger exists); never fails boot.

**Checks:** build/vet/lint(0, `--build-tags it`)/gofmt clean; `-race` unit green; it-test
`TestIntegration_ReapOrphanedCheckpoints` (aged orphan reaped+forgotten, fresh entry retained, re-reap
no-op) on a fresh isolated control ledger; full it-suite (ledger/ledgerstore/service) + DB-less boot smoke.
Conventional commit; not on `main`; no OpenAPI change.

| # | Sev | Finding | Status |
|---|---|---|---|
| F26 | — | **Resolved.** Cancellation-surviving Release (6b-2) + startup age-thresholded reaper (6b-3). | ✅ resolved |
| — | LOW | Reaper is **startup-only** — orphans clean on the next boot (aligns with crash→restart under an orchestrator). A long-lived instance that never restarts won't reap its own orphans until it does; acceptable since deferred Release covers the common path. A periodic reaper can be added if needed. | ⬜ noted |

### Event delivery step ED-1 — self-describing alert transition events (SDLC review, 2026-07-06)

First post-Phase-1 step (RFC §4.4, "delivery now"). Stamps a `last_transition` envelope
(`{type: reconciliation.alert.<t>, subject, alertID, prevStatus, newStatus, occurredAt, correlationID,
payload}`) into `alert:item` metadata on every transition, so each ledger log entry for that write is
self-describing for an event-sink consumer — `COMMITTED_TRANSACTION` for lifecycle moves (open/ack/
resolve/accept/auto-resolve), `SAVED_METADATA`/`DELETED_METADATA` for snooze/unsnooze. Stamped at all 7
write paths by adding the key to the existing atomic metadata write (zero extra round-trips). The key is
**undeclared** (like `label.*`) → no chart change, no it control-ledger bump. `correlationID` = the
evaluation id for eval-driven transitions (open/occurred/reopened/auto-resolved), empty for operator
actions (ack/resolve/accept/snooze/unsnooze). Added **`Client.ApplyMetadata`** (atomic set+delete) so
unsnooze records the transition (now attributing the actor `by`) and clears the snooze key in one batch;
`SaveAccountMetadataValues` refactored to share the add-request builder.

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit (envelope shape +
operator-vs-eval correlation; snooze/unsnooze mock expectations updated) + full it-suite incl.
`TestIntegration_TransitionEventStamped` (opened→acknowledged envelopes on the live ledger); conventional
commit; not on `main`; no chart/OpenAPI change; mock regenerated. No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| — | LOW | `last_transition` is LWW — the account holds only the latest transition; full history is the log's ordered sequence of these writes (read via the sink), consistent with the deferred `ListAlertEvents`. | ✅ by design |
| — | LOW | `occurred` covers both OPEN→OPEN (repeat) and ACK→OPEN (resurface); `prevStatus` disambiguates for consumers. | ✅ acceptable |
| F17 | — | Envelope derives from occurrence/evidence state already in the batch, so it doesn't materially widen the content-sensitive-idempotency window. | ⬜ unchanged |

### Event delivery step ED-2 — provision the ledger events sink (SDLC review, 2026-07-06)

Restores alert-event delivery (dropped at 6a-5a) via the ledger's native HTTP webhook sink — no
recon-owned message bus. `Client.{Add,Remove,Get}EventsSink` over `BucketService` (Apply
`Request_AddEventsSink` + the `GetEventsSinks` RPC). Boot-provisions the `reconciliation` webhook sink in
the provisioner OnStart **when `--events-sink-url` is set** (`--events-sink-secret` optional), with
`event_types = [COMMITTED_TRANSACTION, SAVED_METADATA, DELETED_METADATA]` — the three types carrying alert
transitions (lifecycle moves are transactions; snooze/unsnooze are metadata). Unset URL → no sink
(dev/test quiet). `AddEventsSink` swallows `AlreadyExists` (idempotent boot re-provision, matching
CreateLedger et al.).

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit + full it-suite incl.
`TestIntegration_EventsSink` (add → get → idempotent re-add no-op → remove → double-remove no-op);
**boot smoke** with `--events-sink-url` — the boot log + `ledgerctl events list` confirm the sink
registered with the right event types + endpoint and the ledger attempting delivery (smoke sink removed
after); no-flag boot clean. Conventional commit; not on `main`; no OpenAPI change. No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| — | LOW | Sink filtering is by event **type, not ledger** — the webhook receives events for all ledgers (incl. ledger-connect data-ledger writes); consumers filter on `event.ledger == control`. Per-ledger filtering is upstream-future (RFC §4.4). | ✅ noted |
| — | LOW | Server is **add-only** (not add-or-update despite the proto comment): changing an existing sink's endpoint/filter needs a manual `RemoveEventsSink` first, which resets the per-sink cursor (re-delivery from the log head). Documented on the method; operator action. | ✅ documented |
| — | LOW | A failed `AddEventsSink` at boot **fails startup** (consistent with the provisioner). Right for a genuine config error; a transient ledger blip would crash-loop → k8s restart self-heals. Soften to log-and-continue if flaky. | ⬜ noted |

## W-1 — Workstream: checkpoint alternative (live reads + `_recon` capture)

Owner-steered pivot (2026-07-08, ADR-003): **drop query checkpoints entirely** in favour of live
reads + an immutable audit-grade **capture transaction** in `_recon`. Rationale + option analysis in
[ADR-003](../prd/adr-003-checkpoint-anchor-and-crosscheck.md); the multi-ledger atomic-read gap is
tracked upstream as **EN-1480** (batched read on one snapshot). Staged: (1) remove the runtime
cross-check, (2) remove checkpoints + live reads, (3) capture-as-transaction, (4) docs.

### Checkpoint alternative — Étape 1: remove the kernel/template cross-check (`13b0357`, SDLC review, 2026-07-08)

The three *aggregate* templates (`source_parity`, `ledger_invariant`, `account_threshold`) re-ran their
check through the CEL kernel (`eng.Compile`+`eng.Evaluate` per asset) and asserted the kernel verdict
matched the direct `big.Int` math (`kernel/template disagreement`). Under a checkpoint (or a single
live snapshot) both paths read the **same** state, so the cross-check only re-verified arithmetic
equivalence on identical inputs — a code property, at the cost of 2·N / T·N / N extra reads per eval.
It is also the structural blocker to live reads (two live reads diverge under concurrent writes).

**Change:** direct math is authoritative; the rendered CEL stays in `evidence.compiledCEL` (explain-
ability) and `eng.Compile` stays at rule create (`service/rule.go`, validation, no reads). `eng.Evaluate`
now has no runtime consumer for built-in templates (reserved for post-GA power-mode) — a documented
narrowing of ADR-001 §11. The equivalence moved to a golden test `TestCrossCheck_DirectMathMatchesRenderedCEL`
(direct verdict == rendered-CEL verdict over representative pass/fail specs incl. ledger↔pool). New
helper `templates.poolPitPerSource` reproduces the Tier-2 `pit_per_source` the kernel used to populate
(only `source_parity` can carry a pool source; invariant/threshold are ledger-only → empty).

**Checks:** `go build ./...` ✅ · `go vet ./internal/templates/… ./internal/engine/…` ✅ · `go test -race
./internal/...` green ✅ · gofmt clean (also normalised the pre-existing comment reflow in
`ledger_invariant.go` since it's now edited) ✅ · `golangci-lint ./internal/templates/...` 0 issues ✅ ·
not on `main` ✅ · no OpenAPI change ✅ · `engine`/checkpoint code untouched (Étape 2). No CRITICAL/HIGH.

| # | Sev | Finding | Status |
|---|---|---|---|
| — | LOW | `eng` is now an unused param of `LedgerInvariant.Evaluate` (interface-required; lint skips interface methods). Kept for the `Evaluator` contract; still used by the other two templates' per_account paths. | ✅ acceptable |

### Checkpoint alternative — Étape 2: drop checkpoints, live reads (`8979795`, SDLC review, 2026-07-08)

Reconciliation no longer creates query checkpoints. Ledger reads are **live** — a single
`AggregateVolumes` is computed against one server-side Pebble snapshot (internally consistent);
cross-ledger reads are per-source, their skew absorbed by tolerance (ADR-003). The atomic
multi-ledger cut is deferred to a ledger primitive (**EN-1480**).

Removed: `internal/ledger/checkpoint.go` + `checkpoint_registry.go` (Acquire/Release/wait/record/
forget/reap); client `CreateQueryCheckpoint`/`DeleteQueryCheckpoint`; the `checkpointID` param from
the client read helpers (`AggregateVolumes`/`QueryAccountsFunc`/`QueryAccounts`/`GetAccount` — always
live) and from the engine (`EvalInput.CheckpointID`, `LedgerResolver`), templates, and the
`ledgerresolver` adapter; `service.Checkpointer` (+ the per-eval Acquire/Release in `EvaluateRule`);
the `cmd` checkpointer provider + startup reaper. `CheckpointReader` → `Reader`/`NewReader` (it reads
live). ledgerstore control-ledger reads pass no anchor; mock regenerated. it-tests rewritten to the
live model (`TestIntegration_LiveReads` / `LiveListAccounts` / `EvaluateLive`);
`checkpoint_registry_it_test.go` deleted.

**Findings closed:** **F26** (checkpoint lifecycle/reaper) and **F32** (checkpoint read-index race)
are now **without object** — there are no checkpoints.

**Checks:** build/vet(+`-tags it`)/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit
green; full it-suite (`-p 1 -count=1`, `recon-it4`) green against the live ledger — live
`source_parity` PASS→FAIL end-to-end, live per-account reads + budget abort. Conventional commit; not
on `main`; no OpenAPI change. Large net deletion.

| # | Sev | Finding | Status |
|---|---|---|---|
| — | LOW | Live reads are eventually-consistent on the read index (F25/F27): a read just after a write may briefly lag. Acceptable for reconciliation (settled balances; the next tick re-observes); the `min_log_sequence` freshness floor is gone (ledger EN-1946) — reads self-align to the fixed Raft horizon of their main-store snapshot. | ✅ noted |
| — | LOW | `in engine.EvalInput` is now unused in `LedgerInvariant`/`AccountThreshold` `Evaluate` (interface-required); still consumed by `SourceParity` (pool PIT) + carried for the period/`RecordCapture` in the service. | ✅ acceptable |

### Checkpoint alternative — Étape 3: audit-grade capture in `_recon` (`932e931`, SDLC review, 2026-07-08)

Every evaluation now records an immutable **capture** transaction on the control ledger (ADR-003):
the durable "what reconciled and when" — positive assurance on a pass, break evidence on a fail —
recorded independently of the alert lifecycle. This revises the "evaluations non-durable" decision
(RFC §4.4.2): the durable record is the capture transaction, not a queryable evaluation table.

- **Chart** (+2 account types, +1 asset, +1 numscript): `capture:rule:{ruleId}:per:{period}` (NORMAL)
  bucket + `capture:pool:rule:{ruleId}` (NORMAL) mint source; asset `CAPTURE` (precision 0); numscript
  `capture` mints 1 CAPTURE from the pool into the bucket. `-balance(bucket, CAPTURE)` = captures per
  (rule, period); each capture is a distinct transaction, so the account's tx log is the period's
  ordered series.
- **Snapshot** on the transaction metadata (`COMMITTED_TRANSACTION`, undeclared/self-describing):
  `type, rule_id, template_kind, period, evaluation_id, captured_at, verdict, trigger, evidence`. The
  immutable, append-only transaction is the audit record.
- **Store**: `ledgerstore.RecordCapture` (`internal/ledgerstore/capture.go`) via `CreateTransaction`,
  idempotent per (rule, period, evaluation) (`alertActionKey("capture", …)`); `store.CaptureInput`.
- **Wiring**: `EvaluateRule` records the capture inside the eval's `inTx` (before driving alerts);
  `EvaluateRuleRequest.Trigger` (`scheduled`|`manual`, default manual) — set by the scheduler,
  defaulted for the API.

**Chart change → it control-ledger bumped `recon-it4` → `recon-it5`** (F8).

**Checks:** build/vet(+`-tags it`)/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit green
(incl. `TestEvaluateRule_RecordsCapture` — verdict + trigger wiring — and `TestNumscriptCapture`);
full it-suite (`-p 1 -count=1`, fresh `recon-it5`) green — `TestIntegration_RecordCapture` proves the
CAPTURE counter increments per eval and a same-eval replay is idempotent, on the live ledger.
Conventional commit; not on `main`; no OpenAPI change.

| # | Sev | Finding | Status |
|---|---|---|---|
| — | LOW | Continuous rules write one capture transaction per evaluation (the assumed cost of the transaction form). Throttling (on-change / heartbeat) is a documented follow-up if continuous volume bites. | ⬜ noted |
| — | LOW | The capture stores the evaluation's (failing-outcome) evidence + verdict; full pass-side observed balances (all outcomes) and a ledger-signed read proof (EN-1480) are documented follow-ups. | ⬜ noted |
| F8 | — | Chart evolution on an existing ledger is still unhandled: a fresh deploy gets the capture chart via CreateLedger; an existing one needs an idempotent add-types pass. it-ledger bumped to `recon-it5`. | ⬜ open |

## W-2 — Workstream: metadata type audit (typed schema round-trip)

Audit of every metadata key recon declares/writes/reads against the ledger's 11 typed
`MetadataType`s (STRING/INT64/UINT64/INT8/16/32/UINT8/16/32/BOOL/DATETIME), verifying the
**declared type (`schema.MetadataSchema`) ⇔ value written (`ledgerstore` `strVal`/`boolVal`/`dtVal`)
⇔ value read (`getStr`/`getBool`/`getTime`)** are coherent end-to-end for every field.

**Conclusion: the control schema is already correctly typed** — no string↔int mismatch. UUIDs
(`id`, `rule_id`, `last_evaluation_id`), enums (`status`, `severity`, `template_kind`, `period_type`),
free text (`name`, `fingerprint`, `compiled_cel`), the `period` id (alnum+`-`, not an int), and all
JSON blobs (`evidence`, `resolution`, `ack`, `snooze`, `schedule`, `spec`, `notifications`) are
correctly **STRING** (the ledger has no UUID/enum/JSON metadata type). Timestamps are **DATETIME**
(micros), `enabled` is **BOOL**. The one true counter — `occurrence-count` — is correctly modelled as
the **OCC asset balance**, not metadata. Dynamic `label.*` / `last_transition` stay undeclared STRING
by design. Capture-tx metadata is undeclared, transaction-level, audit-only and never read back, so
its `captured_at` as an RFC3339Nano string (vs the alert-side DATETIME micros) is an intentional
human-readable-envelope choice, not a mismatch — left as-is.

**Two fixes landed:**
- **Dead schema declarations removed** — `reopened_at` (DATETIME) and `parent_resolution` (STRING)
  were declared in `MetadataSchema()` but **never written or read** (no `models.Alert` field, no
  producer/consumer, no docs ref). `parent_resolution` also *contradicted* the reopen design
  ("a reopen drops the prior closure — its audit lives in the event stream", `alert.go`). Removed
  both the constants and the schema entries. A declared-but-unpopulated field is a coherence defect
  (and reserves a forward-index encoding slot for nothing). If `reopened_at` is ever wanted, its
  timestamp is already in `last_transition.occurredAt`; re-add via the F8 schema-bump discipline.
- **`MetadataToMap` made lossless (F33)** — the flatten kept **only `StringValue`**, silently
  dropping any INT64/UINT64/DATETIME/BOOL/NullValue key. It feeds the **data-ledger** read path
  (`ledger.Reader` → `resolver.accountFromProto` → `engine.Account.Metadata`), where recon does not
  control the (customer-declared) metadata types. Latent today (that field is not yet read by any CEL
  builtin/template — the CEL env exposes only `ledgerSet`/`pool`/`balance`/`balances`/`sum`/`abs`),
  but a landmine the moment account metadata is surfaced to CEL. Now stringifies every scalar
  (int/uint → base-10, bool → `true`/`false`, datetime → RFC3339Nano UTC, null → its preserved raw
  original); no key is dropped except a nil/unset value. New round-trip tests in
  `internal/ledgerpb/commonpb/metadata_helpers_test.go`.

**Schema change → it control-ledger bumped `recon-it5` → `recon-it6`** (F8): removing declared fields
changes the `CreateLedger` schema, so a fresh control ledger is provisioned for the it-suite.

**Checks:** build/vet(+`-tags it`)/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit green
(incl. the new `MetadataToMap` lossless-flatten + round-trip tests); full it-suite (`-p 1 -count=1`,
fresh `recon-it6`) green — schema provisions cleanly with the two fields gone. Not on `main`; no
OpenAPI change.

| # | Sev | Finding | Status |
|---|---|---|---|
| F33 | LOW | `commonpb.MetadataToMap` silently dropped non-`StringValue` keys when flattening ledger metadata to `map[string]string` (data-ledger read path → `engine.Account.Metadata`), so a typed data-ledger field would vanish from a rule's view. Latent (the field is not yet read by CEL). **Fixed:** lossless stringify of every scalar type. Full typed metadata in the CEL object model (a typed `map[string]any`) stays a Phase 4 concern. | ✅ fixed |
| F8 | — | Same schema-evolution gap as before: removing the two dead fields is only picked up by a fresh `CreateLedger`; an existing ledger keeps the orphan declarations until an idempotent reconcile pass (`SetMetadataFieldType`/`RemovedMetadataFieldType`) exists. it-ledger bumped to `recon-it6`. | ✅ superseded by idempotent-schema-provisioning (additive) |

## W-3 — Workstream: idempotent schema provisioning (F8 resolved)

`Provision` runs on every boot but only ever called `CreateLedger`, which applies the full chart
**atomically on first boot** and returns `AlreadyExists` (swallowed) forever after — so an
already-created control ledger never received later **additive** chart changes (new account type /
metadata key). The standing workaround was renaming the it-ledger (`recon-it4`→`it5`→`it6`) to force
a fresh create, which is impossible in production. This closes the recurring F8.

**Fix:** after `CreateLedger`, `Provision` reads the ledger's current chart (`GetLedgerInfo`) and runs
two **delta-based** reconcile passes — applying only what is missing or mistyped:
- **Account types** — `AddAccountType` for types the ledger does not have (sorted for a deterministic
  apply order); the client still swallows `AlreadyExists` as a race/read-lag backstop.
- **Metadata fields** — `SetMetadataFieldType` for a key only when it is absent OR its declared type
  differs from the chart.

**Why delta, not unconditional (F34):** the ledger FSM (`processSetMetadataFieldType`) has **no
unchanged-type guard** — every `SetMetadataFieldType` on an *indexed* field bumps its
`forward_encoding_version` and flips the index to BUILDING, i.e. schedules a forward-index **rewrite**.
recon indexes 13 metadata fields, so a naive "re-declare every field on every boot" would rewrite all
13 indexes on **every boot**. Reading the current schema and skipping already-correct fields keeps a
steady-state boot free of schema mutations (proven: the full it-suite's per-test re-provisions on the
shared `recon-it6` issue zero `AddAccountType`/`SetMetadataFieldType`).

New client methods `Client.{GetLedgerInfo,AddAccountType,SetMetadataFieldType}` (mutations routed
through the standard `Apply` batch; `GetLedgerInfo` maps `NotFound`→`(nil,nil)`) + `Client.DeleteLedger`
(test-hygiene, swallows `NotFound`). `provisionAPI` + its mock extended.

**Scope / residual:** the reconcile is **additive**. Destructive evolution stays out of scope and is
the *only* case still needing an it-ledger rename: removing a declared field (needs
`RemoveMetadataFieldType` — an orphan declaration is otherwise harmless, no writes), retyping a field
on populated data, or changing an account type that already holds accounts
(`ACCOUNT_TYPE_HAS_ACCOUNTS`). A genuine account-type redefinition surfaces its error rather than
being silently applied.

**Convention change:** an it-ledger rename is no longer required for an **additive** chart change —
only for a destructive one (handoff + step-3c-4 note updated).

**Checks:** build/vet(+`-tags it`)/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit green —
`TestProvisioner_Provision` (bare ledger → full chart reconciled) + `TestProvisioner_UpToDateLedgerSkipsReconcile`
(the churn guard: a fully-provisioned ledger issues **zero** `AddAccountType`/`SetMetadataFieldType`).
Full it-suite (`-p 1 -count=1`, `recon-it6`) green with the reconcile active — the shared ledger's
per-test re-provisions stay clean no-ops. New it-test `TestIntegration_ProvisionReconcilesExistingLedger`
seeds a **stale** ledger (only the `rule` type, no schema), provisions, and asserts via `GetLedger` that
every chart account type + metadata field is now present, then re-provisions idempotently (unique
ledger, deleted on teardown). Not on `main`; no OpenAPI change.

| # | Sev | Finding | Status |
|---|---|---|---|
| F8 | MED | Additive schema/chart evolution on an existing ledger — **resolved** via delta reconcile in `Provision`. | ✅ resolved |
| F34 | LOW | Ledger `SetMetadataFieldType` has **no unchanged-type guard**: it bumps `forward_encoding_version` (an index rewrite) even when the declared type is identical. recon works around it by diffing against `GetLedgerInfo` and only declaring the delta. Upstream fix: the FSM could no-op an identical redeclaration. | 🟡 mitigated in-recon; upstream follow-up |
| — | LOW | Destructive evolution (remove/retype a field, change a populated account type) is still unhandled and needs an it-ledger rename or a manual `RemoveMetadataFieldType`/type migration. Low frequency; documented. | ⬜ noted |

## W-4 — Workstream: capture history endpoint (`GET /rules/{id}/captures`)

Exposes a rule's **evaluation history** — the immutable captures recorded per evaluation (ADR-003) —
as a read API. Key insight (owner): captures are **transactions**, not the alert-transition log, so
they are queryable **live** via `ListTransactions` on the capture bucket address — no ClickHouse/
Databricks sink needed (that gate, `ListAlertEvents`, remains for the *alert-transition* timeline,
which is a different axis: a capture is per-`(rule, period)` and covers the whole evaluation, pass or
fail; an alert timeline is per-break). This unblocks the strongest demo-UI view — "every reconciliation
run, verdict + observed evidence" — without waiting on Phase 4.

**Vertical slice:**
- `Client.ListTransactionsFunc` — streaming transaction reader (mirrors `QueryAccountsFunc`, cursor via
  trailer). `models.Capture` — typed record. `store.GetCapturesQuery`/`CapturesFilters{Period}`.
- `LedgerStore.ListCaptures(ruleID, q)` filters transactions on `CaptureRulePrefix` (all periods) or
  `CaptureAccount(rule, period)` (scoped), maps each tx's self-describing metadata via
  `captureFromTransaction` (all-string round-trip), sorts newest-first, offset-slices (F23-class,
  bounded to one rule).
- Service passthrough + `backend.Service` + handler `GET /rules/{ruleID}/captures?period=` + DTO +
  OpenAPI (`Capture`/`CapturesCursorResponse`). Mocks regenerated (`ledgerClient`, `backend.Service`);
  `fakeV1Store` extended.

**Provisioning (F34-adjacent, additive):** address-filtering transactions needs the ledger's
**transaction address index** (`TX_BUILTIN_INDEX_ADDRESS`) — without it the query fails
`FailedPrecondition: index not found: address`. Added `schema.TransactionIndexes()`; the provisioner
now creates account-metadata **and** transaction indexes. **No it-ledger rename** — F8's additive
reconcile created the index on the existing `recon-it6` on next `Provision` (`CreateIndex` swallows
`AlreadyExists`). A live validation of the F8 workstream.

**Checks:** build/vet(+`-tags it`)/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` unit green
(`captureFromTransaction` round-trip + not-a-capture; `ListCaptures` filter-prefix/order + period scope
via mock; handler `TestListRuleCaptures_Nominal` — DTO + `?period=` threading). it-suite (`-p 1`,
`recon-it6`) green incl. new `TestIntegration_ListCaptures` (record across periods → list newest-first
live, period filter). OpenAPI validated (`yq`). Not on `main`.

| # | Sev | Finding | Status |
|---|---|---|---|
| — | LOW | `ListCaptures` collects one rule's captures and offset-slices client-side (F23-class). Bounded per rule, but a long-lived continuous rule accumulates one capture per evaluation — a native `ListTransactions` cursor threaded to the HTTP layer is the follow-up. | ⬜ noted |
| — | LOW | Capture reads are eventually-consistent on the transaction read index (F25/F27 class): a list right after `RecordCapture` may briefly lag; the it-test waits via `require.EventuallyWithT`. | ⬜ noted |

## W-5 — Workstream: ledger-only reconciliation (drop Payments/Tier-2)

**Commit:** `feat(ledger-v3): make reconciliation strictly ledger-only` (`12496f9`, single reviewed
increment, 2026-07-09). Not on `main`.

Owner decision (2026-07-09): remove the **Payments / Tier-2 pool** resolver entirely — reconciliation
becomes strictly **Ledger↔Ledger**. Rationale: the Formance SDK existed *only* for the pool read
(`engine.SDKPaymentsResolver`); the Ledger-V2 SDK methods on `SDKFormance` were already dead in v3
(ledger reads go through the internal gRPC client, ADR-003). Without a pool, `pitPerSource` was always
empty and `mergePitPerSource` returned `{}` — dead weight. Two judgement calls tranchés:
- **A — drop `pitPerSource` end-to-end** (the Tier-2 audit vestige): removed from `EvalOutput`,
  `Outcome`, `models.Evaluation` (+ bun column tag), the API `evaluationResponse`, and the OpenAPI
  `Evaluation` schema.
- **B — simplify `SourceSpec` to `{ledger, query}`** (drop the `kind` discriminant + `poolID`).
  Only one kind shipped; a future `external_gl` (ADR-001 §7) reintroduces an **optional** `kind`
  defaulting to `"ledger"` → non-breaking.

**Removed:** `engine.PaymentsResolver` + `Resolvers.Payments`; `internal/engine/sdk_resolvers.go`
(SDKClient + SDKPaymentsResolver); the `pool()` builtin (declaration + binding + `makePool`) and the
`SourcePaymentsPool` resolve branch; `evalCtx.pitPerSource`; the `if resolvers.Payments == nil` guard;
`templates.poolPitPerSource` / `resolverNeed` / `supportsPerAccount`; `service.SDKFormance` +
`NewSDKFormance` + `sdkFormanceClient` + `Service.client`; `mergePitPerSource`; `cmd` `stackClientModule`
+ `--stack-url/-client-id/-client-secret` flags. `go mod tidy` dropped `formance-sdk-go` (verified: no
other consumer). **No chart/schema change** → control-ledger it stays `recon-it5`/`recon-it6` (unchanged).

**`source_parity` is now ledger↔ledger only.** `SourceSpec.Validate` drops the kind switch; `resolve`/
`resolveAccounts` call the ledger resolver directly; per_account no longer needs the "both sides ledger"
guard (always true). `account_threshold` / `ledger_invariant` build ledger-only `SourceSpec`s.

**Checks:** `go build`/`go vet`/`golangci-lint --build-tags it` (0 issues)/gofmt clean (only the
pre-existing dirty `engine/{budget,types}.go` remain, untouched); `-race ./internal/...` green; it-suite
(`-p 1 -count=1 -run TestIntegration` over `ledger`/`ledgerstore`/`api/service`) green against live
Ledger v3; **DB-less boot smoke** — `serve --ledger-insecure` starts with **no `--stack-*` flag** (the
fx graph wires without the SDK; passing `--stack-url` now errors `unknown flag`).

| # | Sev | Finding | Status |
|---|---|---|---|
| — | NOTE | `workflows.md` still describes reads at a "query checkpoint" (superseded by ADR-003 live reads) — pre-existing drift from the checkpoint-alternative workstream, out of scope here; flagged for a follow-up doc sync. | ⬜ noted |

## W-6 — Workstream: account_metadata source (reconcile a synced-into-metadata balance)

**Commit:** `feat(ledger-v3): account_metadata source — reconcile a balance synced into account metadata`
(`f0711ae`, 2026-07-09). Not on `main`.

Use case (owner): an external balance is synced into a Formance ledger account as a **metadata value**
(a "mirror" account) rather than materialised as postings; reconcile that synced number against a real
ledger balance. First occupant of the optional `kind` seam ADR-001 §7 reserved (and the ledger-only
refactor kept non-breaking): `SourceSpec` gains optional `kind` (default `"ledger"`) + `metadataKey` +
`asset`; `kind: "account_metadata"` reads `metadataKey` off the matched accounts (via `ListAccounts`,
bounded by `MaxAccountsScanned`), sums it as a base-10 integer in minor units, and keys it by the
declared asset. It **composes into the existing `source_parity`** (and could into `ledger_invariant`) —
no new template.

**Kernel.** New `metadataInt(source, key) -> int` builtin (declaration + binding) so a metadata rule's
rendered `compiled_cel` type-checks at create (`CreateRule` compiles Explain output). A shared
`engine.SumAccountMetadataInt` is used by both the builtin and the templates' Go path, so the two agree
by construction. A matched account missing the key / holding a non-integer → error (a synced value that
didn't populate is surfaced, not read as zero).

**Templates.** `source.go`: kind-aware `Validate`/`resolve`(now takes the accounts budget)/`celTerm`
(renders `metadataInt(...)` for the metadata kind)/`label` (`metadata:ledger[key]`). `source_parity`
threads the budget into `resolve` and rejects an `account_metadata` source in `per_account` scope
(aggregate-only — no per-account breakdown). `account_threshold` updated for the `resolve` signature.

**Not full Tier-2:** still a ledger *read* (no external transport) — a snapshot-in-metadata whose clock
is the connector's last sync. Deferred: `synced_at`/staleness surfacing + max-staleness bound;
multi-asset metadata (asset-suffixed keys / JSON-map value); `ledger_invariant` metadata terms;
missing-key-as-zero opt-in (currently ERROR). openapi unchanged (`templateSpec` is opaque).

**Checks:** `go build`/`go vet`/`golangci-lint --build-tags it` (0 issues)/gofmt clean; `-race
./internal/...` green (new engine `metadataInt`/`SumAccountMetadataInt` tests; templates
ledger↔metadata PASS→drift→FAIL + Validate + Explain-compiles + per_account-rejection). **Proven live**
against Ledger v3 via `serve`: created a `source_parity` rule (ledger `cash:stripe` vs metadata
`mirror:stripe[ext_balance]`), PASS at 35000==35000, then drifted the synced value to 34000 → FAIL
(Δ1000, evidence labels the metadata side).

### account_metadata — per-asset (multi-currency) mode (`92c504f`, 2026-07-09)

Extends the source with a **per-asset** mode alongside the single-asset one: `metadataKeyPrefix`
(e.g. `reported_balance.`) reads keys of the form `<prefix><asset>` (`reported_balance.USDC`,
`reported_balance.EURC`, …) into a per-asset map, so **one mirror account carries a synced reported
balance per currency**. Composes into `source_parity` for free — its per-asset union checks each
currency independently (one Outcome per asset). Modes are mutually exclusive; assets are discovered
from the keys present (bare-`prefix` empty suffix skipped, non-integer value → ERROR). **No kernel
change**: the per-asset `compiled_cel` renders `metadataInt(ledgerSet(…), "<prefix>" + asset)` — CEL
string-concat evaluates to the concrete `<prefix><asset>` key before the existing `metadataInt`
builtin runs. New engine `SumAccountMetadataByPrefix` (shares the int-parse with
`SumAccountMetadataInt`).

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` green (engine
`SumAccountMetadataByPrefix` + non-integer; templates ledger↔metadata-prefix multi-asset
PASS→per-asset-drift→FAIL(EURC only) + mode-exclusivity Validate + Explain-compiles). **Proven live**
via `serve`: `cash:custody` (real USDC 1_000_000 + EURC 500_000) vs `mirror:custody`
`reported_balance.{USDC,EURC}` — PASS both, then drifted `reported_balance.EURC`→400_000 → FAIL on
`asset:EURC` only (Δ100_000), USDC still reconciles.

### account_metadata — asset-code validation for the per-asset suffix (`9e124a3`, 2026-07-17)

Closes a silent-false-break gap in per-asset mode: the suffix after `metadataKeyPrefix` was taken
**verbatim** as the asset code, so `reported_balance.updated_at` or a typo became a phantom "asset"
reconciled against 0. The suffix should equal the ledger's own asset code (incl. precision, `EURC/6`)
— that's what makes the two sides align. Two layers, sharing **one** validator:

- **Eval-time guard** (protects discovery mode). New engine `ValidAssetCode` — a local mirror of the
  ledger's posting validator (`github.com/formancehq/invariants` v0.11.0): base `[A-Z][A-Z0-9]{0,16}`,
  optional precision `/[1-9][0-9]{0,2}` value 1–255, no underscore/leading-zero. `SumAccountMetadataByPrefix`
  now treats a suffix as an asset **only** if it clears `ValidAssetCode`, else **skips** it (lenient —
  a connector may namespace sidecar keys like `reported_balance.updated_at` under the same prefix; a
  typo'd/missing currency still surfaces as a break against the ledger side, which has the asset).
  Mirrored rather than imported: reconciliation talks to the ledger only via generated protobuf and
  pins no ledger/invariants module.
- **Create-time `assets` allowlist** (optional, per-asset only). `SourceSpec.Assets []string`: `Validate`
  checks each is a well-formed code (bad → `ErrInvalidSpec`) and rejects `assets` alongside
  `metadataKey`/`asset` or on a `ledger` source; when set, `resolve` reads exactly `<prefix><asset>`
  for each declared asset and ERRORs on a matched account **missing** one (strict presence, via the
  existing `SumAccountMetadataInt`). Same asset-code grammar as the engine guard.

**Residual (documented, not prevented):** a well-formed but *mismatched* suffix (`reported_balance.USDC`
vs ledger `USDC/6`) — both valid, they don't align → one-sided false break. Mitigate with the `assets`
allowlist (pins exact codes) + the single-sided balances already in evidence. No kernel change; no
chart/it bump.

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` green (engine
`ValidAssetCode` table + prefix-sum skips non-asset suffixes; templates `assets` Validate — bad code
/ with-single-mode / on-ledger-kind → `ErrInvalidSpec` — + `source_parity` ledger↔metadata-prefix
with `assets` PASS, + missing-declared-asset → ERROR). **Proven live** via `serve` (:8085) against a
fresh data ledger `recon-topica-live1` (`cash:custody` USDC 1_000_000 / EURC 500_000; `mirror:custody`
`reported_balance.{USDC,EURC}` + a `reported_balance.updated_at` sidecar):
- **Create-time** — `assets:["usdc"]` → 400 `right.assets contains "usdc", which is not a valid asset
  code`; `assets` on a ledger source → 400 `left.assets is only valid with kind "account_metadata" +
  metadataKeyPrefix`; `assets` with `metadataKey`+`asset` → 400 `right.assets requires metadataKeyPrefix`.
- **Discovery skip** — prefix rule (no allowlist) → `PASS` (the `updated_at` sidecar is skipped; were
  it read as an asset, ledger-0 vs 1_720_000_000 would FAIL). Drift variant (USDC/EURC off by 1) →
  exactly two alerts `asset:USDC` + `asset:EURC`, **no `asset:updated_at`**.
- **Allowlist** — `assets:["USDC","EURC"]` → `PASS`; against `mirror:onlyusdc` (no EURC key) →
  evaluation `result: ERROR` (`account "mirror:onlyusdc" has no metadata[reported_balance.EURC]`).
Demo rules deleted, demo alerts resolved (shared `reconciliation` control ledger).

### account_metadata — restore explicit key/asset rules (2026-07-17)

Corrects `452519c`: metadata keys are opaque and do not encode the asset. An
`account_metadata` source once again requires one `metadataKey` plus one `asset`;
for example, `asset: "USD/2"` may read either `metadataKey: "reported.USD"` or
`metadataKey: "value_known.toto"`. Prefix discovery and the `assets` allowlist are
removed. A metadata rule scopes the comparison to its declared asset, so other
assets held by the matched ledger account do not produce outcomes; configure one
rule per additional key/asset pair.

### account_metadata — unify on the prefix shape, drop single-asset mode (`452519c`, 2026-07-17)

Since prefix mode + a one-entry `assets` allowlist already expresses the single-asset case (the asset
is the key suffix, e.g. `reported_balance.USD/2`), the separate single-asset mode (`metadataKey` +
`asset`) was redundant — two ways to say the same thing, and its `asset` was the *only* place the
currency was stated (a typo there was an unvalidated false-break waiting to happen). Collapsed to one
shape: `account_metadata` requires `metadataKeyPrefix`; optional `assets` allowlist narrows discovery
to strict presence. **Removed** `SourceSpec.MetadataKey` and `SourceSpec.Asset`; `Validate` now just
requires the prefix (+ well-formed allowlist codes); `resolve`/`celTerm`/`label` lost their
single-asset branches. Single currency = `metadataKeyPrefix` + `assets:["USD/2"]` — the asset lives
in the key, never declared separately.

**Breaking** the `account_metadata` source contract (drops two fields) — acceptable pre-GA; an old
`metadataKey`/`asset` spec now fails create with `metadataKeyPrefix is required`. No kernel change; no
chart/it bump.

**Checks:** build/vet/`golangci-lint --build-tags it` (0)/gofmt clean; `-race` green (templates suite
updated — single-currency-via-one-entry-allowlist PASS→drift→FAIL, prefix-required Validate, allowlist
bad-code/no-prefix/on-ledger → `ErrInvalidSpec`, discovery multi-asset, missing-declared-asset ERROR).
**Proven live** via `serve` (:8085) on `recon-topica-live1`: old single-mode spec (`metadataKey`+`asset`)
→ 400 `right.metadataKeyPrefix is required for kind "account_metadata"`; single currency
(`cash:usdonly` USD/2 5000 vs `mirror:usdonly` `reported_balance.USD/2`) via `assets:["USD/2"]` → `PASS`;
multi-currency discovery → `PASS`. Demo rules deleted.

### Phase 1 step 3c-4 — burn-on-close (2026-07-03)

Closes a real leak in the state model: EPHEMERAL purges a marker only at **zero** balance, but
3c-3's resolve *parked* the marker at `st:resolved` (balance 1) → **resolved markers never
purged** (accumulate O(all-resolved)). Fix = **burn-on-close** (anticipated in RFC §4.1.2): resolve
/ accept / auto-resolve **burn** the marker back to the pool (`alert_move` with destination = the
rule pool) instead of parking it, draining `st:{from}` → EPHEMERAL purge. Consequences:

- **Markers exist only for active alerts** (open / ack). A closed alert has **no marker**; its state
  lives on the item's `status` mirror + the burn tx. Marker regex tightened to `^(open|ack)$`;
  `st:resolved` is no longer a marker location (`StateResolved` survives only as the status↔segment
  mapping value).
- **Reopen re-mints** (`alert_open`) instead of a guarded move from `st:resolved` (there is no marker
  to move). Resurface from **ACK** stays a guarded move (`alert_reopen`, marker at `st:ack`). Guards
  stay where they matter (ack, resolve/burn, ack→open); open and reopen are unguarded mints
  (idempotency + serialized eval protect — as open always was).
- `−balance(pool, ALERT)` now = **active (open+ack) count**, self-correcting on close.
- No new numscript (burn reuses `alert_move` with the pool as destination).

Tests: unit updated (Reopen → `alert_open` re-mint; resolve/auto-resolve → burn to pool); it-test
`TestIntegration_AlertTransitions` on a fresh **`recon-it4`** now drives ack → **burn (st:ack
purges)** → **reopen (re-mint at st:open)** → re-close, asserting the marker is gone after close.
build/vet/lint(0)/gofmt/-race clean.

> **it-test invocation:** run the full it suite with **`-p 1`** — the packages share one live
> ledger, and default package-level parallelism causes index-propagation contention (a spurious
> `Eventually` timeout in the ledger checkpoint it-test). `go test -tags it -p 1 -run TestIntegration
> ./internal/ledgerstore/... ./internal/ledger/...`.

**Chart challenge recap (answered, no further change):** `alert:item` = the durable canonical
record (stable-address metadata + OCC + status mirror + dedup key + id-index target) — persists like
the Postgres alert row; bounding it is a retention concern (RFC §10.5). `per:{p}` = the dedup-scope
segment; continuous rules use the constant `per:continuous` (functionally used by the period-scoped
sweep) — kept uniform to avoid forking the address shape/code path for a cosmetic gain.

## W-7 — EN-1930 Phase 1: externally-verifiable audit chain (2026-09-01 → 09-07)

**Epic:** [EN-1930](https://formance-team.atlassian.net/browse/EN-1930). Design:
[`audit-chain-v3.md`](../technical/audit-chain-v3.md). Recipe + reference verifier:
[`audit-verification.md`](../technical/audit-verification.md), [`verify-audit.mjs`](../technical/verify-audit.mjs).

**The reorder that shaped this.** The plan originally opened with signed closures, inherited from the
abandoned Postgres design ([PR #94](https://github.com/formancehq/reconciliation/pull/94)) which had
no native chain to lean on. On V3 roughly two-thirds of that PR is subsumed by the ledger itself — a
Raft-replicated keyed-BLAKE3 chain, a dense `audit_sequence`, a built-in `CheckStore` verifier — so
the auditor's question (*did the control run, is anything missing, was anything changed?*) is
answered directly by the ledger's per-batch Ed25519 signing. Closures became a later, separable
phase that adds a compact per-period summary. `3ebf4dee` records the reorder.

| Step | Scope | Commit |
|---|---|---|
| P1.1 | Every `_recon` write commits as a `SignedApplyBatch`; key registered via `RegisterSigningKey`, pinned by `--audit-signing-key-seed`. The ledger verifies unconditionally, so **an accepted write is a passed verification**. Same-seed restart is idempotent. | `fcda3fd` |
| P1.2 | End-user attribution. `CallerSnapshot` is *reconciliation's* identity, so the human is bound inside the signed payload instead: `subjectMiddleware` decodes the already-verified bearer subject, `resolveActor` writes a `{subject, source, declared}` provenance actor, and the self-declared `by` is demoted to a note. ack/resolve/accept first (`f6dd1cc`), snooze/unsnooze as the fast-follow (`7b6f994`). | `f6dd1cc`, `7b6f994` |
| P1.3 | Serve the chain: `GET /audit/signing-keys` (`8185a2c`), `GET /audit/entries` (`2a34be7`), `GET /audit/entries/{sequence}` with failure detail (`453a09e`), per-order business-intent decoding (`01c2d07`), `GET /audit/entries/by-transaction/{transactionId}` (`030d41b`). An auditor needs no ledger credentials. | `030d41b` |
| P1.4 | Publish the verification recipe + a zero-dependency reference verifier, and correct the guide's completeness overclaim. | `45c80d6`, `f9760f2` |
| W6 (half) | `GET /alerts/{id}/events` backed by a projection over the `_recon` activity stream (`3344546`) — see the note below. `GET /rules/{id}/revisions` remains unbuilt. | `3344546` |

**The `/alerts/{id}/events` reversal.** Phase 1 step 6a-4 stubbed this to empty and the phase table
deferred it to a ClickHouse/Databricks sink, on the reasoning that the ledger log has no account
filter so per-request replay would be O(all `_recon` writes). That premise was narrower than it
looked: the rule-scoped **activity accounts** added alongside the `ACTIVITY` asset give exactly the
filter that was assumed missing. `ListAlertEvents` now scans the rule's activity account and shapes
the committed transitions as append-only events, each carrying the `TransactionID` of the write
behind it — so an auditor can pull an alert's whole history and locate every write in the signed
chain. The cost is O(rule history) per page, the same order the rule timeline already paid; an
alert-keyed index would make it O(alert) and is noted as a follow-up in `alert_events.go`. **No
external sink is required, and Phase 4 is closed on those grounds.**

**The completeness question, resolved (`27f2abe`).** Whether to isolate `_recon` in its own bucket so
the audit sequence would be reconciliation's alone. Rejected: the ledger's `audit_sequence` is
bucket-wide and dense, so gap-detection over a filtered view is not gap-detection over the chain.
The recipe reads entries in sequence order and checks for gaps against the bucket sequence instead.
`13c8d91` notes the interaction with EN-1932 (§9): moving mutable control state to a K/V store would
move those writes off the transaction log, and the completeness argument has to be restated for
whatever the K/V store's own ordering guarantee turns out to be.

**Security fixes found in-flight.** `f928285` — the Ed25519 signing seed was reaching the logs.
`eaf458a` — the UI verified every audit entry against the *current* key rather than the entry's own,
which both broke verification after a rotation and masked a resolved entry. `455ea85` — the API
trusted the token subject even when auth enforcement was off, letting an unauthenticated caller
self-attribute an action into the signed payload; the subject is now only honoured when auth is
actually enforced.

**Verified** live against ledger `release/v3.0`.

---

## W-8 — `stale_holds`: the catalogue's first time-based control (2026-09-07 → 09-08)

**Design:** [`stale-holds.md`](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md) (includes the decision log Q1–Q6).

Flags held funds whose deadline has passed (mode `stale`) or is about to (mode `approaching`). A
hold is one ledger account with a non-zero balance plus a deadline in its metadata — either a
recorded expiry, or a creation instant plus `maxAge`.

Two properties drove the design:

1. **The time predicate is pushed into the ledger query.** Ledger V3 has no point-in-time read
   (ADR-003), so age cannot be derived by comparing *now* against *then*. It is read from state, and
   the comparison is done by the ledger's own metadata index: the evaluation clock is materialised
   into an integer cutoff and appended to the rule's query as a `$lte` clause (plus a `$gt` lower
   bound in `approaching` mode). The read therefore scales with the number of *stale* holds, not the
   number of holds.
2. **The kernel stays time-free.** The clock enters as a literal, never as a `now()` builtin, so the
   `compiledCEL` recorded in evidence is an exact, re-runnable record of the predicate that ran. A
   builtin reading the wall clock would silently re-clock on replay.

| Step | Scope | Commit |
|---|---|---|
| — | template + spec + deadline encodings (`datetime`, `epoch_{seconds,millis,micros}`; nanos excluded — JSON numbers are rejected past 2^53) | `8e944fe` |
| — | exposed on the contract | `455580c` |
| — | **new-alert cap**: one evaluation may newly open at most `DefaultMaxNewAlertsPerEvaluation = 200` alerts; beyond that the transitions are withheld rather than paging an operator 10 000 times | `258b692` |
| — | generalised beyond card authorizations (the motivating client shape) | `0f0b413` |
| `!` | **made aggregate-only** — `scope` and `identityKeys` removed; one outcome per asset | `8bab4ce` |
| — | count the holds the authoritative in-Go recheck declines (`holdsRejected`), rather than dropping them and breaking the evidence partition | `f95eaf8` |
| — | `GET /ledgers/{ledger}/accounts?filter=…` runs a stored account query, so an operator can list the accounts behind an aggregate alert from its recorded `effectiveQuery` instead of the alert embedding a list that grows with the problem | `9578fb1`, `aeb209c` |

**Why aggregate-only** (ADR-004 amendment, 2026-09-08). `per_hold` was kept at first on the grounds
that its evidence is proportional to the problem rather than to the account set — true, and beside
the point. An alert per stuck hold pages an operator once per problem, which is the wrong shape
exactly when a systemic failure strands thousands at once; the bounds that made it safe protect the
system, not the person reading the inbox. Client clarification settled it: rules are written per
watched subset (address prefix + a metadata match narrowing to one desk or book), so the aggregate
over that subset *is* the signal, and separate sets are already separate rules with separate
severities. With this, **per-account fan-out is absent from the whole catalogue**.

**EN-2036 dependency.** A released hold keeps its account row and its deadline metadata — Ledger v3
evicts only the zeroed volume — so it still matches the deadline filter and must be discarded
client-side (`stale_holds.go:289`), counted as `holdsReleased`. [EN-2036](https://formance-team.atlassian.net/browse/EN-2036)
fixes this at the source (PR [ledger#2058](https://github.com/formancehq/ledger/pull/2058)),
superseding EN-1972's proposed live-volume query predicate (`0127f22`). When it lands the counter
should be **version-gated, not deleted**: older ledgers still return released holds, and captures
already written carry the key in a `schemaVersion: 2` evidence document.

> **Update 2026-10-02.** EN-2036 shipped in ledger `v3.0.0-beta.6` (`38c6eef55`), and
> `v3.0.0-beta.7` reverts it (`23ea97c7f`, ledger#2169). The ticket is reopened for Ledger v3.1. So
> on V3.0 the dependency stays open: the post-filter (now `stale_holds.go:294`) and `holdsReleased`
> stay as they are. See the *Upstream dependencies* table above.

---

## W-9 — Catalogue convergence: one contract, one catalogue (2026-09-07 → 09-08) `!`

The V1 catalogue could not be *migrated*, only re-implemented, for two missing capabilities. Both
closed in this workstream, after which the positional contract had nothing left that the named-source
model could not say — so it was retired rather than carried.

| Gap | Closed by | Commit |
|---|---|---|
| `account_threshold` had no named-source equivalent (no template gave one source a target band) | **`balance_bounds`** — one named source's balance inside inclusive per-asset limits. The only template whose asset universe is *declared* (the bounds table) rather than discovered from what its source holds: a floor must keep failing when a set drains to nothing. | `3f45377` |
| a multi-asset V1 rule (`tolerance: {USD/2: 0, EUR/2: 0}`) is one rule emitting one outcome per asset; its named-source equivalent was one rule *per asset* | **the `*` asset wildcard** — a source declares every asset it holds and the operation fans out, aligning by exact asset code. A spec must be wholly wildcard or wholly fixed; mixing is rejected, because that is precisely the case where an operation would have to guess how `USD/2` lines up with "any asset". Rejected on `account_metadata` sources and by `exchange_rate_bounds`. | `3706bb8`, `5ba809b` |

`TestAssetWildcard_MatchesV1MultiAssetParity` pins the claim: a V1 multi-asset `source_parity` rule
and the single `balance_equation` replacing it produce the same outcomes against the same ledger.

Then the retirement, in dependency order:

| Step | Scope | Commit |
|---|---|---|
| — | migrate every demo rule onto the converged catalogue | `cdd5af1` |
| `!` | retire the V1 template catalogue (`ledger_invariant`, `source_parity`, `account_threshold`) | `cc5f7d6` |
| `!` | unmount the V1 API surface and prune its spec | `09913df` |
| `!` | drop the `/v2` route prefix — it distinguished nothing once V1 was gone | `52c0cdb` |
| `!` | drop the V2 suffix from the spec's names | `5e5ec51` |
| — | surface an unknown template kind instead of failing silently — a persisted rule naming a retired kind now takes the engine-error path visibly | `6d00484` |

**What was deliberately dropped, not overlooked.** Per-account fan-out (`account_threshold` mode
`per_account`, `source_parity` scope `per_account`) has no named-source equivalent and is retired.
It had already been parked out of the V1 GA surface once (`1bd99ec`) for unbounded PASS evidence;
reviving it needs an explicit alignment key and missing-row semantics that no shipped rule asks for.
Recorded in the ADR-004 amendment (2026-09-07) so retirement is a decision rather than a side effect
of a cleanup.

**What was *not* rewritten.** No data migration. A persisted V1 rule still names a retired kind and
evaluates to an ERROR rather than being translated; historical captures, alerts and accepted
evidence snapshots keep the shape they were written with. The immutable `contractVersion` stamp is
unaffected — it was never derived from the route.

**Residue, tracked in the handoff.** `internal/templates` still carries the V2 vocabulary
(`V2NamedSource` et al.) although the API and UI dropped it, and `contractVersion`'s live plumbing is
now single-valued.

---

## W-10 — `cadence` → `periodType` (2026-09-01) `!`

Renamed across the API contract, the docs and the frontend in three paired commits
(`e4f568d`, `35f6873`, `a57b21e`). "Cadence" read as *how often the rule runs*, which is the
schedule; the field actually names *how long a reconciliation period lasts*, which is what scopes
alert identity. Breaking, and taken while the V3 surface is pre-GA.

---

## W-11 — Upstream-fact corrections (2026-09-14 → 09-17)

Recon's docs and tickets had drifted against Ledger v3 in ways that were invisible locally because
nothing referenced the removed code. Three corrections (`ec869c6`):

- **Transaction receipts are gone.** Ledger EN-1952 (#1900) removed `common.Log.receipt`,
  `GetTransactionResponse.receipt` and `internal/infra/receipt`. The removal note disqualifies them
  for attestation anyway — the HS256 JWT used a symmetric cluster-local secret and was never
  client-verifiable. The primitive that *does* fit is `signature.SignedLog`: server-signed, Ed25519,
  verifiable against the public key from `Discovery`.
- **`min_log_sequence` is gone** from the public read contract (ledger EN-1946, #1881). Live reads
  now align automatically to the fixed Raft applied horizon of their main-store snapshot. Any
  design text offering it as a freshness knob is stale — including F25's original proposal.
- **`previous_audit_hash` is not a stored field.** It is an input to a **keyed** BLAKE3 hash derived
  from the immutable ClusterID. Consequence for the audit story: the Ed25519 signature is verifiable
  by anyone holding the public key, but the `audit_hash` chain is only re-verifiable by the ledger or
  its `CheckStore`. The two anchors have different audiences, and text that blurs them overpromises.

Also `faa9993` (clear EN-2036 against the control ledger's own `EPHEMERAL` usage — recon's alert
markers are burn-on-close, so the purge change is safe for `_recon` itself) and `5facf76` (re-sync
protos **and** declare the service protocol revision — see the appendix).

> **Update 2026-10-02.** Ledger `v3.0.0-beta.7` reverts the purge (`23ea97c7f`), so the clearance
> now covers a change that is no longer in V3.0. The markers do not depend on it either way:
> `TestIntegration_AlertTransitions` passes on beta.7, where a drained marker keeps its row
> ([ledger-v3-storage.md](../technical/ledger-v3-storage.md#the-one-ephemeral-type-and-why-en-2036-does-not-affect-it)).

**This is a recurring class of drift, not a one-off.** Ledger renumbers proto fields between
revisions and Go names do not move, so a stale vendored proto misdecodes silently. Diff the protos
before blaming business logic.

---

## W-12 — Coverage & CI (2026-09-17) 🚧

- `36f8f8a` — the coverage figure excluded nothing, so the 12 generated `internal/ledgerpb/*pb`
  packages (~96% of statements, ~1.6% covered) reported 4.5% where the hand-written figure is ~68%.
  `just tests` now builds `-coverpkg` from `go list` minus the `*pb` packages; `codecov.yml` applies
  the equivalent exclusion server-side. `grpcprotocol` lives under the same tree but is hand-written,
  so the filter matches only the `*pb` package *names*.
- `7e27d1b` — `Queries()` exercised for every registered template.
- `e562e78` — the signed-batch write path covered.
- **Uncommitted:** codecov wiring in `.github/workflows/main.yml` (`enable-codecov`,
  `coverage-files`, `CODECOV_TOKEN`).

Known gaps at the time of writing: `internal/ledgerresolver` 20.0% (its real suite is `it`-tagged),
`internal/ledger` 57.0%, `internal/api` 66.2% (`service.ListRules` / `service.ListAlerts` /
`service.ListRuleActivities` at 0%), and `frontend/` with no CI job at all. `internal/scheduler`
was 40.7% here; W-14 took it to 69.7%.

---

## W-13 — Docs consolidation (2026-09-18)

- `46fb644` — describe one catalogue and one API surface (with W-9).
- `be7fb21` — retire `per_account` from the catalogue reference, which still documented it as
  available after W-9 removed it.
- `3885ada` — record what colour segregation costs the catalogue.
- `3aec083` — repoint PRD §2 and §9 at code that still exists.

Docs still carrying known residue, tracked in the handoff rather than fixed here:
`architecture.md` §tree and §layer-table still describe `templates/` as "V1 binary controls + V2
named-source controls"; ADR-004's closing `## Migration` section still says V1 APIs keep returning
their existing bodies; and the word "V1" means the product milestone, the retired contract *and* the
Postgres implementation across the doc set.

---

## W-14 — Scheduler correctness (2026-09-18) 🚧

Two defects in the same file, found in the branch review. Both are *silent* — the scheduler keeps
reporting healthy while a control stops running, which is the failure class this product exists to
catch.

### Which rules a tick sees — [EN-2239](https://formance-team.atlassian.net/browse/EN-2239)

`listCronRules` asked for **one page of all rules** with an empty filter and narrowed to enabled cron
rules in Go. The 1000-rule cap therefore counted disabled and on-demand rules against a budget only
enabled cron rules can spend, and a full page was logged and **scheduled anyway** — so past 1000
rules, an enabled rule sorting late simply never fired.

Fixed by pushing the predicate down and draining the cursor:

- `enabled` is filtered **server-side** — it is type-declared and indexed (`MetaEnabled` in
  `MetadataIndexes()`), and `ruleLeaf` already mapped the key (`ledgerstore/filter.go`), so this
  passes a predicate rather than building anything.
- Every page is drained, bounded by `maxRulePages = 100` (100k enabled rules). Past that the tick
  **fails** instead of firing an arbitrary slice.
- Cron-ness stays a client-side check: `schedule` is opaque JSON with no indexed discriminator.

### Shutdown — [`scheduler.md`](../technical/scheduler.md#shutdown--evaluations-drain-they-are-not-cancelled)

`tick` fired `go s.fire(ctx, r)` on the **loop's** context, and fx's `OnStop` cancelled it and
returned without waiting. Because `Service.inTx` is a passthrough — the control ledger has no
cross-operation transaction — one `EvaluateRule` records its capture and then opens each alert as
separate ledger transactions. A stop mid-tick therefore cut evaluations at an arbitrary point:

| Cancelled… | Result |
|---|---|
| before the capture | read the ledgers, recorded **nothing** — the rule silently never ran that tick |
| between capture and alerts | capture claims N breaks whose alerts were never opened |
| partway through the alerts | some of that evaluation's alerts opened, the rest did not |

Only reachable on process stop — so, on a rolling deploy, reachable every release.

Fixed by splitting the two contexts the code conflated. The loop context still stops the loop; the
work context is detached (`context.WithoutCancel`) so an in-flight evaluation finishes. `Run` drains
before returning, bounded by `defaultShutdownGrace = 10s`, and `OnStop` waits for `Run` — bounded by
fx's own stop context, never failing shutdown. Past the grace the work context *is* cancelled with a
loud log: an unbounded wait would hang shutdown.

The grace **must** stay under fx's stop timeout (`fx.DefaultTimeout`, 15s, not overridden here), or
fx cuts the drain short first and the warning naming the risk to the capture never prints. A first
pass used 30s and justified it as "matching `engine.DefaultLimits.MaxWallClock`" — wrong twice over,
and caught by the SDLC review: the value was unreachable, and that limit guards only
`Engine.Evaluate`, the CEL kernel path, which no shipped template has called since ADR-003 removed
the kernel/template cross-check. A scheduled evaluation is untimed end to end; the grace is a
shutdown budget and nothing more.

Both regressions are pinned: reverting either the detached context or the drain fails
`TestRun_DrainsInFlightEvaluationOnCancel`. Package coverage 51.4% → 73.0% (`Run` and `drain` at
100%, `cronExpr` 0% → 100%).

**Not addressed — the fan-out bound.** A tick still starts one unbounded goroutine per due rule, so
N rules sharing a midnight cron start N concurrent evaluations, each issuing a live read per source.
Deliberately left open: bounding it would falsify the premise of the EN-1480 comment arguing the
ledger's checkpoint cap binds *because* peak concurrency equals the number of rules due at once.
That argument survives restatement — the cap is cluster-wide and shared, and a self-imposed bound
would serialize evaluations behind checkpoint availability — but the two need deciding together.

**Also untested:** `FXModuleFromFlags`. The drain logic is covered; the fx wiring that calls it is
not, and exercising `OnStop` needs an fx harness with a `backend.Service`.

---

## Appendix — proto re-sync procedure (F5)

The Ledger protos are **copied**, not submoduled. Steps 1–3 below are now automated:

```
just sync-ledger-proto /path/to/ledger    # defaults to ../ledger
```

The recipe copies `<ledger>/misc/proto/*.proto` into `proto/ledger/`, rewrites every `go_package`
prefix from `github.com/formancehq/ledger/v3/internal/proto/` to
`github.com/formancehq/reconciliation/internal/ledgerpb/`, prints the source revision and branch,
and regenerates the bindings (replacing only generated `*.pb.go`, preserving hand-written helpers).

**The step the old manual procedure omitted, and the reason this drifts silently.** The vendored
protos and `internal/ledgerpb/grpcprotocol/protocol.go` are **one contract**. Ledger renumbers proto
fields between revisions while the Go names stay put, so vendoring new protos without bumping the
declared revision — or bumping without re-vendoring — reintroduces exactly the silent misdecode the
EN-1851 gate exists to catch. It builds, it runs, and the hot path can keep working, which is why it
is invisible until something far away is wrong. `just sync-ledger-proto` therefore prints both
revisions side by side for comparison; `5facf76` declared the service protocol revision so there is
something to compare against.

After the recipe:

1. If the two printed revisions differ, update `internal/ledgerpb/grpcprotocol/protocol.go` **before
   shipping**.
2. `go mod tidy && just tests`, then `just tests-integration` (`-p 1`, live ledger).
3. `git diff --check`, and review every protobuf/API shape change before committing the vendored
   definitions and the regenerated output.

Record the exact Ledger revision each sync targets in the commit message. When a diagnosis points at
business logic after a ledger bump, **diff the protos first**.
