# Reconciliation v3.0.0 on Ledger v3: Engineering handover

Audit of 2026-12-03. This document is the source of truth for what the v3 code claims and what proves it. Update it in the same change as the code it describes: a claim whose evidence moves or breaks changes status here.

| Pin | Value |
|---|---|
| Code | `spike/control-ledger-layout` at `62b433f6`, plus the commit that follows it (audited at `67069e55`; fixes `0ffd3a02`, `356815ad`, `83b6f9b0`; removals `926ae329`, `5aa9083b`; list paging B3 `17a5fd66`; UI handover alignment `cbe83714`..`3fd775f7`; product review fixes `0f13af19`..`3d02d6ca`; console error states `a5ac97ed`, `8c7e782a`, frontend only; timeline and alert events `9f467171`, `504684ee`; endpoint audit `34e2eabc`..`c3aa61d6` and its review `3e3acc95`; tests and Codecov `d67f6e5a`, `64f9a512`; console Overview `207a6d31`; contract error codes `bb5c6809`; trace context on Ledger RPCs `a22b421a`; test-only Ledger calls moved to `ledgertest` `d5092fed`; one go-libs major, v5, `bfabce4a`; scopes declared on every operation and checked against the method rule `3fbedc56`; request logs on the application logger `600e9f17`; the Ledger's formatters in `.golangci.yml` `ce8b0c23`; code generators pinned in the Nix shell and `generate` in `just pre-commit` `6496b2fc`; AGENTS.md routing by code area `e2be4eec`; the ADR index `d8c6f2c9`; Operator facts re-checked `da8a0090`; AGENTS.md invariants, definition of done and known traps `23d4b8e5`; what the Operator lacks to deploy v3.0.0 `e1647afc`; the signing integration test on a Ledger of its own `ffd28f67`; refusals classified by reason in `provisionV3` and the reference lookup `1766f3ae`; the message fallbacks removed from `mapError` `88b418ca`; an evaluation's batch within the Ledger's metadata limit per command (B5) `0e59ad44`, merged by `cb8fdf77`; CI on pushes to `spike/*` `5538c947`, joined to it by `f91c4273`; a transient Ledger refusal retried, not rejected, `3a58f9f6`, merged by `25b4750e`; the Ledger CI pin and the vendored protos moved to `v3.0.0-rc.6` `1d429e77`, joined to it by `eaf1ecd9`; an account read stopped early closes its stream `99034468`; the ephemeral Ledgers' tmpfs raised to 8 GiB for rc.6 `715bd929`; the relay's restore test `62b433f6`; `If-Match` optional on alert actions written as a choice, the commit after `62b433f6`) |
| UI handover | [Reconciliation UI Handover](https://claude.ai/artifact/TtcHe7Kbzygx11Qwh92pa3), for the platform front team: screens, API calls, actions, error states, dashboard vs Console widgets |
| Last integration run | 2026-12-09: the commit after `62b433f6` changes docs only. CI on `62b433f6`: Default and Integration passed, the first green Integration run on `v3.0.0-rc.6` (`just tests-integration-ephemeral`, plain and signing Ledgers on an 8 GiB tmpfs). `715bd929` and `62b433f6` change the CI recipe, add a unit test and change docs; their unit tests pass. CI on `eaf1ecd9` (first run on `v3.0.0-rc.6`): Default passed; Integration failed, the ephemeral Ledger blocking writes at 89% of its 2 GiB tmpfs ("writes blocked disk full", 1.8 GiB used a minute into the suite), which `715bd929` fixes. Before that: 2026-12-09 at `99034468` (an account read stopped early closes its stream) on native builds of Ledger `v3.0.0-rc.6` (the CI pin), plain, auth-enabled and signing, under `-race`: 194 `TestIntegration_` tests and subtests, 190 passed, 4 benchmarks skipped; the unit tests pass. Before that: 2026-12-09 at `eaf1ecd9` (the merge of `3a58f9f6` and `1d429e77`) on native builds of Ledger `v3.0.0-rc.6` (the CI pin), plain, auth-enabled and signing, under `-race`: 194 `TestIntegration_` tests and subtests, 190 passed, 4 benchmarks skipped; the unit tests pass and lint with the `it` tag finds nothing. `1d429e77` alone, on the same builds: 194 `TestIntegration_` tests and subtests, 190 passed, 4 benchmarks skipped (they need `RECON_BENCH=1`), protocol check, signing and least-privilege tests included; the unit tests pass. CI on `f91c4273`: Default (Dirty, unit tests) passed, the first CI check of the spike; its Integration run was cancelled by the next push. Before that: 2026-12-09 at `3a58f9f6` (a transient Ledger refusal retried) on native builds of Ledger `main` `e5484eac3`, plain, auth-enabled and signing, under `-race`: 194 `TestIntegration_` tests and subtests, 190 passed, 4 benchmarks skipped; the unit tests pass. Before that: 2026-12-09 at `cb8fdf77` (the merge of B5 `0e59ad44`) on native builds of Ledger `main` `e5484eac3`, plain, auth-enabled and signing, under `-race`: 194 `TestIntegration_` tests and subtests, 190 passed, 4 benchmarks skipped (they need `RECON_BENCH=1`); the unit tests pass. `0e59ad44` alone: 194, 190 passed, 4 benchmarks skipped (a first run that day lost its Ledgers halfway, stopped by another session, and is not counted). `5538c947` changes CI triggers and docs only, and the commit after `cb8fdf77` merges it with no code change; their first CI run on `spike/control-ledger-layout` is the first CI check of the spike. Before that: 2026-12-09 at `88b418ca` (and before it at `ffd28f67` and `1766f3ae`, same result) on native builds of Ledger `main` `e5484eac3` (the CI pin), plain, auth-enabled and signing (a plain Ledger of its own, `RECON_LEDGER_SIGNING_ADDR`), under `-race`: 193 `TestIntegration_` tests and subtests, 189 passed, 4 benchmarks skipped (they need `RECON_BENCH=1`); the unit tests pass, and `just tests-integration-ephemeral`, which now starts the signing Ledger too, was not run (Docker off). Before that: 2026-12-08 at `600e9f17` on the same Ledger, plain and auth-enabled, 192 tests, 188 passed, 4 benchmarks skipped; same result the same day at `bfabce4a`, `d5092fed` and `bb5c6809`. `ce8b0c23` reorders imports only; its unit tests pass under `-race` and the `it` build compiles. `6496b2fc` changes the dev tooling and regenerates code with no change in behaviour (version headers, a comment, an import name in a mock); its unit tests pass under `-race` and the `it` build compiles. `e2be4eec`, `d8c6f2c9`, `da8a0090`, `23d4b8e5` and `e1647afc` change docs only. Before that: 2026-12-07 at `30745f3f` (code of `832e413f`) on Ledger `main` `30a8654e9`, 183 tests, 180 passed |
| Ledger | `v3.0.0-rc.6` (`adae7b5d0`, 2026-12-08, protocol 40), the code of `main` `f75d690cf` (only docs and CI files follow the tag): the CI pin (`ledger_it_image`) and the vendored protos since 2026-12-09, and nothing the spike calls changed (section 7). Before: `main` `e5484eac3` (2026-12-02), protos of `60ea68347`. RC.7 is announced with a one-time storage break and maybe a new protocol revision (Ledger `docs/ops/upgrades.md` at `f75d690cf`) |
| RFC | 0022, internal-rfcs#37 at `51a7239` (OPEN, CHANGES_REQUESTED) |
| EN-1480 POC | `poc/en-1480-batch-aggregate` at `8c146a688`, not on main. Results: [EN-1480 BatchAggregateVolumes](https://claude.ai/artifact/1AEVWdvSyELx8sLohKy7q8) |

How to read this document. Each claim has evidence (code `file:line`, a test, or a Ledger fact with its SHA) and a status:

- **proven**: a test or code path shows it;
- **proven by IT**: only an integration test on a live Ledger shows it;
- **partly**: true in the normal case, with a gap that is named;
- **not proven**: argued, with no test;
- **wrong**: the code does something else.

Each section ends with the decisions Engineering must take. Decisions already taken by product are listed once, in section 1, and are not reopened here.

## 1. Decisions already taken

| Decision | Where it is recorded |
|---|---|
| No closing run in v3.0.0. A period is attested by its last capture before the cut-off. The monthly close runs on a Ledger query checkpoint, in phase 4. | RFC `fb33699`; `docs/technical/control-ledger-layout-spike.md` "Closing a period" |
| Five templates, no CEL | ADR-006 (`docs/prd/adr-006-templates-without-cel.md`) |
| Tolerances per asset, exact by default | `docs/technical/templates.md` |
| Alert events go out through a relay on the broker, not through a Ledger events sink | Spike doc "Alert events"; the EN-2724 ask is withdrawn |
| The scheduler Lease is an optimization only. Correctness comes from the rule's sequence. | RFC UQ8; contract `TwoSchedulersCommitATickOnce` |
| EN-1480 is the target for stable reads | EN-2746; POC `8c146a688` |
| Lifecycle behavior is not configurable per rule | Spike doc "The alert lifecycle", audit of 18 scenarios (2026-11-30) |
| Signing is optional in v3.0.0. With a seed every control-ledger write is signed; without one writes are unsigned, and startup refuses to run on a cluster that requires signatures (`requireSignatures`, cluster-wide, off by default, Ledger `admission.go:1219` at `255391b6c`). Settles M1. | Owner, 2026-12-03; `ledger.Client.CheckSigningPolicy`, `TestSigningPolicy`, `TestIntegration_UnsignedClientOnAClusterThatAllowsIt`, `TestIntegration_SignedServeOnAClusterThatRequiresSignatures` |
| Provisioning stays at startup, as in the spike. The runtime token keeps the provisioning scopes; the RFC's one-shot job is dropped. Settles M3. | Owner, 2026-12-03 |
| `/_healthcheck` stays process-local, safe as a liveness probe. Startup fails when the Ledger is unreachable (`Discovery`); during an outage requests answer `503`. | Owner, 2026-12-03 |
| Of the API the RFC promises and the spike lacks, only `Idempotency-Key` on `POST` and `PATCH` stays in v3.0.0. The `/v3/` prefix, `Retry-After`, and per-RPC deadlines leave the v3.0.0 scope. Settles M2, M8, M9. | Owner, 2026-12-03 |
| `X-Request-ID` stays in v3.0.0, as the Formance engineering standard asks (`api-conventions.md`, request and trace correlation): the caller's identifier or a generated one, on every response, in logs and audit records, passed to the Ledger; a replay says it was replayed. Amends the decision above for the request ID; `Retry-After` stays out. | Owner, 2026-12-07 |
| Acknowledgements that make a slow evaluation re-read its sources until it runs out of attempts (B-D3) are an accepted risk in v3.0.0: the next tick tries again. | Owner, 2026-12-03 |
| Removed from the spike on 2026-12-04, for a first stable release: the `stale_holds` template (phase 4, last at `f2456dc4`); the `/ledgers*` and `/audit/*` routes, with the console's Audit tab (the audit API comes back with signing in phase 4, and a UI reads the data ledgers through the Ledger API with its user's token); the contract version stamp (one contract). The runtime no longer claims `ledger:ReadAudit`. Kept: `POST /rules/preview`, snooze and unsnooze, and the console as the front team's starting point. Snooze, unsnooze and `POST /rules/preview` ship in v3.0.0 (RFC amended). | Owner, 2026-12-04; spike `926ae329`, `5aa9083b`; `TestAuditAndLedgerIntrospectionRoutesAreNotServed`, `TestIntegration_LeastPrivilegeScopes` |
| The rule timeline and the alert events ship in v3.0.0: 17 operations. The timeline filters on the control ledger by view (`changes` hides the routine evaluations), category, period, verdict and a `[startTime, endTime)` window, and each evaluation returns its `transitionCount`; the console opens a timeline on the changes, with "+N more" linking to the rule's alerts when an evaluation made more than the 50 transitions it lists. The alert events take `view=changes` too, which hides the occurrences. A time window spans one month at most (31 days, owner 2026-12-08), a cursor's included; an open end is frozen at the first page. | Owner, 2026-12-08; `docs/technical/control-ledger-layout-spike.md` "Timeline filters"; `TestPortRuleTimelineFilters`, `RecordsBetweenTimes`, `TestAlertTransitionsAreNotable`, `TestAlertEventsView`, `TestRuleTimelineCursorIsChecked`, `frontend/lib/recon/timelineFilters.test.ts` |
| Alert actions carry no `by`: the actor is the token subject, or `anonymous` with `actor.source = "anonymous"` when auth is off; a body with `by` answers 400. A note is optional on `resolve`, as the v3.0.0 contract says, and required on `accept` only. The console sends an `Idempotency-Key` on the eight writes, one per distinct request while its form is open, and its Overview reads counts from the rules list instead of listing every alert, and lists the rules with active alerts rather than a sample of alerts (`207a6d31`). A source on a data ledger that does not exist shows its 400 on the Ledger field of every source that reads that ledger; a 503 reads "try again in a moment", matched on the status, not the code. | Owner, 2026-12-07 and 2026-12-08; `TestResolveActor`, `TestPortAlertActionsBindTheActor`, `TestHTTPOnMemstate`, `frontend/lib/recon/{idempotency,overview,client,ledgerNotFound}.test.ts` |
| The endpoint audit of 2026-12-08, one commit per point: one `transactionID` name, an integer, on every control-ledger reference; captures read by transaction range (`afterTransactionID`, `beforeTransactionID`, `order`); a capture carries `verdict` only, with `transitionCount` and `notable`, and a rule names its `lastEvaluationID`, so the rules list reads no capture; history pages check the rule and read their records at once; an evaluation replay reads its record after the claim marker; `PATCH` and `DELETE` read the rule once; a resolution's transaction references are read in parallel; the delete sweep lists only active alerts. The console reads resolved alerts on demand, a page at a time, and refreshes once after a write, without polling. | Owner, 2026-12-08; `34e2eabc`..`c3aa61d6`, review `3e3acc95`; `TestCapturesByTransactionRange`, `TestRuleTimelineCursorIsChecked`, `TestHistoryPagesReadTheRuleAndTheRecordsAtOnce`, `TestReplayedEvaluationReadsOneRecord`, `TestCaptureSaysWhetherTheRunIsNotable`, `TestRuleWritesReadTheRuleOnce`, `TestTransactionRefsAreReadAtOnce`, `TestCloseAlertsReadsOnlyActiveAlerts`, `TestRepeatedDeleteReadsNoAlert` |
| Every error the service answers carries an RFC-0016 code of the v3 contract: a path ID that is not a UUID and a body that is missing, not JSON, names an unknown field or is above 1 MiB answer `400 VALIDATION`, with `details` naming the parameter (`ruleID`, `alertID`) or `body`; an unreadable ledger answers `503 UNAVAILABLE`. The 401 and 403 stay as the go-libs auth middleware answers them for now (section 6). | Owner, 2026-12-08; `bb5c6809`; `TestContractDeclaresTheBadIDAnswer`, `TestGetRule_InvalidUUID`, `TestHTTPOnMemstate`; `docs/technical/api.md` "Errors" |

## 2. Release blockers

B1 to B4 were found by the audit of 2026-12-03, each reproduced or read in the code, and fixed the same day; B5 by the bug bounty of 2026-12-09. The last column gives the fix and the test that fails without it.

| # | Defect | Evidence | Failure | Fix |
|---|---|---|---|---|
| B1 | The default scopes cannot provision on current Ledger main. | Ledger `cb000799a` (#2680) moves index RPCs to `ledger:ReadIndexes` / `ledger:WriteIndexes` (`internal/adapter/auth/scopes.go:39-40` at `e5484eac3`). `ProvisioningScopes` (`internal/ledgerauth/token.go:46`) has neither. CI pins `nightly-1b606067c`, which predates the change. | Startup fails with PermissionDenied on an auth-enabled Ledger main. | **Fixed**: provisioning claims `ReadIndexes` and `WriteIndexes` (`ledgerauth/token.go`); a Ledger older than `cb000799a` ignores them. `TestProvisioningClaimsTheIndexScopes`; live on an auth-enabled `e5484eac3`, `TestIntegration_LeastPrivilegeScopes` passes, and fails without the fix (`missing required scope (required: [ledger:ReadIndexes])`). |
| B2 | A failure outside the read is silent and retried forever. | `scheduler.go:183-187`; probe `TestProbeFailedTickRetriedEveryInterval` | A planning error (duplicate fingerprint, non-integer amount) or a commit error (metadata limit) writes no capture and opens no `evaluation.failed`. The same firing re-reads every source each interval: 30 runs in 30 minutes. | **Fixed**: unusable outcomes are an evaluation failure, and a plan the store refuses for good is replaced by the capture of the refusal (`failedStage=commit`, `tick.Fallback`), so the tick is recorded once with `evaluation.failed`. Only transient failures are tried again. `TestUnusableOutcomesAreRecordedAsAFailure`, `TestARefusedPlanIsRecordedAsAFailure`, `TestARefusedTickIsRecordedOnce`, `TestPortARefusedEvaluationIsRecorded`. |
| B3 | The alert cap counts occurrences, so a busy period freezes. | `alertlife/plan.go:333` counts `Put` + `Bumps` | Above about 200 failing fingerprints, every run hits `alert.cap`: nothing opens, nothing resolves, and a checked manual resolution answers 503. | **Fixed**: the cap counts alert writes only; occurrences have their own bound (`MaxOccurrences`, 200), past which the alerts seen longest ago go first and the capture records `occurrencesSkipped`. `TestABusyPeriodIsNotFrozenByTheCap`, `TestSkippedOccurrencesRotate`. |
| B4 | Alert fields have no bound, except the raw evidence. | Evidence is bounded at 4 KiB per outcome (`alertlife/evidence.go:21-27`); notes, labels, actors and `transactionRefs` are not | A note just under 16 KiB on an acknowledgement makes the later auto-resolve exceed the metadata limit. The rule's whole evaluation batch then fails on every tick (B2), and a deletion sweep never finishes. | **Fixed**: the API bounds notes (1 KiB), the actor (256 B), labels (32, 1 KiB) and references (10 × 128 B), and `alertlife.FitAlert` keeps every alert write under 14 KiB by summarizing the evidence copies first. `TestFitAlertKeepsTheFieldsUnderTheBudget`, `TestAPoisonNoteNoLongerBlocksTheRule`, `TestPortBoundsWhatPeopleType`, `TestRuleLabelsAreBounded`. |
| B5 | An evaluation's batch can exceed the Ledger's metadata limit per command, and the period then freezes. Found by the bug bounty of 2026-12-09. | The caps count writes (200) and occurrences (200), not bytes (`alertlife/plan.go`); `checkLimits` checked the command limit per transaction (`ledgerstate/discovery.go`), while the Ledger adds up the whole batch (Ledger `main` `f919af17d`, `internal/domain/processing/processor.go:285-288`) | 200 alerts with 4 KiB of evidence and 20 labels carry 1.18 MB in one batch. The Ledger refuses it (`METADATA_LIMIT_EXCEEDED`, `dimension=command`) on every run: each records `evaluation.failed`, and nothing opens, resolves or counts in the period. B3's fix did not cover it. | **Fixed**: the planner measures a plan with `UnitOfWork.Bytes`, an upper bound of what the adapter writes, against `controlstate.MaxUnitBytes` (768 KiB): alert writes past it cap the plan like `MaxTransitions` (`alert.cap` with `plannedBytes`, `maxBytes`), occurrences past it wait like past `MaxOccurrences`; `checkLimits` adds up the whole batch. `TestOccurrencesPastTheByteBudgetWait`, `TestWritesPastTheByteBudgetCap`, `TestAnEvaluationFitsOneLedgerCommand`, `TestUnitBytesBoundTheLedgerBatch`, `TestCheckLimitsCountsTheWholeBatch`; live, `TestIntegration_ABusyPeriodFitsOneCommand` passes, and fails without the fix (`actual="1179425", dimension="command", limit="1048576"`). The deletion and expiry sweeps commit pages of 100 alerts: about 590 KB with 4 KiB of evidence, a 1 KiB note and 1 KiB of labels each, so under the limit; `checkLimits` now refuses a page that would not be |

## 3. Control ledger architecture

| Claim | Evidence | Status |
|---|---|---|
| One account per entity: `rule:{id}`, sequence `eval:rule:{id}`, alert per (rule, period, fingerprint), gauge `pool:rule:{id}` | `ledgerstate/layout.go:86-138`, chart `:164-184` | proven |
| The control ledger is STRICT, and a ledger without the ownership marker is refused | `ownership.go:42-79`; `TestCheckOwner`, `TestIntegration_ClaimControlLedger` | proven. The chart itself is not compared. |
| A version is claimed by the transaction reference `<entity>:v<n+1>`; a stale writer gets `TRANSACTION_REFERENCE_CONFLICT` | `layout.go:140-142`, `ledgerstate.go:444, 613-617`; Ledger `common.proto:2147` at `e5484eac3`. Recon never sets `skippable_reasons`. | proven |
| A rejected batch frees its references | `TestIntegration_RejectedBatchFreesItsReferences` | proven by IT |
| An idempotency key is never reused after a rejection | `plan.go:406-417`, `rulelife.go:252-260`, `actions.go:307` | partly: if an alert's `status` field and its status unit ever disagree, the re-plan rebuilds the same key and replays the rejection forever |
| Status units OPEN / ACK / ACCEPTED move between the gauge and the entity; giving back a unit the entity does not hold fails | `ledgerstate.go:556-570`, `scripts.go:59-87`; contract `StatusMoveGuardsTheStatus` | proven |
| `OCC` counts occurrences without changing the version; an occurrence holds the status unit | `ledgerstate.go:456-500, 583-585`; contracts `BumpKeepsTheVersion`, `BumpHoldGuardsTheStatus` | proven (a small ABA gap remains) |
| A precondition without a write uses two TRANSIENT accounts | `ledgerstate.go:589-593`; Ledger `write_set.go:1177` `ValidateTransientVolumes` at `e5484eac3` | proven, but no production path uses it today |
| Option B: a rule change claims the rule's sequence in the same transaction | `rulelife.go:259-266`; contracts `RuleChangeInvalidatesEvaluation`, `RuleChangeRetriesPastEvaluation` | proven |
| Only three Ledger reasons count as a conflict | `ledgerstate.go:638-727` | fixed 2026-12-03: a refusal without a reason is a rejection (the protocol gate sends none). Since 2026-12-09 the three reasons are the only conflicts: a Numscript short of funds carries `INSUFFICIENT_FUNDS` itself. Since 2026-12-09 (bug bounty) a refusal with the code `Unavailable` is transient whatever its reason, and so is `BALANCE_NOT_PRELOADED` (a balance the preload missed, as after a node starts; Ledger `main` `f75d690cf` `internal/domain/errors.go:1383-1401`): both were rejections, never retried, so a write right after a Ledger node started failed for good. `TestMapErrorClassifiesEveryKind` |
| Refusals are classified by their `ErrorInfo` reason, never by message text (AGENTS.md, invariant 3) | `ledger.ErrorReason` (`internal/ledger/reason.go`); `TestErrorReason`, `TestGetTransactionByReferenceReadsTheReason` | fixed 2026-12-09, four places: a key the cluster does not know reads `MISSING_SIGNATURE` (domain `ledger.signing`, Ledger `main` `f919af17d` `internal/adapter/grpcerr/signing.go:19`, since `ffab53d1c`), proven live by `TestIntegration_SignedServeOnAClusterThatRequiresSignatures`; a missing reference index reads `INDEX_NOT_FOUND` (`internal/domain/errors.go:349`), proven live by `TestIntegration_TransactionLookups`. In `ledgerstate.mapError`, the fallbacks on the message are gone: checked live on Ledger `e5484eac3`, a reused idempotency key carries `IDEMPOTENCY_KEY_CONFLICT` and a Numscript short of funds carries `INSUFFICIENT_FUNDS`, inline and stored (Ledger `main` `f75d690cf` `internal/domain/processing/numscript/vm.go:181-187`, since `0f4656d1e`, 2026-10-08), so a reuse falls back to nothing and `NUMSCRIPT_EXECUTION_ERROR` is a rejection whatever its message. The contract suite on the Ledger, in the three script modes, goes through both paths |
| Every list is an exact match on an indexed field | `ledgerstate.go:252-266`; Ledger `internal/query/compile.go:433-466` | partly: the rules list is a prefix scan paged in memory; captures, alerts, timelines and alert events page on the ledger since 2026-12-07 (B3), alerts defaulting to the active view |
| An index needs its field declared first | `ledgerstate.go:100-136`; Ledger `processor_index.go:89` | proven |
| Performance: +31 to 35 % commits/s, 23 accounts per rule instead of 204 | Spike doc "Benchmark" (2026-11-27 run, benchmark since removed) | proven at the time; not reproducible from the current tree |

**For Engineering:** decide whether the ownership check also compares the chart.

## 4. Rule and alert workflow

| Claim | Evidence | Status |
|---|---|---|
| Create, update, turn on or off and delete check If-Match against the rule version inside the write | `rulelife.go:126-143, 233-266`; contracts `DeleteRequiresTheVersionRead`, `SetEnabledRequiresTheVersionRead` | proven |
| A deleted or disabled rule stops before any source read | `tick.go:82-87`, `rulelife.go:102-110`; `DisableStopsAScheduledTickInFlight` | proven |
| Deletion resolves open alerts by a resumable sweep, in batches of 100 | `rulelife.go:299-357`; `DeleteClosesTheRuleAlerts` (3 alerts) | proven: `rulelife_test.go` (88.7 %), `TestSweepCrossesPages` (207 alerts over 3 pages) |
| Startup recovery finishes a sweep that was cut short | `port_recover.go:27-64`; `TestPortRecoverFinishesCutSweeps` | proven since 2026-12-03: it runs in the background after start and goes on past a failing rule (`TestPortRecoverGoesOnPastAFailingRule`); it still runs on every replica |
| Planner transition table, `not_reported`, `evaluation.failed` | `plan.go:286-347, 613-722`; alertlife tests (93 % coverage) | proven, for read, evaluate and commit failures since B2 was fixed |
| Checked resolution on continuous rules | `actions.go:92-120`; `TestResolveChecked*` | proven. Periodic rules (even the open period), disabled rules and meta-alerts resolve without a check, by design. |
| Acceptance: `exact` / `up_to`, limit, margin rounded towards the accepted amount, expiry at most 90 days, expiry sweep | `actions.go:148-253, 380-437`, `plan.go:670-694`; `TestAcceptCeiling`, `TestAcceptUpTo`, `TestExpireAcceptances` | proven, in `big.Int` |
| Closing an alert clears its snooze | `TestPortClosingAnAlertClearsItsSnooze` | proven |
| Two schedulers commit one tick once; an older tick stops after a newer one | `tick.go:72-114`; contracts `TwoSchedulersCommitATickOnce`, `OlderTickStopsAfterANewerOne` | proven (memory store; on the Ledger by IT) |
| Missed firings | `scheduler.go:168-227`; `TestDueAt_CollapsesMissedFirings` | proven: they collapse into the latest firing. Periods in between get no capture, and nothing flags it. |
| Event ID is a persisted UUIDv7; delivery at least once; the relay cursor moves by compare-and-swap | `plan.go:499-542`, `port_events.go:141-216`; `TestEventRelayRepublishesAfterABrokerFailure`, `TestEventRelayAfterARestoreRepublishesUnderTheSameIDs` | proven. Stable across a restore: proven on the port (a restore replays the backup's units of work into a fresh store); the Ledger side read in the code at `f75d690cf`: a backup is a whole Pebble checkpoint and `PrepareForBackup` drops only the cluster-local zones and the cache (`internal/infra/attributes/prepare.go:33-165`, zones in `internal/storage/dal/store.go:196-222`), so records, the relay cursor and idempotency keys rewind together. A real Ledger backup and restore is not run. |

Gaps found (not blockers):

- **Acknowledgements starve evaluations.** Each acknowledgement during a read forces a re-plan. Five in a row exhaust the attempts, and the tick is lost.
- **Clock skew.** A replica whose clock runs ahead commits a future tick, and every other replica stops until real time catches up (`tick.go:88`).
- **Period boundaries.** Periods are UTC and computed before the read; `schedule.tz` shifts only the cron (`port_eval.go:89`).
- **Read cost grows with history.** A continuous rule loads every alert it ever had, and the expiry sweep pages every accepted alert of a rule on each tick.
- **No per-rule in-flight guard.** A slow read overlaps the next tick of the same rule.

**For Engineering:**

1. A backoff for transient failures, which are still tried on every interval (B2 records the others since 2026-12-03).
2. The default of `MaxOccurrences` (200), now that occurrences no longer count towards the cap (B3).
3. How a period with no capture is detected.
4. Clock authority: refuse future ticks, or bound them by Ledger time.
5. Concurrency per rule and a global limit on reads.
6. Where recovery runs: it runs in the background on every replica; one replica would be enough.
7. Continuous rules: load only the reported fingerprints and the non-resolved alerts.
8. Deployment topology (M4, laouji's thread of 2026-10-15): one container with a Lease, or an API deployment and a single-replica worker for the scheduler, relay and recovery. Correctness holds either way; several relays publish duplicates. The owner leaves it to Engineering.
9. A status field that disagrees with its status unit (A-D7): move from the balances the alert holds, as `CloseAlerts` does, or detect it and open a meta-alert. The owner leaves it to Engineering.

Items 1, 3, 4 and 5 were offered to the owner for v3.0.0 on 2026-12-03 and left to Engineering as technical choices. RFC 0022 `c8b0303` (Implementation Plan, "Technical choices to validate") records a recommendation for each item: backoff per rule capped at the rule's interval; a count of collapsed firings on the capture with a meta-alert above one; refuse a tick ahead of the Ledger's time; an in-flight guard per rule, a global limit and a wall-clock bound; `MaxOccurrences` kept at 200 as a flag; recovery on the worker; continuous rules load only the reported fingerprints and the non-resolved alerts; an API deployment plus a single-replica worker; move from the balances for A-D7. None of it is built.

## 5. Safeguards

| Safeguard | Evidence | Status |
|---|---|---|
| If-Match / ETag on rules and alerts, checked inside the write | `port_rule.go:239-242`, `actions.go:280-308`; `TestPatchRule_IfMatchStale`, `TestIfMatch` | proven. A stale `If-Match` answers `409` even on a no-op `PATCH` (`TestPortNoOpPatchChecksIfMatch`, `356815ad`). Alert actions without `If-Match` apply to the current version, still checked inside the write against concurrent writes and by the status rules: decided on 2026-12-09, written in `api.md` ("Versions, ETags and If-Match") and `openapi.yaml`. |
| Ledger idempotency keys | `ledgerstate.go:345-353`; contracts `ReplayReturnsFirstOutcome`, `RejectedKeyStaysConsumed` | proven |
| API `Idempotency-Key` header | `internal/api/idempotency.go`, `controlstate/claim.go`, `ledgerstate/claim.go`; claim scenarios of the contract suite, `TestIdempotencyKey*`, `TestIntegration_IdempotencyKeyOnTheControlLedger` | proven since 2026-12-07, on the eight writes. Storage as RFC 0022 `895cd22` decides: a marker transaction `idem:{h}` rides on the request's first commit, with the fingerprint, and stores no response. A replay answers `Idempotent-Replay: true` with the success status and the entity as it is now (read like a `GET`), another request under the key 409 `IDEMPOTENCY_KEY_REUSED`, and a request that wrote nothing records a final answer (a no-op success, replayed like a write, or 409 `INVALID_TRANSITION`, `TRANSACTION_REF_MISMATCH`, stale `If-Match`, replayed word for word). See `control-ledger-layout-spike.md`, Idempotency-Key |
| Occurrence hold, ownership marker | see section 3 | proven |
| Transaction references on a resolution | `port_alert.go`, `port_refs.go`; `TestPortResolveChecksTransactionRefs`, `TestPortTransactionRefsBelongToTheCurrentEpisode` | proven since `356815ad`: checked against the current episode (`openedAt`, else `firstSeenAt`); at most 10 per resolution, bounded at the API (B4) |
| Evidence summarized above 4 KiB per outcome; every alert write under 14 KiB | `evidence.go` (`TruncateEvidence`, `FitAlert`), `discovery.go:92-133`; `TestOversizedEvidenceIsTruncatedDeterministically`, `TestFitAlertKeepsTheFieldsUnderTheBudget` | proven (B4 fixed) |
| Exact precision in `math/big`, never a silent zero | `plan.go:299`, `actions.go:174-199`, `ledgerstate.go:298-300` | proven since 2026-12-03: a gauge that holds units or overflows int64 fails the read (`gaugeCounts`, `TestGaugeCountsNeverReadsABrokenGaugeAsZero`) |
| Least-privilege scopes | `ledgerauth/token.go`; `TestProvisioningClaimsTheIndexScopes`, `TestIntegration_LeastPrivilegeScopes` | proven on an auth-enabled Ledger `e5484eac3` (B1 fixed, 2026-12-03). `WriteOps` is still claimed for key registration (see UQ5). The runtime token keeps `WriteLedger`, so the production client holds no call it does not use: deleting a ledger, seeding account metadata and the other test-only calls live in `internal/ledger/ledgertest`, which production code does not import. |
| Strict bodies | `api/decode.go`: 1 MiB, unknown fields refused, unknown query parameters refused | proven |
| Signing optional, required by the cluster policy | `cmd/ledger.go` (no seed: unsigned writes), `ledger.Client.CheckSigningPolicy` at startup; `TestSigningPolicy`, `TestIntegration_UnsignedClientOnAClusterThatAllowsIt`, `TestIntegration_SignedServeOnAClusterThatRequiresSignatures` | proven since 2026-12-09 against a live Ledger of its own (`RECON_LEDGER_SIGNING_ADDR`): the serve command with a seed registers its key, provisions and commits signed writes; after `require_signatures` is turned on, a start without a seed fails with `ErrSignaturesRequired` before any write, the Ledger refuses an unsigned write (`Unauthenticated`, reason `MISSING_SIGNATURE`, Ledger `main` `f919af17d` `internal/adapter/grpcerr/signing.go:19`), and a signed restart finds its key registered and creates a rule through the API. The test fails when the startup check is removed |
| Bounded retries | every re-plan loop stops at 5 attempts | proven |
| A Ledger account read stopped early closes its stream | `ledger.Client.QueryAccountsFunc` cancels its stream on return; `TestAStoppedAccountReadClosesItsStream` | fixed 2026-12-09 (bug bounty): a read past the accounts budget, or the one-account probe of `ValidateQuery`, left its stream open, and the Ledger's handler blocked in it, until the context ended. The scheduler reads under a context that lasts as long as the process, so a rule over its budget held one more Ledger read on every tick until shutdown. |

## 6. Ledger v3 and Connectivity conventions

Sources: Ledger `main` `e5484eac3` (AGENTS.md, 245 lines), Connectivity `main` `f2d47af5` (AGENTS.md, 271 lines), `formance-engineering-standards` 3.4.0.

| To adopt | Recon today |
|---|---|
| A real AGENTS.md: routing by code area, authority order between docs, numbered invariants, commands, definition of done, known traps; CLAUDE.md as `@AGENTS.md` | since `356815ad`: precision rule, Ledger facts, tests, generated code, docs by change type. Since 2026-12-09: routing by code area (docs to read and invariants for `internal/controlstate`, `api`, `ledger*`, `scheduler`, `templates` and `cmd`), an authority order between code, `openapi.yaml`, `docs/technical/` and the ADRs, six numbered invariants, a definition of done, known traps, and `CLAUDE.md` as `@AGENTS.md` |
| A `.golangci.yml` allowlist (Ledger `main` `f919af17d`: 64 linters, including `exhaustive`, and the formatters gci, gofmt and goimports) | since 2026-12-08, `.golangci.yml` runs the Ledger's formatters with its import order (standard, dependencies, `github.com/formancehq/`, module) over golangci-lint's standard linters. The Ledger's 64 linters, measured on the spike the same day: 1,182 findings, of which `nlreturn` 826, `gci` and `goimports` 95 (now fixed), `modernize` and `intrange` 126 (auto-fixable), `gosec` 48 (32 in `tools/bench-txlevel`; in the service, integer conversions on bounded page sizes and counts, and key and CA files read from a configured path), `errchkjson` 25 (`json.Marshal` on string maps), `errorlint` 11 (all deliberate: `%w` on the sentinel, `%v` on the cause, to keep internals out of the answer), 51 others. No finding in the service code is a bug. The full list is left to slice S0 |
| `generate` in `just pre-commit` | since 2026-12-09, `just pre-commit` runs `generate`, then tidy and lint, so CI's Dirty job fails on stale generated code. The Nix shell takes `protoc` 32.1 from the stable channel and the generators from `nixpkgs-unstable`, locked to the Ledger's revision `c043004d` (Ledger `main` `f919af17d`, `flake.nix:108-114`): `protoc-gen-go` v1.36.12, `protoc-gen-go-grpc` 1.6.2, `protoc-gen-go-vtproto` 0.6.0, `mockgen` 0.6.0. The same lock moves golangci-lint in the shell from 2.11.0 to 2.13.2 (0 issues) |
| A real readiness check, switched off first at shutdown | `/_healthcheck` stays process-local by decision (section 1) |
| `X-Request-ID` on every response, in logs and audit records, passed to the Ledger | missing; stays in v3.0.0 by decision (section 1), slice S12 |
| `Retry-After` on every 503 (Ledger `error_handler.go:112-126`) | missing; out of v3.0.0 by decision (section 1) |
| `Idempotency-Key` on POST, with a documented replay window (Ledger keeps keys 24 h) | built 2026-12-07 (section 5); markers last as long as the control ledger |
| Scopes per route, checked by a test | per HTTP method, which with two scopes is per route: a `GET` needs `reconciliation:read` or `:write`, any other method `:write` (go-libs v5.6.1 `pkg/authn/jwt/scopes.go:12-26`). go-libs checks it only with `--auth-check-scopes`; the Operator sets it by default in a Stack with Auth (`AUTH_CHECK_SCOPES=true`, `AUTH_SERVICE=reconciliation`; Operator `main` `c4049800`, 2026-12-08, `internal/resources/auths/env.go:58-114`). `openapi.yaml` declares that scope on every operation (`GET /rules/{ruleID}/captures` declared none until 2026-12-08), held by `TestContractScopesMatchTheMethodRule`. Scopes per route read from the contract (go-libs `CheckEndpointSpecificScopesClaim`) wait for finer rights (RFC 0019) |
| 401 `UNAUTHENTICATED` and 403 `PERMISSION_DENIED`, with the error envelope (RFC-0016, v3 contract) | the go-libs auth middleware answers first with a bare 401, a missing scope included, and never 403. go-libs v5.6.1 reports a missing method scope as untyped text, so Recon cannot tell it apart without reading the message. Left as is for now (owner, 2026-12-08); the fix belongs in go-libs: a typed missing-scope error and an envelope on both statuses |
| An ADR index with status and implementation columns (Connectivity `docs/decisions`) | since 2026-12-09, [`docs/prd/adr-index.md`](../prd/adr-index.md): each ADR with its status and its implementation on the spike, the RFCs that shape them, and the rule that a status change or an implementation updates the index in the same change |
| `/v3/` paths, or a recorded waiver | unversioned paths; out of v3.0.0 by decision (section 1), so the RFC records the waiver |

Where Recon is aligned: one go-libs major, v5.6.1, wired like the Ledger (`observefx`, `authnfx`, `servicefx`; v1.7.2 and its logger bridge removed on 2026-12-08), one logger for the whole process, HTTP requests included, so request errors follow `--json-formatting-logger` and carry the request's `trace_id` and `span_id` when traces are on (`TestRequestErrorsGoToTheApplicationLogger`, `TestRequestErrorsCarryTheRequestSpan`), error envelope, RFC-0016 error codes on every service error (`bb5c6809`) and cursors, strict decoding, classification by `ErrorInfo` reason, retries on `UNAVAILABLE` only with bounded backoff, the trace context on every Ledger RPC (`otelgrpc` on the client, so a request and the Ledger's server spans form one trace; `TestClientCarriesTheTraceContextOnUnaryRPC`, `…OnStreamingRPC`), `-race`, and Codecov at 80 % on new code, fed by the unit run and the integration run against a pinned Ledger (2026-12-08: 83 % of the code in Codecov's scope from the unit run, 91 % with the integration run), shared `formancehq/ci` workflows, CI check of the protocol version. Neither Ledger nor Connectivity has ETag / If-Match on HTTP; Recon is ahead there. One open point: a stale `If-Match` answers `409`, where HTTP would use `412` (RFC-0016 allows `409`).

Deployment check from the go-libs v5 move: `--otel-traces`, `--otel-metrics` and `--licence-enabled` are gone. Traces and metrics are on when `--otel-traces-exporter` or `--otel-metrics-exporter` names an exporter (`stdout` or `otlp`); empty, the default, turns them off. A deployment that passes the removed flags on the command line fails at startup; as environment variables (`OTEL_TRACES`, `OTEL_METRICS`, `LICENCE_ENABLED`) they are ignored. The Operator passes environment variables only, and names the exporter (`OTEL_TRACES_EXPORTER=otlp`, `OTEL_METRICS_EXPORTER=otlp`) whenever it turns telemetry on, so a Stack keeps its traces and metrics (Operator `main` `c4049800`, 2026-12-08, `internal/resources/settings/opentelemetry.go:217-238` with a collector, `:260-280` without). The licence check runs only in a build with the `production` tag, as for every go-libs v5 service; with v1 it never ran, because `--licence-enabled` was read from the persistent flags and Recon declared it on the command.

The Operator cannot deploy v3.0.0 yet. Checked on Operator `main` `c4049800`, 2026-12-08:

- It lists Reconciliation among the modules incompatible with Ledger v3 (`internal/resources/ledgers/compatibility.go:15-26`) and refuses to switch a Stack's Ledger to v3 while the module is installed (`:63-91`).
- The Reconciliation reconciler requires a Ledger before `v3.0.0-0` (`internal/resources/reconciliations/init.go:121`). Once the primary Ledger v3 cluster exists, `CleanupLegacyModuleOnV3` deletes the module's Deployments, Jobs, AuthClient and GatewayHTTPAPI.
- What the Operator calls the "v3 topology" is the Postgres line from v2.4.0 (`ReconciliationV3Version`, `api/formance.com/v1beta1/reconciliation_types.go:24`). For it the Operator:
  - runs the database migrations (`init.go:83`);
  - starts a `serve` and a `worker` Deployment (`deployments.go:56`, `:67`);
  - passes the `POSTGRES_*` variables;
  - issues an AuthClient with `ledger:read payments:read` (`init.go:69`).

  The spike has no Postgres, no `migrate` command and no `worker` command: it runs `serve` only.

Deploying v3.0.0 is Operator work. The Operator's Connectivity reconciler is the model for it:

- It waits for a ready primary Ledger v3.
- It creates a ledger-operator `Credentials` with `superuser: false` and fixed scopes, and waits for its `keyID` and the Secret distributed into the Stack namespace (`internal/resources/connectivities/init.go:827-894`).
- It routes the Ledger gRPC traffic through the Stack Gateway (#576).

For Recon v3, the Operator work is:

1. **A version gate.** v3.0.0 and later require Ledger v3; earlier versions keep requiring Ledger v2.
2. **A `Credentials` object**, holding the scopes the token claims by default: `ledgerauth.RuntimeScopes` plus `ProvisioningScopes` (`internal/ledgerauth/token.go:44-55`). `ledger:WriteOps` serves one call only, `RegisterSigningKey`, which runs only when a signing seed is set (`internal/ledger/client.go:257-271`; UQ5).
3. **The environment** (go-libs binds every flag to its upper-case name):
   - the Ledger connection: `LEDGER_GRPC_ADDRESS`, `LEDGER_AUTH_KEY_ID`, `LEDGER_AUTH_KEY_FILE`, `LEDGER_AUTH_SUBJECT`, and the `LEDGER_TLS_*` variables, or `LEDGER_INSECURE`;
   - `LEDGER_CONTROL_V3_NAME`;
   - `AUDIT_SIGNING_KEY_SEED_FILE`, when signing;
   - the publisher variables, since alert events go out only with a broker.
4. **Removals.** Drop the database, the migration job and the worker.

Not ticketed yet.

## 7. RFC 0022

| Question | Answer and evidence | Status | Left to Engineering |
|---|---|---|---|
| UQ1 gRPC for the public API | HTTP only in v3.0.0. gRPC is not planned in phase 4: it waits for a first consumer, or for RFC-0012 to settle the artifact registry and the conformance suite (owner, 2026-12-08; RFC `51a7239`; Jira EN-3628, not scheduled; `ledger-grpc-audit.md:57-73`) | answered, not proven | Decision Meeting (RFC-0012 exception) |
| UQ2 Per-ledger authorization (EN-2771) | Not a blocker: ownership marker, no management scope at runtime | mitigation proven (`TestIntegration_LeastPrivilegeScopes`) | Adopt EN-2771 when it ships |
| UQ3 Published protos (EN-2813) | Vendored, pinned, checked in CI (`TestIntegration_ProtocolVersionMatchesServer`) | proven | Pin policy: tag or main nightly |
| UQ4 Recon's own rights | `reconciliation:read` / `:write`; granular rights wait for RFC 0019 | answered, not proven | Accept the two labels; RFC 0019 has had no review since 2026-11-02 |
| UQ5 Signing key custody | The Operator registers the key | **not built**: the spike registers its own key with `WriteOps` | Since signing is optional (M1), only deployments with a seed need the key registered. Operator work for those; decide whether the runtime keeps `WriteOps` |
| UQ6 Phase exception | One integration branch, draft PR, review per slice | answered, not proven (CI runs on pushes to `spike/*` since 2026-12-09: Dirty, unit tests, and the integration suite on the pinned Ledger `main` nightly, signing Ledger included) | Decision Meeting (RFC-0002 exception) |
| UQ7 EPHEMERAL purge (EN-2036) | Not needed by the control ledger | proven | none for v3.0.0 |
| UQ8 Scheduler election | Lease as an optimization; since `c8b0303` the RFC names the alternative, an API deployment plus a single-replica worker with no Lease | proven for captures | **The relay runs with the scheduler**: several schedulers mean duplicate publishes. Decide the mechanism and answer laouji. |

Review threads still open on #37:

- gfyrag (CHANGES_REQUESTED, 2026-11-05): the event ID is answered in `8d32db6` and built in the spike, but his re-review was never requested.
- flemzord: no review yet.
- laouji (2026-10-15): what the API guarantees, who calls it, and why not separate scheduler and API containers. No reply.
- Two bot threads with no reply: `/_healthcheck` outside `/v3/` (L208); L420 contradicts L185 on repeat failures.

RFC text that contradicts the spike:

| # | RFC says | Spike does | Decision |
|---|---|---|---|
| M1 | v3.0.0 does not sign (L252, L383) | signs when a seed is set; refuses to start without one on a cluster that requires signatures | **Decided** 2026-12-03: optional signing; RFC amended |
| M2 | every route under `/v3/` | unversioned routes | **Decided** 2026-12-03: no prefix in v3.0.0; RFC amended |
| M3 | a one-shot provisioning job | provisions at startup, with every provisioning scope | **Decided** 2026-12-03: provisioning at startup; RFC amended |
| M6 | never decodes `serialized_order` | decoded it for the audit tab until 2026-12-04 | **Settled**: the audit routes and the decoding were removed from the spike on 2026-12-04 |
| M8, M9 | deadlines on every RPC; `Idempotency-Key`; `Retry-After`; `VERSION_MISMATCH` | none is built | **Decided** 2026-12-03: only `Idempotency-Key` stays in v3.0.0 (slice S12); RFC amended |
| M10 | 12 operations in v3.0.0 | 17, including preview, snooze, timeline and events | **Settled** 2026-12-04: snooze and preview ship in v3.0.0, RFC `2376248` amended to 15 operations; 2026-12-08: the timeline and the alert events ship in v3.0.0 too, 17 operations (P3 leaves phase 4) |
| M14 | `status: accepted` | the PR has changes requested | Set `proposed` until the Decision Meeting |

Ledger asks:

| Ask | Ticket | On Ledger main `30a8654e9` | Needed for v3.0.0? |
|---|---|---|---|
| One-snapshot multi-ledger reads | EN-1480, EN-2329 | POC only (`8c146a688`) | target for stable reads |
| Per-ledger authorization | EN-2771 | absent | no (mitigated) |
| Published protos / Go client | EN-2813, EN-2476 (#2149) | absent | no |
| K/V in the same batch | EN-2772 (#2487 draft) | absent | no |
| EPHEMERAL full purge | EN-2036 (#2529) | per-volume purge only; `has asset` per cell since `30a8654e9` (#2710, EN-3436), the step the Ledger set before re-landing the purge | no (phase 4, stale holds, where `has asset` can replace the teardown write) |
| Monthly query checkpoint | none | `SetQueryCheckpointScheduleRequest` exists | phase 4 |
| Sink filter by ledger | EN-2724 | absent | **no longer needed**: remove from the RFC |
| List ordering | EN-1351 | absent | no |

Ledger `main` from `e5484eac3` to `f75d690cf` (36 commits; read in the code up to `30a8654e9` on 2026-12-07, the five after it on 2026-12-09). `v3.0.0-rc.6` (`adae7b5d0`) has the code of `f75d690cf`. Protocol 40 throughout; the wire changes are additive except one removed RPC. None touches a call the spike makes:

| Change | Ledger | Effect on the spike |
|---|---|---|
| `has asset` lists the accounts that hold a volume cell, no longer every account that ever held one; an EPHEMERAL account drops out once purged | #2710 (`30a8654e9`, EN-3436), not in rc.5 | none: the spike never filters on an asset. It matters for `stale_holds` (phase 4) and ADR-005's hold listing |
| `ClusterPolicy` gains the technical settings (bloom filters, hash, rotation) | #2691 (`cab2ce178`, EN-3340) | none: `Discovery` reads only the metadata limits, unchanged (`ledgerstate/discovery.go:68-80`) |
| `RestoreService.ValidateRestore` removed (wire exception, rc.6) | #2718 (`b3ad0e0d4`) | none: not called |
| Kafka sink: `acks=all`, idempotent producer, Kafka 2.1 minimum | #2722 (`eae4126e5`) | none: the relay publishes alert events, no Ledger sink |
| New reverts post the compensating postings in reverse order | #2624 (`1042c7958`) | none: the spike reads only `reverted` on cited bookings |
| A transaction's `updated_at` moves on a later metadata change or revert (capability `TransactionUpdatedAt`) | #2681 (`a50b04bd7`) | none: the spike reads `id`, `reverted` and `inserted_at` only (`api/service/port_refs.go:145`) |

## 8. Order of work proposed to Engineering

1. Review the fixes of B1 to B4 (2026-12-03). The CI pin is `v3.0.0-rc.6` since 2026-12-09 (`nightly-e5484eac3` before), past `cb000799a`; the whole integration suite, auth included, passed on that commit, and again on 2026-12-07 at `3fd775f7` (B3 paging and the UI handover alignment included).
2. Agree with or challenge each technical choice before the slice that ports it starts: RFC 0022 `c8b0303` (Implementation Plan, "Technical choices to validate") and the checklist on EN-2746, 80 choices in 13 use cases, owner decisions included.
3. M1 and M3 are settled (section 1). Left for UQ5: whether the runtime keeps `ledger:WriteOps` to register its own key on a cluster with no key yet, or the platform always registers it. The RFC recommends claiming it only when a signing seed is configured (`c8b0303`).
4. Answer laouji, request gfyrag's re-review, get flemzord's review, then the Decision Meeting on UQ1 and UQ6.
5. Fix the RFC text (M2, M5 to M14, the two bot threads).
6. ~~Build `Idempotency-Key` on `POST` and `PATCH`~~: built on the spike on 2026-12-07 (section 5); the reference index is now provisioned at startup.
7. Then the workflow gaps of section 4 and the conventions of section 6.
