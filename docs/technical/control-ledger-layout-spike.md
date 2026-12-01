# Control ledger layout spike

This spike implements the control ledger layout of RFC 0022 (`9959818`) behind the `ControlState` port. It runs the contract suite on a live Ledger, then benchmarks the new layout against the prototype's layout. Branch `spike/control-ledger-layout`, 2026-11-27, Ledger `main` at `60ea68347` (protocol 40), one local node.

## What the spike adds

| Package | Change |
|---|---|
| `internal/controlstate` | Adds `Write.Move` (status units), `Bump` (a counter and live fields, with no version change), and `Entry.Balances` and `Entry.Live`. |
| `internal/controlstate/memstate` | Implements `Move` and `Bump`, as the reference behavior. |
| `internal/controlstate/controlstatetest` | Adds two contract tests: `StatusMoveGuardsTheStatus` and `BumpKeepsTheVersion`. |
| `internal/controlstate/ledgerstate` | The new adapter: one account per entity, `[V 1]` under the reference `<entity>:v<n+1>`, status assets, a gauge per rule, indexed transaction metadata, and `Load` in one `ListAccounts`. `layout.go` holds the generic layout for the contract suite and the reconciliation chart (`Recon`, STRICT). |
| `internal/controlstate/rulelife` | Rule creation, turning a rule on and off, deletion, and the sweep that resolves a deleted rule's alerts. See [Deleting a rule](#deleting-a-rule) and [Turning a rule off](#turning-a-rule-off). |
| `internal/controlstate/alertlife` | The evaluation planner and the alert actions (acknowledge, resolve, accept). See [The alert lifecycle](#the-alert-lifecycle). |
| `internal/controlstate/tokenstate` | The prototype adapter (one account per version), kept for comparison. |

How the new adapter maps the port:

- **A write** posts `[V 1]` from the gauge to the entity, under the transaction reference of version n+1. A writer that read an outdated version gets `TRANSACTION_REFERENCE_CONFLICT`, which the adapter returns as `ErrConflict`.
- **A move** posts a status unit between the gauge and the entity. Giving back a unit the entity does not hold fails with `INSUFFICIENT_FUNDS`.
- **A precondition without a write** moves n units of `V` to a TRANSIENT account, moves the rest of the balance to a second TRANSIENT account, then moves the n units back. A later version leaves a balance on the second account, which fails the whole batch with `TRANSIENT_ACCOUNT_NON_ZERO`. This settles the RFC's open point without `balance()`.
- **A bump** posts the counter asset (`OCC`) and sets `live.*` account metadata, without posting `V`.
- **A record** rides on its subject's write transaction. Otherwise it is a transaction of its own that posts `[CSR 1]` from the gauge to itself. Records are listed through the indexed transaction metadata `cs_subject`.
- **Error mapping.** Refusals are classified by the Ledger's `ErrorInfo` reason. Only a reference conflict, insufficient funds or a non-zero transient account count as `ErrConflict`. A chart refusal (`ACCOUNT_NOT_MATCHING_TYPE`) is returned as it is, so callers do not retry it.

Fact checked against this Ledger: an index needs its field declared in the metadata schema first (`SetMetadataFieldType`). Otherwise `CreateIndex` fails with `metadata field not in schema`.

## Tests

- `TestIntegration_ControlStateContract`: 28 of 28 scenarios pass on Ledger `main`. They include the three reproduced races, the guard without a write, the status move and the bump. They also include the two rule-change scenarios of option B. In the first, a rule change claims the rule's sequence, so an evaluation planned on the old rule conflicts and re-plans. In the second, a rule change that loses the sequence to an evaluation retries with the same rule version, without a `409`. The last two check the scheduler rule of RFC 0022 Unresolved Question 8 (package `internal/controlstate/tick`): two replicas that run the same tick both read the sources, one capture commits and the other gets a conflict, re-reads the sequence, finds its tick in `lastTick` and stops, with no error and no second read; and a replica that wakes up after a newer tick was captured stops before reading anything. So the scheduler Lease only saves reads: correctness comes from the sequence. The four deletion scenarios and the three on/off scenarios are described in [Deleting a rule](#deleting-a-rule) and [Turning a rule off](#turning-a-rule-off).
- `TestIntegration_ReconChart`: one alert's life on the reconciliation chart in STRICT mode. The test checks the gauge balances at each step (`V -4, OPEN -1, OCC -1`, then `V -5, ACK -1, OCC -2`) and the projected `status` metadata. It also checks that an address outside the chart is refused, and that the refusal is not a conflict.

- `TestIntegration_RejectedBatchFreesItsReferences`: a batch the ledger rejects takes none of its transaction references. The batch writes a new rule A, then a stale write on rule B, in that order. B's reference conflict rejects the batch, and A's reference `rule:{a}:v1` stays free: no transaction holds it, and the same write re-planned under a new idempotency key commits at version 1. Replaying the rejected idempotency key returns the first outcome, the same conflict. So re-planning after a conflict never needs a new reference, only a new idempotency key.

- `TestIntegration_ReconAlertLifecycle`: the planner and the alert actions on the reconciliation chart in STRICT mode. An alert opens, takes an occurrence, is acknowledged and accepted, absorbs a failure with the same amount, reopens on a new amount and is resolved by a pass. A read failure opens `evaluation.failed`, and the next run resolves it. At the end the rule's gauge counts no open, acknowledged or accepted alert.
- `TestIntegration_ReconCheckedResolveAndExpiry`: on the STRICT chart, a checked resolution is refused while the gap is there and lands with its capture once it is gone; an `up_to` acceptance past its `expiresAt` is reopened by the expiry sweep.
- `TestIntegration_ReconRuleDeletion`: a rule with an open alert is deleted on the reconciliation chart in STRICT mode. The rule leaves the active list, the alert is resolved, the gauge counts no open alert, and the rule account stays, marked `deleted`.

Run them with `RECON_LEDGER_ADDR=<ledger> go test -tags it -run 'TestIntegration_' ./internal/controlstate/ledgerstate/`.

## Benchmark

`TestIntegration_BenchLayouts` runs with `RECON_BENCH=1`, and `RECON_BENCH_RULES`, `RECON_BENCH_CYCLES`, `RECON_BENCH_WORKERS` and `RECON_BENCH_OUT` set the scale and the output file.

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
4. **Alerts are resolved by a sweep.** `CloseAlerts` resolves the deleted rule's open and acknowledged alerts with the resolution `rule_deleted`, in batches of 100, and gives their `OPEN` or `ACK` unit back to the gauge. Accepted and resolved alerts stay as they are, and occurrences are kept. The number of alerts has no bound, so they cannot ride on the deletion itself. The sweep can run again at any time. Until it ends, the rule's gauge still counts the alerts, which is how a sweep that stopped half-way is found again.

**Filtering in the API.** Two projected fields carry it, each an exact match on an indexed metadata key:

| Read | Filter | Effect |
|---|---|---|
| List rules (default) | `state=active` | Deleted rules are left out. |
| List rules, `?state=deleted` | `state=deleted` | Deleted rules only, for an audit view. |
| Scheduler | `enabled=true` | A deleted rule, or one that is off, is never scheduled. |
| List alerts (default) | `status=open` | Swept alerts are left out. |
| Alert history | `status=resolved` | Swept alerts appear with the resolution `rule_deleted`. |
| Counts per rule | the gauge `pool:rule:{id}` | Zero open and acknowledged alerts after the sweep. |

`controlstate.Lister` is the new port method behind these reads: `List(kind, match)` answers one `ListAccounts` with the kind's address prefix and one exact match per projected field. Matching a field the layout does not project fails with `ErrInvalid`, so a list never scans. Every write now also stores its key as the account metadata `cs_key`, so a list can name the entities it finds.

Proposed API behavior, not built: `GET /rules/{id}` on a deleted rule answers `404` by default, and its captures and timeline stay readable by ID. The service still runs on the prototype store, so none of this is wired to the HTTP API yet.

Contract scenarios: `DeletedRuleLeavesTheActiveList`, `DeleteRequiresTheVersionRead`, `DeleteStopsEvaluations` and `DeleteClosesTheRuleAlerts`, on `memstate` and on Ledger `main`.

## Turning a rule off

Before this change, turning a rule off on the new layout had a gap. The sequence did not carry the flag, so a scheduled tick that lost the sequence to the change re-read it, found nothing to stop it, re-planned and committed a capture for a rule that was off. The prototype API also answered `500` to Run now on a rule that is off.

Now `rulelife.SetEnabled` is a rule change like the others:

- **One write, with If-Match.** It sets `enabled` on the rule and on its sequence, claims the sequence (option B), and records `rule.disabled` or `rule.enabled`. Asking for the flag the rule already has writes nothing. A deleted rule cannot be turned on again: `ErrNotFound`.
- **No evaluation while off.** `rulelife.Evaluable(seq)` is the check every evaluation runs on the sequence it loaded: `ErrDisabled` for a rule that is off, `ErrNotFound` for a deleted one. `tick.Commit` returns `RuleDisabled` before reading any source. An evaluation planned while the rule was on conflicts on the sequence, and its re-read finds the rule off.
- **Run now is refused with `409`.** The prototype API maps `service.ErrRuleDisabled` to `409 INVALID_TRANSITION` on `POST /rules/{id}/evaluate`, instead of `500`. The console already disables Run now on a rule that is off.
- **Alerts stay as they are.** Turning a rule off stops new evidence. It does not settle what was found: open alerts stay open and keep counting on the rule's gauge.
- **Lists.** A rule that is off stays in the default list (`state=active`), where the console shows it as Off. The scheduler lists `enabled=true` only. `state=active` with `enabled=false` lists the rules that are off.

Contract scenarios: `DisabledRuleLeavesTheSchedulerList`, `DisableStopsAScheduledTickInFlight` (the rule is turned off while the tick reads its sources: one read, no capture, `RuleDisabled`), and `SetEnabledRequiresTheVersionRead`, on `memstate` and on Ledger `main`.

## The alert lifecycle

Package `internal/controlstate/alertlife` holds the evaluation planner and the actions people take on alerts. Nothing uses it in the service yet: the service still runs on the prototype store.

**The planner.** `Plan` is a pure function. It takes the state loaded before the sources were read (the sequence, the period's alerts, the two meta-alerts) and what the evaluation found, and returns one unit of work: the capture, which claims the next version of the sequence, and every alert transition. `Evaluate` (on demand) and `TickPlan` (for `tick.Commit`) load, read the sources, plan and commit. A conflict means the rule, its sequence or an alert moved: they load and read again.

| Result \ alert | None | Open or acknowledged | Resolved | Accepted |
|---|---|---|---|---|
| Fail | Open (`OPEN +1`, `OCC +1`) | Occurrence: a bump (`OCC +1`, `lastSeenAt`, `lastAmount`), the version stays | Reopen, `failed_again` | Occurrence while the amount stays within what was accepted (`exact` or `up_to`) and `expiresAt` is ahead; otherwise reopen, `amount_changed` or `acceptance_expired` |
| Pass | Nothing | Auto-resolve, the unit goes back | Nothing | Resolve |

- An open, acknowledged or accepted alert of the evaluated period that the evaluation no longer reports is resolved with the resolution `not_reported`, not `auto`: after a rule change that renamed its sources, the gap did not pass, it left the result. Alerts of other periods never move.
- A read or evaluation failure moves no data alert. The capture records the error, and the meta-alert `evaluation.failed` opens or takes an occurrence. The next successful run resolves it.
- A plan with more alert transitions than `MaxTransitions` (200 by default) moves no data alert and opens `alert.cap`, with the planned count. A later run that fits resolves it.
- Every transition except an occurrence expects the alert's version and moves its status unit, and records an `activity` with an event ID (UUIDv7) for the publisher.
- The idempotency key is derived from the rule, the period and every version the plan expects, so a re-plan after a conflict never reuses a rejected key.

**The actions.** `Ack`, `Resolve` and `Accept` take the alert version read (`If-Match`; an occurrence does not change it). Each checks and writes in one commit, which the prototype API does not. A status that forbids the action returns `ErrInvalidTransition`, which the API answers with `409`.

- **Resolve on a continuous rule** is `ResolveChecked` (decision of 2026-10-12): it runs an evaluation first. If the gap is still there, nothing is written and the result is `ErrStillFailing`, which the API answers with `409`. Otherwise the capture of that evaluation and the manual resolution land in one batch, so the resolution carries the evidence that the gap is gone. A failed read or a plan too large returns `ErrNotChecked` and writes nothing.
- **Resolve without the check** (`Resolve`) is for periodic rules after their cut-off, which cannot be evaluated again, for rules that are turned off, and for the meta-alerts. Both need a note.
- **Accept** needs a note and records the latest amount as the amount accepted. The person chooses the mode: `exact` (the default) holds for that amount only; `up_to` holds while a later gap keeps the same sign and is no larger in absolute value than a ceiling, so a gap that shrinks does not reopen it. The ceiling is the amount accepted, or an explicit `Limit` (a signed integer in minor units, on the side of the gap and not below it), or the amount accepted plus `MarginBps` basis points (at most 10,000, that is 100 %). A margin is computed once, in integers, and rounded towards the amount accepted, so the ceiling never exceeds what was asked: 10 % on −5,005 gives −5,505. The alert keeps the request (`acceptMarginBps`) and the ceiling (`acceptLimit`), and the planner only compares two integers. A continuous rule needs `expiresAt`, at most 90 days ahead. A periodic rule refuses it: its acceptance ends with the period, because the next period has alerts of its own.
- **Expiry** does not wait for a failure. `ExpireAcceptances` reopens the rule's accepted alerts past their `expiresAt` (reason `acceptance_expired`) through a status-filtered list, in batches; the scheduler runs it on every tick of every rule. `AcceptanceExpired` lets the API show an acceptance as expired before the sweep reopens it.

**This fixes the third race of the 2026-10-07 review**: an accepted alert no longer reopens on the next failing run that reports the same amount.

**Known limits**

- An occurrence is a bump with no precondition, as RFC 0022 wants, so an acknowledgement written meanwhile lands. The other side: if a person resolves the alert while an evaluation that still fails is in flight, the bump lands on the resolved alert and the reopen waits for the next run. A guard on the alert would close this, at one more transaction per failing fingerprint.
- Occurrences carry no event ID. RFC 0022 keeps `UPDATED_ALERT`; the publisher would derive it from the capture.
- The `transactionRefs` check of a resolution needs ledger reads, so it stays in the service.
- Lifecycle behavior is not configurable per rule, by choice: an audit of 18 scenarios (2026-11-30) found that the template's tolerances, the Webhooks event filters and the accept mode cover the legitimate differences between customers.
- The closing evaluation of a period and snooze are not in the planner yet.

Tests: 48 cases in `alertlife` on memory, 92 % coverage, including two races (an acknowledgement during an evaluation keeps both; an acceptance during a passing evaluation makes it re-read and resolve the accepted alert), and the STRICT integration test above on Ledger `main`.

## API and UI

The spike also brings the API contract and the UI in line with the design. They still run on the prototype store.

| Change | API | UI |
|---|---|---|
| Optimistic concurrency on rules | `GET` and `PATCH /rules/{id}` return an `ETag` header. `PATCH` accepts `If-Match`; a stale value answers `409 CONFLICT` with the current `ETag` and writes nothing. `openapi.yaml` documents it. | Every rule patch sends the revision it read as `If-Match`: from the list toggle, the detail page and the edit dialog. On `409`, the UI explains that the rule changed, reloads its latest version, and the next action succeeds. The Next proxy forwards `If-Match` and `ETag`. |
| Live alert counts on the rules list | Already served (`alerts.open`, `alerts.acknowledged`). | Shown on each rule: "1 open", "2 acknowledged". |
| Optimistic concurrency on alert actions | Every alert carries `version`, also its `ETag` on `GET /alerts/{id}` and on each action. It hashes the lifecycle state (status, acknowledgement, resolution, snooze), so another occurrence of the same failure keeps it, as `OCC` keeps `V` on the control ledger. `ack`, `resolve`, `accept`, `snooze` and `unsnooze` accept `If-Match`; a stale value answers `409 CONFLICT` with the current `ETag` and applies nothing. | Every action sends the version it read, from the list (bulk) and from the alert page. On `409`, the console says the alert changed (someone acted, or a run changed its status), reloads it and logs a warning. Checked live: a new run took the occurrences from 3 to 4 and kept the version; a snooze behind the console's back made its resolve answer `409`, and the reloaded page showed the snooze. |
| Rule sequence (option B) | Already served: activity `sequence` and `ruleRevision`. | Each configuration change in the timeline states that evaluations after it, in the rule's sequence, use its revision. |

**CEL removed from the API and the UI (ADR-006).**
- The rule response and `openapi.yaml` no longer carry `compiledCEL`, and the handler tests assert its absence.
- The UI no longer shows "Implementation details" (rule detail and revision snapshot) or "Technical details (compiled CEL)" (evidence), and the guide no longer mentions generated CEL.
- The CEL engine (`cel-go`, `engine.Compile` at rule create and patch) and the `compiledCEL` formula that templates still write into evidence leave with S5 (EN-2755). The UI already ignores that formula.

Checked end to end on Ledger `main` with the spike server (`:18081`) and the UI (`:13003`):
- create two rules and evaluate them, so one fails;
- see "1 open" on the failing rule;
- change that rule through the API behind the UI's back;
- toggle it in the UI and get the conflict message, with the new name reloaded;
- toggle again, which succeeds;
- see the boundary note on every configuration change.

Limits on the prototype store:
- The ETag is the rule's revision (content hash), not the `V` balance of the new layout.
- The `If-Match` check happens before the write, not in the write.
- The server-side retry of option B and an `accepted` count need the new storage behind the service.

## The console on the prototype store

The service still runs on the prototype store, so the console can only show what that store serves. On 2026-11-30 the prototype service gained the alert rules of `alertlife`, so that the console tells the truth:

- **Acceptance window.** An evaluation drops the failures that an acceptance still covers (`alertlife.AcceptanceEnds`), so an accepted alert no longer reopens on the same gap. The gap is read from the outcome's evidence (`residual`, `excursion` or `spread`, `templates.GapAmount`). The prototype keeps no occurrence on the accepted alert for them.
- **Accept** takes `mode`, `limit` and `marginBps`, checks `expiresAt` against the rule's period type, and stores the terms on the resolution (`acceptedAmount`, `acceptMode`, `acceptLimit`, `acceptMarginBps`). Invalid terms answer `400`.
- **Resolve on a continuous rule** evaluates the rule first, without writing, and answers `409 INVALID_TRANSITION` while the gap is still there, or `503` when the sources cannot be read.
- **`not_reported`.** A fingerprint that disappears from the result is resolved with this kind instead of `auto`.
- **Console.** The accept form offers the four choices (exactly, up to this gap, up to a limit, up to the gap plus a margin), shows the resulting ceiling, and asks for an end date only on continuous alerts. Alert details show the terms under Acceptance, with an Expired marker. A refused resolution shows "The gap is still there". The user guide has a "What stays accepted" table and a "How alerts close by themselves" list.

Not in the prototype: the expiry sweep (an expired acceptance reopens on the next failing run only) and the checked resolution's capture (the check writes nothing).

## Coverage and exchange-rate templates

On 2026-12-01 the spike brought `coverage_ratio_bounds` and `exchange_rate_bounds` to the console, to see what including them in V1 costs. RFC 0022 still places them in phase 4: this is a proposal, not a decision.

- **Gap.** Both now report a signed integer gap, so the acceptance window works for them as for the other templates. Coverage: `excursion`, the numerator's distance to the bound crossed, in minor units, rounded away from zero ("Short of coverage by 2,955.00 USD"). Exchange rate: `excursionBps`, the distance to the band in basis points of the bound crossed, rounded away from zero ("Above the band by 68 bps").
- **Golden cases.** 13 cases in `testdata/golden/coverage_ratio_bounds.json` and `exchange_rate_bounds.json`: inside, below and above the bounds, rounding, signed terms, mixed precisions, undefined ratios and invalid bounds. The harness accepts an expected `fingerprint` for outcomes that are not per asset.
- **Console.** Both are in `V3_TEMPLATES`, so New rule offers them. Alert titles state the gap; the evidence shows the observed rate or ratio as a decimal (exact up to 8 places, otherwise marked ≈), the bounds and the gap; portfolio totals are in major units. An acceptance limit for an exchange-rate alert is typed in basis points.
- **Checked** on Ledger `main` with live balances: a coverage rule short by 2,955.00 USD and a rate rule 68 bps above its band; the rate alert accepted up to 100 bps stays accepted on the next run.
- **Not done.** Their evidence still carries `compiledCEL`, like every template until S5 (ADR-006). Bounds stay exact decimal strings, or a target with a tolerance in basis points, as in the prototype.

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
| Form | "New rule" and "Create rule", without "advanced" or "V2". Only the three v3.0.0 templates are offered. An empty or `*` account selector is refused. |
| Alert actions | Each action says what it does. Accept asks for an end date (30 days by default, 90 at most), sent as `expiresAt`. |
| Technical details | The timeline folds start, end, read instant ("Balances read at", no longer "PIT") and sequence under "Technical details". Account queries read `gl:cash` instead of raw JSON. |

P3, done next:
- **Header.** The brand stacks in the sidebar instead of spilling over the tab bar. The tab bar keeps its four tabs whole, and the endpoint and health controls wrap below them.
- **Delete.** In the rules list, Delete moved behind a "…" menu, away from Run now.
- **Back to the ledger.** Each source card in the rule detail has "Show accounts", which lists the accounts the source selects in its ledger, with live balances in major units.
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

Checked and fine: byte-equal replay (the ledger hashes the batch deterministically), the replayed rejection reason, the soundness of the guard without a write, and atomicity. Nothing outside `internal/controlstate` imports the port. The full `-tags it` suite of the prototype (ledger client, `ledgerstore`, resolver, API) passes on Ledger `main`.

Left as known risks:
- `Load` has no explicit barrier. Address filters read the main store, so this is low risk.
- The global `guard:a` and `guard:b` accounts are TRANSIENT and never persisted. The ledger applies serially anyway.
- Metadata limits (16 KiB per value, 128 keys per entity per command) are not checked before the commit.
- Nothing restarts an unfinished alert sweep after a crash yet. A startup job could list deleted rules whose gauge still counts open or acknowledged alerts.
- `List` reads the whole match in one call, with no pagination, and waits on a `Barrier` first.

## Migrating to the key-value store

The draft store of formancehq/ledger#2487 offers Get, Put and Delete inside `Apply`, with no compare-and-swap and no listing. A key-value adapter therefore keeps:

- preconditions, `Move` and `Bump` on ledger accounts, because they need the reference, insufficient funds and commutative adds;
- the projected metadata on the ledger, because the store cannot list.

Only `Fields` and `Live` move to `Put`, in the same batch, with `Live` under a key of its own so that a bump never overwrites a concurrent write. Because `Load` would read accounts and values separately, the value must carry its version so that a torn read is detected. The port's interface does not change: the switch is a new adapter that reuses the layout and the contract suite.

## Limits

- One local node, Ledger `main` built from source, with no other load. Absolute numbers will differ on a cluster: compare layouts, not absolutes.
- The benchmark loads entities through the port. It does not exercise the reconciliation service, templates or source reads.
- The prototype benchmark uses the same workload with no status units and no occurrence counter.
