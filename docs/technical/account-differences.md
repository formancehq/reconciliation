# Design: `account_differences`, a limit checked on each account alone

> **2026-12-22: the Ledger no longer drops accounts at zero.** formancehq/ledger#2842 (`main` `aab8ac072`, for
> RC.7) removed EPHEMERAL accounts. Settled accounts stay in the read. Verdicts do not change, but the list
> grows with every settled account unless the query selects on a tag of open accounts. What this page says about
> EPHEMERAL accounts is history; templates.md is up to date.
>
> **2026-12-23: the Ledger can now leave settled accounts out of a list.** formancehq/ledger#2846 (`main`
> `1f5bdeca1`, for RC.7) filters accounts on a balance, `balance[EUR/2] != 0`, with the index `account:balance`.
> The template does not use it yet: a rule's query refuses it. Two points to settle first. The filter reads one
> color, and the template sums the colors of an account. An account at zero that should hold an amount would be
> left out, as an EPHEMERAL one was.
>
> Status: step 1 is built (2026-12-17); [templates.md](./templates.md#6-account_differences) describes what the
> code does. Step 2, the file, is not built, and its [open points](#open-points-of-step-2) are not settled.
> Every decision needed to start step 1 was taken by the owner on 2026-12-16
> ([list](#decisions-for-the-owner)). **One alert per account is a second mode of the rule, decided on
> 2026-12-17, specified on 2026-12-18 and built** ([why](#one-alert-per-account)); templates.md describes
> it. It comes before step 2. It answers PROD-261 (per-account balance bounds). It shares its account
> read with [open-items.md](./open-items.md), which is next, after `account_differences`, and continues that document's decision
> numbers.
>
> Written against spike `d8ce1348`. Ledger facts were checked on main `5df003428` and, after the merge of
> formancehq/ledger#2779 (EN-2036), on `78fa59de3` and `4e75c4d7e`. #2779 is not in `v3.0.0-rc.6`. It removes
> an EPHEMERAL account's metadata when the account reaches zero
> ([the two behaviors](./open-items.md#two-purge-behaviors)).

## The control in one sentence

**Every selected account is within its limit, each one checked alone.** An account at +2,500 and an account at
-2,500 are two differences. Their sum, zero, proves nothing.

The first use: a book keeps one EPHEMERAL account per card-network settlement batch. When the bank transfer of
a batch is booked, the same request tags the account `completed`. What remains is the difference between what
the network reported and what the bank paid.

The template is generic. The rule's query selects the accounts, and the template knows no customer tag.

| Use | Query | Limit |
|---|---|---|
| A settled batch is at zero, within 5 euros | `batch:*`, tagged `completed` | `min: "-500"`, `max: "500"` |
| A settled batch is at zero, within 10 basis points of the reported amount | same | `bps: 10`, `of: "reportedAmount"` |
| A wallet is never negative | `wallet:*` | `min: "0"` |
| A suspense account never holds more than 10,000 euros | `suspense:*` | `max: "1000000"` |

Reconciliation never writes to the monitored ledger. The customer's own system books the write-offs.

## The design at a glance

1. A run reads the selected accounts live, and compares each balance with the limit.
2. The rule has **one alert** per period. It is open while at least one account is above its limit.
3. The control ledger keeps the figures and every human decision. **The alert and its event name no account** (D26).
4. The **full list of accounts goes to a file** in object storage, with its hash in the capture.

| | Step 1: no storage | Step 2: with files |
|---|---|---|
| Alert, figures, acknowledgement, snooze | yes | yes |
| Accounts named in the alert, its event or the capture | none | none |
| Accounts in the answer of an evaluation or a preview | none (owner, 2026-12-21) | none |
| Full list at this moment | read live on the data ledger | in the last file |
| Full list of a past run | no | yes, 13 months by default |
| Accounts that entered, left or changed | unknown | yes |
| Accounts within the limit | number and totals | listed, as an option of the rule |
| Acceptance | refused, with the reason | yes |
| Work outside the template | none | S3 and Azure storage, settings in the Operator |

**In step 1 the customer can find every account with a direct Ledger query.** The rule at the capture's
`ruleVersion` gives the query and the asset; the capture holds no filter (owner, 2026-12-21). The
Ledger returns each selected account that still holds funds, with its balance and metadata. Two limits:

- up to rc.6 the Ledger cannot filter on a balance, so the caller compares each balance with the limit;
  from RC.7 a ledger with the index `account:balance` can (`balance[EUR/2] != 0`);
- the answer is the state of now. An account written off since the run is no longer in it.

**The two steps ship in this order (D20).** Step 1 lets the customer try the rule on their own data, and say
whether one alert per rule suits them, before the work on storage. It is a trial: the alert says how many
accounts are above the limit and for how much, and the direct query says which ones. A rule with no storage
configured keeps working as in step 1 after step 2 ships.

## The spec

```jsonc
{
  "accounts": {
    "id": "batches",
    "ledger": "settlement",
    "query": { "$and": [
      { "$match": { "address": "batch:*" } },
      { "$match": { "metadata[status]": "completed" } }
    ] },
    "asset": "EUR/2"
  },
  "limit": { "min": "-500", "max": "500" },              // minor units
  // or: "limit": { "bps": 10, "of": "reportedAmount" }  // integer metadata key, minor units
  // or: "limit": { "bps": 10, "ofVolume": "input" }     // total credited to the account
  "contextKeys": ["batchKey", "network", "transferDate"],
  "alertPer": "account",                                 // or "rule", the default
  "maxAccountsScanned": 20000
}
```

| Field | Rule |
|---|---|
| `accounts` | A `Source` of kind `ledger` with one named asset. One rule per asset in the first version: a limit in minor units means nothing across currencies. |
| `limit` | Either `min` and `max` (at least one of the two, `min <= 0 <= max`), or `bps` with one of `of` and `ofVolume`. Never both forms (D15). An exact check is `"min": "0", "max": "0"`, written out. |
| `limit.bps` | An integer from 0 to 10,000, applied on both sides of zero. `of` names a metadata key on the same account. |
| `limit.ofVolume` | `input` (total credited) or `output` (total debited) of the same account, in place of `of` (D28). The field name is a proposal. |
| `contextKeys` | 0 to 8 metadata keys, copied to the file and, with `alertPer: account`, to the alert of each account. A value is cut at 128 bytes and marked as cut. A missing key is shown as missing and never changes the verdict. The values leave the data ledger, so they must not hold secrets or personal data. |
| `alertPer` | `rule`, one alert for the set (the default), or `account`, one alert per account above its limit (D12, D30). |
| `listWithin` | Step 2, not built: whether the file also lists the accounts within the limit that are not at zero (D19). Off by default: with `min: "0"` alone, every positive wallet is within. The service refuses it until the file exists. |
| `maxAlerts` | 1 to 5,000, 200 by default, with `alertPer: account` only (2026-12-22): how many alerts one evaluation may open, those that open again after a resolution included. |
| `maxAccountsScanned` | Lowers the budget of 50,000 accounts per evaluation. It cannot raise it. |

**Zero is always accepted.** An EPHEMERAL account at zero is not in the read, so a rule that asks for at least
100 euros on each account would pass on an emptied one. The service refuses such a limit.

## Evaluation

1. Build the filter `accounts.query AND has asset EUR/2`. The template always adds `has asset`, through the
   translation path and not the public query dialect (D5, D6).
2. List the matched accounts with their volumes and metadata, within the budget. Over the budget, the run
   fails. It never truncates.
3. Compare each balance, summed across colors, with the limit, in Go.
4. Give the planner **one outcome**, with a fingerprint declared by the spec: `accounts:batches|asset:EUR/2`.
   It fails when at least one account is above its limit. ADR-004 stands.

In this document, "above its limit" means outside it, on either side.

### The Ledger cannot list the offenders

The Ledger has no balance predicate on account queries (EN-1972). The run therefore reads every selected
account that still holds funds, then compares. The read grows with the accounts not yet written off, within
the limit or not. **The budget of 50,000 accounts is the first limit a large book meets.** With 5,000 new
differences per day and no write-off, the rule reaches it in 10 days, and `evaluation.failed` opens. A higher
budget was not measured.

A query that selects no account passes, with `accountsRead: 0` in the capture. A wrong query looks the same,
so the preview must show that number.

### NORMAL accounts

A NORMAL account settled to zero keeps its cell and matches `has asset` forever (tested below). The
verdict stays right, because zero passes. The read grows with every batch ever completed. Such a
book needs one of these:

1. EPHEMERAL accounts, a chart change on the customer's side (preferred);
2. a different tag once the account is closed, such as `status: closed`;
3. a start date in the query, which hides older differences and so is the last choice.

### The limit

The comparison is exact, with no division and no rounding:

```text
fixed bounds:  within = min <= balance <= max
basis points:  within = |balance| * 10000 <= |reported| * bps
```

The limits are inclusive. A customer who needs both forms splits the accounts between two rules, with a tag in
each query. With basis points, a small amount has a small limit: 10 basis points of 10 euros is one cent. The
documentation of the template must say so.

With basis points:

| Case | Result |
|---|---|
| `reported` is zero | Only a balance of zero is within. |
| `reported` is negative | Its absolute value is used, so either sign convention works. |
| `reported` is missing or not an integer | A balance of zero is within. Any other balance is above, with `reason: reported_amount_unreadable`. Counted in `accountsUnreadable`. |
| `reported` is in major units (`1234.50`) | Not an integer, so the row above applies. An integer in major units cannot be detected. It makes the limit 100 times too small for `EUR/2`, so it causes false alerts and never a silent pass. |

With #2779, a missing amount has a new cause. A batch paid by two transfers can touch zero after the first
one, and lose `reportedAmount` there (`split` in the test). Writing the key in the completing request avoids it
(see [What the customer must do](#what-the-customer-must-do)).

An unreadable amount fails its own account and not the whole run. One badly tagged batch must not hide the
differences of the others, `accountsUnreadable` counts it, and the list names the account to fix. This is how invariant 2 of AGENTS.md applies
here: the value is never read as zero, and the failure is visible.

### The reported amount: metadata, or the total credited

The balance is the difference only. Basis points need a second figure, the reported amount, from one of two
places (D28, owner, 2026-12-17):

| | `of`: a metadata key | `ofVolume: "input"` |
|---|---|---|
| The customer writes | the amount on each account | nothing |
| Right when | the key is written in the request of the tag | the account is credited with the reported amount only, and never touches zero before the last transfer |

The Ledger returns the total credited and the total debited with each balance, so the second way costs no other
read. A scratch test on 2026-12-17, on rc.6 and main `4e75c4d7e`, not committed, gives the same result on both:

| EPHEMERAL batch, 1,000,000 reported | Balance | Total credited read |
|---|---|---|
| 997,500 or 1,002,500 paid | 2,500 or -2,500 | 1,000,000 |
| Reported in two bookings | 2,500 | 1,000,000 |
| 1,002,500 paid, then a correction of 2,000 credited | -500 | 1,002,000 |
| Paid in full, then 2,500 more: the account touched zero | -2,500 | **0** |

- **After zero, the total starts again.** The limit is then too small. The rule opens a false alert, and never a
  silent pass.
- **Other credits raise the limit.** A correction of a small difference barely moves it. An amount that goes in
  and out of the account, such as a transfer booked twice then reversed, raises it and can hide a small
  difference. A book that does this must use the metadata key.
- `output` is for the opposite flow, where the reported amount is debited.

### Why only two forms of limit

**The limit keeps two forms, fixed bounds and basis points (D27, owner, 2026-12-17).** With any query and any
metadata key in `of`, they already cover more than the first use:

| Need | Covered |
|---|---|
| A settled batch at zero, within an amount or a share of the reported amount | yes |
| A floor or a ceiling, the same for every account | yes, `min` or `max` |
| A ceiling of its own for each account, such as a `creditLimit` metadata key | yes, with `bps: 10000`, but on both sides of zero |
| A balance equal to an expected amount written on the account, such as a bank statement balance | **no** |
| A fixed and a relative limit together | no, set aside by D15 |

**The expected amount is the one useful gap.** It would be a third form of `limit`, so adding it later changes
no existing rule. Two reasons to wait:

- no customer is known to ask for it;
- an EPHEMERAL account at zero is not in the read. If 100 euros were expected on it, the difference would go
  unseen. This form needs an answer to that first.

An expression language would cover every case. It was removed from the templates on purpose: such a rule is
harder to check and to explain.

**Reopen D27 when** a customer needs to compare each account with an expected amount.

## What the control ledger keeps

### The capture

Each run writes one capture, pass or fail. The figures have a fixed size, about 2 KiB:

| Key | Content |
|---|---|
| `limit` | the limit in force. No filter: the rule at `ruleVersion` gives it, and a read of it now is not the state of the run (owner, 2026-12-21) |
| `accountsRead`, `accountsOk`, `accountsWithin`, `accountsAbove`, `accountsUnreadable` | every account read is in exactly one of ok (within its limit, zero included) and above. `accountsWithin` counts the accounts of ok not at zero, those behind `withinPositive` and `withinNegative`; the accounts at zero are `accountsOk` minus `accountsWithin`. `accountsUnreadable` is a subset of above. The file of the run gives the detail (owner, 2026-12-18) |
| `withinPositive`, `withinNegative`, `abovePositive`, `aboveNegative` | totals by sign, never netted |
| `entered`, `left`, `changed` | compared with the previous file. **Absent, never zero, when the run could not compare** |
| `file` | address, hash and expiry of the file, or the reason why there is none |

The figures have a fixed size, so they stay under the evidence limits of the control ledger (4 KiB for an
outcome, 12 KiB for the capture).

### The alert and its events

**The alert and its event carry the figures only, and no account** (D26, owner, 2026-12-17): the number of
accounts above the limit, the totals by sign, the limit and the rule. The exact list has one place, the file of
the evaluation. What this brings:

- no partial list that a reader could take for the full one;
- no address and no context value in a notification, or in the control ledger, which keeps its history for life;
- no limit on the number or the length of the context values, beyond their own.

The cost: the person who receives the alert has to open the evaluation to know which accounts to look at. In
step 1 they query the data ledger instead.

**An event goes out when the figures change** (D17), as for every template: a failing run whose evidence
equals the alert's latest records no occurrence and sends no event. In `rule` mode the figures hold the
totals, so a change on any account sends one. In step 2 the event also carries `entered`, `left` and
`changed`, as numbers.

`POST /rules/{id}/evaluate` returns the figures and names no account. `POST /rules/preview` does the same, except with
`alertPer: account`, where it also returns one outcome per account above its limit. They listed 50 accounts
until 2026-12-21; the owner removed that list, which the file replaces, to keep this release simple.

### What each action means

| Action | Effect when the list changes |
|---|---|
| Acknowledge | Stays. In step 2 the events give the number of new accounts. |
| Snooze | Stays until its date. |
| Accept | Covers [the listed accounts only](#what-an-acceptance-covers). |
| No account above its limit | The alert resolves, `auto`. |

Reconciliation has no action on one account: acknowledging or accepting a single account is not possible. If a
customer needs it, the rule uses [one alert per account](#one-alert-per-account).

### One alert per account

> Built. D12 was revised on 2026-12-17; the owner approved the specification below on 2026-12-18.

A customer who acknowledges, corrects and justifies each account needs an audit trail for each one. With
hundreds of batches a day, a single alert would also stay open for good. The rule therefore chooses
(`alertPer`):

| | `rule`, the default | `account` |
|---|---|---|
| Alerts | One per period, for the whole set | One per account above its limit |
| Accounts named in the alert and its event | None (D26) | The account, its balance, the reported amount, the limit applied and the `contextKeys` |
| Acceptance | Needs [the file of the run](#what-an-acceptance-covers) | Needs no file: it compares the difference of that account |
| More than 200 accounts change in one run | Nothing special | More than `maxAlerts` alerts to open: none opens and the evaluation fails (`evaluation.failed`). Resolutions have no limit (D14) |
| Capture | The figures | The figures, no account named |

A change of `alertPer` on an existing rule closes the alerts of the old mode as `not_reported` at the next run,
and opens those of the new one.

**The specification** (owner, 2026-12-18):

1. One alert per account above its limit. Fingerprint: ledger, asset and account, built by one function of
   the mode and the account read. A later value of `alertPer` may group the accounts by a metadata key, with
   the key in a field of its own.
2. The evidence of an alert stays under 1 KiB: account, asset, balance, limit, reported amount when there is
   one, reason, and the `contextKeys` values, cut shorter to fit.
3. An open alert gets an occurrence only when its evidence changed since the last one. Otherwise nothing is
   written and no event goes out (D17). This holds for every template.
4. An evaluation loads the active alerts only (open, acknowledged, accepted), then the alerts of the accounts
   found above their limit by their key. It never reads the resolved history.
5. An active alert whose account the read no longer returns: its exact address is read. Zero or not found
   resolves it as `auto`; funds still there resolve it as `not_reported`; a failed read moves nothing and
   fails the evaluation (D13).
6. The same account above its limit again reopens the same alert (`failed_again`).
7. Acknowledge, resolve, accept and snooze work per alert. An acceptance compares that account's own
   difference.
8. Opens and reopens stay all or nothing above `maxAlerts`, 200 by default: the evaluation fails. Resolutions
   have no limit. An evaluation past one Ledger batch is written in several, from one reading, its capture last (D14).

Two choices were made while building it:

- The capture names no account in either mode, the five largest differences included: the file of the run
  will list them (owner, 2026-12-18). The figures already say how many accounts are within, above and
  unreadable.
- `listWithin` is removed from the rule until the file exists: listing the accounts within the limit is out
  of scope. A rule that sets it is refused.

"Not found counts as zero" relies on the Ledger returning no account for an EPHEMERAL account drained to
zero, checked on main `a01d17c4c` (`TestIntegration_AccountDifferences`). A NORMAL account drained to zero
is still returned, at zero, which resolves the alert in the same way.

## The file of a run

Each run writes one gzipped NDJSON file. One row per account:

| Field | Content |
|---|---|
| `account`, `asset`, `balance` | identity and signed balance, in minor units |
| `state` | `above` or `within` |
| `reason` | `over_limit` or `reported_amount_unreadable`, on `above` rows |
| `reported`, `limitApplied` | with basis points only. `limitApplied` is rounded down for display |
| `enteredAt` | the run that first saw the account above its limit, copied from file to file |
| `context` | the `contextKeys` values |

- **Any volume takes the same path.** The control ledger grows by one capture per run, whatever the number of
  accounts.
- **Entries and exits** come from the comparison with the file of the rule's previous run. An account that is no
  longer in the list has *left*. The file does not say that it was settled: a purged account and an untagged
  one look the same.
- **After a change of the rule's query or limit,** the comparison would show entries and exits that did not
  happen. The run does not compare, and says why (proposal).
- **Write order:** the file, then the capture. A stop in between, or a run that loses the race for the rule's
  sequence, leaves a file that no capture names. It expires like the others.
- **Retention: 13 months by default, a deployment setting (D24).** It covers a full year and the time of its
  audit. ADR-005 keeps its own 90 days, so each kind of file has its own path prefix and its own lifecycle
  rule. After the retention, the capture still proves the figures, and the hash still proves a copy that the
  customer kept.

Estimated sizes, for one run per day and about 70 bytes per row before compression. Real rows with context
values are larger:

| Accounts listed each day | One file | 13 months |
|---|---|---|
| 5,000 | 0.13 MB | 0.05 GB |
| 45,000 | 1.2 MB | 0.5 GB |
| 1,000,000 | 26 MB | 10 GB |

### When the storage is down

**The control goes on without the detail** (owner, 2026-12-16). The capture is written, the alert moves and the
event goes out with the figures. The capture says that the detail is missing. If the previous file cannot be
read, `entered`, `left` and `changed` are absent. The next run compares with the last file written. ADR-005
differs: there, a refused write stops the job.

### What an acceptance covers

**Only the accounts listed when the alert is accepted, each with its balance** (D22). A total would hide
differences that cancel out, and a ceiling on the rule would hide a new account.

| At the next run | The alert |
|---|---|
| Same accounts, same balances | stays accepted |
| An accepted account leaves the list, or its difference shrinks on the same side | stays accepted |
| An account that was not listed is above its limit | reopens |
| An accepted account's difference grows, or changes sign | reopens |

- The acceptance records the hash and the figures of its file. Each run compares its list with that file. If
  the file cannot be read, the alert reopens: an extra alert is better than a hidden difference.
- When the last run has no file, the service refuses the acceptance and says why.
- The acceptance ends with its file at the latest, and after 90 days at most on a continuous rule, as today.

If new accounts are above the limit every day, an acceptance never lasts. It is made for old, stable
differences.

### What exists to reuse

No branch of this repository writes to object storage (checked on 2026-12-16).

| Part | State |
|---|---|
| Path layout, gzipped NDJSON, retention, presigned links | Specified in ADR-005 and [transaction-level-results.md](./transaction-level-results.md) |
| Writing and hashing a file | A benchmark, on the local disk: [`tools/bench-txlevel/files.go`](https://github.com/formancehq/reconciliation/blob/49dcbc10/tools/bench-txlevel/files.go), removed since |
| Reading | [`tools/lettering-duckdb`](https://github.com/formancehq/reconciliation/tree/49dcbc10/tools/lettering-duckdb), removed since, and a Results tab on `feat/lettering-results-ui` that reads test data |
| S3 and Azure drivers | In the Ledger only, `internal/infra/backup` (MIT). An internal package: copied, not imported |
| Bucket settings for Reconciliation in the Operator | None (Operator `e5154c7f`) |

### Open points of step 2

Settled: the files go to a destination of their own (D29). With no destination, a rule runs as in step 1 and
writes no file.

Proposals, to settle before step 2 starts:

| Point | Proposal |
|---|---|
| The storage layer is also meant for ADR-005, which is not scheduled | Three calls only (put, get, presign), behind a small interface. No manifest: a run has one file, and the capture plays that part. Keep the ADR-005 path layout. |
| A presigned link gives addresses and balances to anyone who holds it | Short-lived links, given after the API has checked the scope |
| RFC 0022 says that the module has no store of its own | The file is optional: losing it loses no rule, no alert and no decision. The RFC needs a sentence that says so. |
| How the file is read | A download through the API, for one evaluation. Paging inside a file was not studied. |

## Other stores for the list, compared on 2026-12-17

> **The file comes first (D25, owner, 2026-12-17).** Postgres was recommended earlier the same day, then set
> aside after a review by the engineering team. This section keeps the comparison of the results ledger,
> Postgres and the file, for the day a queryable store is needed. The sections above describe the choice.

**One ledger of results per month, shared by every rule:** `reconciliation-results-2026-12`. A run writes one
account per listed account, such as `rule:{rule}:run:{run}:above:batch:b1042:incoming`. Its balance is the
difference, and its context values are metadata. It is a snapshot: nothing in it changes later. The capture in
the control ledger names the ledger and the run. After the retention (13 months, D24), the whole month is
deleted in one command.

One ledger per run would also work, but a daily rule alone would keep about 400 of them in the customer's list
of ledgers. A deleted name can never be used again, so the names carry the month.

### Measured

On rc.6 and main `4e75c4d7e`, one node, with scratch tests that are not committed: 45,000 accounts per run, 30
runs in one monthly ledger. Same results on both, unless stated.

| | Result |
|---|---|
| Write one run | 0.8 s on rc.6, 1.1 s on main |
| List one run, first and last of the month | 0.5 s on rc.6; 0.5 s and 0.8 s on main |
| Delete the month | 15 ms |
| Disk of the current state, freed by the deletion | 43 bytes per row on main, 23 on rc.6 |
| **Disk that stays for life** (log and audit) | **about 29 bytes per row**, 39 with three context values (main, 10 runs) |
| Create and delete 1,500 small ledgers | no slowdown of the other ledgers (main) |
| The last part of the list and the capture, in two ledgers, in one `Apply` | all or nothing |

The sizes are after a compaction. The Ledger's cache also held 59 MB (rc.6) to 125 MB (main) on disk at the end
of the test. It rotates with later writes. Its use of memory was not measured, nor the Raft log, nor three nodes.

**Deleting a ledger does not delete its history.** `DeleteLedger` removes the current state, and "the global log
and audit history [...] retains the ledger's entries" (`docs/ops/disk-space.md`, main `4e75c4d7e`). At one run
per day, on each node:

| Accounts listed each day | Kept for life, per year | Current state, 13 months |
|---|---|---|
| 5,000 | 0.05 GB | 0.1 GB |
| 45,000 | 0.5 GB | 0.8 GB |
| 1,000,000 (above the budget of 50,000 today) | 11 GB | 17 GB |

Add about a third to the history for three short context values.

### Compared with Postgres and the file

Postgres was added on 2026-12-17, after a question from the engineering team, and measured the same day with the
same load: 45,000 accounts per run, 30 runs in one monthly partition. Postgres 17.12, default memory settings,
one connection, one node, same machine. One row per listed account, a primary key on month, run, state and
account, `COPY` in one transaction, pages of 1,000 rows as the Ledger client reads. The program is not committed.

| | Results ledger (main `4e75c4d7e`) | Postgres |
|---|---|---|
| Write one run | 1.1 s, 2.0 to 2.8 s with context | 0.09 s, 0.10 s with context |
| List one run | 0.5 to 0.8 s, up to 1 s with context | 0.02 s, 0.04 s with context |
| The 50 largest differences of a run | not possible without reading the run | 11 to 19 ms, 0.5 ms with an index on the amount |
| Delete the month | 15 ms | 10 ms |
| Disk while the month is kept, history included | 72 bytes per row, about 113 with context | 187 bytes per row, 276 with context, 411 with the index on the amount |
| Disk after the deletion | 29 bytes per row, 39 with context, for life | none |

The context columns of the Ledger come from the test with one ledger per run (10 runs). Postgres also wrote 229
to 496 bytes of WAL per row, recycled later unless an archive keeps it.

At 45,000 accounts per day, Postgres holds 3.3 to 4.9 GB for 13 months, then stops growing. The results ledger
holds about 0.8 to 1.3 GB, plus 0.5 to 0.7 GB per year for life, on each node. It passes Postgres after about 5
years. **Postgres is about 10 to 25 times faster, but a run per day does not need it:** both write and list a run
in a few seconds at most.

| | Results ledger | Postgres | File |
|---|---|---|---|
| What has to be added | nothing outside Reconciliation | a database, migrations and a client in Reconciliation v3. The Operator already creates databases for other modules, and for Reconciliation v2 (main `3d55c304`) | object storage, drivers, Operator settings |
| Commit with the capture | together, for a list of up to about 1,500 accounts. A larger list takes several batches, and the capture commits with the last | two stores: the list first, then the capture | two stores: the file first, then the capture |
| Store down while the Ledger is up | cannot happen | to handle | to handle |
| Paging and filters | by address and metadata. No sort or filter on the balance | any query, sort by amount included | to build |
| Proof that the list did not change | the Ledger's audit chain | a hash in the capture | a hash in the capture |
| Full deletion, addresses and context values included | **no: the log keeps them for life** | yes, by dropping the partition of a month. Backups follow their own retention | yes |
| Backup | with the Ledger's | separate | separate |
| Load | on the customer's Ledger cluster | on the database | outside |
| One row per transaction (ADR-005) | no | not studied | yes |

**Decision: the file first, Postgres only for a confirmed need.** The choice starts from what a person does after
the alert: open the evaluation, get the exact list, investigate, then book a corrective transaction from their
own system. One file per evaluation covers it.

| Need given by the owner | Results ledger | Postgres | File |
|---|---|---|---|
| Delete the data completely | no | yes | yes |
| More volume, or more runs | no: 12 to 17 GB per year for life, on each node, for 45,000 accounts at one run per hour | yes | yes |
| Filter, sort by amount, follow one account across runs | in part | yes | no |

Only the last need justifies Postgres, and PROD-261 does not ask for it.

- **The download starts from the Reconciliation API,** which may answer with a short-lived link. A later move to
  a queryable store then breaks no client (proposal).
- **Reopen D25 when** a customer needs to filter the list in the console, or to follow one account across runs.
  Postgres is then the first candidate: for the lists only, never for rules, alerts, acceptances or captures.
- The file costs a storage driver and Operator settings. ADR-005 needs the same layer.

RFC 0022 (a proposal, read at `65185eb`) rejects Postgres for the control state, for two reasons: the audit
chain, and one more database to provision, back up and migrate. The first is weaker here. A list is derived
data, and a hash in the capture covers it. The second stays. Choosing Postgres means changing that RFC, which
says that the module opens no database connection.

**Risks of the results ledger:**

- **Personal data.** Addresses and context values stay in the log after the deletion. The data ledger already
  keeps the same addresses for life, so this adds a copy, not a new kind of data.
- **Events sinks.** A sink of the customer reads every ledger of the cluster and has no ledger filter. It would
  also send the results, so the customer has to ignore these ledgers.
- **Rights.** Creating and deleting a ledger needs the Ledger's `LedgersWrite` scope, which covers every ledger
  of the cluster. The service already claims `ledger:WriteLedger` by default, to create its control ledger. The
  code must refuse to delete a name outside its own prefix.
- **A rule that runs often.** At one run per hour, the history is 24 times larger. The run writes a new list
  only when it differs from the previous one, and the capture names the list in force.
- **It is not a separate layer.** These ledgers share the disk, the log and the backups of the cluster. Real
  isolation needs a second Ledger cluster for Reconciliation. The service has one Ledger address today.

### What the results ledger would change

- **D12** keeps one alert per rule. The list moves from the file to the results ledger. **D19, D22 and D24** keep
  their meaning. The rule "when the storage is down" has no object any more.
- **D20:** the second step needs no work outside Reconciliation, so it can join the first.
- **`open_items`** can write its late items in the same monthly ledger, with the same code. The life of an item
  stays in the customer's ledger: a second copy that follows each change would have to be kept in step.
- **An action on one account,** which D12 gave up, becomes cheap later: one entity in the control ledger for
  each account a person acts on, and none for the others.
- **ADR-005 keeps its files:** one row per transaction is too much for a log that is never purged.
- **Export:** a file made on demand from the results ledger, for a customer who wants the list elsewhere.

## Proof for a third party: the list is not covered

Checked in Jira on 2026-12-17. Two Ledger tickets plan a read that an external auditor can verify with the
Ledger's public key. Both are in review, with a proof of concept and no pull request named in the tickets.
EN-1873 is proposed for Ledger 3.1.

- [EN-1480](https://formance-team.atlassian.net/browse/EN-1480) reads up to 64 **aggregates**, on any ledgers,
  from one snapshot.
- [EN-1873](https://formance-team.atlassian.net/browse/EN-1873) signs that read: the items, the results and the
  position in the log. A missing source is then visible.

**This template reads a list of accounts, not an aggregate, so neither ticket covers it.** The capture would
prove what Reconciliation recorded, not what the Ledger returned. The same holds for `open_items`.

| To prove | Covered by |
|---|---|
| The balances of a rule that compares totals | EN-1480 and EN-1873, once shipped |
| **The accounts and balances read by this template** | **nothing planned** |
| That the stored list is the one the run produced | its hash in the capture |
| A decision by a person | the signed write of Reconciliation, when signing is on. It attests that the service recorded the decision for that person. The audit API that would serve it is not built (EN-1930) |

**Need for later, not a blocker for `v3.0.0`:** extend the attestation to a list of accounts. The read takes
several pages, so the signature has to cover the filter, the snapshot and the fact that no page is missing. How
to do it was not studied, and the Ledger team was not asked.

A signed read stays valid wherever it is stored, so this need does not change the choice of D25.

## Running the rule when a batch is tagged

The customer books the transfer, then calls `POST /rules/{id}/evaluate`.

**The read sees the booking.** The Ledger's default read is linearizable, and a read that uses an index waits
until the index has caught up. The test below reads right after each of 50 bookings, with no retry, and finds
each one.

**Every call checks the full set.** Checking only the new account would make the others leave the list. A scoped
evaluation is possible later, if the full read becomes slow (D18).

**Two calls at the same time.** Both read the rule's sequence, one commits, and the other reads the sources
again and plans again, up to 5 attempts. After 5 lost attempts the call returns `409`. The caller must then
retry: the run that won may have read before this caller's booking.

**The cost of a call per booking** is one capture, one event and, in step 2, one file. One call per group of
bookings, for example per bank statement, is enough, with a schedule as a safety net for a lost call.

## Periods

The customer chooses the rule's `periodType`, as for every template (D16). The default stays `continuous`. The
smallest period is a day.

| | `continuous` | `daily`, `weekly`, `monthly` |
|---|---|---|
| Alerts | one, as long as at least one account is above its limit | one per period with a difference |
| An account that stays above its limit | in one alert | in the alert of each period |
| An account settled in a later period | leaves the list | the alert of the earlier period stays open until someone closes it: alerts of other periods never move ([workflows.md](./workflows.md#3-alert-lifecycle)) |
| Fits | following what is open now | certifying each day, week or month |

The documentation of the template must state the third row. The schedule is free too, with one run per day as
the suggested value.

## Using it with `open_items`

`open_items` is next, after `account_differences` (owner, 2026-12-17). Once it exists, the two templates answer different questions
about the same accounts.

| Question | Rule | Alert |
|---|---|---|
| Is the difference too large? | `account_differences`, on completed accounts | one, with the number of accounts and the totals |
| Was the bank transfer never booked? | `open_items`, on accounts not completed, 2 business days after the report | one for all late batches |
| Was a difference never written off? | `open_items`, on completed accounts, 3 business days after the transfer | one for all late batches |

```jsonc
// Rule 2: the transfer is missing
{ "items": { "id": "batches", "ledger": "settlement", "query": { "$match": { "address": "batch:*" } }, "asset": "EUR/2" },
  "clock": { "key": "reportedAt", "meaning": "entered", "encoding": "datetime" },
  "calendar": { /* … */ },
  "segments": [ { "id": "awaiting-transfer", "limit": { "businessDays": 2 },
    "query": { "$not": { "$match": { "metadata[status]": "completed" } } } } ] }

// Rule 3: the difference is still open
{ "items": { "id": "batches", "ledger": "settlement", "query": { "$match": { "address": "batch:*" } }, "asset": "EUR/2" },
  "clock": { "key": "transferDate", "meaning": "entered", "encoding": "datetime" },
  "calendar": { /* … */ },
  "segments": [ { "id": "not-written-off", "limit": { "businessDays": 3 },
    "query": { "$match": { "metadata[status]": "completed" } } } ] }
```

- Rules 2 and 3 are two rules because `open_items` has one clock per rule, and these deadlines start
  from two dates. An optional clock per segment would join them. It is a small addition to that
  design, and this is the first case that needs it.
- Rule 3 covers the small differences that rule 1 lets pass. Without it, a customer job that stops
  writing them off goes unnoticed, except in `withinPositive` and `withinNegative`.
- A large difference still open after 3 business days appears in both rules: once in
  a list, once in a count. A difference accepted in rule 1 stays in rule 3 until it is written off, because an
  acceptance does not move funds.

## Late bookings after completion

A booking can reach a batch that was already completed. What happens depends on the account:

| The completed batch | Up to rc.6 | With #2779 |
|---|---|---|
| still has a difference | The balance changes, and the next run checks the new one | same |
| settled to zero, then receives a booking | The old tag is still there, so the account is checked again | The tag is gone. The new account has no tag, so this rule **does not see it** |

The second case also applies to an account at zero when it is tagged: the tag is removed at once. This is
a limit of the template. It checks the balance of the accounts its query selects, and a purged account
selects nothing. Rule 2 of the [combination above](#using-it-with-open_items) catches the case in part:
the new account is not completed and has no `reportedAt`, so `open_items` reports it as an open item with
no entry time (D21).

**An alert on each late booking is not a template.** "A transaction reached a completed batch" is an
event, and a rule checks a state when it runs. The customer's system knows which batches are completed,
so it can give late items their own account, such as `late:{batchKey}`. That account exists only once a
late item arrives, so any balance on it is work to do:

- `account_differences` with the query `address: late:*` and the limits `"min": "0", "max": "0"` lists each
  batch concerned. It is a rule of its own: these accounts have no `completed` tag.
- `balance_bounds` with a minimum and a maximum of 0 checks their total with today's templates. It gives
  one figure for all, and +100 on one batch hides -100 on another.

The key comes after the fixed word, not before. A rule's `address` filter accepts a prefix or an exact
address, so `batch:{batchKey}:late` cannot be selected without also selecting the other accounts of
every batch.

**Keep the lasting "completed" status outside the EPHEMERAL account**: in the customer's system, or on a
NORMAL account. The tag on the batch account is a selector for this rule. It lasts as long as the
difference, and with #2779 no longer.

## What the customer must do

- Tag the account in the same request as the transfer. With two requests, a run between them misses
  the batch until the next run. If the tag comes first, the run opens a false alert on the full
  amount.
- Write `reportedAmount`, when the rule reads it, and the context keys **in the same request as the tag**. With #2779, a value
  written before the first funding is removed at once, and a value written earlier is removed if the
  batch touches zero on the way. `reportedAmount` is an integer in the asset's minor units.
- Write `reportedAt` in the request that books the reported amount, for the `open_items` rule.
- Build two Ledger indexes: the `status` metadata key and the account-asset index. Declare
  `transferDate` and `reportedAt` as `datetime` and index them for the `open_items` rules.
  `reportedAmount` and the context keys need no index, since they are read and never filtered.
- Allow the batch account to go below zero. Otherwise the Ledger refuses a transfer larger than the reported
  amount, and no difference exists to check. Two ways:

  | The transaction debits | Use |
  |---|---|
  | the batch account only | `force: true`, or an overdraft: same result. With plain postings, `force` is the only way |
  | another account too | a Numscript overdraft on the batch account |

  `force` belongs to the transaction, not to an account: it skips the balance check of every source in it. The
  accounts that are only credited are never checked, so a transfer to a regular bank account is safe. An account
  type has no overdraft setting. A Numscript overdraft applies to one source, and the others stay checked:

  ```numscript
  send [EUR/2 12500] (
    source = @batch:b42 allowing unbounded overdraft
    destination = @bank
  )
  ```

  `allowing overdraft up to [EUR/2 500]` adds a ceiling, but then a larger difference is refused and never
  reaches this control.
- Give each bank transfer a unique transaction `reference`. Once the balance check is off, it no longer stops a
  transfer booked twice.

## What was compared

### A separate template, or a `scope` on `balance_bounds` (D11)

| Question | `scope: per_account` on `balance_bounds` | Separate template |
|---|---|---|
| Which accounts are checked | The template declares its universe, so that a floor keeps failing on a set with no funds. Per account, the universe is what the query finds. One field would reverse the meaning of the empty case. | One meaning: an account with no balance is settled. |
| What a run reports | One observed value | A number of accounts, totals, and a list in a file |
| Fields | Basis points of a metadata key and context keys apply to one scope only. | Every field applies. |
| Catalogue | Brings back the `scope` field that ADR-004 removed. | One more template to document. |

### Where the list of accounts lives (D12)

Measured or estimated on 2026-12-16. The scratch tests are not committed. Sizes are for one node.

| Option | For | Why not |
|---|---|---|
| One alert per account | An action on each account. This is what PROD-261 asks for. | 6.5 KB per account, kept for life: about 12 GB per year at 5,000 accounts per day. Each alert that opens sends an event. |
| One EPHEMERAL account per item in the control ledger | The Ledger pages the list. 45,000 items listed in 0.47 s. 0.17 KB per item. | The history stays for life. Entries and exits take several batches (4,000 items at most on rc.6, 2,000 on main). Exposed to EN-3712. |
| The list in transaction metadata | No item account. The replay of 90 days takes 0.39 s. 0.13 KB per item. Up to about 11,000 items in one unit of work. | The history stays for life: 4.9 GB per year at 100,000 accounts per day, 49 GB at 1,000,000. |
| A Ledger query checkpoint per run | The whole state of that moment | It covers every ledger of the cluster, at most 10 exist by default, a restore loses them, and the list has to be computed again. |
| The Ledger's key-value store (formancehq/ledger#2487, a draft, `f8832e6db`) | Values of any shape | No listing and no expiry. Each value stays in the log and in the audit history. |
| Postgres | Real deletion, any query, sort by amount | Not compared on 2026-12-16. See [the comparison](#compared-with-postgres-and-the-file). |
| **A file per run** | Any volume, and it expires | **Chosen on 2026-12-16**, confirmed on 2026-12-17 (D25). It needs object storage. |

**Two Ledger limits found on the way.**

- **EN-3712.** On main `4e75c4d7e`, after about 50,000 EPHEMERAL purges, a page of 200 accounts takes about 4 s
  instead of 10 ms, in every ledger of the cluster, and a batch that creates 1,000 accounts takes about 5 s
  instead of 30 ms. The cause is the two range deletions per purged account: a build without them stays fast
  after 200,000 purges. Only a manual compaction fixes it. rc.6 is not affected. **A data ledger with many
  EPHEMERAL batch accounts meets it, whatever the design here.**
- **4,096 attributes per batch** (`--max-execution-plan-size`, `EXECUTION_PLAN_TOO_LARGE`). Since 2026-12-22 an
  evaluation counts them and is cut into batches that stay under it
  ([workflows.md](./workflows.md#6b-what-one-evaluation-writes)).

## Ledger facts

Checked on Ledger main `5df003428f207297f2b20b4f97ecbf8330587c3a` (2026-12-16).
[open-items.md](./open-items.md#ledger-facts) lists the facts both designs share.

| Fact | Where | Checked how |
|---|---|---|
| A default read is linearizable. | `docs/technical/architecture/data-flows.md`, "Linearizable Read (ReadIndex)" | Read, and 50 reads right after a write |
| A read through an index waits for the index to cover the applied state. An index still being built answers `INDEX_BUILDING`. | `docs/technical/architecture/subsystems/indexer/indexer.md:487-505`, `internal/query/aligned_snapshot.go` (`AlignmentOwed`) | Read, and the same test |
| A transaction and a metadata write commit together in one `Apply`. | `CreateTransactionPayload`, `servicepb.Request` | Test |
| `force` lets a posting drive its source below zero. | `CreateTransactionPayload.force` (field 7) | Test: -2,500 |
| `force` skips the balance check of every source of the transaction. In a Numscript with a fallback source, the first source pays all. | `internal/domain/processing/processor_transaction.go` (`producePostings`), `numscript/vm.go` (`GetBalance`) on main `9a9b2ed25` | Scratch test on 2026-12-17, not committed, on rc.6 and main `4e75c4d7e`: a regular account holding 50 goes to -30 |
| A Numscript overdraft on one source leaves the others checked. | `AccountType` has no overdraft field (`misc/proto/common.proto`) | Same test: the whole transaction is refused when a regular source is short |
| `has asset` matches negative balances. | as in open-items.md | Test |
| Account queries have no balance predicate. | `misc/proto/common.proto` (`QueryFilter`) | Read |

### Integration test

`TestIntegration_AccountDifferencesQuery` in
[internal/ledger/account_differences_it_test.go](../../internal/ledger/account_differences_it_test.go)
reports 10,000 `EUR/2` per batch, then books the transfer and the tag in one request. It reads which
purge behavior the Ledger has from the `exact` batch.

| Batch | Booked | Up to rc.6 and main `5df003428` | With #2779 |
|---|---|---|---|
| `exact` | 10,000 | no match, tag kept | no match, account gone |
| `under` | 7,500 | 2500 | same |
| `over` | 12,500 | -2500 | same |
| `waiting` | no transfer, no tag | no match | same |
| `exact`, NORMAL account | 10,000 | matches, 0 | same |
| `under`, written off, read by exact address | 2,500 | a row with no cell | no row |
| `exact`, late booking | 300 after completion | **matches** through the old tag, 300 | **no match** |
| `split` | 10,000, then 2,500 with the tag | -2500, `reportedAmount` kept | -2500, **`reportedAmount` lost** |

`AggregateVolumes` on the same filter returns 0 for `under` and `over` together, which is why the
rule cannot be an aggregate. Writing off `under` removes it from the next read.

On 2026-12-16 the test passes three times in a row on a native build of Ledger main `5df003428`, on the
`v3.0.0-rc.6` binary, and on a native build of #2779 at `c106548ca`. After the merge, it passes three times
in a row on a native build of main `78fa59de3`, with the results of the #2779 column. It
proves the Ledger read only: the template, written since, has its own live test,
`TestIntegration_AccountDifferences`.

## Decisions for the owner

All taken on 2026-12-16, except D25 to D30 (2026-12-17) and D13, D14 and D17 (2026-12-18). D18 is open.

| # | Question | Decision |
|---|---|---|
| D11 | A separate template, or a `scope` on `balance_bounds` | A separate template, generic, with no customer convention in its spec |
| D12 | One alert per account, or one that lists the accounts | Both, at the choice of the rule (revised 2026-12-17). The first decision was one alert per rule only; a customer then needed an audit trail for each account |
| D13 | How the alert of a drained account resolves, in `account` mode | Its exact address is read: zero or not found resolves it as `auto`, funds still there as `not_reported`, a failed read moves nothing (2026-12-18) |
| D14 | What happens past 200 alerts, in `account` mode | Opens and reopens all or nothing, past a limit the rule sets (`maxAlerts`); resolutions have no limit, and a large evaluation is written in several batches (2026-12-18, revised 2026-12-22) |
| D15 | How fixed bounds and basis points combine | They do not: a rule has one or the other |
| D16 | Periodic rules | Allowed, at the customer's choice |
| D17 | Events when nothing changed | None, for every template and both modes: an unchanged failure records no occurrence and sends no event (2026-12-18). Unchanged means the same gap, or, with one alert for the rule, the same accounts above their limit in number and total: the accounts within it do not count (2026-12-23) |
| D18 | Evaluate one account only after its booking | Open. Proposal: later, if the full read becomes slow |
| D19 | The accounts within the limit | Listed in the file, marked `within`, as an option of the rule. Not built: out of scope until the file (2026-12-18) |
| D20 | Delivery | Two steps: no storage first, then the files. `open_items` is next, after `account_differences` (owner, 2026-12-17) |
| D22 | What an acceptance covers | The listed accounts only, each with its balance |
| D23 | The form of the limit | A minimum and a maximum, zero always accepted |
| D24 | How long the files are kept | 13 months by default, a deployment setting |
| D25 | The list in a file, in Postgres or in a monthly results ledger | The file first, one per evaluation, downloaded through the API (2026-12-17). Postgres only if filtering or following an account across runs is a confirmed need ([why](#compared-with-postgres-and-the-file)) |
| D26 | What the alert and its event say about the accounts | In `rule` mode, figures only, no account named (2026-12-17). The list is in the file of the evaluation. It replaces the list of about 20 accounts of the first design |
| D27 | A more generic limit | Not now (2026-12-17). Fixed bounds and basis points only. An expected amount per account can be added later ([why](#why-only-two-forms-of-limit)) |
| D28 | Where the reported amount comes from, with basis points | A metadata key, or the total credited to the account, at the customer's choice (2026-12-17, [details](#the-reported-amount-metadata-or-the-total-credited)) |
| D29 | Where the files are stored | A destination dedicated to Reconciliation, with its own credentials (2026-12-17). It is optional: with none, a run writes no file. Reconciliation gets no access to the backups of the ledger, and its retention is set apart from theirs. ADR-005 (decision 33) takes the backup destination by default; that default can be added later |
| D30 | The name of the option and its default | `alertPer`, `rule` or `account`; `rule` by default (2026-12-17) |

Questions for the customer, through product:

- Is one alert per rule enough, with the number of accounts and the totals but no account named? Do they need to acknowledge
  or accept one account alone?
- Is it enough to download the list of one evaluation, or do they need to filter it in the console and follow one
  account across runs? The second answer reopens D25.
- Do they need to know each day which accounts entered and left? If so, step 1 is not enough.
- Fixed bounds, basis points, or one rule of each? Is a limit of a few cents acceptable on small amounts?
- Is the reported amount the only credit on the batch account, or is it also in its metadata, as an integer in
  minor units?
- How many batches are completed per day, and how long do small differences stay open?
- Are the accounts EPHEMERAL, and may they go below zero?
- Can a booking reach a batch after it is completed, and can it go to a separate account?

## Not in this design

- Booking anything: write-offs stay with the customer.
- An alert on a transaction that reaches a completed batch. See
  [Late bookings](#late-bookings-after-completion) for the pattern that replaces it.
- Comparing the accounts of two ledgers one by one. That needs an alignment key (ADR-004).
- A limit that excludes zero, such as a minimum float for each wallet. An account at zero can disappear from
  the read, so that control needs a declared list of accounts. `balance_bounds` covers it today, with one rule
  per account.
