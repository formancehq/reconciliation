# Design: `open_items`, a template for items that stay open past their deadline

> **2026-12-22: the Ledger no longer drops accounts at zero.** formancehq/ledger#2842 (`main` `aab8ac072`, for
> RC.7) removed EPHEMERAL accounts. A released item therefore stays in the read, at zero, on every run. The
> read budget and the two purge behaviors below assume the opposite: **revise this design before building it.**
> `TestIntegration_OpenItemsQuery` shows what the read returns now.
>
> **2026-12-23: a filter on the balance gives that behavior back.** formancehq/ledger#2846 (`main` `1f5bdeca1`,
> for RC.7) lists accounts with `balance[EUR/2] != 0`, once the ledger has the index `account:balance`. A released
> item, at zero, is then left out of the read with no write at release. Base the revision on it. The filter reads
> one color at a time, and it finds every matching account before it returns the first page.
>
> Status: ⏳ design, not built. Proposed on 2026-12-15 against spike `d8ce1348` and Ledger main
> `22c7a2047`. It replaces `stale_holds` (last at
> [`f2456dc4`](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md))
> with one template that also covers aging limits per clearing state (PROD-17) and other
> per-item account designs. The decisions it needs are in
> [Decisions for the owner](#decisions-for-the-owner).
> Its sibling [account-differences.md](./account-differences.md) checks the amount left on each account
> (PROD-261) and shares the account read of this design.
> Updated on 2026-12-16 for formancehq/ledger#2779 (EN-2036), read at `c106548ca` and merged into main as `6ac1a6178` the same day: see
> [Two purge behaviors](#two-purge-behaviors).

## The control in one sentence

Many books keep one ledger account per open item: a card authorization, a payment in a clearing
state, a payout on hold, a transaction waiting for settlement. Each item has a deadline. The
control says: **no item account still holds funds after its deadline**.

`open_items` checks that with one account query per segment, which the Ledger answers from its
indexes:

```text
address ^= "clearing:pending:" and metadata[time] < <cutoff> and has asset EUR/2
```

The Ledger returns only the items that are open and past their deadline. The read grows with the
number of late items, not with the number of items the book ever had.

Three facts make this possible on Ledger main, and all three are checked below:

1. `has asset EUR/2` lists the accounts that hold a volume cell of `EUR/2` now. An EPHEMERAL item
   account loses its cell when its balance reaches zero, so a released item stops matching with no
   write at release. This holds on both [purge behaviors](#two-purge-behaviors).
2. A `datetime` metadata key is filtered in raw epoch microseconds. Reconciliation computes the
   cutoff from the evaluation clock and the item's limit, and sends it as an integer.
3. The three conditions combine with `and` in one query.

## What changed since `stale_holds`

`stale_holds` had the right pushdown, and one problem it could not solve: a released hold kept its
account and its deadline metadata, so it kept matching the deadline filter. The template dropped it
on its zero balance after the read, and the read grew with every hold ever placed. The design asked
each client to clear the deadline key at release.

Ledger `30a8654e9` (formancehq/ledger#2710, EN-3436, in `v3.0.0-rc.6`) changed `has asset` from
"ever held" to "holds a volume cell now". For an EPHEMERAL book that closes the gap with no write on
the client's side. The rest of `stale_holds` carries over: the clock enters the query as a literal
cutoff, the outcome is an aggregate, and an over-budget read fails instead of truncating.

What `open_items` adds:

- per-segment limits in one rule, for books where each state has its own deadline;
- business days, through a calendar declared in the spec;
- bounded evidence that names the oldest items, and a Ledger filter that lists all of them;
- a layout-free spec: segments are queries, so the template does not parse addresses.

## Two purge behaviors

What the Ledger removes when an EPHEMERAL account reaches zero is about to change. The design holds on
both behaviors.

| | Up to `v3.0.0-rc.6` and main `5df003428` | With formancehq/ledger#2779 (main from `6ac1a6178`) |
|---|---|---|
| Removed at zero | The volume cell of each drained asset | When no asset or color has a balance left: the cells, **all the account's metadata** and its index entries |
| Kept | The metadata, and so the old entry time | Transactions and audit history only |
| The address is funded again | The old metadata is still there | The account starts with no metadata |
| Metadata written before the first funding | Kept | Removed at once |
| `GetAccount` on the drained address | The account, with no volumes | `NotFound` (404) |
| NORMAL accounts | Keep a zero cell and their metadata | The same |

A chart change that turns a NORMAL type into EPHEMERAL does not clean up existing accounts with #2779.
Each one is converted by its next write.

One rule for the writer is right on both: **write the clock key in the same request as every posting
that puts an item into a state**. Writing it earlier loses it with #2779. Not writing it at a re-entry
leaves a stale date up to rc.6, and no date with #2779. The close happens at the end of a Ledger
proposal, so an item drained and funded again inside one proposal keeps its old date even with #2779.

## The spec

```jsonc
{
  "items": {
    "id": "items",
    "ledger": "clearing",
    "query": { "$match": { "address": "clearing:*" } },   // the item universe
    "asset": "EUR/2"
  },
  "clock": {
    "key": "time",                 // metadata key on the item account
    "meaning": "entered",          // "entered" (start of the wait) or "due" (the deadline itself)
    "encoding": "datetime",        // datetime | epoch_seconds | epoch_millis | epoch_micros
    "fallback": { "key": "created_at", "meaning": "entered" }   // optional
  },
  "calendar": {                    // required when a limit counts business days
    "timeZone": "Europe/London",
    "weekend": ["SAT", "SUN"],
    "holidays": ["2026-12-25", "2026-12-28", "2027-01-01"],
    "validThrough": "2027-12-31"
  },
  "segments": [
    { "id": "pending",   "query": { "$match": { "address": "clearing:pending:*" } },   "limit": { "businessDays": 1 } },
    { "id": "suspended", "query": { "$match": { "address": "clearing:suspended:*" } }, "limit": { "businessDays": 7 } }
  ],
  "mode": "overdue",               // "overdue" or "approaching"
  "warnWithin": null,              // a limit, required with mode "approaching"
  "groupBy": { "addressSegment": 2 },   // optional, evidence breakdown only
  "topK": 5,                       // oldest items kept in evidence, 1 to 10
  "maxItemsScanned": 20000         // optional, at most the default budget
}
```

The fields, and why each one has its shape:

| Field | Rule |
|---|---|
| `items` | A `Source` of kind `ledger`, with one named asset. Its query selects the whole item universe. Every segment query is joined to it with `and`. |
| `clock.key` | The metadata key that dates the item. It must be declared on the Ledger (`datetime` or an integer type) and indexed for accounts. Rule creation probes it through `Queries()` and `ValidateQuery`, as `stale_holds` did. |
| `clock.meaning` | `entered`: the key holds when the item entered its current state, and the deadline is entry plus the segment's limit. `due`: the key holds the deadline itself, such as a processor's hold expiry, and the limit is an optional grace period. |
| `clock.fallback` | The second key, used when an item does not carry the first one. Expiry-else-creation from `stale_holds` is `{key: expires_at, meaning: due}` with a fallback `{key: created_at, meaning: entered}`. The query expresses it as an `$or` over `$exists`, as before. |
| `calendar` | Section [Calendar and business days](#calendar-and-business-days). |
| `segments` | 1 to 32 entries. Each has a stable `id`, an optional `label`, a query, and a limit. The `id` is part of the fingerprint. |
| `limit` | Exactly one of `businessDays` (integer, 0 to 366), `calendarDays` (integer), or `duration` (a Go duration such as `"48h"`). Typed fields, not a small grammar such as `"2bd"`: templates have no expression language (ADR-006). |
| `mode`, `warnWithin` | As in `stale_holds`: `approaching` selects the band `now < deadline <= now + warnWithin`, so an item that becomes late leaves the warning rule and its warning alert resolves as the overdue alert opens. |
| `groupBy` | `addressSegment` (0-based index in the `:`-separated address) or `metadata` (a key). It adds a breakdown to the evidence. It never adds a fingerprint (see [Grouping](#grouping)). |
| `topK` | How many of the oldest late items the evidence names. Default 5, at most 10. |
| `maxItemsScanned` | Lowers the read budget below `engine.MaxAccountsScanned` (50,000). It cannot raise it. |

### Segments instead of a layout

A segment is a query. The template never parses an address and never assumes where a state, a
merchant or a day lives. The same spec shape covers these layouts:

| Layout | Segment query |
|---|---|
| One account per item and state, state in the address: `clearing:{state}:{item}` | `{"$match":{"address":"clearing:pending:*"}}` |
| One account per item, state in metadata: `items:{id}` with `metadata[state]` | `{"$match":{"metadata[state]":"pending"}}` |
| Several schemes, each with its own limit: `chargebacks:{scheme}:{id}` | one segment per scheme prefix |
| One limit for the whole universe | one segment with the universe's own query |

With the state in metadata, the writer must update `metadata[state]` and the clock key in the same
batch on every transition. A stale clock key on a new state makes the item look late too early. An
item account that changes state keeps its balance, so it never purges between states: `has asset`
still tells open from closed, but only for the item as a whole.

## Evaluation

For each segment, in the order the spec lists them:

1. Compute the cutoff from the evaluation's time, which `Evaluator` does not pass today, the segment's limit and the calendar.
   The cutoff is the first entry instant that is still on time. It is a pure function, with no read
   (see [Calendar and business days](#calendar-and-business-days)).
2. Build the query:
   `items.query AND segment.query AND clock-range(cutoff) AND has-asset(items.asset)`.
   With `meaning: entered`, the range is `metadata[key] < cutoff`. With `meaning: due`, it is
   `metadata[key] <= now - grace`. The cutoff is an integer in the key's encoding: epoch
   microseconds for `datetime`.
3. List the matched accounts with `ListHoldings`, under the budget that remains for the run. Over
   the budget, the read stops and the evaluation fails. It never truncates.
4. For each account, read its balance in the asset, summed across colors, and its clock value.
   - A zero balance counts in `itemsZero` and is dropped. On an EPHEMERAL book this does not happen,
     because a zero item no longer matches `has asset`. On a NORMAL book, a drained item keeps a zero
     cell and still matches.
   - The clock value is parsed and the deadline is checked again in Go. The pushdown makes the read
     small. The Go check is the verdict. A disagreement counts in `itemsRejected`, as in
     `stale_holds`.
5. List the **open items with no readable clock value**, with a second query
   (see [Items with no entry time](#items-with-no-entry-time)).
6. Accumulate the count, the signed total, the `topK` oldest items, and the `groupBy` totals. The
   matched accounts are not kept in memory beyond those.
7. Emit one outcome for the segment.

The new reads, compared with today's templates:

- `open_items` needs the per-account balance. `LedgerResolver.ListHoldings`, built since for
  `account_differences`, lists the accounts that hold an asset, with their volumes and metadata.
- Recon's query dialect has no `has asset` leaf. `ListHoldings` adds the condition to the translated
  query itself, not through the public query dialect, so a rule's own `query` keeps today's grammar. Whether the dialect should accept it too is an open decision.

### Items with no entry time

A range filter does not match an account whose key is missing. It does not match a `datetime` key that
holds text such as `soon` either, which the Ledger accepts without an error. Such an item holds funds,
is never late, and no query of step 2 returns it. The rule would pass in silence, against invariant 2 of
AGENTS.md. It can happen on every version. #2779 makes it more likely, because a re-entry with no new
date now has no date at all.

The template therefore runs a second query per segment, the complement of the widest range:

```text
items.query AND segment.query AND has-asset(items.asset)
  AND NOT (metadata[key] >= <smallest int64>)
```

With a fallback key, the query adds the same `NOT` for that key. In a healthy book it returns nothing.
In a broken one it returns open items only, and they count against the same read budget.

**What the run reports (D21).** Four options:

| Option | Result |
|---|---|
| Ignore them | A silent pass. Ruled out. |
| Fail the run | One undated item hides every late item of every segment. |
| **Fail the segment's outcome** (recommended) | The alert of the segment opens or stays open, with `itemsUndated` next to `itemsOverdue`. The late items are still reported. |
| A separate outcome per segment | Two alerts to read per segment, for one writer defect. |

An undated item cannot be shown to be on time, so it fails. Its amount is part of `excursion`, so an
accepted alert reopens when an undated item appears. A rule in `approaching` mode counts undated items
and does not fail on them: the `overdue` rule owns that problem.

A writer that funds an item in one request and dates it in the next one will see short false alerts.
That is the reason for the single request above.

### Outcomes and fingerprints

One outcome per segment: fingerprint `asset:EUR/2|segment:pending`. The outcome fails when the
segment has at least one open item that is late or has no readable entry time.

- The fingerprint set is the list of segments. It is declared, never discovered, so a book that
  empties does not make outcomes disappear, and a book that fills does not create new ones.
- Adding a segment adds a fingerprint. Removing one resolves its open alert as not reported, which
  is visible on the alert. Renaming a segment `id` resolves the old alert and opens a new one, so
  the API should refuse to rename an `id` on a rule that has open alerts, or the guide should say
  that a rename is a remove plus an add.
- An alert per item is ruled out for the reason `stale_holds` gave on 2026-09-08: when a release
  feed breaks, every live item becomes late at once, and an inbox gets one alert per item. The
  segment aggregate names the problem once, and the evidence names the items.

The acceptance compares the outcome's `Gap`: the late and undated amount in minor units. The evidence shows
it as `excursion`, as `balance_bounds` does: what lies beyond the bound, here a bound of zero late funds. An acceptance without a `limit` reopens when the late amount changes. One with a `limit`
holds while the amount stays on the same side and within it. One item that leaves and
another that arrives with the same amount keep the total, so an acceptance can hide a new item.
`itemsOverdue` is in the evidence, but the planner compares amounts only.

### Evidence and drill-down

The planner keeps each outcome's evidence within `alertlife.OutcomeEvidenceBytes` (4 KiB). Past
that, `TruncateEvidence` keeps the top-level scalars and drops nested values. The capture keeps
every outcome's evidence within `CaptureFieldBytes` (12 KiB); past that, it keeps the result and the gap
of each outcome.

So the evidence puts every fact an operator needs in top-level scalars, and the lists come last:

| Key | Content |
|---|---|
| `operation`, `schemaVersion`, `asset`, `segment`, `segmentLabel`, `ledger` | identity |
| `evaluatedAt`, `cutoff`, `limit`, `calendarDigest` | what "late" meant in this run |
| `itemsOverdue`, `amountOverdue`, `excursion` | the verdict, and the gap the acceptance compares |
| `itemsUndated`, `amountUndated`, `firstUndatedAddress` | the open items with no readable entry time |
| `oldestEnteredAt`, `oldestAddress`, `oldestAmount` | the worst item, kept even when the lists are cut |
| `itemsScanned`, `itemsZero`, `itemsRejected`, `budget` | the read, as `stale_holds` partitioned it |
| `ledgerFilter` | the Ledger filter that lists every late item, in the Ledger's text form |
| `oldest` | up to `topK` items: address, amount, entered or due instant |
| `groups` | up to `topK` groups by amount: key, count, amount, and `groupsTotal` |

Sizes: a 60-character address with its amount and instant is about 130 bytes, so five oldest items
and five groups take about 1.3 KiB, and the whole evidence about 2 KiB. A rule with more than six
failing segments then exceeds the capture's 12 KiB, and the capture keeps the digest only. Each alert
keeps its own full evidence. If a long address pushes an evidence past 4 KiB, the summary still keeps the
count, the total, the oldest item and the filter.

**Listing every late item.** The alert carries `ledgerFilter`, for example:

```text
address ^= "clearing:pending:" and metadata[time] < 1765756800000000 and has asset EUR/2
```

`GET /v3/{ledger}/accounts?filter=<ledgerFilter>` on the Ledger lists every item, paged. This
matches the decision of 2026-12-04: a UI reads data ledgers through the Ledger API with its user's
token, and reconciliation serves no `/ledgers*` route. The filter freezes the cutoff and reads live
balances, so a later run of it answers "the items still open that were late at that run". Items
released since then are gone from it. That is the useful question for an operator. The list the
verdict saw, as it was, is the job of the result store (ADR-005, EN-2324), which this design does
not need.

The filter text is rendered by reconciliation from the query it built. The Ledger also accepts its
structured JSON form on the same parameter. Rendering the text form needs a small formatter in
reconciliation, with the Ledger's quoting rules. Using the JSON form needs no formatter but is
harder to read and to paste into the Ledger console.

## Calendar and business days

Limits in card clearing count business days, for example 1 for pending and 7 for suspended. A
calendar-day approximation fails both ways. One business day is one calendar day on Monday to Thursday and three
over a weekend, so `calendarDays: 3` hides an item that is two days late from Monday to Thursday.

**The convention.** An item that enters on local date `E` is due by the end of business day
`E + N`, where `E + N` is the Nth business day after `E`. An entry on a Saturday counts from Monday:
Friday + 1, Saturday + 1 and Sunday + 1 are all Monday. This is the T+N settlement convention.

**The cutoff.** At evaluation instant `now`, with `today` its local date in the calendar's time
zone, an item is late when `E + N < today`. The function `E -> E + N` never decreases, so the late
items are exactly those that entered before one boundary date `B`: the earliest date with
`B + N >= today`. The cutoff is the start of `B` in the time zone, as an instant. The query is
`metadata[time] < cutoff`.

A worked case, N = 1, weekend Saturday and Sunday, no holiday:

| Evaluation day | `B` | Late | On time |
|---|---|---|---|
| Tuesday | Monday | entered before Monday 00:00 | entered on Monday or later |
| Monday | Friday | entered before Friday 00:00 | entered Friday, Saturday or Sunday (due end of Monday) |
| Saturday | Friday | entered before Friday 00:00 | entered on Friday (due end of Monday) |

The cutoff moves only at local midnight, so a continuous rule ticking every 15 minutes uses the
same cutoff all day. It needs nothing but the calendar, so it is unit-tested without a Ledger and
recorded in the evidence as `cutoff`.

**Where the calendar lives.** Three options:

| Option | For | Against |
|---|---|---|
| **A. Inline in the spec** (recommended for the first version) | The rule version carries the calendar, so the audit trail shows which holidays a verdict used. No new entity, API or lifecycle. One rule per book with a limit table needs one calendar. | Each rule repeats its holidays, and each needs an edit once a year. |
| B. A named calendar, stored on the control ledger | Edited once, shared by rules. | A new entity with its own API, versions and events. A calendar edit changes verdicts of rules that did not change, so the rule's own version no longer explains its verdict. |
| C. Calendars built into the binary (TARGET2, UK bank holidays) | No input from the customer. | Holiday data ships with releases, and a customer's own closing days are not covered. |

Out of scope, with calendar days only, is not an option for these books (see above).

Rules for option A, all checked at rule creation:

- `timeZone` is an IANA name that Go's `time.LoadLocation` resolves. Start of day is computed in it,
  so daylight saving changes are handled by the time package.
- `weekend` lists 0 to 6 day names.
- `holidays` holds at most 512 `YYYY-MM-DD` dates, sorted, without duplicates.
- `validThrough` is required. An evaluation whose computation reaches past it fails with
  `evaluation.failed`, stage `evaluate`, and names the field. A calendar with no more holidays
  defined reads as "no holidays", which is a silent zero (invariant 2). Failing makes someone update
  it.
- `calendarDigest` in the evidence is the SHA-256 of the canonical calendar, so two alerts can be
  compared without reading the rule versions.

A `duration` limit ignores the calendar. A `calendarDays` limit uses the calendar's time zone for
the day boundary, and the spec must carry `timeZone` for it.

## Per-state limits: one rule or one per state

A limit table in one rule, with one outcome per segment, is the recommendation.

- **Fingerprints are the same either way.** One rule with nine segments has the nine fingerprints
  `asset:EUR/2|segment:<state>`. Nine rules have one fingerprint each. An alert names one state in
  both cases.
- **What one rule gives.** One calendar, one item universe, one read budget, one capture per run
  that shows the whole pipeline. One place to change when the customer adds a state.
- **What one rule costs.** Severity is a rule property. Every alert of a rule takes `rule.Severity`.
  If `suspended` must page and `pending` must not, they need two rules. A rule edit, such as a new
  limit for one state, is a new version of the rule for every state, so the timeline shows one edit
  where per-state rules would show it on the one state.

Severity per segment would need `Outcome.Severity` through `alertlife`, which `stale_holds` already
named as later work. Until then, split by severity, not by state: one rule per severity level, each
with its table.

## Grouping

An operator needs the count, the total, the oldest items and a way to list every open item. A
breakdown by merchant, scheme or day helps an operator read one alert. The question is whether a
group becomes a fingerprint.

**Recommendation: a group is evidence, never a fingerprint.**

- The groups are discovered from data. Merchants number in thousands. An outcome per merchant
  makes the alert count follow the data, which is the per-item problem one level up.
- One run opens at most 200 alerts (`alertlife.DefaultMaxAlerts`). Past it, the
  run moves no data alert and fails. A day when a feed breaks across 300 merchants would
  fail the rule exactly when it matters.
- The breakdown keeps the useful part: `groups` lists the largest groups with their counts and
  amounts, and `groupsTotal` says how many there are.

If a customer needs an alert per group, the declared form already exists: one segment per group,
with a query each. The set stays declared and bounded by the 32-segment limit.

`groupBy.addressSegment` splits the address on `:`. For `clearing:{state}:{item}`, segment 1 is the
state and segment 2 the item. For `settlement:{psp}:{yyyymmdd}:{tx}`, segment 2 is the day.

## Read budget

The budget is one number per run, shared by the segments: `min(maxItemsScanned,
MaxAccountsScanned)`, 50,000 by default. The client pages at 1,000 accounts (`queryPageSize`), so a
full budget is 50 pages.

On an EPHEMERAL book, the matched set is the late items only. A healthy book reads close to
nothing. A broken feed reads the backlog, and the budget is the size of backlog the rule can still
describe. Past it, the evaluation fails with stage `read`, the existing alerts stay as they are,
and `evaluation.failed` opens. The error names the segment and the budget. Truncating would report
a smaller backlog than the real one.

On a NORMAL book, every drained item keeps a zero cell and matches. The read grows with the items
ever dated before the cutoff, as with `stale_holds`. `itemsZero` shows that growth in every run.
Such a book needs one of these, in this order of preference:

1. declare the item accounts EPHEMERAL (a chart change on the customer's side). Accounts drained before
   the change keep matching until their next write;
2. write a marker at release, such as deleting the clock key or setting `metadata[status]`, and
   add it to the segment query;
3. accept the growth, and watch `itemsZero` against the budget.

Before failing on the budget, a segment can read its total cheaply: `AggregateVolumes` on the same
filter returns the sum without listing, and `group_by_prefixes` returns one sum per declared
prefix. The verdict cannot come from the aggregate alone: balances are signed, so a +100 item and a
-100 item sum to zero and would pass. The aggregate is a possible addition to a failed run's error,
not a replacement for the listing.

## Partial settlement

A partial release leaves the item account with a residual and a volume cell. The item still matches
`has asset` and is reported with its residual, not its original amount (`partial` in the test
below: 2,500 in, 1,000 out, reported 1,500). Its clock does not move: the deadline belongs to the
item, not to its last movement. A writer that wants a partial settlement to restart the clock
writes the clock key again with the partial posting.

Two related cases:

- **Over-settlement.** An item driven below zero holds a negative cell and matches. It is late
  money too, in the other direction. It counts in `itemsOverdue`, its negative amount is part of
  the signed `amountOverdue`, and the evidence adds `itemsNegative` so a total that nets to a small
  number does not hide two large items.
- **Re-entry.** An item that leaves a state and comes back later re-enters an EPHEMERAL account that
  was purged. The writer must write the clock key with every posting into a state. If it does not, the
  result depends on the Ledger (`reentered` in the test). Up to rc.6 the old entry time is still there,
  and the item looks late at once: a false alert. With #2779 the item has no entry time, and it is
  reported as undated.

## Periods

`periodType: continuous` is the right default, and the guide should say why. A late item is a live
condition. With a periodic rule, a new period opens new alerts for the same stuck items, and the
alerts of the old period stay open, because alerts of other periods never move. An item stuck for a
week would then appear as seven open daily alerts. A rule that should run once a day keeps
`continuous` and sets a daily schedule: the schedule decides when the rule runs, the period decides how alerts are keyed.

`warnWithin` must exceed the schedule's interval, or an item can cross the warning band between two
runs. The template sees the spec only, so this check belongs in the service, where the schedule is
known. `stale_holds` documented it and did not enforce it.

## Scenarios

### (a) `stale_holds`: one account per card authorization

```jsonc
{
  "items": { "id": "holds", "ledger": "cards", "query": { "$match": { "address": "holds:*" } }, "asset": "USD/2" },
  "clock": {
    "key": "hold_expires_at", "meaning": "due", "encoding": "datetime",
    "fallback": { "key": "hold_created_at", "meaning": "entered" }
  },
  "segments": [ { "id": "all", "query": { "$match": { "address": "holds:*" } }, "limit": { "duration": "48h" } } ]
}
```

- The expiry, when present, is the deadline. The fallback dates the hold from its creation plus
  48 hours, the segment's limit. For a `due` key the limit is a grace period: here it applies to the
  fallback only, so the spec needs a way to say "no grace on the expiry". Decision D7.
- The warning is a second rule with `mode: approaching` and `warnWithin: {duration: "6h"}`, at a
  lower severity.
- With EPHEMERAL hold accounts, a released hold drops out of the read. The teardown write that
  `stale_holds` asked the client for is no longer needed. With NORMAL hold accounts it still is.

### (b) Card clearing: transactions through EPHEMERAL state accounts

The book: each transaction moves through EPHEMERAL accounts `clearing:{state}:{item}`. The posting into a state
writes `metadata[time]`, the entry instant. Each state has a limit in business days.

```jsonc
{
  "items": { "id": "items", "ledger": "clearing", "query": { "$match": { "address": "clearing:*" } }, "asset": "EUR/2" },
  "clock": { "key": "time", "meaning": "entered", "encoding": "datetime" },
  "calendar": { "timeZone": "Europe/London", "weekend": ["SAT", "SUN"], "holidays": [ /* … */ ], "validThrough": "2027-12-31" },
  "segments": [
    { "id": "created",   "query": { "$match": { "address": "clearing:created:*" } },   "limit": { "businessDays": 1 } },
    { "id": "pending",   "query": { "$match": { "address": "clearing:pending:*" } },   "limit": { "businessDays": 1 } },
    { "id": "returned",  "query": { "$match": { "address": "clearing:returned:*" } },  "limit": { "businessDays": 2 } },
    { "id": "suspended", "query": { "$match": { "address": "clearing:suspended:*" } }, "limit": { "businessDays": 7 } },
    { "id": "cleared",   "query": { "$match": { "address": "clearing:cleared:*" } },   "limit": { "businessDays": 2 } }
  ],
  "groupBy": { "addressSegment": 2 },
  "topK": 5
}
```

What the alert on `asset:EUR/2|segment:suspended` gives:

| Ask | Where |
|---|---|
| Count | `itemsOverdue` |
| Total | `amountOverdue` |
| Oldest items | `oldest`, up to 5 items with amount and entry time. `oldestAddress` survives truncation |
| Every open item | `ledgerFilter`, run on the Ledger's account list |
| Audit and signatures | the capture of each run is on the control ledger, signed when signing is on, with the cutoff and the calendar digest |

To confirm with the customer before building: how `metadata[time]` is written (declared `datetime`,
an integer epoch, or an undeclared string), whether it is indexed, and whether a re-entry into a
state writes it again. An undeclared RFC3339 string cannot be filtered at all. Declaring the key
and building the index is the customer's step, on their ledger.

The `groupBy` on segment 2 is the transaction, which is one group per item: here it adds nothing to
`oldest`. A merchant or a scheme in metadata is the useful grouping, if the book writes one.

### (c) Per-transaction settlement sub-accounts under a daily account

The book: `settlement:{psp}:{yyyymmdd}:{tx}`, one EPHEMERAL sub-account per transaction expected in
the PSP's settlement for that day. At T+n, the day must be at zero.

```jsonc
{
  "items": { "id": "settlement", "ledger": "psp", "query": { "$match": { "address": "settlement:acme:*" } }, "asset": "EUR/2" },
  "clock": { "key": "settlement_day", "meaning": "entered", "encoding": "datetime" },
  "calendar": { "timeZone": "Europe/Paris", "weekend": ["SAT", "SUN"], "holidays": [ /* … */ ], "validThrough": "2027-12-31" },
  "segments": [ { "id": "acme", "query": { "$match": { "address": "settlement:acme:*" } }, "limit": { "businessDays": 2 } } ],
  "groupBy": { "addressSegment": 2 }
}
```

- The outcome fails while any sub-account of a day at or before T-2 is open. `groups` lists the days
  that are not at zero, with their open counts and amounts. `oldest` names the sub-accounts.
- "The daily account" is the address prefix `settlement:acme:20261210:`. The Ledger has no account
  hierarchy, and the template needs none.
- The day must be in metadata (`settlement_day`). The template cannot filter on a part of the
  address. An address-date mode that queries one prefix per day over a lookback window would miss
  anything older than the window, with no error. That is a silent pass, so this design does not
  offer it.
- If the PSP settles in several batches per day, each sub-account clears on its own and the day
  reaches zero when the last one clears. A partial batch leaves the rest listed.

### (d) Other per-item designs

| Design | Universe and segments | Clock | Notes |
|---|---|---|---|
| Payouts on hold | `payouts:hold:{payout}`, one segment per hold reason if limits differ | `metadata[release_at]`, `due` | A held payout past its release date. |
| Escrow release dates | `escrow:{contract}` | `metadata[release_date]`, `due`, grace in business days | Release date is a contract term. A `calendarDays` grace fits contracts that count calendar days. |
| Suspense or unapplied cash | `suspense:{receipt}` | `metadata[received_at]`, `entered`, 5 business days | Often NORMAL accounts. Needs a release marker or EPHEMERAL accounts (see [Read budget](#read-budget)). |
| Chargebacks pending | `chargebacks:{scheme}:{case}`, one segment per scheme | `metadata[opened_at]`, `entered`, per-scheme `calendarDays` | Scheme deadlines count calendar days. A segment per scheme gives each scheme its own alert. |
| PSP settlement expected at T+n | `psp:{psp}:pending:{payment}`, one segment per PSP | `metadata[captured_at]`, `entered`, T+1 or T+2 business days | The same shape as (c), keyed by payment instead of day. |
| One account per item, state in metadata | `items:*`, one segment per `metadata[state]` value | `metadata[state_entered_at]`, `entered` | The writer updates the state and its clock in one batch. |

The spec stays layout-free across these: segments are queries, the clock is a declared key, and
grouping reads either an address segment or a metadata key.

## Ledger facts

Each fact was checked on Ledger main `22c7a20477efe90158289020c6e0f63734080078` (fetched
2026-12-15), unless the row says otherwise.

| Fact | Where | Checked how |
|---|---|---|
| `has asset BASE/PREC` lists the accounts that hold a volume cell of the asset now, in any color. A NORMAL account drained to zero keeps its cell. An EPHEMERAL account stops matching once its cells are purged. | `misc/proto/common.proto` (`AccountHasAssetCondition`), `internal/query/compile.go:1109-1129`. Changed in `30a8654e9` (#2710), contained in tag `v3.0.0-rc.6` | Integration test, on main and on rc.6 |
| `has asset` needs the `ACCT_BUILTIN_INDEX_ASSET` index. It is not built by default, and there is no fallback on scan. | `internal/query/resolve_leaf_conditions.go:31-50` (`requireIndexReady`) | The test creates it, as the customer must |
| The text operand of `has asset` is unquoted: `has asset EUR/2` parses, `has asset "EUR/2"` is a parse error. | `internal/pkg/filterexpr/parser.go:788-812` (`AssetCond`) | Parsed with `filterexpr.Parse` on main |
| A metadata range takes integer operands only. A `datetime` key is written as a datetime and filtered in raw microseconds. `metadata[k] <= "2026-12-01T00:00:00Z"` is refused: "range operators only support integer values". | `internal/pkg/filterexpr/parser.go:1192-1204` (`parseIntValue`) | Parsed on main. The test filters a `datetime` key with a micros bound |
| A filtered metadata key must be declared and indexed. | `stale_holds` integration test, 2026-10-02, unchanged | Test declares and indexes `entered_at` |
| Up to rc.6 and main `5df003428`, account metadata is kept when an EPHEMERAL account is purged. | `docs/technical/architecture/subsystems/attributes/account-incarnations-benchmark.md:19` | Test: the released item has no volume and keeps `entered_at` |
| With #2779, an EPHEMERAL account with no non-zero cell left at the end of a proposal is removed with its metadata and index entries. A metadata-only write on one is removed at once. | PR head `c106548ca`: `internal/infra/state/account_incarnations.go` (`adjustIncarnationVolumeCounts`), `docs/technical/architecture/subsystems/attributes/account-lifecycle.md` | Test, on a build of the PR head |
| With #2779, `GetAccount` answers `NotFound` for an EPHEMERAL address with no current account. A list query returns no row for it, and no error. | PR head `c106548ca`: `internal/application/ctrl/controller_default.go:520-557` | Test, on a build of the PR head |
| With #2779, a change of account type alone converts no existing account. | PR head `c106548ca`: `account-lifecycle.md`, `TestAccountTypeAdditionDefersConversionUntilNextWrite` | Read |
| The Ledger accepts text that is not a date under a key declared `datetime`. No integer range matches it, and the `NOT` of the widest range does. | | Test (`misdated`), on main, rc.6 and the PR head |
| The only account builtin index is `ACCT_BUILTIN_INDEX_ASSET`. There is no balance predicate, and `first_usage`, `insertion_date` and `updated_at` are not filterable. `FieldRef` names a metadata key only. | `misc/proto/common.proto` (`AccountBuiltinIndex`, `FieldRef`) | Read |
| An account read returns its volumes per `(asset, color)`. | `misc/proto/common.proto` (`Account.volumes`) | Test reads the residuals from `ListAccounts` |
| `AggregateVolumes` accepts `group_by_prefixes`: one sum per declared prefix, each account in the first prefix it matches. | `misc/proto/bucket.proto:1424` | Read |
| Metadata limits: 16 KiB per value, 64 KiB per entity, 128 entries per entity, 1 MiB per command. | `internal/domain/metadata_limits.go:39-45` | Read |
| On main, an EPHEMERAL account's incarnation closes when its last cell is purged. A later write opens a new incarnation with a new `inserted_at`, and account reads return it as `insertion_date`. | `account-incarnations-benchmark.md:7-19`, `a6ceba9403` (#2529, 2026-12-11), **not in rc.6** | Read in the code, not probed |

### Integration test

`TestIntegration_OpenItemsQuery` in
[internal/ledger/open_items_it_test.go](../../internal/ledger/open_items_it_test.go) builds a ledger
with an EPHEMERAL account type `clearing:{state}:{item}`, a NORMAL type `nrm:{state}:{item}`, a
`datetime` key `entered_at` with its index, and the account-asset index. It runs the deadline query of
this design (address prefix, `entered_at <= now - 24h`, `has asset EUR/2`) and the query for undated
items. It reads which purge behavior the Ledger has from the `released` item, then expects that
behavior everywhere.

| Item | History | Up to rc.6 and main `5df003428` | With #2779 |
|---|---|---|---|
| `openold` | funded, entered 72 h ago | late, 2500 | same |
| `openrecent` | funded, entered 1 h ago | on time | same |
| `released` | funded, fully drained | no match, metadata kept | no match, account gone |
| `partial` | 2,500 in, 1,000 out | late, 1500 | same |
| `reentered` | drained, then funded 700, no new date | **late** on its old date, 700 | **undated**, 700 |
| `redated` | drained, then funded 700 with a new date | on time | same |
| `undated` | funded, never dated | undated, 2500 | same |
| `misdated` | funded, dated `soon` | undated, 2500 | same |
| `datedfirst` | dated 72 h ago, then funded | **late**, 2500 | **undated**, 2500 |
| `otheronly` | holds `USD/2` only | no match | same |
| `sametx` | funded and drained in one transaction | no match | same |
| `normalzeroed` (NORMAL) | drained to zero | matches, zero cell kept, 0 | same |

Without `has asset`, the released items match the deadline query up to rc.6. With #2779 they do not,
but `otheronly` and `normalzeroed` still do.

Runs on 2026-12-16, three times each, all passing:

- a native build of Ledger main `5df003428`;
- the `v3.0.0-rc.6` binary (the CI pin);
- a native build of #2779 at `c106548ca`, before its merge;
- a native build of main `78fa59de3`, which holds the merged #2779. Same results as the PR build.

A run on 2026-12-15 found a protocol drift that this design does not depend on. On main `22c7a2047`,
`DiscoveryResponse.server_info` moved from field 2 to field 1 (`6ff777ab0c`, #2734) while
`grpcprotocol.Version` stays `40`. Reconciliation's vendored rc.6 protos then read an empty
protocol revision, and `TestIntegration_ProtocolVersionMatchesServer` fails on main. This is the
RC.7 break that AGENTS.md lists under Known traps: the per-RPC gate does not catch it.

## What the Ledger must offer

Needed, and present from `v3.0.0-rc.6`:

- `has asset` with the current-cell meaning, and its index on the customer's ledger;
- integer ranges on declared, indexed `datetime` keys;
- `and` across an address prefix, a metadata range and `has asset`;
- volumes on listed accounts.

Asks that would make the template simpler or cheaper, none blocking:

1. **A filterable incarnation date on accounts.** For an EPHEMERAL state account, the incarnation's
   `inserted_at` is the entry into the state, written by the Ledger. It is new at every re-entry,
   which fixes the re-entry case with no client write, and no item could be undated. If accounts could filter on it, the card
   clearing book would need no `metadata[time]`, no declared type and no index. Today it is readable, not
   filterable, and only on main after rc.6. It is the write time of the proposal, not a transaction
   date, so a backdated import would show a later entry.
2. **A count without listing.** A count of matched accounts would give the verdict and the count of
   an over-budget segment without reading it.
3. **A balance predicate on account queries (EN-1972).** It would let NORMAL books drop drained items
   in the query. EPHEMERAL books do not need it.
4. **A datetime operand for ranges**, so a filter can say `metadata[time] < 2026-12-14T00:00:00Z`.
   It would make `ledgerFilter` readable without converting microseconds.

## Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| D1 | Where a calendar lives: inline in the spec, a named entity, built-in calendars, or out of scope. | Inline (option A), with a required `validThrough` that fails the run when it is past. |
| D2 | The business-day convention: due by the end of business day `E + N`, or `N` business days at the same time of day. | End of business day `E + N` (T+N settlement). |
| D3 | Per-state limits: one rule with a segment table, or one rule per state. | One rule per severity level, each with its table. Per-segment severity is later work. |
| D4 | Groups as evidence only, or as fingerprints with a group cap. | Evidence only. A per-group alert is a declared segment. |
| D5 | Push `has asset` always (the customer builds the index), or make it optional for ledgers without it. | Always. Rule creation names the missing index, as it does for a metadata key. #2779 does not change this: rc.6 needs it to drop released items, and after #2779 it still drops accounts that hold another asset only. It becomes redundant only for EPHEMERAL accounts with one asset, and the template cannot know that from the query. |
| D6 | The read path: plumb account volumes into `engine.Account` for this template, and add `has asset` to the query translation only, not to the public query dialect. | Yes to both, built since as `ListHoldings` for `account_differences`. The public dialect can follow if a rule needs `has asset` in its own query. |
| D7 | Grace on a `due` key: the segment limit applies to the fallback only, or a separate `grace` field. | A separate optional `clock.grace`, so `limit` always means "time allowed after entry". |
| D8 | `ledgerFilter` in the Ledger's text form (a formatter in reconciliation) or its JSON form. | Text form. It is what an operator pastes into the Ledger console. |
| D9 | When `open_items` ships: phase 4 with `stale_holds` (P7), or earlier for the customer behind PROD-17. | Phase 4, replacing `stale_holds` rather than adding beside it. Ledger rc.6 is enough. |
| D10 | A Ledger ticket for the filterable incarnation date (ask 1). | Raise it with the Ledger team as a question, comment only, after D9. #2779 makes it more useful: the date would replace metadata that the purge removes. |
| D21 | An open item with no readable entry time: fail its segment, fail the run, or a separate outcome. D11 to D20 are in [account-differences.md](./account-differences.md#decisions-for-the-owner). | Fail the segment's outcome, with its own count (see [Items with no entry time](#items-with-no-entry-time)). |

Questions for the customer, through product: the type and index of `metadata[time]`, whether every
posting into a state writes it, the calendar (time zone and holidays) behind "business day", and
whether a merchant or scheme key exists on the item accounts for grouping.

## Not in this design

- Writing anything to the monitored ledger. Write-offs, releases and markers stay on the customer's
  side.
- A list of the late items as they were at the run. That is the ADR-005 result store (EN-2324).
- Per-item alerts on age. An alert per account on the amount is
  [account-differences.md](./account-differences.md), which also shows the two rules side by side.
- An expression language. Every limit, calendar and grouping is a typed field.
