# Design: `account_differences`, one tolerance checked on each account alone

> Status: ⏳ design, not built. Proposed on 2026-12-16 against spike `d8ce1348` and Ledger main
> `5df003428`. It answers PROD-261 (per-account balance bounds). It shares its account read with
> [open-items.md](./open-items.md), and its decisions continue that document's numbering:
> [D11 to D20](#decisions-for-the-owner).
> Updated on 2026-12-16 for formancehq/ledger#2779 (EN-2036), read at `c106548ca` and merged into main as `6ac1a6178` the same day
> (after `v3.0.0-rc.6`). It makes the
> Ledger remove an EPHEMERAL account's metadata when the account reaches zero
> ([the two behaviors](./open-items.md#two-purge-behaviors)).

> **D12 decided by the owner on 2026-12-16: one alert per rule, and the accounts in a file outside the
> control ledger** ([The list in a file](#the-list-in-a-file)). The sections that describe one alert per
> account (Recommendation items 3 and 4, The alert of one account over time, The alert cap) predate this
> decision and must be rewritten.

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
  would have read every batch ever settled. Up to rc.6 this condition is what drops a settled batch,
  because its `completed` tag is kept. With #2779 the tag goes with the account, and the condition
  still drops accounts that hold another asset only. The template keeps it in both cases.
- A customer asks for it, with a case per account and not a sum.

The other reason ADR-004 gives still holds: comparing two ledgers account by account needs an
alignment key and rules for missing rows. This template compares an account with itself, so it needs
neither. Accepting this design means amending ADR-004 for this template only (D12).

## The limit on each account

**Decided by the owner on 2026-12-16 (D23): a minimum and a maximum per account, each optional, at least one
of the two.** They are inclusive, in minor units, with the vocabulary of `balance_bounds`. A tolerance of 5
euros around zero is `min: "-500"`, `max: "500"`. An account that must never be negative is `min: "0"`.

- **Zero must always be accepted:** `min <= 0 <= max`. An EPHEMERAL account at zero is not in the read, so a
  rule that requires at least 100 euros on each account would pass on an emptied one. The service refuses
  such bounds.
- **Listing the accounts within the bounds becomes an option of the rule** (follows from D19 and D23). With
  `min: "0"` alone, every positive account is within, and the file would list them all.

**Decided by the owner on 2026-12-16 (D15): a rule has fixed bounds or a limit in basis points, never both.**
The limit in basis points is relative to an amount that the customer writes on the account. The service
refuses a rule with both, or with neither.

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
  "contextKeys": ["batchKey", "network", "transferDate"],
  "maxAccountsScanned": 20000
}
```

| Field | Rule |
|---|---|
| `accounts` | A `V2NamedSource` of kind `ledger` with one named asset. One rule per asset in the first version: a tolerance in minor units means nothing across currencies. |
| `limit` | Either `min` and `max` (at least one of the two, `min <= 0 <= max`), or `bps` and `of`. An exact check is `"min": "0", "max": "0"`, written out. |
| `limit.bps` | An integer from 0 to 10,000, applied on both sides of zero. `of` names a metadata key on the same account. |
| `contextKeys` | 0 to 8 metadata keys, copied to the alert's evidence. A value is cut at 128 bytes and marked as cut. A missing key is shown as missing and never changes the verdict. The values are copied to the control ledger, so they must not hold secrets or personal data. |
| `maxAccountsScanned` | Lowers the engine's budget of 50,000. It cannot raise it. |

The rule's query says when an account is ready to be checked. The template does not know the word
`completed`: that tag is one customer's convention, and it stays in the query (owner, 2026-12-16).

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

The comparison is exact, with no division and no rounding. The rule uses one of the two forms (D15):

```text
fixed bounds:  within = min <= balance <= max
basis points:  within = |balance| * 10000 <= |reported| * bps
```

The limits are inclusive. The two forms are never combined. A customer who needs both splits the accounts
between two rules, with a tag in each query. With basis points, a small amount has a small limit: 10 basis
points of 10 euros is one cent. The documentation of the template must say so.

With basis points:

| Case | Result |
|---|---|
| `reported` is zero | Only a balance of zero is within. |
| `reported` is negative | Its absolute value is used, so either sign convention works. |
| `reported` is missing or not an integer | A balance of zero is within. Any other balance is above, with `reason: reported_amount_unreadable`. Counted in `accountsUnreadable`. |
| `reported` is in major units (`1234.50`) | Not an integer, so the row above applies. An integer in major units cannot be detected. It makes the limit 100 times too small for `EUR/2`, so it causes false alerts and never a silent pass. |

With #2779, a missing amount has a new cause. A batch paid by two transfers can touch zero after the
first one, and lose `reportedAmount` there (`split` in the test). Writing the key in the completing
request avoids it (see [What the customer must do](#what-the-customer-must-do)).

An unreadable amount fails its own account and not the whole run. One badly tagged batch must not
hide the differences of the others, and the alert names the account to fix. This is how invariant 2
of AGENTS.md applies here: the value is never read as zero, and the failure is visible.

### What the alert carries

| Key | Content |
|---|---|
| `account`, `asset`, `ledger` | identity |
| `balance` | signed: positive when the bank paid less than reported, in a book like the one above |
| `residual` | the absolute difference, which acceptances compare |
| `min`, `max`, or `reported`, `bps`, `limitApplied` | what the verdict used. `limitApplied` is rounded down for display only |
| `reason` | `over_tolerance` or `reported_amount_unreadable` |
| `context` | the `contextKeys` values: batch key, network, transfer date |

This evidence stays under 1 KiB with normal values. An alert event carries the whole alert,
evidence included, so the batch key, the network and the date reach the customer's webhook with no
second call. With #2779 the alert is also where these values stay after the write-off: the account no
longer has them.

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

**Proposal (D13).** After the read, take the active alerts whose account was not returned, and list
those exact addresses with one query (`address == A or address == B …`), without the rule's own filter.
The number of addresses is limited by the number of active alerts. An `or` of 5,000 exact addresses
answered in about 30 ms on an almost empty local ledger.

It must be a list query and not `GetAccount`. With #2779, `GetAccount` answers `NotFound` for a drained
account, and a missing ledger can answer `NotFound` too. A list returns no row for a drained account
and an error for a missing ledger, so a broken read never looks like a settled account.

| Second read | Meaning | Resolution |
|---|---|---|
| No row (#2779), or a row with no cell (up to rc.6) | Drained | `auto`, balance 0 |
| A row with a zero balance | Drained, NORMAL | `auto`, balance 0 |
| A row with funds | The tag is gone, the query changed, or the account was drained and funded again | `not_reported`, with the balance found |

**An account funded again between the two reads.** It was absent from the first read because it had
been drained, so closing the alert is right. Only the kind is imprecise: `not_reported` instead of
`auto`. If the new funds carry the tag, the next run reads them and reopens the same alert if they are
over the tolerance. If they carry no tag, the account is not selected any more
(see [Late bookings](#late-bookings-after-completion)). From #2529 on, the account's `insertion_date`
can tell the two lives apart. That is a later refinement: rc.6 does not return it.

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

## Storage

No account of the control ledger becomes EPHEMERAL for this template: the alert could not reopen after a
purge (see [ledger-v3-storage.md](./ledger-v3-storage.md#no-ephemeral-account)). Measured there, an alert
costs about 6.5 KB to open and resolve, and each repeat occurrence about 2 KB. An alert that stays open
for one day under an hourly rule therefore costs about 50 KB. The lever on storage is the number of
occurrences (D17).

## One alert per account, or one alert that lists them

Open question (D12), raised by the owner on 2026-12-16 for books with thousands of accounts above the
tolerance per day. The sections above describe one alert per account. The alternative is one alert per
rule, with one light item per account: its address, the balance at entry, the context values and the
date. An item is not an alert. It has no version, no status and no occurrence.

| | One alert per account | One alert, light items |
|---|---|---|
| Disk per account, entry and exit | about 6.5 KB | about 0.2 KB |
| 5,000 accounts per day, one node, one year | about 12 GB | about 0.4 GB |
| Accounts kept in the control ledger | all of them, for life | the items still open |
| Accounts that can enter in one batch | 200 | 4,000 on rc.6, 2,000 on main `78fa59de3` (tested, no metadata) |
| Fingerprints | from the data: ADR-004 is amended | declared: ADR-004 stands |

The light item was measured on 2026-12-16 on a native build of Ledger main `78fa59de3`, with a scratch
test that is not committed. 5,000 EPHEMERAL accounts, each with one unit and 0.1 KB of metadata, entered
and left in batches of 1,000. They leave no current state behind. Up to rc.6 their metadata would stay.

An item with no metadata is better: it leaves nothing behind on rc.6 either (5,000 accounts, same test,
rc.6 and main `78fa59de3`). Its address encodes the monitored account in a reversible way, and the
transaction that opens it carries the balance at entry and the context values. The disk cost is the
same, about 0.2 KB. The purge of #2779 is then not a condition for this design.

The same list as transaction metadata took two batches, one in and one out, and about 0.1 KB per account.

**The Ledger limits the keys of one batch.** It refuses a batch that touches more than 4,096 attributes
(`--max-execution-plan-size`, `EXECUTION_PLAN_TOO_LARGE`). A light item with no metadata takes one on rc.6
and two on main. The planner's two caps
do not know this limit. With 200 alerts open, an evaluation that opens 200 more is refused on rc.6 and on
main `78fa59de3`; on main, 150 open and 200 new is already too much. The run then records an error and
`evaluation.failed` opens, so nothing is silent. The templates of today have too few fingerprints to
reach it. One alert per account would.

### Light items at volume

The item account needs no metadata. Its address gives the day of entry and the monitored account, such as
`item:rule:{rule}:day:{day}:acct:{encoded account}`. The Ledger lists by address, so the oldest items come
first. The current balance is read live. The balance at entry and the context values are in the
transaction that adds the item.

Measured on 2026-12-16 with a scratch test that is not committed: a stock of 45,000 items, then 30 days
with 5,000 entries and 5,000 exits each, in batches of 1,000.

| | rc.6 | main before #2779 (`2944e54aa`) | main `78fa59de3` |
|---|---|---|---|
| List the 45,000 items, first and last day | 0.46 s, 0.47 s | 0.47 s, 0.49 s | 0.47 s, then **about 17 s per page of 200** |
| One day of entries, then of exits | about 0.1 s each | about 0.15 s each | about 0.15 s each |
| Empty the whole list | 0.7 s | 0.9 s | not reached |
| Disk per item, entry and exit | 0.17 KB, no state left | not measured | not measured |

**The slow read is a Ledger defect, filed as EN-3712.** It is confirmed on Ledger main `4e75c4d7e` and on
the open formancehq/ledger#2808 (`4caeff428`), which changes when metadata on an unfunded EPHEMERAL account
is refused, not the purge cost. After about 50,000 purges:

- a page of 200 accounts takes about 4 s instead of about 10 ms, and so does a page of **another ledger**
  that has no EPHEMERAL account;
- a batch that creates 1,000 accounts takes about 5 s instead of about 30 ms;
- time and more writes do not fix it, a manual compaction does.

The cause is the two range deletions per purged account (`internal/infra/state/account_purge_range.go`): a
scratch build of the same commit without them stays fast after 200,000 purges. A data ledger that purges
many accounts is affected too, whatever design Reconciliation chooses.

**Emptying a list.** An exit takes the unit back with no overdraft, so a second exit of the same item is
refused. A second entry is not: the balance becomes 2. Each batch must therefore claim the rule's
sequence, as a capture does. A large entry or exit takes several batches, and they are not atomic together.
After a stop in the middle, the next run compares the list with the read and does what is left.

**The limit is the number of accounts still open, not the number per day.** A run reads at most 50,000
accounts, tolerated ones included. At 5,000 new differences per day and no write-off, the rule reaches it in
10 days, and `evaluation.failed` opens.

### The list in transactions only

Proposed to the owner on 2026-12-16, not decided. The transactions already hold every entry and exit, so the
item accounts are not needed. A run writes what changed as lists in transaction metadata: the accounts that
entered, with balance and context values, and the accounts that left. The current list is the replay of these
transactions since the alert opened. A run with no change writes no list.

| | EPHEMERAL item accounts | Transactions only |
|---|---|---|
| Current list of 45,000 items | 0.47 s | 0.16 s after 30 days, 0.39 s after 90 days (59 MiB read) |
| Disk per item, entry and exit, rc.6 | 0.17 KB | 0.13 KB |
| Most items in one atomic batch | 4,000 on rc.6, 2,000 on main | 15,000 (20,000 is refused) |
| Purges, exposure to EN-3712 | one purge per exit | none |
| Page or filter on the server | by address | no: Reconciliation replays, then pages |
| Double entry or exit | exit refused by the Ledger, entry not | neither refused: the rule's sequence orders the runs |

Measured with a scratch test that is not committed, on rc.6 and main `4e75c4d7e` (same times), 5,000
entries and 5,000 exits per day. The replay read the whole ledger with no filter: the read of one rule
through the `cs_subject` index was not measured.

- **Limits.** The Ledger takes 64 KiB of metadata per transaction, about 900 items here, and 1 MiB per
  command. The unit of work stops at 768 KiB, about 11,000 items.
- **One transaction with many postings** works too: 4,000 postings on rc.6, 2,000 on main. It brings nothing
  here, because the posting only serves the item account.
- **Growth.** Both designs keep the same history for life. At 5,000 items per day it is about 0.25 GB per
  year and per node. The history grows with the changes, not with the list at each run.
- **Long-lived alerts.** The replay grows with the age of the alert. A full copy of the list from time to
  time bounds it. At the measured rate this is not needed in the first months.
- **History of one account.** It needs the replay in this design. With item accounts it needs the `address`
  transaction index, which the control ledger does not create.

### At 100,000 or 1,000,000 accounts per day

Raised by the owner on 2026-12-16, not decided. The list in transactions does not fit this volume. Estimates
from the measured size per item, for accounts that enter and leave each day:

| New accounts per day | History kept for life, per node | Batches per run (11,000 items) | Full list as one gzip file |
|---|---|---|---|
| 5,000 | 0.24 GB per year | 1 | 0.1 MB |
| 100,000 | 4.9 GB per year | about 10 | 2.6 MB |
| 1,000,000 | 49 GB per year | about 90 | 26 MB |

The history cannot be purged, every node and backup carries it, and several batches are not atomic together.
The proposal bounds what the control ledger keeps:

- **Always in the capture:** the number of accounts above the bounds, the total per asset, and the largest
  differences.
- **Up to a cap (10,000 accounts to start with):** the full list, as above, with entries and exits.
- **Above the cap:** no list. The capture says so explicitly, and the event carries counts only. The current
  list is read live from the data ledger.
- **Later, if the full list of a past day is needed above the cap:** one file per run in object storage, with
  its hash in the capture and a retention. ADR-005 already chooses this for its per-key detail.

Above the cap, entries and exits cannot be told apart, because the previous list is not kept. A run also
reads 50,000 accounts at most today: this limit comes first, and a higher one was not measured.

**The Ledger's key-value store does not help.** formancehq/ledger#2487 (`f8832e6db`, a draft) has Get, Put and
Delete only: no listing and no expiry. Each value also stays in the log and in the audit history, so the
growth is the same or worse. A store outside the Ledger adds a second source of truth and a write that is
not atomic with the capture.

### The list in a file

**Decided by the owner on 2026-12-16** (D12). It replaces the capped list above. Each run writes one file with every account above the bounds: address, balance, context values and
date of entry. The capture keeps the figures, the largest differences, the file's address and its hash.

- **One mechanism for every volume.** 5,000 and 1,000,000 accounts take the same path. The control ledger
  grows by one capture per run, whatever the number of accounts.
- **Entries and exits** come from the comparison with the file of the previous run. The date of entry is
  copied from one file to the next. No replay, no item account.
- **The disk use is bounded.** Files expire after **13 months by default, a deployment setting (owner,
  2026-12-16, D24)**: a full year, plus the time of its audit. Estimates for one run per day: about 0.5 GB for
  45,000 accounts listed each day, about 10 GB for 1,000,000. ADR-005 keeps its own 90 days, so each kind of
  file has its own path prefix and its own lifecycle rule.
- **Write order:** the file, then the capture. A stop in between leaves a file that no capture names. The
  capture names the file to compare with, so two runs cannot disagree.
- **After the retention,** the list of a past day is gone. The capture still proves the figures, and the hash
  still proves a copy the customer kept.

**What exists to reuse.** Checked on 2026-12-16: no branch of this repository writes to object storage.

| Part | State |
|---|---|
| Path layout, gzipped NDJSON, retention, presigned links | Specified in ADR-005 and [transaction-level-results.md](./transaction-level-results.md) |
| Writing and hashing a file | A benchmark, on the local disk: `tools/bench-txlevel/files.go` |
| Reading | `tools/lettering-duckdb`, and a Results tab on `feat/lettering-results-ui` that reads test data |
| S3 and Azure drivers | In the Ledger only, `internal/infra/backup` (MIT). An internal package: copied, not imported |
| Bucket settings for Reconciliation in the Operator | None (Operator `e5154c7f`) |

**Risks, and the proposed answer to each.** The first two are decided, the others are not.

| Risk | Proposal |
|---|---|
| The storage is down, and the control stops with it. | **Decided by the owner on 2026-12-16: the control goes on without the detail.** The run still writes its capture and moves the alert, and the event still goes out with the figures. The capture says that the detail is missing. If the previous file cannot be read, the entries and exits are reported as unknown, never as zero. The next run compares with the last file written. ADR-005 differs: there, a refused write stops the job. |
| The file is deleted, then nobody can tell which accounts an accepted alert covered. | **Decided by the owner on 2026-12-16:** [an acceptance covers the listed accounts](#what-an-acceptance-covers), so it records the hash and the figures of its file. The retention is 13 months by default (D24), and a customer with a longer duty raises it. |
| The alert means nothing without its file. | The count, the totals and the largest differences stay in the capture and in the event. |
| The storage layer is built for ADR-005, which is not scheduled. | Build three calls only (put, get, presign), behind a small interface. No manifest: the capture plays that part, since a run has one file. Keep the ADR-005 path layout. |
| A presigned link gives account addresses and balances to anyone who holds it. | Short-lived links, given after the API has checked the scope. |
| RFC 0022 says the module has no store of its own. | The file is an optional output: losing it loses no rule, alert or decision. The RFC needs a sentence that says so. |

Proposed order:

1. **First, with no storage:** the figures and the largest differences in the capture, and the current list
   read live from the data ledger. No list is kept, so the entries and exits are not known.
2. **Then, the file,** built once for this template and for ADR-005. A rule with no storage configured keeps
   working as in step 1, and says that the list is not kept.

### What an acceptance covers

**Decided by the owner on 2026-12-16 (D22): only the accounts listed when the alert is accepted, each with its
balance.** A total would hide differences that cancel out, and a ceiling on the rule would hide a new account.

| At the next run | The alert |
|---|---|
| Same accounts, same balances | stays accepted |
| An accepted account is settled, or its difference shrinks on the same side | stays accepted |
| An account that was not listed is above the bounds | reopens |
| An accepted account's difference grows, or changes sign | reopens |

An acknowledgement is not concerned: it stays when the list changes, as for every template.

Consequences, to confirm when the spec is rewritten:

- The acceptance records the file's hash, and each run compares its list with that file. If the file cannot
  be read, the alert reopens: an extra alert is better than a hidden difference.
- An acceptance needs a file. When the last run has none (no storage configured, or storage down), the
  service refuses the acceptance and says why. An acknowledgement still works.
- The acceptance cannot outlive its file. Its expiry is at most the expiry of the file, and at most 90 days
  on a continuous rule, as today.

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

**Decided by the owner on 2026-12-16 (D16): the customer chooses the rule's `periodType`,** as for every
template. The default stays `continuous`. The smallest period is a day, as the period types already are.

| | `continuous` | `daily`, `weekly`, `monthly` |
|---|---|---|
| Alerts | one, as long as at least one account is above the bounds | one per period with a difference |
| An account that stays above the bounds | in one alert | in the alert of each period |
| An account settled in a later period | leaves the list | the alert of the earlier period stays open until someone closes it: alerts of other periods never move ([workflows.md](./workflows.md#3-alert-lifecycle)) |
| Fits | following what is open now | certifying each day, week or month |

The earlier proposal refused periodic rules, because each account had its own alert and the open alerts of
several periods counted the same difference several times. With one alert per rule (D12), that reason is gone.
The template's documentation must state the third row.

The schedule stays free too, with one run per day as the suggested value. Each run writes one file.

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

**Decided by the owner on 2026-12-16 (D19): option E.** The file of each run ([The list in a
file](#the-list-in-a-file)) also lists the accounts within the tolerance that are not at zero. Each row says
`within` or `above`. The customer finds the accounts to write off in the file, and the threshold lives in the
rule only. These accounts open no alert, and they do not count as entries or exits in the event. The capture
keeps their number and their total. With no storage configured, only these figures are available.

The customer's write-off and the evaluation can run in any order. If the write-off comes first, the
account is purged and never read. If it comes second, the account passed.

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

- `account_differences` with the query `address: late:*` and `"absolute": "0"` gives one alert per
  batch. It is a rule of its own: these accounts have no `completed` tag.
- `balance_bounds` with a minimum and a maximum of 0 checks their total with today's templates. It gives
  one alert for all, and +100 on one batch hides -100 on another.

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
- Write `reportedAmount` and the context keys **in the same request as the tag**. With #2779, a value
  written before the first funding is removed at once, and a value written earlier is removed if the
  batch touches zero on the way. `reportedAmount` is an integer in the asset's minor units.
- Write `reportedAt` in the request that books the reported amount, for the `open_items` rule.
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
proves the Ledger read only. No template code exists.

## Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| D11 | A separate template, or `scope: per_account` on `balance_bounds`. | **Decided by the owner on 2026-12-16: a separate template, generic, with no customer convention in its spec.** It shares the account read with `open_items`. |
| D12 | Amend ADR-004: alerts whose fingerprints come from the data, for this template only. | **Decided by the owner on 2026-12-16: no amendment. One alert per rule with a declared fingerprint, and the accounts in a file in object storage** ([why, and the risks](#the-list-in-a-file)). |
| D13 | A drained EPHEMERAL account resolves as `auto` or `not_reported`. | **Without object since D12 (2026-12-16).** No account has an alert of its own. An account that the query no longer returns leaves the list. The file says that it left, not that it was settled: a purged account and an untagged one look the same. |
| D14 | Past the alert cap: keep all or nothing, or let resolutions drain over several runs. | **Without object since D12 (2026-12-16).** A rule has one alert per period, so a run never reaches the cap. |
| D15 | Absolute and relative tolerance together: the greater or the smaller. And an unreadable reported amount: fail the account or the run. | **Decided by the owner on 2026-12-16: never together. A rule has fixed bounds or basis points** ([details](#the-tolerance)). An unreadable amount fails its own account, not the run: proposal, not contested. |
| D16 | Refuse periodic rules for this template, or allow and document them. | **Decided by the owner on 2026-12-16: allowed, at the customer's choice.** Default `continuous`, effects documented ([Periods](#periods)). |
| D17 | Repeat occurrences when the amount did not change: keep them, or skip them. | **Decided by the owner on 2026-12-16: one event per run** as long as an account is above the bounds, as for every template. The event carries the number of accounts that entered, left and changed, so a consumer can ignore a run with no change. The three numbers are absent, not zero, when the run could not compare. |
| D18 | Evaluate one account only after its booking. | Later, if the full read becomes slow. |
| D19 | How to show the accounts within the tolerance (options A to E). | **Decided by the owner on 2026-12-16: E, in the file of each run**, marked `within` ([details](#showing-the-accounts-within-the-tolerance)). |
| D20 | When it ships, and in which order with `open_items` (D9). | The shared read layer first, then this template, then `open_items`: this one needs no calendar. The planner changes (D13, D14) come before it. |
| D22 | What an acceptance covers when the alert lists accounts. | **Decided by the owner on 2026-12-16: the listed accounts only, each with its balance** ([details](#what-an-acceptance-covers)). |
| D24 | How long the files are kept. | **Decided by the owner on 2026-12-16: 13 months by default, a deployment setting**, separate from the 90 days of ADR-005 ([The list in a file](#the-list-in-a-file)). |
| D23 | The form of the limit on each account. | **Decided by the owner on 2026-12-16: `min` and `max`**, zero always accepted ([details](#the-limit-on-each-account)). |

Questions for the customer, through product:

- **Is one alert that lists the accounts enough?** PROD-261 asks for one alert per account. The owner confirmed
  D12 on 2026-12-16 with that difference in view: the initial request is not fixed, and one alert per rule is
  the solution to propose. The proposal to the customer includes an event that carries each new account above
  the bounds, with its address, balance and context values, up to a fixed number (50 to start with).
- Is `reportedAmount` on the account, as an integer in minor units?
- Is a limit in basis points alone acceptable on small amounts, or do they need a rule of their own with fixed bounds?
- How many batches are completed per day, and how long do small differences stay open?
- Are the accounts EPHEMERAL, and may they go below zero?
- Can a booking reach a batch after it is completed, and can it go to a separate account?

## Not in this design

- Booking anything: write-offs stay with the customer.
- An alert on a transaction that reaches a completed batch. See
  [Late bookings](#late-bookings-after-completion) for the pattern that replaces it.
- Comparing the accounts of two ledgers one by one. That needs an alignment key (ADR-004).
- Bounds other than zero per account, such as a minimum float for each wallet. An account at zero can
  disappear from the read, so that control needs a declared list of accounts. `balance_bounds` covers
  it today, with one rule per account.
