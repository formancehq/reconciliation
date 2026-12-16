# Design: `account_differences`, one tolerance checked on each account alone

> Status: ⏳ design, not built. Proposed on 2026-12-16 against spike `d8ce1348` and Ledger main
> `5df003428`. It answers PROD-261 (per-account balance bounds). It shares its account read with
> [open-items.md](./open-items.md), and its decisions continue that document's numbering:
> [D11 to D20](#decisions-for-the-owner).

## The control in one sentence

A book keeps one EPHEMERAL account per card-network settlement batch, with many batches per day.
When the bank transfer of a batch is booked, the same request tags the account `completed`. What
remains on the account is the difference between what the network reported and what the bank paid.

The control says: **every completed account is at zero, within a tolerance, each one checked
alone**. A batch at +2,500 and a batch at -2,500 are two alerts. Their sum, zero, proves nothing.

A difference within the tolerance is the normal case and opens no alert. The customer's own system
books it to a differences account. Reconciliation never writes to the monitored ledger.

## Recommendation

1. Build a **separate template**, `account_differences` (working name), and no `scope` on
   `balance_bounds`.
2. Share one account-reading layer with `open_items` (D5 and D6).
3. Open one alert per account above the tolerance. Record the accounts within it as counts and
   totals in the capture, not one by one.
4. Change the planner in three places before shipping: how a drained account resolves, how a large
   number of resolutions drains, and how the alerts of a period are loaded. Per-account alerts turn
   all three from edge cases into normal operation.

### Why not `scope: per_account` on `balance_bounds`

| Question | `scope` on `balance_bounds` | Separate template |
|---|---|---|
| Which accounts are checked | The template declares its universe, so that a floor keeps failing on a set with no funds. Per account, the universe is what the query finds. One field would reverse the meaning of the empty case. | One meaning: an account with no balance is settled. |
| What a bound can say | A minimum of 10,000 passes in silence on a purged account, because the read no longer returns it. The service would have to refuse every bound that excludes zero. | The target is zero. The spec cannot express the trap. |
| The gap an acceptance compares | `excursion`, the part beyond the bound. A 2,600 difference with a 2,500 tolerance reports 100. | `residual`, the whole difference: 2,600, the amount a person has to explain. |
| Fields | Basis points of a metadata key and context keys apply to one scope only. | Every field applies. |
| Fixed at creation | `PATCH /rules/{id}` can change both `templateKind` and `templateSpec` today. No field is immutable, so a fixed `scope` needs new service code. | Same limit as any template: a change of kind resolves the old alerts as not reported. |
| Catalogue | Brings back the `scope` field that ADR-004 removed. | One more template to document. |

A mode of `open_items` is not better. Both templates read the same accounts, but they disagree on
what one problem is. When a feed breaks, 400 late items are one problem, so `open_items` opens one
alert per segment. Two differences on two batches are two investigations, with two counterparties
and two amounts, so this template opens one alert per account.

### What changed since `per_account` was parked

v2.5.1 parked the per-account mode (`perAccountParkedMsg`, `internal/templates/source.go`) because a
broad query stored one evidence object per account and asset, passing ones included. ADR-004 then
dropped per-account fan-out from the catalogue, since no shipped rule asked for it. Today:

- A passing account needs no stored evidence. The capture has a size limit (12 KiB), and a capture
  over the limit keeps a digest.
- The planner limits the alert writes of one run (`alert.cap`). It did not exist then.
- `has asset` limits the read to accounts that still hold funds (Ledger `30a8654e9`, rc.6). v2.5.1
  would have read every batch ever settled.
- A customer asks for it, with a case per account and not a sum.

The other reason ADR-004 gives still holds: comparing two ledgers account by account needs an
alignment key and rules for missing rows. This template compares an account with itself, so it needs
neither. Accepting this design means amending ADR-004 for this template only (D12).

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
  "tolerance": {
    "absolute": "500",                                   // minor units
    "relative": { "bps": 10, "of": "reportedAmount" }    // integer metadata key, minor units
  },
  "contextKeys": ["batchKey", "network", "transferDate"],
  "maxAccountsScanned": 20000
}
```

| Field | Rule |
|---|---|
| `accounts` | A `V2NamedSource` of kind `ledger` with one named asset. One rule per asset in the first version: a tolerance in minor units means nothing across currencies. |
| `tolerance` | At least one of `absolute` and `relative`. An exact check is `"absolute": "0"`, written out. |
| `tolerance.relative` | `bps` is an integer from 0 to 10,000. `of` names a metadata key on the same account. |
| `contextKeys` | 0 to 8 metadata keys, copied to the alert's evidence. A value is cut at 128 bytes and marked as cut. A missing key is shown as missing and never changes the verdict. The values are copied to the control ledger, so they must not hold secrets or personal data. |
| `maxAccountsScanned` | Lowers the engine's budget of 50,000. It cannot raise it. |

The rule's query says when an account is ready to be checked. The template does not know the word
`completed`.

## Evaluation

1. Build the filter `accounts.query AND has asset EUR/2`. The template always adds `has asset`,
   through the translation path and not the public query dialect (D5, D6).
2. List the matched accounts with their volumes and metadata, within the budget. Over the budget,
   the run fails. It never truncates.
3. Compare each balance, summed across colors, with the tolerance, in Go.
4. Give the planner one outcome per account. A failing outcome carries evidence. A passing one
   carries its fingerprint only.

The fingerprint is `asset:EUR/2|account:batch:b1042:incoming`, the order v2.5.1 used.

### The Ledger cannot list the offenders

The Ledger has no balance predicate on account queries (EN-1972). The rule therefore reads every
completed account that still holds funds, then compares. Two consequences:

- The read grows with the accounts not yet written off, within the tolerance or not. A customer who
  books small differences quickly keeps it small. One who never books them reaches the budget, and
  `evaluation.failed` opens.
- An alert cannot carry a Ledger filter that lists only the accounts above the threshold, as
  `open_items` does for late items. The filter in the capture lists every completed account that is
  still open.

### NORMAL accounts

A NORMAL account settled to zero keeps its cell and matches `has asset` forever (tested below). The
verdict stays right, because zero passes. The read grows with every batch ever completed. Such a
book needs one of these:

1. EPHEMERAL accounts, a chart change on the customer's side (preferred);
2. a different tag once the account is closed, such as `status: closed`;
3. a start date in the query, which hides older differences and so is the last choice.

### The tolerance

The comparison is exact, with no division and no rounding:

```text
within = |balance| <= absolute
      or |balance| * 10000 <= |reported| * bps
```

The limits are inclusive. The account passes when either part accepts it, so the effective tolerance
is the greater of the two. This is what "10 bps, but never bother me below 5 euros" means. A cap
("10 bps, and never more than 500 euros") is the opposite combination. It is not in the first
version (D15).

| Case | Result |
|---|---|
| `reported` is zero | The relative part accepts nothing but zero. The absolute part still applies. |
| `reported` is negative | Its absolute value is used, so either sign convention works. |
| `reported` is missing or not an integer | If the absolute part accepts the balance, the verdict does not depend on the key and the account passes. Otherwise the account fails with `reason: reported_amount_unreadable`. Both cases are counted in `accountsUnreadable`. |
| `reported` is in major units (`1234.50`) | Not an integer, so the row above applies. An integer in major units cannot be detected. It makes the tolerance 100 times too small for `EUR/2`, so it causes false alerts and never a silent pass. |

An unreadable amount fails its own account and not the whole run. One badly tagged batch must not
hide the differences of the others, and the alert names the account to fix. This is how invariant 2
of AGENTS.md applies here: the value is never read as zero, and the failure is visible.

### What the alert carries

| Key | Content |
|---|---|
| `account`, `asset`, `ledger` | identity |
| `balance` | signed: positive when the bank paid less than reported, in a book like the one above |
| `residual` | the absolute difference, which acceptances compare |
| `reported`, `toleranceAbsolute`, `toleranceBps`, `toleranceApplied` | what the verdict used. `toleranceApplied` is rounded down for display only |
| `reason` | `over_tolerance` or `reported_amount_unreadable` |
| `context` | the `contextKeys` values: batch key, network, transfer date |

This evidence stays under 1 KiB with normal values. An alert event carries the whole alert,
evidence included, so the batch key, the network and the date reach the customer's webhook with no
second call.

## The alert of one account over time

| What happens to the account | Wanted result | Today |
|---|---|---|
| Written off to zero, EPHEMERAL | `auto`: the problem is fixed | `not_reported` |
| Written off to zero, NORMAL | `auto` | `auto`: the account is still read, and passes |
| Comes back within the tolerance | `auto` | `auto`, if passing outcomes reach the planner |
| `completed` tag removed, funds still there | `not_reported`: the rule stopped looking | `not_reported` |
| Rule's query edited, funds still there | `not_reported` | `not_reported` |
| Difference appears again on the same account | The same alert reopens, `failed_again` | same |
| Difference accepted by a person | Stays accepted within the window, and resolves when the account is drained | same, with the kind issue of the first row |

The first row is the normal end of every alert, and today it gets the wrong kind. `not_reported`
means "this left the result", and an auditor cannot tell a written-off difference from a removed
tag.

**Proposal (D13).** After the read, take the active alerts whose account was not returned and read
those exact addresses. The number of reads is limited by the number of active alerts. No cell, or a
zero balance, becomes a passing outcome with a balance of 0, and the alert resolves as `auto`. Funds
still there become `not_reported`. This second read is later than the first, so a difference that
was written off in between also resolves correctly.

## The alert cap and a large backlog

One run writes at most 200 alert changes, or 712 KiB of metadata, whichever comes first. Over either
limit, no data alert moves and `alert.cap` opens. Opens and resolutions count the same.

The planner's byte limit was measured on 2026-12-16 with a scratch test on `alertlife.Plan`, with
fingerprints of about 70 characters. The test is not committed.

| Evidence per alert | Opens that fit, no labels | Opens that fit, 1 KB of rule labels |
|---|---|---|
| 600 B | 280 | 201 |
| 1 KiB | 238 | 178 |
| 2 KiB | 171 | 138 |
| 4 KB | 113 | 97 |

Small evidence is therefore a requirement here. Under 1 KiB, the count of 200 is the limit that
applies unless the rule has large labels.

**More than 200 new differences in one run.** This is a systemic failure: a wrong tag, a wrong
tolerance, a missing file. One `alert.cap` is better than 200 alerts, and the capture shows the real
counts. It recovers when the count drops below the limit. At onboarding, an old backlog can be
legitimate. The customer then writes it off first, or adds a start date to the query, or uses one
rule per network.

**More than 200 differences resolved in one run.** This case does not recover today. A scratch test
with a cap of 3 and 5 open alerts ran four times with every account clean: each run was capped and
no alert resolved. The plan stays the same size on every run. A manual resolution runs the same plan,
so it is refused too (`503`). A customer who books a month of write-offs in one batch would block the
rule for good. Today's templates have few fingerprints and do not reach this state. This one can.

**Proposal (D14).** Opens and reopens stay all or nothing. Resolutions fill what is left of the
limit, and the next runs resolve the rest. The capture records `resolutionsDeferred`. This does not
break the "all or nothing" rule of [workflows.md](./workflows.md#6b-the-alert-cap--withholding-a-runaway-plan).
That rule exists because a truncated result makes unreported alerts look resolved. Here the planner
still knows every outcome, and it only delays correct resolutions.

## The capture

The capture counts outcomes, so `outcomes` and `failing` are correct as long as passing accounts
reach the planner, even with no evidence. The evidence list is not enough to explain a run: past
12 KiB, `TruncateEvidence` reduces a list to its digest and its size. 60 accounts already reach that
point in the scratch test.

The template therefore returns a **scan summary** of fixed size, stored as its own field on the
capture. A field next to the evidence survived the truncation in the same test.

| Key | Content |
|---|---|
| `ledgerFilter` | the filter that was read |
| `tolerance` | the tolerance in force |
| `accountsRead`, `accountsZero`, `accountsWithin`, `accountsOver`, `accountsUnreadable` | every account read is in exactly one of zero, within and over. `accountsUnreadable` is a subset |
| `withinPositive`, `withinNegative`, `overPositive`, `overNegative` | totals by sign, never netted |
| `largest` | the 5 largest differences: account and balance |

It takes about 2 KiB. `accountsWithin` with its totals is the proof that the small differences were
seen and tolerated, and it is the figure to compare with what the customer's own system booked.

Two responses have no size limit today and must get one: `POST /rules/{id}/evaluate` and
`POST /rules/preview` return every outcome. For this template they return the scan summary and at
most 50 failing accounts.

## Running the rule when a batch is tagged

The customer books the transfer, then calls `POST /rules/{id}/evaluate`.

**The read sees the booking.** The Ledger's default read is linearizable, and a read that uses an
index waits until the index has caught up. The test below reads right after each of 50 bookings,
with no retry, and finds each one.

**Every call checks the full set.** Checking only the new account would report nothing for the
others, and the planner would resolve their alerts as `not_reported`. A scoped evaluation is possible
later. It must tell the planner which alerts are in scope, mark the capture as partial, and leave the
rule's last verdict alone. The gain is small while the read is a few pages (D18).

**Two calls at the same time.** Both read the rule's sequence, one commits, and the other reads the
sources again and plans again, up to 5 attempts. No alert opens twice. After 5 lost attempts the call
returns `409`. The caller must then retry: the run that won may have read before this caller's
booking.

**The cost of a call per booking.** Each failing run writes one occurrence per open alert and emits
one `UPDATED_ALERT` event for it. With 300 bookings per day and 20 open differences, this is 6,000
occurrences and 6,000 events per day about facts that did not change. The first version should ask
for one call per group of bookings, for example per bank statement, plus a schedule as a safety net
for a lost call. If a customer needs a call per booking, the planner can skip the occurrence when the
amount did not change (D17).

**Every run loads every alert of the period.** The planner lists the rule's alerts of the period,
resolved ones included. A continuous rule has one period, so the list only grows: 20 differences per
day are 7,300 alerts after a year, read on each run. The fix is to load active alerts by status, then
the failing fingerprints by their key. Both reads follow what is open now. This is required work, not
a decision.

## Periods

`periodType: continuous` is the only type that fits. An open difference is a live fact, not a fact
about a month. With a periodic rule, a difference still open at the end of the period opens a second
alert in the new one, and the first stays open: alerts of other periods never move
([workflows.md](./workflows.md#3-alert-lifecycle)). The count of open alerts would then be higher than
the count of open differences. The service should refuse a periodic rule of this template at creation
(D16). A rule that runs once a day uses `continuous` with a daily schedule.

## Showing the accounts within the tolerance

The customer's system has to find the small differences in order to book them. Two thresholds, one in
each system, can drift apart.

| Option | For | Against |
|---|---|---|
| A. Counts and totals in the capture | Fixed size. Enough to notice a drift. | Does not name the accounts. |
| B. The full list in the capture | Durable. | 12 KiB holds about 100 accounts. The rest is lost to truncation. |
| C. The list in the evaluate response | No storage. | Lost with the response, and an idempotent replay cannot return it. Useless for scheduled runs. |
| D. A live read, `GET /rules/{id}/accounts?result=within`, paged | Same code as the verdict, so the threshold lives in one place. | Reconciliation serves data-ledger accounts again, which the removal of `/ledgers*` on 2026-12-04 ended. The answer is live and can differ from the run. |
| E. A result file per run | Complete and durable. | Needs the ADR-005 result store (EN-2324). |

**Recommendation (D19): A now, D if the customer asks.** The rule holds the threshold. The customer's
system reads it with `GET /rules/{id}`, lists the completed accounts on the Ledger and applies the
formula above, which this page documents for that use. A difference between its count and
`accountsWithin` shows a drift.

The customer's write-off and the evaluation can run in any order. If the write-off comes first, the
account is purged and never read. If it comes second, the account passed.

**A result file per run stays out of the first version.** It would prove, account by account, what
each run saw, with a digest in the signed capture. The alerts already prove each failing account, the
capture proves the counts, and the Ledger keeps every posting. A request for a per-account proof of
the passing accounts would be the reason to add it.

## Using it with `open_items`

The two templates answer different questions about the same accounts.

| Question | Rule | Alert |
|---|---|---|
| Is the difference too large? | `account_differences`, on completed accounts | one per account |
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
- Rule 3 covers the small differences that rule 1 tolerates. Without it, a customer job that stops
  writing them off goes unnoticed, except in `accountsWithin`.
- A large difference still open after 3 business days appears in both rules: once as a case, once in
  a count. A difference accepted in rule 1 stays in rule 3 until it is written off, because an
  acceptance does not move funds.

## What the customer must do

- Tag the account in the same request as the transfer. With two requests, a run between them misses
  the batch until the next run. If the tag comes first, the run opens a false alert on the full
  amount.
- Write `reportedAmount` as an integer in the asset's minor units, before or with the tag.
- Build two Ledger indexes: the `status` metadata key and the account-asset index. Declare
  `transferDate` and `reportedAt` as `datetime` and index them for the `open_items` rules.
  `reportedAmount` and the context keys need no index, since they are read and never filtered.
- Allow the account to go below zero, or book the transfer with `force`. Otherwise the Ledger refuses
  a transfer larger than the reported amount, and no difference exists to check.

## Ledger facts

Checked on Ledger main `5df003428f207297f2b20b4f97ecbf8330587c3a` (2026-12-16).
[open-items.md](./open-items.md#ledger-facts) lists the facts both designs share.

| Fact | Where | Checked how |
|---|---|---|
| A default read is linearizable. | `docs/technical/architecture/data-flows.md`, "Linearizable Read (ReadIndex)" | Read, and 50 reads right after a write |
| A read through an index waits for the index to cover the applied state. An index still being built answers `INDEX_BUILDING`. | `docs/technical/architecture/subsystems/indexer/indexer.md:487-505`, `internal/query/aligned_snapshot.go` (`AlignmentOwed`) | Read, and the same test |
| A transaction and a metadata write commit together in one `Apply`. | `CreateTransactionPayload`, `servicepb.Request` | Test |
| `force` lets a posting drive its source below zero. | `CreateTransactionPayload.force` (field 7) | Test: -2,500 |
| `has asset` matches negative balances. | as in open-items.md | Test |
| Account queries have no balance predicate. | `misc/proto/common.proto` (`QueryFilter`) | Read |

### Integration test

`TestIntegration_AccountDifferencesQuery` in
[internal/ledger/account_differences_it_test.go](../../internal/ledger/account_differences_it_test.go)
reports 10,000 `EUR/2` per batch, then books the transfer and the tag in one request.

| Batch | Transfer | Matches | Balance |
|---|---|---|---|
| `exact` | 10,000 | no: purged, tag kept | |
| `under` | 7,500 | yes | 2500 |
| `over` | 12,500 | yes | -2500 |
| `waiting` | none, no tag | no | |
| `exact`, NORMAL account | 10,000 | yes, zero cell kept | 0 |

`AggregateVolumes` on the same filter returns 0 for `under` and `over` together, which is why the
rule cannot be an aggregate. Writing off `under` removes it from the next read.

The test passes three times in a row on a native build of Ledger main `5df003428` and on the
`v3.0.0-rc.6` binary, on 2026-12-16. It proves the Ledger read only. No template code exists.

## Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| D11 | A separate template, or `scope: per_account` on `balance_bounds`. | Separate, `account_differences`, sharing the account read with `open_items`. |
| D12 | Amend ADR-004: alerts whose fingerprints come from the data, for this template only. | Yes. Every other template keeps declared fingerprints. |
| D13 | A drained EPHEMERAL account resolves as `auto` or `not_reported`. | `auto`, after a second read of the exact addresses of the alerts that were not returned. |
| D14 | Past the alert cap: keep all or nothing, or let resolutions drain over several runs. | Resolutions drain. Opens stay all or nothing. Without this, more than 200 resolutions block the rule for good. |
| D15 | Absolute and relative tolerance together: the greater or the smaller. And an unreadable reported amount: fail the account or the run. | The greater. Fail the account. |
| D16 | Refuse periodic rules for this template, or allow and document them. | Refuse at creation. |
| D17 | Repeat occurrences when the amount did not change: keep them, or skip them. | Keep them in the first version, with one call per group of bookings. Skip them if a customer needs a call per booking. |
| D18 | Evaluate one account only after its booking. | Later, if the full read becomes slow. |
| D19 | How to show the accounts within the tolerance (options A to E). | A in the first version, D on request. No result file per run. |
| D20 | When it ships, and in which order with `open_items` (D9). | The shared read layer first, then this template, then `open_items`: this one needs no calendar. The planner changes (D13, D14) come before it. |

Questions for the customer, through product:

- Is `reportedAmount` on the account, as an integer in minor units?
- Does the relative tolerance need a maximum, or a minimum?
- How many batches are completed per day, and how long do small differences stay open?
- Are the accounts EPHEMERAL, and may they go below zero?

## Not in this design

- Booking anything: write-offs stay with the customer.
- Comparing the accounts of two ledgers one by one. That needs an alignment key (ADR-004).
- Bounds other than zero per account, such as a minimum float for each wallet. An account at zero can
  disappear from the read, so that control needs a declared list of accounts. `balance_bounds` covers
  it today, with one rule per account.
