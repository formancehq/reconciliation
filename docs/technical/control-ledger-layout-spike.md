# Control ledger layout spike

> **Record, not a reference.** This page is the dated log of the spike: what was tried, measured, reviewed and decided. It is not authoritative for current behavior. When it disagrees with [architecture.md](./architecture.md), [ledger-v3-storage.md](./ledger-v3-storage.md), [workflows.md](./workflows.md), [api.md](./api.md) or [scheduler.md](./scheduler.md), those pages are right. Do not update a past entry to match the code: update the page that owns the fact.

This spike implements the control ledger layout of RFC 0022 (`9959818`) behind the `ControlState` port. It runs the contract suite on a live Ledger, then benchmarks the new layout against the prototype's layout. Since 2026-12-01 the service and the console run on it: see [The service on the port](#the-service-on-the-port-s12). Branch `spike/control-ledger-layout`, started 2026-11-27 on Ledger `main` at `60ea68347` (protocol 40), one local node. The work of 2026-12-01 ran on the same build; the whole `it` suite also passes on Ledger `v3.0.0-rc.5` and on `main` at `1b606067c` (see [CI on Ledger main](#ci-on-ledger-main)).

## What the spike adds

| Package | Change |
|---|---|
| `internal/controlstate` | Adds `Write.Move` (status units), `Bump` (a counter and live fields, with no version change), and `Entry.Balances` and `Entry.Live`. |
| `internal/controlstate/memstate` | Implements `Move` and `Bump`, as the reference behavior. |
| `internal/controlstate/controlstatetest` | Adds two contract tests: `StatusMoveGuardsTheStatus` and `BumpKeepsTheVersion`. |
| `internal/controlstate/ledgerstate` | The new adapter: one account per entity, `[V 1]` under the reference `<entity>:v<n+1>`, status assets, a gauge per rule, indexed transaction metadata, and `Load` in one `ListAccounts`. `layout.go` holds the reconciliation chart (`Recon`, STRICT); the generic layout of the contract suite is test code (`generic_it_test.go`). |
| `internal/controlstate/rulelife` | Rule creation, turning a rule on and off, deletion, and the sweep that resolves a deleted rule's alerts. See [Deleting a rule](#deleting-a-rule) and [Turning a rule off](#turning-a-rule-off). |
| `internal/controlstate/alertlife` | The evaluation planner and the alert actions (acknowledge, resolve, accept, snooze, unsnooze). See [The alert lifecycle](#the-alert-lifecycle). |
| `internal/api/service` (`port*.go`) | `PortService`, the API on the port: rules, evaluations, alerts, captures, timeline, transaction references, startup recovery. See [The service on the port](#the-service-on-the-port-s12). |
| `internal/scheduler` | On the port, each due rule goes through `tick.Commit` for its cron instant, and the expired acceptances of every rule that holds an accepted alert are swept on every tick. |
| `cmd` | serves `PortService` on the control ledger `--ledger-control-v3-name` (`recon-control`), created STRICT with the reconciliation chart and the ownership marker (a ledger without it is refused). The prototype store and `--control-store` were removed on 2026-12-01 (see Prototype removed). |

How the new adapter maps the port:

- **A write** posts `[V 1]` from the gauge to the entity, under the transaction reference of version n+1. A writer that read an outdated version gets `TRANSACTION_REFERENCE_CONFLICT`, which the adapter returns as `ErrConflict`.
- **A move** posts a status unit between the gauge and the entity. Giving back a unit the entity does not hold fails with `INSUFFICIENT_FUNDS`.
- **A hold** posts the status unit from the entity to itself before the bump's counters: nothing moves, and an entity that does not hold it fails with `INSUFFICIENT_FUNDS`.
- **A precondition without a write** is invalid since 2026-12-22. Its two callers, the acceptance and the expiry sweep, expected the rule only to learn that it was not deleted; the outcome of a crossing deletion no longer needs it. Before, it read the `V` balance with Numscript `balance()` (2026-12-21), and first used two TRANSIENT accounts, which formancehq/ledger#2842 removes.
- **A bump** posts the counter asset (`OCC`) and sets `live.*` account metadata, without posting `V`.
- **A record** rides on its subject's write transaction. Otherwise it is a transaction of its own that posts `[CSR 1]` from the gauge to itself. Records are listed through the indexed transaction metadata `cs_subject`.
- **Error mapping.** Refusals are classified by the Ledger's `ErrorInfo` reason. Only a reference conflict or insufficient funds (`INSUFFICIENT_FUNDS`) count as `ErrConflict`. A refusal without a reason, such as the gRPC protocol gate, is a rejection, never a conflict. A chart refusal (`ACCOUNT_NOT_MATCHING_TYPE`) is returned as it is, so callers do not retry it.

Fact checked against this Ledger: an index needs its field declared in the metadata schema first (`SetMetadataFieldType`). Otherwise `CreateIndex` fails with `metadata field not in schema`.

## Tests

- `TestIntegration_ControlStateContract`: the suite has 33 scenarios (`suite.go`, 2026-12-02); 32 of 32 passed on Ledger `main` (`60ea68347` and `1b606067c`, 2026-12-01), in each of the three script modes. Five were added on 2026-12-01: `ListPageWalksEveryMatchOnce`, `RecordsPageNewestFirst`, `BumpHoldGuardsTheStatus`, `ReceiptNamesTheRecords` and, with the event relay, `FeedReadsRecordsInCommitOrder`. They include the three reproduced races, the guard without a write (removed on 2026-12-22 with the capability), the status move and the bump. They also include the two rule-change scenarios of option B. In the first, a rule change claims the rule's sequence, so an evaluation planned on the old rule conflicts and re-plans. In the second, a rule change that loses the sequence to an evaluation retries with the same rule version, without a `409`. `TwoSchedulersCommitATickOnce` and `OlderTickStopsAfterANewerOne` check the scheduler rule of RFC 0022 Unresolved Question 8 (package `internal/controlstate/tick`): two replicas that run the same tick both read the sources, one capture commits and the other gets a conflict, re-reads the sequence, finds its tick in `lastTick` and stops, with no error and no second read; and a replica that wakes up after a newer tick was captured stops before reading anything. So the scheduler Lease only saves reads: correctness comes from the sequence. The four deletion scenarios and the three on/off scenarios are described in [Deleting a rule](#deleting-a-rule) and [Turning a rule off](#turning-a-rule-off).
- `TestIntegration_ReconChart`: one alert's life on the reconciliation chart in STRICT mode. The test checks the gauge balances at each step (`V -4, OPEN -1, OCC -1`, then `V -5, ACK -1, OCC -2`) and the projected `status` metadata. It also checks that an address outside the chart is refused, and that the refusal is not a conflict.

- `TestIntegration_RejectedBatchFreesItsReferences`: a batch the ledger rejects takes none of its transaction references. The batch writes a new rule A, then a stale write on rule B, in that order. B's reference conflict rejects the batch, and A's reference `rule:{a}:v1` stays free: no transaction holds it, and the same write re-planned under a new idempotency key commits at version 1. Replaying the rejected idempotency key returns the first outcome, the same conflict. So re-planning after a conflict never needs a new reference, only a new idempotency key.

- `TestIntegration_ReconAlertLifecycle`: the planner and the alert actions on the reconciliation chart in STRICT mode. An alert opens, takes an occurrence, is acknowledged and accepted, absorbs a failure with the same amount, reopens on a new amount and is resolved by a pass. A read failure opens `evaluation.failed`, and the next run resolves it. At the end the rule's gauge counts no open, acknowledged or accepted alert.
- `TestIntegration_ReconCheckedResolveAndExpiry`: on the STRICT chart, a checked resolution is refused while the gap is there and lands with its capture once it is gone; an `up_to` acceptance past its `expiresAt` is reopened by the expiry sweep.
- `TestIntegration_ReconRuleDeletion`: a rule with an open alert is deleted on the reconciliation chart in STRICT mode. The rule leaves the active list, the alert is resolved, the gauge counts no open alert, and the rule account stays, marked `deleted`.

Run them with `RECON_LEDGER_ADDR=<ledger> go test -tags it -run 'TestIntegration_' ./internal/controlstate/ledgerstate/`.

## Benchmark

`TestIntegration_BenchLayouts` ran with `RECON_BENCH=1`, and `RECON_BENCH_RULES`, `RECON_BENCH_CYCLES`, `RECON_BENCH_WORKERS` and `RECON_BENCH_OUT` set the scale and the output file. It was removed with the prototype store on 2026-12-01 (see [Prototype removed](#prototype-removed-2026-12-01)); the results below stay. They are historical: measured once, on a Ledger beta of the time, against a prototype that no longer exists. The current layout has not been re-measured since; the benchmark's single-layout half is in `9d890450^` (`internal/controlstate/ledgerstate/bench_it_test.go`).

The run measured here: 100 rules, 20 cycles of 6 evaluations each, 16 workers. Each cycle runs in a period of its own:

1. pass
2. fail, which opens the alert
3. fail again
4. acknowledge
5. fail again
6. pass, which resolves the alert

That makes 12,100 commits per layout.

### Writes

| Layout | Commits/s | Commit latency p50 / p95 / p99 | Accounts after | Accounts per rule |
|---|---|---|---|---|
| Prototype: one account per version | 439 | 18.4 / 23.7 / 26.4 ms | 20,401 | 204 |
| RFC 0022: one account per entity | **577** (+31 %) | 17.7 / 21.8 / 24.2 ms | **2,300** | **23** |
| Second run, after the review fixes: prototype / RFC 0022 | 420 / **565** (+35 %) | 18.1 / 22.0 / 24.4 ms (RFC 0022) | 20,401 / 2,300 | 204 / 23 |

The new layout keeps one gauge, one rule, one counter and one alert account per (rule, period) that failed. The prototype adds one account per version written, about 10 per evaluation cycle, and the gap grows with every run. Commit latency is set by the Raft commit on both layouts. The throughput gain comes from creating fewer accounts. This matches Ledger ADR 0004, which measured about 55k tx/s when transactions create accounts against about 120k when they reuse them.

### Reads on the new layout (30 repetitions, p50 / p95)

| Read | Call | Latency |
|---|---|---|
| Load a unit of work (rule, counter, alert) | 1 `ListAccounts` on an `or` of 3 exact addresses | 10.5 / 11.4 ms |
| Same | 3 `GetAccount` | 31.4 / 32.3 ms |
| Counts for a page of 100 rules | `ListAccounts` on `pool:rule:` (the gauges) | 10.6 / 17.1 ms |
| Same | `AggregateVolumes` grouped, `status` filter (active alerts only) | 10.5 / 11.9 ms |
| Same | `AggregateVolumes` grouped, address prefix only (visits all 2,000 alerts) | **20.7 / 23.9 ms** |
| Counts for one rule | `GetAccount` on its gauge | 10.3 / 11.1 ms |
| Is the last period green, over all rules? | `AggregateVolumes`, `period` + `status` filter | 10.5 / 11.1 ms |
| Timeline of one rule, first page | `ListTransactions` on `metadata[rule]`, page 100 | 10.5 / 13.9 ms |

Reading the numbers:

- **About 10 ms is the floor of any read on this node.** It is the linearizable read barrier, so a single call costs the same whatever it reads. That is why one `ListAccounts` on 3 addresses is three times faster than 3 `GetAccount`.
- **The aggregation rule is confirmed.** Without a `status` filter, `AggregateVolumes` visits every alert account, resolved history included, and doubles its cost at 2,000 alerts. That cost grows with the history. With the filter, or with the gauges, the cost stays at the floor.
- The gauge read is one point read per rule, and needs neither a scan nor the read index.

## Rule changes: option B

A rule change writes the rule and also claims the next version of the rule's sequence (`eval:rule:{id}`), in one transaction. Evaluations need no guard on the rule, so the hot path keeps one transaction per evaluation. The sequence becomes the rule's ordered, gapless audit trail: every capture sits after the configuration it used, and every change sits between two evaluations, with its actor and diff. The alternative, a TRANSIENT guard on the rule in every evaluation, would have added one transaction to each evaluation. The guard stays available for rare cases. RFC 0022 records the choice.

## Deleting a rule

The ledger deletes nothing, so a deleted rule keeps its accounts, captures and timeline. Package `internal/controlstate/rulelife` makes the deletion a rule change, like option B:

1. **One unit of work** takes the next version of the rule and of its sequence. Both get `state=deleted`. The rule also gets `enabled=false` and `deletedAt`, and keeps its definition. The sequence records the `rule.deleted` activity, so the deletion has its place among the evaluations.
2. **If-Match.** The caller passes the rule version it read. A rule that moved since then fails with `ErrConflict`, which the API answers with `409`. A sequence that moved alone, because an evaluation committed in between, is re-read and the deletion retried. Deleting a deleted or unknown rule returns `ErrNotFound`, which is `404`.
3. **Evaluations stop.** An evaluation planned on the live rule expected the old sequence version, so its capture conflicts. The scheduler's next tick finds the sequence deleted: `tick.Commit` returns `RuleDeleted` before reading any source.
4. **Alerts are resolved by a sweep.** `CloseAlerts` resolves the deleted rule's open and acknowledged alerts with the resolution `rule_deleted`, in batches of 100, and gives their `OPEN` or `ACK` unit back to the gauge. Accepted and resolved alerts stay as they are, and occurrences are kept. The number of alerts has no bound, so they cannot ride on the deletion itself. The sweep can run again at any time. Until it ends, the rule's gauge still counts the alerts, which is how a sweep that stopped half-way is found again. The sweep lists the rule's alerts with a `status` filter (`open`, then `ack`), so it never reads the resolved and accepted ones, which only accumulate; a `DELETE` repeated on a deleted rule reads the gauge first and lists nothing when it counts no active alert.

**Filtering in the API.** Two projected fields carry it, each an exact match on an indexed metadata key:

| Read | Filter | Effect |
|---|---|---|
| List rules (default) | `state=active` | Deleted rules are left out. |
| Deleted rules (port only) | `state=deleted` | Deleted rules only, for a future audit view. The API does not expose it: `GET /rules` rejects a `state` key. |
| Scheduler | `state=active` (`ActiveRules`) | A deleted rule is never listed. Every listed rule has its expired acceptances swept; only a rule that is on is evaluated. |
| List alerts (default) | `status=open` | Swept alerts are left out. |
| Alert history | `status=resolved` | Swept alerts appear with the resolution `rule_deleted`. |
| Counts per rule | the gauge `pool:rule:{id}` | Zero open and acknowledged alerts after the sweep. |

`controlstate.Lister` is the new port method behind these reads: `List(kind, match)` answers one `ListAccounts` with the kind's address prefix and one exact match per projected field. Matching a field the layout does not project fails with `ErrInvalid`, so a list never scans. Every write now also stores its key as the account metadata `cs_key`, so a list can name the entities it finds.

Built in the API since 2026-12-01: `GET /rules/{id}` on a deleted rule answers `404`, the rules list leaves it out, and its timeline and captures stay readable by ID (`GET /rules/{id}/timeline` ends with `rule.deleted`; `ruleHistoryVisible` in `port_eval.go`), so its alerts can still show their evidence. A sweep cut short is finished at startup: see [Recovery](#recovery-pagination-and-the-occurrence-guard).

Contract scenarios: `DeletedRuleLeavesTheActiveList`, `DeleteRequiresTheVersionRead`, `DeleteStopsEvaluations` and `DeleteClosesTheRuleAlerts`, on `memstate` and on Ledger `main`.

## Turning a rule off

Before this change, turning a rule off on the new layout had a gap. The sequence did not carry the flag, so a scheduled tick that lost the sequence to the change re-read it, found nothing to stop it, re-planned and committed a capture for a rule that was off. The prototype API also answered `500` to Run now on a rule that is off.

Now turning a rule on or off is a rule change like the others:

- **One write, with If-Match.** `PATCH /rules/{id}` with `enabled` goes through `rulelife.Update` (`PatchRule`, `port_rule.go`). It sets `enabled` on the rule and on its sequence, claims the sequence (option B), and records `rule.updated` with the rule's snapshot, its `enabled` flag included. Asking for the flag the rule already has writes nothing. A deleted rule cannot be turned on again: `ErrNotFound`. Until 2026-12-10 a separate `rulelife.SetEnabled` recorded `rule.disabled` or `rule.enabled`; the API never called it, and the contract scenarios went through it, so they did not cover the path the API takes. It is removed, and the scenarios turn rules on and off through `Update`, as the API does (`controlstatetest.SetEnabled`).
- **No evaluation while off.** `rulelife.Evaluable(seq)` is the check every evaluation runs on the sequence it loaded: `ErrDisabled` for a rule that is off, `ErrNotFound` for a deleted one. `tick.Commit` returns `RuleDisabled` before reading any source. An evaluation planned while the rule was on conflicts on the sequence, and its re-read finds the rule off.
- **Run now is refused with `409`.** The API maps `service.ErrRuleDisabled` (`port_eval.go`) to `409 INVALID_TRANSITION` (`internal/api/module.go`) on `POST /rules/{id}/evaluate`, instead of `500`. The console already disables Run now on a rule that is off.
- **Alerts stay as they are.** Turning a rule off stops new evidence. It does not settle what was found: open alerts stay open and keep counting on the rule's gauge.
- **Lists.** A rule that is off stays in the default list (`state=active`), where the console shows it as Off. The scheduler lists `state=active` (`ActiveRules`), sweeps expired acceptances for every listed rule, and evaluates only the rules that are on. `state=active` with `enabled=false` lists the rules that are off.

Contract scenarios: `DisabledRuleLeavesTheSchedulerList`, `DisableStopsAScheduledTickInFlight` (the rule is turned off while the tick reads its sources: one read, no capture, `RuleDisabled`), and `TurningARuleOnOrOffRequiresTheVersionRead`, on `memstate` and on Ledger `main`.

## The alert lifecycle

Package `internal/controlstate/alertlife` holds the evaluation planner and the actions people take on alerts (acknowledge, resolve, accept, snooze, unsnooze). `PortService` uses it for every evaluation and every action.

**The planner.** `Plan` is a pure function. It takes the state loaded before the sources were read (the sequence, the period's alerts, the two meta-alerts) and what the evaluation found, and returns one unit of work: the capture, which claims the next version of the sequence, and every alert transition. `Evaluate` (on demand) and `TickPlan` (for `tick.Commit`) load, read the sources, plan and commit. A conflict means the rule, its sequence or an alert moved: they load and read again.

| Result \ alert | None | Open or acknowledged | Resolved | Accepted |
|---|---|---|---|---|
| Fail | Open (`OPEN +1`, `OCC +1`) | Occurrence: a bump (`OCC +1`, `lastSeenAt`, `lastAmount`), the version stays | Reopen, `failed_again` | Occurrence while the amount stays within what was accepted (`exact` or `up_to`) and `expiresAt` is ahead; otherwise reopen, `amount_changed` or `acceptance_expired` |
| Pass | Nothing | Auto-resolve, the unit goes back | Nothing | Resolve |

- An open, acknowledged or accepted alert of the evaluated period that the evaluation no longer reports is resolved with the resolution `not_reported`, not `auto`: after a rule change that renamed its sources, the gap did not pass, it left the result. Alerts of other periods never move.
- A read or evaluation failure moves no data alert. The capture records the error, and the meta-alert `evaluation.failed` opens or takes an occurrence. The next successful run resolves it.
- A plan with more alert writes than `MaxTransitions` (200 by default), or more metadata than its byte budget (`controlstate.MaxUnitBytes`, 768 KiB, under the Ledger's 1 MiB per batch), moves no data alert and opens `alert.cap`, with the planned count and size. A later run that fits resolves it. Occurrences past `MaxOccurrences` or past what is left of the budget wait for a later run. Since 2026-12-22 a large evaluation is written in several batches, and only the alerts to open have a limit ([workflows.md §6b](./workflows.md#6b-what-one-evaluation-writes)).
- Every transition except an occurrence expects the alert's version and moves its status unit, and records an `activity` with an event ID (UUIDv7) for the publisher. An occurrence records an `alert.occurred` activity on its bump transaction (see [Alert events](#alert-events)).
- The idempotency key is derived from the rule, the period and every version the plan expects, so a re-plan after a conflict never reuses a rejected key.

**The actions.** `Ack`, `Resolve` and `Accept` take the alert version read (`If-Match`; an occurrence does not change it). Each checks and writes in one commit, which the prototype API did not. A status that forbids the action returns `ErrInvalidTransition`, which the API answers with `409`.

- **Resolve on a continuous rule** is `ResolveCheckedRun` (decision of 2026-10-12): it runs an evaluation first. If the gap is still there, nothing is written and the result is `ErrStillFailing`, which the API answers with `409`. Otherwise the capture of that evaluation and the manual resolution land in one batch, so the resolution carries the evidence that the gap is gone. A failed read or a plan too large returns `ErrNotChecked` and writes nothing.
- **Resolve without the check** (`Resolve`) is for periodic rules after their cut-off, which cannot be evaluated again, for rules that are turned off, and for the meta-alerts. Both need a note.
- **Accept** needs a note and records the latest amount as the amount accepted. The person chooses the mode: `exact` (the default) holds for that amount only; `up_to` holds while a later gap keeps the same sign and is no larger in absolute value than a ceiling, so a gap that shrinks does not reopen it. The ceiling is the amount accepted, or an explicit `Limit` (a signed integer in the gap's unit: minor units, or basis points for `exchange_rate_bounds`; on the side of the gap and not below it), or the amount accepted plus `MarginBps` basis points (at most 10,000, that is 100 %). A margin is computed once, in integers, and rounded towards the amount accepted, so the ceiling never exceeds what was asked: 10 % on −5,005 gives −5,505. The alert keeps the request (`acceptMarginBps`) and the ceiling (`acceptLimit`), and the planner only compares two integers. A continuous rule needs `expiresAt`, at most 90 days ahead. A periodic rule refuses it: its acceptance ends with the period, because the next period has alerts of its own.
- **Expiry** does not wait for a failure. `ExpireAcceptances` reopens the rule's accepted alerts past their `expiresAt` (reason `acceptance_expired`) through a status-filtered list, in batches; the scheduler runs it on every tick of every rule whose gauge counts an accepted alert. The reopened alert keeps the fields of its episode (severity, labels, evidence, contract version, evaluation). `AcceptanceExpired` lets the API show an acceptance as expired before the sweep reopens it.

**This fixes the third race of the 2026-10-07 review**: an accepted alert no longer reopens on the next failing run that reports the same amount.

**Known limits**

- An occurrence holds the alert's status unit (`Bump.Hold`, 2026-12-01): a resolution or an acceptance written while the evaluation reads the sources makes the commit conflict, and the re-plan reopens the alert. An acknowledgement makes the evaluation re-plan once, and both land. See [the occurrence guard](#recovery-pagination-and-the-occurrence-guard).
- Each occurrence carries an event ID (UUIDv7) in `live.lastEvent`, and the capture lists it with the transitions, for the publisher's `UPDATED_ALERT`.
- The `transactionRefs` check of a resolution needs ledger reads, so it is in the service (`PortService`), before the resolution writes anything.
- Lifecycle behavior is not configurable per rule, by choice: an audit of 18 scenarios (2026-11-30) found that the template's tolerances, the Webhooks event filters and the accept mode cover the legitimate differences between customers.
- There is no closing evaluation of a period: `v3.0.0` attests a period by its last capture before the cut-off (see "Closing a period"). Snooze is an action (`Snooze`, `Unsnooze`): a write with no status move. Every transition that closes an alert clears its snooze (`3db3b180`), so a reopened alert is never muted by an old one.

Tests: 55 cases (29 tests and their subtests) in `alertlife` on memory, 87.7 % statement coverage (rerun 2026-12-02), including two races (an acknowledgement during an evaluation keeps both; an acceptance during a passing evaluation makes it re-read and resolve the accepted alert), and the STRICT integration test above on Ledger `main`.

## API and UI

The spike also brought the API contract and the UI in line with the design. This was done on the prototype store, before the service moved to the port. Superseded for the storage side: see [The service on the port](#the-service-on-the-port-s12), where the ETag is the control-ledger version `V` and `If-Match` is checked inside the write.

| Change | API | UI |
|---|---|---|
| Optimistic concurrency on rules | `GET` and `PATCH /rules/{id}` return an `ETag` header. `PATCH` accepts `If-Match`; a stale value answers `409 CONFLICT` with the current `ETag` and writes nothing. `openapi.yaml` documents it. | Every rule patch sends the revision it read as `If-Match`: from the list toggle, the detail page and the edit dialog. On `409`, the UI explains that the rule changed, reloads its latest version, and the next action succeeds. The Next proxy forwards `If-Match` and `ETag`. |
| Live alert counts on the rules list | Already served (`alerts.open`, `alerts.acknowledged`). | Shown on each rule: "1 open", "2 acknowledged". |
| Optimistic concurrency on alert actions | Every alert carries `version`, also its `ETag` on `GET /alerts/{id}` and on each action. On the prototype store it hashed the lifecycle state (status, acknowledgement, resolution, snooze); on the port it is the alert's control-ledger version. Either way another occurrence of the same failure keeps it, as `OCC` keeps `V` on the control ledger. `ack`, `resolve`, `accept`, `snooze` and `unsnooze` accept `If-Match`; a stale value answers `409 CONFLICT` with the current `ETag` and applies nothing. | Every action sends the version it read, from the list (bulk) and from the alert page. On `409`, the console says the alert changed (someone acted, or a run changed its status), reloads it and logs a warning. Checked live: a new run took the occurrences from 3 to 4 and kept the version; a snooze behind the console's back made its resolve answer `409`, and the reloaded page showed the snooze. |
| Rule sequence (option B) | Already served: activity `transactionID` and `ruleRevision`. | Each configuration change in the timeline states that evaluations after it, in the rule's sequence, use its revision. |

**CEL removed from the API and the UI (ADR-006).**
- The rule response and `openapi.yaml` no longer carry `compiledCEL`, and the handler tests assert its absence.
- The UI no longer shows "Implementation details" (rule detail and revision snapshot) or "Technical details (compiled CEL)" (evidence), and the guide no longer mentions generated CEL.
- The CEL engine (`cel-go`, `engine.Compile` at rule create and patch) and the `compiledCEL` formula in evidence were left for S5 (EN-2755). Superseded: both were removed on 2026-12-01, see [CEL removed](#cel-removed-adr-006).

Checked end to end on Ledger `main` with the spike server (`:18081`) and the UI (`:13003`):
- create two rules and evaluate them, so one fails;
- see "1 open" on the failing rule;
- change that rule through the API behind the UI's back;
- toggle it in the UI and get the conflict message, with the new name reloaded;
- toggle again, which succeeds;
- see the boundary note on every configuration change.

Limits on the prototype store, at the time (superseded by [The service on the port](#the-service-on-the-port-s12)):
- The ETag was the rule's revision (content hash), not the `V` balance of the new layout. On the port it is `V`.
- The `If-Match` check happened before the write. On the port it is also checked inside the write.
- The server-side retry of option B needed the new storage; the port has it.
- An `accepted` count: served since 2026-12-02 from the gauge's accepted units (`AlertCountsByRule`, `models.AlertCounts.Accepted`); the rules list shows "N accepted".

## The console on the prototype store

Superseded: the service and the console moved to the port on 2026-12-01 (see [The service on the port](#the-service-on-the-port-s12)), which runs the expiry sweep (`ExpireAcceptances`) and lands a checked resolution with its capture.

The service then ran on the prototype store, so the console could only show what that store served. On 2026-11-30 the prototype service gained the alert rules of `alertlife`, so that the console tells the truth:

- **Acceptance window.** An evaluation drops the failures that an acceptance still covers (`alertlife.AcceptanceEnds`), so an accepted alert no longer reopens on the same gap. The gap is read from the outcome's evidence (`residual`, `excursion` or `spread`, `templates.GapAmount`). The prototype keeps no occurrence on the accepted alert for them.
- **Accept** takes `mode`, `limit` and `marginBps`, checks `expiresAt` against the rule's period type, and stores the terms on the resolution (`acceptedAmount`, `acceptMode`, `acceptLimit`, `acceptMarginBps`). Invalid terms answer `400`.
- **Resolve on a continuous rule** evaluates the rule first, without writing, and answers `409 INVALID_TRANSITION` while the gap is still there, or `503` when the sources cannot be read.
- **`not_reported`.** A fingerprint that disappears from the result is resolved with this kind instead of `auto`.
- **Console.** The accept form offers the four choices (exactly, up to this gap, up to a limit, up to the gap plus a margin), shows the resulting ceiling, and asks for an end date only on continuous alerts. Alert details show the terms under Acceptance, with an Expired marker. A refused resolution shows "The gap is still there". The user guide has a "What stays accepted" table and a "How alerts close by themselves" list.

Not in the prototype: the expiry sweep (an expired acceptance reopened on the next failing run only) and the checked resolution's capture (the check wrote nothing). Both exist on the port.

## Coverage and exchange-rate templates

On 2026-12-01 the spike brought `coverage_ratio_bounds` and `exchange_rate_bounds` to the console, to see what including them in V1 costs. RFC 0022 then placed them in phase 4. Since `52a4c24` (head `fb33699`) it ships them in `v3.0.0` with the other three templates.

- **Gap.** Both now report a signed integer gap, so the acceptance window works for them as for the other templates. Coverage: `excursion`, the numerator's distance to the bound crossed, in minor units, rounded away from zero ("Short of coverage by 2,955.00 USD"). Exchange rate: `excursionBps`, the distance to the band in basis points of the bound crossed, rounded away from zero ("Above the band by 68 bps").
- **Golden cases.** 13 cases in `testdata/golden/coverage_ratio_bounds.json` and `exchange_rate_bounds.json`: inside, below and above the bounds, rounding, signed terms, mixed precisions, undefined ratios and invalid bounds. The harness accepts an expected `fingerprint` for outcomes that are not per asset.
- **Console.** Both are in `V3_TEMPLATES`, so New rule offers them. Alert titles state the gap; the evidence shows the observed rate or ratio as a decimal (exact up to 8 places, otherwise marked ≈), the bounds and the gap; portfolio totals are in major units. An acceptance limit for an exchange-rate alert is typed in basis points.
- **Checked** on Ledger `main` with live balances: a coverage rule short by 2,955.00 USD and a rate rule 68 bps above its band; the rate alert accepted up to 100 bps stays accepted on the next run.
- **Not done then.** Their evidence still carried `compiledCEL`, like every template; removed the same day (see [CEL removed](#cel-removed-adr-006)). Bounds stay exact decimal strings, or a target with a tolerance in basis points, as in the prototype.

## CEL removed (ADR-006)

On 2026-12-01 the spike removed CEL, as ADR-006 decided for S5:

- `internal/engine` keeps only the resolvers, the evaluation limits, `EvalInput` and the metadata sum. The CEL environment, `Compile`, `Evaluate`, the builtins and the CEL value types are gone (about 1,000 lines).
- Templates lose `Explain` and every expression renderer. Outcome evidence no longer carries `compiledCEL`, and rules no longer store `compiled_cel`. A spec the template accepts is never rejected by a second parser.
- The tests that compared each template with its CEL form are removed; the direct assertions they held stay.
- `github.com/google/cel-go` and its indirect dependencies leave `go.mod`.
- The console hides a `compiledCEL` key in captures recorded before the removal. A rule's revision hash no longer includes the formula, so a rule saved before the removal shows a new revision on its next change.

## UX pass (P1 and P2 of the UI review)

| Area | Change |
|---|---|
| Schedule | Each rule shows "Runs every 15 minutes (UTC) · next 15:15", or "On demand only" flagged in amber, with a note in the detail page. A new rule gets a 15-minute schedule by default. The alert period reads "One alert per day", no longer only "Daily". |
| Active alerts | The alerts list defaults to Active (open and acknowledged). The overview splits "To handle" (open) from "In progress" (acknowledged and still failing), and adds rule health: failing, never evaluated, on demand only. |
| Amounts | Exact major units everywhere ("8,000.00 USD", "tolerance 10.00 USD"), computed with string arithmetic. Hovering shows the exact ledger integer. |
| Titles and gaps | Alerts are titled by rule and gap ("GL cash matches Stripe balance — Off by 50.00 USD"), with the fingerprint and the period as secondary text. The rules list, the rule detail and the timeline show the latest gap. |
| Compact list | The rules list sorts by "Needs attention" (failing, then never run, then passing), folds the configuration, and shows "Never evaluated". |
| Form | "New rule" and "Create rule", without "advanced" or "V2". Only the five v3.0.0 templates (`V3_TEMPLATES`) are offered. An empty or `*` account selector is refused. |
| Alert actions | Each action says what it does. Accept asks for an end date (30 days by default, 90 at most), sent as `expiresAt`. |
| Technical details | The timeline folds start, end, read instant ("Balances read at", no longer "PIT") and sequence under "Technical details". Account queries read `gl:cash` instead of raw JSON. |

P3, done next:
- **Header.** The brand stacks in the sidebar instead of spilling over the tab bar. The tab bar keeps its four tabs whole, and the endpoint and health controls wrap below them.
- **Delete.** In the rules list, Delete moved behind a "…" menu, away from Run now.
- **Back to the ledger.** Each source card in the rule detail had "Show accounts", which listed the accounts the source selects in its ledger, with live balances in major units. It left on 2026-12-04 with the `/ledgers*` routes (`5aa9083b`): a UI reads the data ledgers through the Ledger API, with its user's token.
- **Rule detail header.** It reads "One alert per day · On demand only".
- **Alert history.** It says "audit record #…", "evaluation …" and "not notified", no longer "tx", "eval" and "suppressed".
- **Deep links.** A link such as `#reconcile?view=rules&rule=…` no longer breaks hydration: the hash is read after mount.
- **Rule names.** At narrow widths they keep at least 16rem; the controls wrap below.

Still open: the overview's period status comes in phase 4.

## Test a rule before saving it

`POST /rules/preview` evaluates a rule configuration on the current balances and writes nothing: no rule, evaluation, capture or alert. It takes the `templateKind` and `templateSpec` a create or an edit would send, validates them as a create does (`400 VALIDATION`), and answers `200` with the verdict (`PASS`, `FAIL` or `ERROR`), the evidence in the capture format, and the instant it read. A failure while reading the sources is a preview with result `ERROR`, as it would be an `ERROR` evaluation on a saved rule. `openapi.yaml` documents it; service and handler tests check that the store stays empty.

This is not the lettering preview of ADR-005 decision 31 (`GET /v3/rules/{id}/preview`, the open items of the day so far on a saved rule). It only tests a configuration.

In the create and edit dialog, **Test on current balances** runs it. The result shows under the form, with the gap and each outcome's evidence, marked "not saved, no alert opened". An edit after the test marks the result as stale. Checked in the browser on Ledger `main`: the GL/Stripe rule fails at a 10.00 USD tolerance (off by 50.00 USD), passes at 60.00 USD, and closing the dialog leaves the rule and its timeline unchanged. The dialog footer now keeps its buttons on one row, so none is clipped on a narrow screen.

## Review fixes

An independent review of the spike commit found the following. The fixes are in the adapter and the port.

| Finding | Fix |
|---|---|
| A projected metadata key that a write dropped stayed on the account, so a list filter could match a stale value. | Every projected key is written on every write, empty when absent. `TestIntegration_ReconChart` checks it. |
| `Load` hid the record asset `CSR`, while the port accepted it in a move. | `CSR` is reserved in the port next to `V`, and `Load` hides nothing. |
| A key outside the reconciliation chart reached the ledger and consumed the idempotency key of the rejected batch. | `Recon.Address` validates the UUID, the period and the hex fingerprint first, and returns `ErrInvalid`. The ledger's STRICT chart stays as the second line. |
| A bump or record replayed after the 24-hour idempotency window would apply twice. | Bump and record transactions carry a reference derived from the unit of work's key. A late replay fails with `ErrConflict` instead. |
| `Validate` accepted two bumps of one key. | Rejected as `ErrInvalid`. |

Checked and fine: byte-equal replay (the ledger hashes the batch deterministically), the replayed rejection reason, the soundness of the guard without a write, and atomicity. At review time, nothing outside `internal/controlstate` imported the port, and the full `-tags it` suite of the prototype (ledger client, `ledgerstore`, resolver, API) passed on Ledger `main`. Both changed later: the service runs on the port, and `ledgerstore` was removed (see [Prototype removed](#prototype-removed-2026-12-01)).

Left as known risks:
- `Load` and the lists use no barrier: Ledger v3 reads are linearizable, and filtered reads wait for the index (see [Ledger gRPC](#ledger-grpc-r1-to-r7)).
- The hold is a posting from the alert to itself, so it needs no shared account. Until 2026-12-21 it went through a TRANSIENT account.
- Metadata limits are checked before the commit, against the cluster policy `Discovery` returns (since 2026-12-01).
- Restarting an unfinished alert sweep after a crash: done on 2026-12-01, see [Recovery](#recovery-pagination-and-the-occurrence-guard).
- `List` reads every page of the match; sweeps read one page at a time with `ListPage`.

## The service on the port (S12)

On 2026-12-01 the service and the console moved to the port. `internal/api/service.PortService` implements the API's `backend.Service` on `controlstate.Store` (the port, its `Lister` and its new `RecordReader`), on the reconciliation chart in STRICT mode. The prototype store stayed behind `--control-store=prototype` for comparison until it was removed the same day (see Prototype removed).

| API | On the port |
|---|---|
| `POST /rules` | `rulelife.Create`: the rule and its sequence, one unit of work; `rule.created` carries the revision and a snapshot. |
| `PATCH /rules/{id}` | `rulelife.Update`, a rule change (option B) with `If-Match` checked in the write. An edit that changes nothing writes nothing. Turning a rule on or off is an edit like the others. |
| `DELETE /rules/{id}` | `rulelife.Delete`, then the `CloseAlerts` sweep. |
| `GET /rules` | One list on `state=active`, then the page's sequences in one `Load` (last evaluation); counts from the gauges in one read (`ledgerstate.Store.Gauges`). |
| `POST /rules/{id}/evaluate` | `alertlife.Evaluate`: the capture and every alert transition in one unit of work. Since 2026-12-02 it returns that capture, and takes no `at`. |
| `GET /rules/{id}/captures` | The capture records on the rule's sequence, newest first or oldest first (`order`), narrowed by period, verdict and a range of control-ledger transactions (`afterTransactionID`, `beforeTransactionID`). |
| `GET /rules/{id}/timeline` | Every record on the sequence: rule changes, and each capture followed by the alert transitions it lists, under the evaluation's correlation ID. Filters `view`, `category`, `periodID`, `verdict`, `startTime` and `endTime`, all on the ledger (see [Timeline filters](#timeline-filters)). |
| `GET /alerts`, `GET /alerts/{id}` | Lists on the projected fields; an alert is found by its API ID, a name-based UUID of its key, projected as `id`. |
| `GET /alerts/{id}/events` | The activity records on the alert (`ListAlertEvents`). Occurrences were first a bump only; since [Alert events](#alert-events) each writes an `alert.occurred` activity and shows here. |
| `POST /alerts/{id}/ack`, `/resolve`, `/accept`, `/snooze`, `/unsnooze` | The `alertlife` actions, with `If-Match` checked in the write. |

**ETags.** A rule's and an alert's ETag is now their version on the control ledger (`"7"`), served as `version` on both responses. Since 2026-12-02 only the service checks `If-Match`, inside the write; a stale tag or a lost race answers `409 CONFLICT` with the current `ETag`. The console sends `version`.

**What the alert keeps.** The planner writes what the service gives it: `Outcome.Extra` for a data alert (evidence, severity, labels, evaluation ID), `Run.Meta` for a meta-alert, `Run.Capture` for the capture (template, revision, contract version, PIT), `Action.Extra` for an action (actor, note, transaction references, accepted evidence). An occurrence writes the same values as live fields, stamped with the `episode` (the `openedAt`) it counted on; a live value counts only when that episode is the alert's current `openedAt` (`alertlife.LiveCurrent`), because live fields outlive a reopen. Before 2026-12-02 it compared times. A reopen keeps the alert's identity (`id`, rule, period, fingerprint, `firstSeenAt`).

**The scheduler.** On the port, the scheduler wakes at the next cron firing of the rules it knows, or after its poll interval (since 2026-12-07, review B4), and lists the active rules on each wake. For each rule it reopens the expired acceptances, then, for a rule that is on and due, commits the capture of the cron instant it came due at (`tick.Commit` with `alertlife.TickPlan`). Two replicas name the same instant, so one capture lands. Missed firings collapse into the latest. Since 2026-12-02 the cron instant only names the tick: the capture is dated by its read time. See [Deep audit of 2026-12-02](#deep-audit-of-2026-12-02).

**The console.** Changes needed by the store:
- `If-Match` uses `version`.
- A 409 counts as a conflict only with the code `CONFLICT`.
- Transaction references are typed `ledger#id` or `ledger@reference`.
- A resolution note is optional (owner decision 2026-12-07); an acceptance still needs one.
- Captures triggered by a resolution read "Resolution check".
- Evaluation IDs are UUIDv7, whose first characters are a timestamp, so short IDs are now their last 8 characters.

**Checked end to end** on 2026-12-01, on Ledger `main` (`60ea68347`), with the server `:18081` (store v3, scheduler on, 30 s) and the console `:13003`. The rule was created through the API; every other step went through the console:
- Run now: FAIL, "1 open" from the gauge, "Off by 50.00 USD".
- Turn the rule off, rename it through the API behind the console's back, turn it on: `409 CONFLICT`, the new name reloaded. Again: on.
- Acknowledge, then the scheduler's tick resolved the alert once the ledger was fixed. The console's next action got a real `409` (version 2, current 3).
- A new gap reopened the same alert. A resolution citing `spikedata@…` answered `409 TRANSACTION_REF_MISMATCH` (no reference index). Citing `spikedata#10` resolved it `fixed_by_booking`, with the capture of the check in the same batch.
- Accept "exactly this gap": a new run kept it accepted at the same version, one more occurrence.
- Delete: `404` on the rule, the timeline and captures stay readable and end with `rule.deleted`, the accepted alert stays accepted.

Known limits of `PortService`:
- The rules list reads every match, then sorts and pages in memory (offset cursors, as the prototype). The captures, alerts, rule timeline and alert events lists page on the ledger since 2026-12-07 (see Pagination).
- A capture's `at` is the instant planned, so the console shows a duration of 0 ms. Since 2026-12-02 that instant is the service's clock when the run starts.
- The rules list filters `id`, `name` and `lastVerdict` in memory.
- Alerts written before 2026-12-01 have no `id` and are left out.

## Recovery, pagination and the occurrence guard

**Changed on 2026-12-22.** Startup recovery finishes deletions only; the scheduler alone reopens expired acceptances, within a tick (one minute by default). The rest of this section describes the first version.

**Startup recovery.** `PortService.Recover` runs at startup, after provisioning. It walks the rules one page at a time, reads each page's gauges in one call, and finishes two kinds of sweep that a crash or a restart cut short:
- a deleted rule whose gauge still counts open or acknowledged alerts gets its `CloseAlerts` sweep;
- a rule whose gauge counts accepted alerts gets `ExpireAcceptances`.

A rule whose gauge counts neither is skipped without listing its alerts. It runs in the background, so a large estate does not hold up the start. A rule whose sweep fails is counted and logged, and the walk goes on with the next rule. The next start or a second `DELETE` finishes a deletion sweep; the next tick or start, an expiry sweep. Tests: `TestPortRecoverFinishesCutDeletions`, `TestPortRecoverGoesOnPastAFailingRule`.

**Pagination.** `controlstate.Lister` gained `ListPage(kind, match, cursor, limit)`, one `ListAccounts` page on Ledger v3. `rulelife.Sweep` walks a list page by page (100 entries), and `CloseAlerts`, `ExpireAcceptances` and `Recover` use it, so a sweep holds one page in memory. `controlstate.RecordReader.Records(subject, kind, match, cursor, limit)` reads records newest first, one `ListTransactions` page on `cs_subject` and `cs_record_kind`, which the adapter now always indexes.

**List pages on the ledger (2026-12-07, review B3).** The API lists used to read the whole history, then page in memory: one page of a one-minute rule's captures cost about 430 sequential ledger reads after 30 days. Now each request reads one ledger page per list:
- **Captures, rule timeline, alert events** pass the API cursor through to `Records`: the API's `next` carries the ledger's cursor (`store.Page.Continue`), and there is no `previous`, since the ledger pages forward only. The timeline's `pageSize` counts records; a capture brings its transitions along.
- **Capture filters.** The layout projects a capture's `period` and `verdict` as indexed transaction metadata (`Layout.RecordProjected`), so `Records` takes a `match` on them and the ledger filters: every page is full. A match on a field the layout does not project fails with `ErrInvalid`.
- **Alerts** default to the active view, as the v3.0.0 contract says: `ListPage` on status `open`, then on `ack` (`RESOLVED` reads `resolved`, then `accepted`). The cursor carries the status reached (`Phase`) and the ledger's cursor within it; a page may cross from one status to the next, at most one ledger page per status. The order is the ledger's address order, rule, period, fingerprint. `severity` is now projected and indexed on the alert account, so it filters on the ledger too.
- A cursor the ledger refuses reads as `ErrInvalid`, `400 VALIDATION` (`mapCursorError`).

Tests: `RecordsFilterOnAField` in the contract suite (memory and live Ledger), `TestPortCapturesPageOnTheStore` (25 captures in pages of 10 cost three store reads), `TestPortCapturesFilterOnTheStore`, `TestPortAlertsPageThroughTheActiveView`, `TestPortTimelinesPageOnTheStore`, `TestCapturesPageThroughTheAPI`, `TestAlertsListDefaultsToTheActiveView`. The spike console reads the active view and the resolved one.

<a id="timeline-filters"></a>

**Timeline filters (2026-12-08).** The rule timeline and the alert events move into v3.0.0 (owner, 2026-12-08). The timeline gains filters, each one run by the ledger:
- **`view=changes`** hides the routine evaluations. The planner writes `notable=true` on a capture whose verdict differs from the sequence's `lastVerdict` (the first capture included) or that lists a transition other than `alert.occurred` (`alertlife.planner.notable`); `rulelife` writes it on every rule change. The layout projects `notable` for every record kind and indexes it.
- **`category`, `periodID`, `verdict`** pick the record kind (`activity` for rule changes, `capture` for evaluations) and match the projected capture fields.
- **`startTime`, `endTime`** bound the transaction timestamp, `[startTime, endTime)`, through the `TX_BUILTIN_INDEX_TIMESTAMP` index that `Provision` now creates. The ledger stores timestamps in microseconds (Ledger `main` `30a8654e9`, `internal/adapter/http/handlers_list_transactions.go:80-97`) and materializes the whole window of the control ledger before it intersects the rule (`internal/query/compile.go:1262-1302`), so the cost grows with every transaction in the window, not with the rule's records. Measured on 2026-12-08 (`TestIntegration_BenchTimelineWindow`, native Ledger `main` `e5484eac3`, 200,000 captures over 64 rules, first page of 15, p50): 10.4 ms without a bound, 10.5 ms for the last tenth of the window, 14.2 ms up to its middle, 30.7 ms over all of it, about 0.1 µs per transaction in the window. A month of 50 one-minute rules (about 2.2 million captures) would cost about 0.25 s per page, and the ledger holds the window's transaction IDs in memory meanwhile. The Ledger materializes an open bound too (`compileTimestampRangeCondition` calls `materializeIterator` whatever the bounds, `internal/query/compile.go:1251-1291` at `e5484eac3`). **Capped at one month** (owner, 2026-12-08): `api.MaxTimelineWindow`, 31 days. A window needs a `startTime`; without `endTime` it runs to the first page's time, frozen in the cursor; a wider window answers `400 VALIDATION`, and a cursor's filters pass the same checks (`validateRuleActivitiesFilters`, `TestRuleTimelineCursorIsChecked`). The console keeps a day range within 31 days: a last day alone gets its first day a month before, an older first day gets a last day, and the request's end never passes the start plus 31 days, even over a clock change (`boundDayRange`, `ruleTimelineQuery`).
- **Sparse changes cost nothing more.** A steady rule has few changes, so the first page of the `changes` view may go through every capture of the rule. Measured on 2026-12-08 (`TestIntegration_BenchTimelineWindow` with `RECON_BENCH_NOTABLE_EVERY`, native Ledger `main` `e5484eac3`, 200,000 captures, first page of 15, p50, 20 reads):

  | Rules × captures each | One change in | `changes`, no bound | `changes`, whole window | Plain timeline, no bound |
  |---|---|---|---|---|
  | 64 × 3,125 | 10 | 10.2 ms | 31.3 ms | 10.1 ms |
  | 64 × 3,125 | 100 | 10.1 ms | 29.7 ms | 10.1 ms |
  | 64 × 3,125 | 1,000 (4 on the page) | 10.1 ms | 29.4 ms | 11.2 ms |
  | 8 × 25,000 | 1,000 | 10.3 ms | 29.6 ms | 10.3 ms |
  | 8 × 25,000 | 10,000 (3 on the page) | 10.4 ms | 30.7 ms | 10.5 ms |

  The match on `notable` costs as little as the rule's own index, even when the page cannot fill. Only the time window costs more, as above.
- **The port.** `RecordReader.Records` takes a `RecordQuery{Kind, Match, From, To}`. A match without a kind is accepted on the fields the layout projects for every kind (`RecordProjected("")`). `Recorded.At` is the commit time: the transaction timestamp on the ledger, the commit instant in `memstate`.
- **`transitionCount`.** A capture lists at most 50 transitions; the API now returns their total on the capture, and the console shows "+N more" with a link to the rule's alerts.
- **The console** opens a rule's timeline on the `changes` view, with filters for the view, the category, the verdict, the period and a range of days (the last day kept whole). The latest evaluation shown above the timeline is read apart, whatever the filters hide. The alert list opens on one rule's alerts (`#reconcile?view=alerts&rule=…`). After **Run now**, when the filters hide the new evaluation (a routine pass on the `changes` view), the toast says so and offers every evaluation. On the default `changes` view it decides from the response's `notable`; it reads the filtered timeline once only when other filters narrow it.
- **Alert events, `view=changes`.** Every alert transition record carries `notable=true`, whichever writer recorded it (the planner, an action, the acceptance sweep, a rule deletion); an occurrence carries none. The events' `changes` view matches it on the ledger and hides the occurrences, which a long-open alert takes once per failing evaluation. The console's alert detail opens on it, with "With occurrences" as the other view.
- **`periodID`.** The captures and the timeline read the period as `periodID`, as the v3.0.0 contract names it (it was `period`).

Records written before 2026-12-08 carry no `notable`: on a ledger that holds them, the `changes` view hides them. No released ledger holds any.

Tests: `RecordsFilterOnAField` (a match without a kind) and `RecordsBetweenTimes` in the contract suite (memory and live Ledger), `TestNotableCaptures`, `TestAlertTransitionsAreNotable`, `TestCloseAlertsResolvesOpenAndAcknowledgedOnly` (the closing is a change), `TestPortRuleTimelineFilters`, `TestPortEvaluationAndAlertLifecycle` (the events' changes view), `TestRuleTimelineFilters`, `TestRuleTimelineRejectsBadFilters`, `TestCheckTimelineWindow`, `TestAlertEventsView`, `frontend/lib/recon/timelineFilters.test.ts`.

<a id="captures-transaction-range"></a>

**Captures by transaction range (2026-12-08).** `GET /rules/{id}/captures` takes `afterTransactionID`, `beforeTransactionID` (both exclusive) and `order` (`desc` by default, `asc`). The records port gains `RecordQuery.After`, `Before` and `OldestFirst`. The Ledger adapter adds `ledgerschema.FilterTransactionIDBetween`, a range on `TX_BUILTIN_INDEX_ID`, which needs no index, as the event relay's `Feed` already does, and pages with `ListOptions.reverse` for the oldest first (`proto/ledger/common.proto:2888-2889`, vendored at protocol 40); every page repeats the order, and the cursor carries it. No window cap: unlike a timestamp bound, an ID range is not materialized over the control ledger. The handler checks a cursor's range like the query's.

- **Why.** The alert detail read every capture of the alert's period: on a continuous rule, the rule's whole history, all pages. It now splits the alert's transitions (the changes view) into lives, from an opening or a reopening to the resolution that follows, and reads one range per life (`alertLives`, `captureRangeOfLife` in `frontend/lib/recon/captureEvidence.ts`, `listAlertCaptures` in `resources.ts`, the latest 10 lives). A transition and its evaluation's capture share a batch, in an order the port does not promise (the Ledger adapter writes in key order, alert keys before the sequence; memstate in record order), so each bound reads the nearest capture and compares its `evaluationID`. A resolution without a run (a person's, a deleted rule) ends the range one above it. A missing transaction ID leaves the period unbounded. The rules list reads no capture: each rule names its last evaluation (`lastEvaluationID`).
- **API clients** sync incrementally: `afterTransactionID` set to the last `transactionID` read, `order=asc`.
- Tests: `RecordsBetweenSequences` in the contract suite (memory and live Ledger), `TestCapturesByTransactionRange` (range, order, cursor walk, 400s, a tampered cursor's range), `alertLives` and `captureRangeOfLife` in `captureEvidence.test.ts`.

**One name for the transaction ID (2026-12-08).** Every control-ledger transaction ID the API returns is `transactionID`, an integer: a capture, a timeline item (was `sequence`, a string) and an alert event, on the API and on the broker (was `transactionId`, a string). The name follows `ruleID` and `alertID`, and the type follows the captures, the transaction references and the `afterTransactionID` and `beforeTransactionID` parameters. A Ledger transaction ID stays far below 2^53, so a JavaScript number holds it.

**Event IDs on occurrences.** An occurrence writes a UUIDv7 to `live.lastEvent` with its bump, and the capture lists it as an `alert.occurred` transition. A restore keeps it, since it is written.

**The occurrence guard.** The race of the known limits: a person resolves an alert (without the check: a periodic rule, a rule turned off, a meta-alert) while an evaluation that still finds it failing reads the sources. Before, the occurrence landed on the resolved alert, and the reopen waited for the next run. Three options, measured on Ledger `main` (`60ea68347`, one node), each commit one evaluation with K occurrences:

| Option | What the commit adds | Latency, 1 client (p50, K = 1 / 20 / 100) | Throughput, 16 rules in parallel, K = 20 (two runs) |
|---|---|---|---|
| None | nothing | 14.9 / 14.7 / 15.0 ms | 1,004 and 1,040 evaluations/s |
| `Bump.Hold`: the bump proves the alert holds its status unit, a round trip through the TRANSIENT `guard:a` in its own transaction | 2 postings per occurrence | 15.1 / 14.9 / 14.9 ms | 792 and 822 (−21 %) |
| TRANSIENT version guard per alert | 1 transaction per occurrence | 14.9 / 15.0 / 15.0 ms | 703 and 628 (−35 %) |

Measured with the TRANSIENT round trips used until 2026-12-21. The hold now saves the balance minus one inside the bump's transaction instead of two postings; it was not measured again.

One client sees no difference: the Raft commit sets the latency. Under load, the hold costs about a fifth of the throughput when every fingerprint of every evaluation is a repeat failure, the worst case. The version guard costs more, and it would also conflict with an acknowledgement or a snooze, which RFC 0022 wants to land beside an occurrence. **Chosen: the hold.** An acknowledgement still makes the evaluation re-plan once, since it moves the unit from `OPEN` to `ACK`; both land. Tests: `TestResolveDuringAFailingEvaluationReopens`, `TestAckDuringAnEvaluationKeepsBoth`, `TestAckDuringAScheduledTick`, and the contract scenario `BumpHoldGuardsTheStatus`. Benchmark: `TestIntegration_BenchOccurrenceGuard` and `…Load` with `RECON_BENCH=1`.

**Replaced on 2026-12-22.** An acceptance sent with the version read before an occurrence landed, and accepted the new amount: from −100 to −5,000,000 in the reproduction. An occurrence now takes a version like any other write (contract `OccurrenceTakesAVersion`, `TestAnActionOnAGapThatMovedConflicts`), and the bump, its live fields, the hold and the benchmark are gone. Cost in the same worst case, on rc.6: about 690 evaluations/s against 850 with the hold (`TestIntegration_BenchScriptModes`, `stored`, four runs each). An occurrence is written only when the gap moved, so a stable gap never makes an action conflict.

The guard exposed a bug, fixed with it. An evaluation's idempotency key hashed only the versions it expects, and an occurrence expects none. A re-plan after a failed hold therefore reused the rejected key with a different content (`ErrKeyReused`). The key now also hashes the version of each alert the plan only bumps. `tick.Commit` keyed its attempt on the sequence version alone, so it now adds the plan's key.

## Transaction references

A manual resolution can cite the bookings that fixed the gap (decision of 2026-10-12). `PortService` checks them before writing anything:

| Case | Answer |
|---|---|
| A reference is not `{ledger, transactionID}` or `{ledger, reference}` with exactly one of the two, or is a plain string | `400 VALIDATION` |
| The ledger is not one of the rule's sources | `409 TRANSACTION_REF_MISMATCH` |
| The transaction does not exist (an unknown ledger reads as a missing transaction) | `409 TRANSACTION_REF_MISMATCH` |
| The transaction is reverted | `409 TRANSACTION_REF_MISMATCH` |
| It was committed (`insertedAt`) before the alert's current episode opened | `409 TRANSACTION_REF_MISMATCH` |
| The data ledger has no reference index, and the reference names a transaction by `reference` | `409 TRANSACTION_REF_MISMATCH`, asking for the transaction ID |
| The ledgers cannot be read | `503` |

The alert's resolution lists them as `ledger#id` or `ledger@reference`. A deleted rule's alert is checked for existence, revert and time only, since its ledgers are unknown.

Facts checked on Ledger `main` (`60ea68347`, and `v3.0.0-rc.5`) by `TestIntegration_TransactionLookups`:
- `GetTransaction` answers `NotFound` for a missing ID and for an unknown ledger.
- Looking a transaction up by `reference` needs the builtin index `TX_BUILTIN_INDEX_REFERENCE`. Without it, Ledger main answers `FailedPrecondition: index not found`, and a ledger created without indexes has none. Created later, the index covers the existing transactions.

## CI on Ledger main

The integration job (`.github/workflows/integration.yml`, `just tests-integration-ephemeral`) ran the `it` suite on `ghcr.io/formancehq/ledger:v3.0.0-beta.7`, protocol 16. The branch vendors protocol 40, so `TestIntegration_ProtocolVersionMatchesServer` and the port's ITs could not pass there.

Ledger main does publish images. Its `Release-Latest` job pushes `nightly-<commit>` and `vX.Y.Z-dev.N.g<sha>` on every green push to `main`: run 46613128651 of 2026-12-01 pushed `ghcr.io/formancehq/ledger:nightly-1b606067c` and `v3.0.0-rc.5.dev.32.g1b60606`. Tags `v3.*` get a release image too (`v3.0.0-rc.5`, digest `sha256:15507a03…`). A red push to main publishes nothing.

Checked on 2026-12-01 with native builds of the same commits (Docker is not running here), on ports 18888 and 19000: the whole `it` suite passes, protocol check included, on `1b606067c` (main of the day) and on `v3.0.0-rc.5`.

Checked again on 2026-12-03 on a native build of `e5484eac3` (main of 2026-12-02), on port 18888 and, for the auth test, a TLS ledger with `--auth-enabled` on port 18890: the whole `it` suite passes, `TestIntegration_LeastPrivilegeScopes` included. That commit has `cb000799a` (#2680), which moved index RPCs to `ledger:ReadIndexes` / `ledger:WriteIndexes`: with the provisioning scopes of before, the same test fails on `missing required scope (required: [ledger:ReadIndexes])`.

Changes:
- `Justfile`: `ledger_it_image` = `ghcr.io/formancehq/ledger:nightly-1b606067c` (protocol 40), an immutable tag of main, with how to bump it. Done on 2026-12-02; bumped to `nightly-e5484eac3` on 2026-12-03 (the image exists on ghcr), then to the release tag `v3.0.0-rc.6` on 2026-12-09, which has the code of main `f75d690cf`, with the vendored protos synced from it;
- `integration.yml` and `main.yml`: since 2026-12-09 the integration suite, the Dirty job (generate, tidy, lint) and the unit tests also run on pushes to `spike/*`, which have no pull request. GoReleaser builds images only on `main` or with its label, and Deploy runs on `main` only.

Not checked: pulling the `nightly-*` image from CI. It sits in the same package as the release images CI already pulls.

Request to the Ledger team, drafted and not sent:

> Reconciliation's integration CI is moving from `ledger:v3.0.0-beta.7` to the `nightly-<commit>` images that `main` publishes (`Release-Latest`), to test against main. Two questions: (1) are `nightly-*` tags kept, or cleaned up after a while? We pin one commit and bump it by hand, so a tag that disappears breaks our CI; (2) are they readable by other `formancehq` repositories' Actions on the same terms as the release tags? Nothing else needed: the protocol revision (`grpcprotocol.Version`, 40) is what we check against.

## Ledger gRPC (R1 to R7)

On 2026-12-01 an audit of the Ledger gRPC API against the spike and Connectivity v1 ([ledger-grpc-audit.md](ledger-grpc-audit.md)) led to seven changes, all on the spike:

- **No `Barrier`** before reads: it cost a Raft proposal (14.5 ms) per list, for nothing.
- **Idempotency keys name the control ledger**, since the Ledger's keys are global to the cluster.
- **Receipts:** a commit reports where each record landed (transaction IDs from the `Apply` response) and whether it was a replay. The evaluation returned `captureTransactionID`; since 2026-12-02 it returns the capture, whose `transactionID` is that ID.
- **`Discovery` at startup:** protocol check, and the cluster's metadata limits checked before each commit.
- **Errors:** `ErrUnavailable` (retry with the same key, `503`) and `ErrRejected` (never retried) join the port.
- **Scopes:** least privilege instead of `god=true`, which a scope-checking Ledger refuses. Proven on a Ledger with auth and TLS.
- **Stored Numscript** by default: same throughput, batches 36 % smaller.

The contract suite then had 32 scenarios (`ReceiptNamesTheRecords` added), run in each script mode. It has 33 since `FeedReadsRecordsInCommitOrder` (see [Alert events](#alert-events)).

## Ownership of the control ledger

Before this guard, startup created the control ledger when absent and only checked that it was STRICT. A `--ledger-control-v3-name` that named a business ledger in STRICT mode by mistake was adopted: Reconciliation declared its chart and indexes in it, then wrote to it.

`ledgerstate.Store.Claim` now runs before any write:

- It creates the ledger with the reconciliation chart in STRICT mode and the ledger metadata `reconciliation.control = rfc0022/v1`, in the same `CreateLedger` command.
- It reads the ledger back and accepts it only when it is live, normal (not a mirror), STRICT and carries that marker.
- A ledger without the marker fails startup with `ErrNotOwned` ("it was not created by Reconciliation and may hold other data; choose another name"). Nothing is written to it: no marker, no chart, no index.
- A marker with another value names another layout version: it is refused, not adopted, until a migration handles it.

Reconciliation never marks a ledger it did not create. An operator who knows a ledger is Reconciliation's (one created before this guard) can set the metadata through the Ledger API; that is a deliberate human act, not a code path. Two replicas starting together both try to create; the second gets `AlreadyExists` and reads the first one's marker.

The guard covers a wrong name. It does not stop another service from writing into the control ledger: that needs per-ledger authorization (EN-2771, Ledger 3.1).

Tests: `TestCheckOwner` (eight cases) and `TestIntegration_ClaimControlLedger` on Ledger `main` (creates and re-claims; refuses a foreign STRICT ledger with the same chart and leaves it untouched).

## Alert events

On 2026-12-01 the service on the port started to publish alert events, as RFC 0022 (Events) describes. Before that, `PortService` published nothing: the messaging module was wired, but no transition reached the broker.

- **One path, the relay.** `service.EventRelay` reads the control ledger's record feed after a cursor, publishes each alert transition, then moves the cursor. There is no publish inside the request: an evaluation or an action nudges the relay, which drains at once, and it also polls every 2 seconds.
- **The feed.** `controlstate.Feeder.Feed(after, limit)` returns every record of every subject, oldest first. On the ledger it is one `ListTransactions` in reverse order (oldest first) on the transactions that carry a record, with a transaction ID range, which needs no index. A contract scenario checks it in each script mode.
- **Occurrences.** An occurrence now records an `activity` (`alert.occurred`, with its event ID and amount) on its own bump transaction, at no extra transaction. The capture lists at most 50 transitions, so it could not be the source. The alert timeline shows occurrences too, as v2.5.0 did.
- **The message.** The v2.5.0 types (`OPENED_ALERT`, `UPDATED_ALERT` for an occurrence, `ACKNOWLEDGED_ALERT`, `RESOLVED_ALERT`, `ACCEPTED_ALERT`, `REOPENED_ALERT`, `SNOOZED_ALERT`, `UNSNOOZED_ALERT`), app `reconciliation`, payload version `v3`, topic `reconciliation`. The payload holds the alert as it stands when published, its version (`alertVersion`), and the event. The message UUID and the idempotency key are the event ID stored with the transition.
- **The cursor** is an entity of the control ledger, `relay:events` (new chart types `relay` and `relay-gauge`, added at provisioning), moved with compare-and-swap. A restore rewinds it with the records. Two relays that read the same page both publish it; the one that loses the cursor re-reads it and goes on.
- **Delivery is at least once.** A broker failure, or a crash between publish and cursor, publishes the same events again with the same IDs. Webhooks deduplicates on the message UUID.
- **No broker, no relay.** Without a broker flag (`--publisher-http-enabled`, NATS, Kafka or SNS), go-libs publishes into an in-memory channel nobody reads, so the relay stays off and the events wait in the control ledger. They go out, from the first one, once a broker is configured.

Checked on 2026-12-01: `TestEventRelayPublishesEachAlertEventOnce` and `TestEventRelayRepublishesAfterABrokerFailure` on memory; `TestIntegration_EventRelayOnTheControlLedger` on Ledger `main`, STRICT chart (opened, two occurrences, acknowledged, resolved, in commit order; a second relay publishes nothing). End to end, the `:18081` server with the go-libs HTTP publisher posted the 8 transitions already in its control ledger to a local endpoint, then an `UPDATED_ALERT` within a second of an evaluation, and nothing again after a restart.

**One relay per Stack.** The relay runs on the replica that runs the scheduler (`--scheduler-enabled`, later the scheduler Lease of RFC 0022, One scheduler), and only with a broker. Another replica would read the same records and publish the same events again: harmless for Webhooks, which deduplicates on the message UUID, but N times the messages and the cursor conflicts. A commit made through the API on another replica is published at the relay's next poll, two seconds at most. Checked by `TestRelayRunsOnTheSchedulerReplicaWithABroker`, and live: the `:18081` replica with the scheduler runs the relay, a second replica without it logs that the relay is off.

**Why not the Ledger events sink** (checked on Ledger `main` `c647e3bb3`, 2026-12-02). The sink would deliver the control ledger's writes too, but as the wrong events and with an identity a restore breaks:

- **Scope.** `SinkConfig` has no ledger field; it filters on `event_types` only. A sink reads the global log of every ledger of the cluster, and a new sink starts at cursor 0, so it replays the whole history first (EN-2724 asks for a ledger filter and a start cursor).
- **Format.** It publishes ledger log events (`COMMITTED_TRANSACTION`, `SAVED_METADATA`, `ACCOUNT_METADATA_UPDATED`…). Every consumer would decode Reconciliation's metadata, and the control ledger's layout would become a public format.
- **After a restore.** The sink's config and cursor are in the Global zone (`dal.ZoneGlobal`, `SubGlobSinkCursor`), which a restore keeps: `attributes.PrepareForBackup` drops only the cluster-local zones. The sink resumes from the backup's cursor, re-sends up to the backup's last log, then the logs written after the restore take sequences the lost tail had already published. A sink event's only identity is `Event.LogSequence` (`events.LogToEvent`; the NATS sink sets no message ID), so a consumer that deduplicates on it would drop new events as duplicates. The relay's event ID is a UUIDv7 stored with the transition, so an event re-sent after a restore keeps its ID and a new one gets a new ID (RFC 0022 `8d32db6`, Geoffrey's review).

The sink stays the right tool to export a ledger's raw history (ClickHouse, Databricks). The comparison is also on the scope page, tab "Alert events: sink vs relay".

## Code review of 2026-12-01

An independent review of `638adf72..f03145bc`, on two axes (Formance engineering standards, and RFC 0022 with EN-2746), found these defects. Each is now covered by a test that fails without its fix.

| Defect | Fix |
|---|---|
| Two writers that read the same versions derived the same idempotency key with different content: two acknowledgements at the same version, two Run now on one rule, two schedulers sweeping the same expired acceptances. The second got `ErrKeyReused`, which no loop re-planned and the API answered as 500 | Every key carries its intent: an action its event ID, an evaluation its evaluation ID, time and trigger, a rule change a hash of what it writes, a sweep its time. A concurrent write then loses on the version reference (`ErrConflict`) and re-plans or answers 409. Sweeps also treat a reused key as a conflict |
| `ErrKeyReused` and the three `ErrExhausted` answered 500; a missing request body answered 500 | `409 CONFLICT` and `400 VALIDATION` |
| A `PATCH` without `If-Match` re-applied fields read at version n on top of a change committed meanwhile, which vanished | The patch expects the version it was built on: a concurrent change answers 409 (RFC: "a concurrent write still answers 409") |
| A rule deletion closed its alerts without an event ID, so the relay published no `RESOLVED_ALERT` | The deletion sweep's activity carries `event`, `fromVersion`, `fromStatus` and `toStatus` like every transition |
| Evidence above 16 KiB made the batch fail the Ledger's metadata limit: no capture, no alert, no meta-alert | An outcome's evidence is capped at 4 KiB and a capture at 12 KiB. Above, it becomes a summary: `evidenceTruncated`, `evidenceDigest` (SHA-256 of the full evidence), its size, and the top-level scalar fields that fit. The amount is read from the full evidence first. A capture that is still too large lists fewer transitions (`transitionsListed`); `transitionCount` counts them all |

Tests: `TestConcurrentAcksConflictInsteadOfReusingTheKey`, `TestConcurrentEvaluationsReplanInsteadOfReusingTheKey`, `TestOversizedEvidenceIsTruncatedDeterministically` (alertlife); `TestPortErrMapsLostRacesToConflict`, `TestPortPatchWithoutIfMatchDoesNotLoseAConcurrentChange`, `TestEventRelayPublishesAlertsClosedByARuleDeletion` (service); `TestIntegration_ReconOversizedEvidenceCommits` on Ledger `main`.

Left for the slices, not fixed here: the `Idempotency-Key` header with `Idempotent-Replay` (a client retry of `POST /rules` still creates a second rule), `VERSION_MISMATCH` instead of `CONFLICT` and `Retry-After` on 503, the runtime holding the provisioning scopes by default, the `--ledger-auth-superuser` opt-in, and the smaller findings (duplicated alert actions, an untyped activity record, ignored parse errors).

## Prototype removed (2026-12-01)

Once the service, the console, the events and the review fixes ran on the port, the prototype had no use left on this branch. Removed: `internal/ledgerstore` (the prototype store), `internal/controlstate/tokenstate` (its one-account-per-version adapter), the Ledger events sink and its `--events-sink-*` flags, the prototype provisioner, chart and inline scripts (`ledger/provisioner.go`, `ledgerschema/addresses.go` and `scripts.go`), the prototype `Service` methods and their tests, `PrototypeServiceModule` and `--control-store`. About 10,000 lines.

- The layout benchmark that compared the two stores (`TestIntegration_BenchLayouts`) went with them; its results stay in Benchmark above.
- `--ledger-control-name` was kept as a deprecated flag with no effect until 2026-12-02, then removed; the control ledger is named by `--ledger-control-v3-name`.
- `Service` keeps only what rule validation and the preview need (the engine, the template registry and the resolvers). The query-validation and preview tests now run on `PortService`.
- The prototype stays on `feat/reconciliation-ledger-v3`, frozen. Pages that describe it on this branch carry a banner.

A verification pass followed: it compared what the deleted tests proved with what the `PortService` tests still prove, and looked for exported code with no caller.

- **Tests restored on `PortService`** (`port_coverage_test.go`): the actor bound on ack, resolve, accept and snooze; snooze and unsnooze; records of another contract version hidden on every route; an engine error or an unknown template kind giving an `ERROR` evaluation with one capture and a meta-alert; validation errors on accept and resolve; each capture's evidence, passes included; a periodic rule opening a case per period, resolved without a re-check; list filters, unknown keys and page cursors. Statement coverage of `api/service`, `controlstate` and `api` together: 78.4 %.
- **One bug found:** `ListRuleActivities` did not check the rule's contract version, so another contract's timeline was readable. It now returns not found, as every other read does.
- **Dead code removed:** the prototype chart, metadata schema and indexes left in `ledgerschema/schema.go`. Only the activity keys the audit labels read remain.
- **Behaviour changed with the prototype, on purpose:** the alert cap counts transitions (0 means the default, not "off"). The prototype cleared a snooze on a manual resolve only; since `3db3b180` every closing path clears it (manual and checked resolve, resolution by an evaluation, acceptance, rule deletion).
- **Left by the prototype, found by the docs audit of 2026-12-02 and removed:** audit entries of v3 writes had no activity label (the audit read only the prototype's `activity_*` metadata; it now reads the record, and an evaluation's batch is labelled by its capture); the rules list served no `accepted` count (the gauge had it); the scheduler kept a path for a service without `TickService`, unreachable since the port, and its tests covered only that path (they now run on `TickService`: due rules, the cron instant, the sweep of every rule, drain and grace); the API kept prototype ETags (a revision for rules, a lifecycle hash for alerts) when no version was read. Tests: `TestListAuditEntriesLabelsControlLedgerRecords`, `TestPortAlertCountsIncludeAcceptedAlerts`, the `internal/scheduler` suite, `TestETagsAreTheControlLedgerVersions`.
- **Decommissioning sweep (2026-12-02).** What still served only the prototype was removed: the `--ledger-control-name` flag; the audit reader of the prototype's `activity_*` labels (a control ledger must carry the ownership marker, so it never holds prototype writes); the Ledger client methods only the prototype called (`AggregateVolumesGrouped`, `ApplyMetadata`, `SaveAccountMetadata`, `DeleteAccountMetadata`, `QueryAccounts`, `NumscriptVersions`) and `templates.GapAmountJSON`; the `RawTransactionRef` constructor (a plain-string reference still decodes, only to be refused with a `400` naming it); the Postgres `bun` tags and table names on the models (`uptrace/bun` is no longer a direct dependency); and the comments that described a prototype path. What stays on purpose: the history in the docs, the frozen branch `feat/reconciliation-ledger-v3`, and the comment of `.github/workflows/integration.yml`, which waits for the CI change that needs the `workflow` scope.
- **Console unit tests:** `frontend/lib/recon/format.test.ts` and `timeline.test.ts`, 14 tests, run by `npm test` (`node --test`). They cover the alert timeline and truncated evidence (`45c3392b`).
- **Summarised evidence amounts** show in the asset's unit, with the exact minor-unit integer kept; a ratio template's basis points stay as they are (`a62f5de2`).

## Deep audit of 2026-12-02

A second review of the branch, file by file, against RFC 0022 and the Formance engineering standards. The defects are fixed and each has a test.

**A. Defects**

| Defect | Fix |
|---|---|
| `POST /rules/{id}/evaluate` took `at`, which RFC 0022 removes ("No `at` parameter"), and answered an Evaluation the target contract does not have | No body field; a body naming one answers 400. It returns the capture it committed (`models.Capture`), with `failedStage` on an error |
| A scheduled run was dated by its cron instant, so a late tick after a cut-off filed its capture in the period before, read after it | The cron instant only names the tick (`lastTick`); the run is dated by the service's clock, its read time |
| A scheduler that was down missed the firings of its downtime: its window started at its own previous tick | The window starts at the rule's last captured tick, or its creation, so the latest missed firing runs once (RFC 0022, Failover) |
| A rule whose stored schedule does not decode was skipped in silence | It is reported on every tick and not evaluated (`ScheduledRule.ScheduleErr`) |
| An expired acceptance reopened the alert without its episode fields: no severity, labels or evidence | `ExpireAcceptances(..., keep...)` carries them, the latest occurrence's when it wrote them |
| `LiveCurrent` compared times, so an evaluation whose instant was earlier than a reopen committed before it lost its live fields | Live fields carry `episode`, the `openedAt` they belong to, and `LiveCurrent` compares episodes |
| A gRPC `Internal` or `Unknown` with no reason (a stream reset) counted as rejected, though the batch may have landed | `ErrUnavailable`: retried with the same key. `Gauges` read errors are classified like other reads |
| An error message of any size went into the capture and the meta-alert, and could push the batch past the metadata limit | Bounded to 1 KiB (`alertlife.ErrorBytes`); `failedStage` (`read` or `evaluate`) is recorded too |
| One alert record the API model could not read blocked every later event of the relay | Skipped and reported |
| A unit of work with a held bump on a key it also writes behaved differently on each adapter | Refused with `ErrInvalid` (`UnitOfWork.Validate`) |
| A timeline showed a person's checked resolution as `alert.auto_resolved` | `alert.resolved` for it, `alert.auto_resolved` otherwise; the transition carries `resolution` |
| With auth enforced, a token without `sub` fell back to the declared `by`, which could name anyone | `client_id` as `client:<id>`, else refused (`400`) |
| Without a seed, a signing key was generated at boot: it changed on every restart, so a ledger holding the first key would refuse the next | A seed signs with a stable key (`AUDIT_SIGNING_KEY_SEED`, `--audit-signing-key-seed`, `--audit-signing-key-seed-file`); `--audit-signing-key-ephemeral` for development only; the seed is never logged. Since 2026-12-03 (M1) no seed means unsigned writes, refused at startup on a cluster that requires signatures |
| `GET /audit/entries/{sequence}` served any ledger's entry of the bucket | `404` for an entry that does not touch the control ledger |
| The audit and introspection routes answered an empty `200` on a Ledger outage | Ledger errors map to 503, 404, 400 or 500 |
| The expiry sweep listed every rule's alerts on every tick | Only for rules whose gauge counts an accepted alert (`MayHoldAccepted`) |

**B. API hygiene**

- `If-Match` is checked only by the service, inside the write; weak (`W/"3"`) and bare (`3`) tags are accepted; a lost race answers `409 CONFLICT` with the current `ETag`. `POST /rules` answers with an `ETag`. Rule IDs are UUIDv7.
- Request bodies are strict: an unknown field answers 400, and a body is at most 1 MiB.
- Create and `PATCH` share the rule checks: `name`, `severity`, `schedule.kind` and the cron expression.
- `notifications` and `costUnits` are gone from the API, the models and the console.
- A missing `by` answers `400 VALIDATION`, not 500. A 500 answers `INTERNAL` with a generic message; a 503 message is generic, except for an action recorded whose read-back failed (reload, do not retry) and a deleted rule whose sweep did not finish (send `DELETE` again). A `DELETE` on a deleted rule finishes its sweep and answers 204.
- `limit` that is not a positive integer answers 400. An audit entry whose signed payload does not carry its transaction answers 500, not 404. Unknown alert severities in a list filter answer 400.

**C. Dead code removed**

`store.OpenAlertInput`, `OpenAlertResult` and `CaptureInput`; `engine.Balance`, `engine.Posting` and `engine.Account.LastActivity`; `models.Evaluation`; `ledgerstate.Store.Layout()`; the AWS IAM flags; `alertlife.ResolveChecked` (use `ResolveCheckedRun`); the seven unused generated proto packages (only `common`, `bucket`, `raft_cmd`, `audit` and `signature` are generated). Test-only helpers moved to `_test.go` files: the `Generic` layout and `AlertID` of `ledgerstate`, `WithPortClock`, and `SigningKey.Verify`, `SeedBase64` and `SigningKeyFromPublic`.

**D. Tests added**

- `alertlife`: `TestExpiredAcceptanceKeepsTheEpisodeFields`, `TestLiveFieldsFollowTheEpisodeNotTheClock`, `TestOversizedCaptureListsFewerTransitions`, `TestExpireAcceptancesRetriesAfterAConcurrentChange`; the contract case "held bump on a key the unit writes"; the `mapError` cases for `Internal` and `Unknown` without a reason.
- `scheduler`: `TestTick_RunsTheLatestMissedFiringOnce`, `TestTick_SweepsOnlyRulesThatHoldAnAcceptance`, `TestTick_SkipsARuleWhoseScheduleDoesNotDecode`, `TestTickOnTheService`.
- `api/service`: `TestPortTimelineNamesWhoResolved`, `TestEventRelaySkipsAMalformedAlertRecord`, `TestEventRelayRunDrainsOnNudge`, `TestPortGaugePath`, `TestPortListAlertsFilters`, `TestIntegration_LedgerTransactionsChecker`, and the actor cases for an unattributed action and a token without a subject.
- `api`: `TestHTTPOnMemstate` (stale and weak `If-Match`, a dated evaluation, an unknown field, a body that names its actor in `by`, an unknown severity, a second `DELETE`), `TestGetAuditEntryIsScopedToTheControlLedger`, and the outage, `limit` and integrity cases of the audit tests; the `client_id` case of the subject tests.
- `cmd`: `TestAuditSigningSeed`. `templates`: `TestUnmarshalSpec_RejectsUnknownFields`, `TestUnmarshalSpec_ScalarToleranceWasReplaced`, `TestTolerances_Validation`, `TestTolerances_PerAssetUnderWildcard`.
- Console: `acceptance`, `captureEvidence`, `client`, `display`, `ruleForm` and `transactionRefs` tests in `frontend/lib/recon/`.

## Closing a period: decision of 2026-12-01

A closing run just before the cut-off was built and tested, then set aside: reads are live, so any run before the cut-off leaves the last minutes uncovered, and the Ledger cannot read at a date (`AggregateVolumes` takes only `checkpoint_id`, Ledger `main` `d1f02f137`). Decision:

- **`v3.0.0`: no closing run.** A period is attested by its last capture before the cut-off, which records its read time ("read at T", not "as of the cut-off").
- **Phase 4: a monthly close on a query checkpoint** taken at each month's cut-off, shared by every monthly rule and read for its closing capture. Every ledger is read at the same point, so a cross-ledger rule closes without tolerance. Daily and weekly periods keep their last capture. To check with the Ledger team: whether the Ledger's own checkpoint schedule can take it.
- No read at the cut-off sees a transaction dated before it but committed after it: late bookings belong to the period status, in phase 4.

The closing-run code (scheduler, `EvaluateClosing`, tests) is kept on the local branch `parked/closing-run` (`0b9d5b44`), not pushed. RFC 0022 records the decision.

## Migrating to the key-value store

The draft store of formancehq/ledger#2487 offers Get, Put and Delete inside `Apply`, with no compare-and-swap and no listing. A key-value adapter therefore keeps:

- preconditions, `Move` and `Bump` on ledger accounts, because they need the reference, insufficient funds and commutative adds;
- the projected metadata on the ledger, because the store cannot list.

Only `Fields` and `Live` move to `Put`, in the same batch, with `Live` under a key of its own so that a bump never overwrites a concurrent write. Because `Load` would read accounts and values separately, the value must carry its version so that a torn read is detected. The port's interface does not change: the switch is a new adapter that reuses the layout and the contract suite.

## Idempotency-Key (2026-12-07)

**Changed on 2026-12-22.** A refusal is no longer recorded: the same request with the same key runs again. A success that wrote nothing still records a marker. When the state refuses a request that wrote nothing, the API looks its marker up again, in case another request with the same key wrote that state. The rest of this section describes the first version.

The eight writes of the API, `POST /rules`, `PATCH /rules/{id}`, `POST /rules/{id}/evaluate` and the five alert actions, take an `Idempotency-Key` header. Preview writes nothing and `DELETE` is idempotent by itself, so neither takes one.

What a client sees is in [api.md](./api.md#idempotency-key). How the marker is stored is in [ledger-v3-storage.md](./ledger-v3-storage.md#idempotency-key-markers).

No response is stored, on purpose: it would need a write after the commit, and a stop between the two would leave a key that answers neither the response nor a fresh run.

Tests: the claim scenarios of the contract suite (`ClaimLandsWithTheWrite`, `HeldClaimRefusesTheUnit`, `RefusedUnitFreesItsClaim`, `ClaimOnlyUnit`, `ConcurrentClaimsOneWinner`, `ClaimingRidesOnTheFirstCommit`, `HeldClaimWinsOverAStaleVersion`, `ClaimFieldsAreBounded`) on memstate and on a live Ledger in the three script modes; `TestIdempotencyKey*` on the HTTP wiring over memstate, eight concurrent creates, a no-op `PATCH`, a replay after the alert moved, an evaluation replay and a replay of a deleted rule included; `TestIntegration_IdempotencyKeyOnTheControlLedger` on the reconciliation chart in `STRICT` mode.

## Limits

- One local node, Ledger `main` built from source, with no other load. Absolute numbers will differ on a cluster: compare layouts, not absolutes.
- The layout benchmark (removed on 2026-12-01) loaded entities through the port. It did not exercise the reconciliation service, templates or source reads.
- Its prototype side used the same workload with no status units and no occurrence counter.

## EPHEMERAL alert accounts, tried on 2026-12-16

Ledger [EN-2036](https://formance-team.atlassian.net/browse/EN-2036) changes what an EPHEMERAL purge removes
(formancehq/ledger#2779, on Ledger main from `6ac1a6178`, after rc.6). The control ledger has no EPHEMERAL
account, so it is not affected.

Making the alert accounts EPHEMERAL was tried on 2026-12-16, on the rc.6 binary and on a native build of
Ledger main `78fa59de3`, with a scratch test that is not committed:

- **The type alone changes nothing.** A resolved alert still holds `V` and `OCC`, so it never reaches
  zero. No other entity does either: `V` counts writes.
- **Returning those units purges the alert, and the rule then stops.** The alert reads as absent, so the
  next failure opens it again as version 1. The reference `alert:…:v1` is taken for the life of the
  ledger, so the batch is refused, and every evaluation fails while that account fails.
- **The alert leaves the API on main.** It is in no list, and `GetAccount` answers `NotFound`. On rc.6 the
  metadata stays: the alert is still listed, with version 0 and no fields. Its transactions and their
  records stay on both, but the API finds an alert, and its events, through its account.

Disk per entity on main `78fa59de3`, one node, after compaction, with about 0.5 KB of evidence. The Raft
log is not included. The figures are totals divided by 2,000 alerts, 2,000 occurrences or 200 captures:

| Entity | Disk | Of which a purge could free |
|---|---|---|
| Alert, opened then resolved | about 6.5 KB | about 1.7 KB (26 %): volumes, metadata, index entries |
| Repeat occurrence | about 2 KB | nothing: it is history |
| Capture of a passing run | about 1.6 KB | nothing: a capture is transaction metadata, not an account |
| Capture of 12 KiB that does not compress | about 36 KB | nothing |
