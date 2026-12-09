# Alert period model

> Why a reconciliation alert is scoped to a **period**, not an immortal
> `(rule, fingerprint)` row — and how that's implemented.

## The problem

An alert's dedup identity used to be `(rule_id, fingerprint)`, a single row that
opened, resolved, and **reopened in place forever**. The fingerprint identifies
*what* is wrong (e.g. `asset:USD/2`); see [api.md §Alerts](api.md). That immortal
row has two failure modes for reconciliation:

1. **It masks past issues.** Reconciliation is *periodic*: "March is reconciled"
   is a permanent claim about a closed accounting period. If a discrepancy
   existed in March, that fact must survive even after the same fingerprint goes
   green later. An immortal alert that flips back to RESOLVED lets a later green
   state hide that an earlier period was red — you can look clean for the
   duration of an audit and fall off again afterwards (cf. Wirecard). The
   discrepancy, and the adjustment that justified it, must stay on the record
   for *their* period.
2. **It conflates distinct incidents.** A USD/2 break in March and an unrelated
   USD/2 break in November are different business events with different root
   causes — not "the same problem recurring." One immortal timeline fuses them,
   muddying per-incident metrics and ownership.

## The decision

Scope the alert's dedup **identity by period**:

```
identity = (rule_id, fingerprint, period_id)
```

- The **fingerprint stays structured** ("what is wrong") — the period is a
  *separate field*, not fused into the fingerprint hash. This is the key to
  not "restricting the model": you can still `GROUP BY` the fingerprint across
  periods to ask family-level questions ("has USD/2 been problematic for six
  months?") while each `(fingerprint, period)` is its own immutable case.
- A new period opens a **fresh case** (new alert id, `opened` — not a reopen of
  a prior period's). Past periods are immutable historical record.
- Reopen-in-place is **bounded to within a period** — the period *is* the flap
  window. No separate time-based reopen timer is needed.

### What we deliberately did **not** build (yet)

- **A two-table issue + episode model.** `unique(issue_id, period_id)` is the
  same dedup as `unique(rule_id, fingerprint, period_id)` plus a materialized
  parent row. A parent "issue" entity only earns its keep once the *family*
  needs its own mutable state (owner, mute, cross-period SLA). Operators work
  *periods* today ("get April green"), so the family is a reporting lens — a
  `GROUP BY`, not a table. The alert row is effectively the episode; an `issues`
  table can be backfilled later without a painful migration.
- **A `scope_type` taxonomy** (instant / run / rolling-window / …). One periodic
  derivation covers V1; the period is a generic string field that generalises
  when a genuinely non-periodic rule appears.

## The mechanism

### 1. Rule period type → period id

A rule declares a **period type** ([models.PeriodType](../../internal/models/rule.go)),
which sets how long a reconciliation period is. This is *not* how often the rule
runs — that is its `schedule`, and the two are independent (an hourly schedule
with a `monthly` period type is normal):

| Period type | `period_id` for a PIT of 2026-03-15T10:30Z | Meaning |
|---|---|---|
| `continuous` *(default)* | `continuous` | Live monitoring — one unbounded scope; reopens in place forever. |
| `daily` | `2026-03-15` | One case per UTC calendar day. |
| `weekly` | `2026-W11` | One case per ISO week (ISO year + week number). |
| `monthly` | `2026-03` | One case per UTC calendar month. |

`PeriodType.PeriodID(pit)` is **deterministic**: any instant in the same bucket
yields the same id, so re-evaluating a period *continues* its existing case
rather than spawning a new one. Bucketing is **UTC-only**, with no per-tenant
timezone or fiscal calendar — a known V1 simplification (a late-March instant in
a western zone buckets to April).

### 2. Evaluation derives and threads the period

`PortService.run` ([port_eval.go](../../internal/api/service/port_eval.go)) computes
`rule.PeriodType.PeriodID(at)` once and puts it in the `alertlife.Run` of the
evaluation, on demand (`alertlife.Evaluate`) and on a scheduled tick
(`alertlife.TickPlan`). `at` is the service's clock when the evaluation runs,
which is its **read time**: the ledger reads are **live** (see
[ADR-003](../prd/adr-003-checkpoint-anchor-and-crosscheck.md)), so `at` buckets
the period and stamps the capture. A caller cannot choose it:
`POST /rules/{id}/evaluate` has no `at` parameter (RFC 0022). A scheduled run keeps the
cron instant it came due at only as the tick's name (`lastTick`); its capture
belongs to the period of its read time, even when a late tick runs after a
cut-off.

The planner (`alertlife.Plan`) loads only the rule's alerts **of that period** and
plans against them:

- **Identity.** The alert's key is `(rule, period, fingerprint)`, so its account is
  `alert:rule:{id}:per:{period}:fp:{hash}`. The period is a segment of the address
  and a projected field (`periodID` in the API).
- **Open / occurrence / reopen.** The first failure in a period opens the alert
  (`OPENED_ALERT`); a later one is an occurrence (`UPDATED_ALERT`); a failure after
  a resolution *in the same period* reopens it (`REOPENED_ALERT`, reason
  `failed_again`). A failure in a *new* period opens a fresh alert.
- **Resolution is scoped to the period.** A passing fingerprint, or one the
  evaluation no longer reports (`not_reported`), closes its case for *this* period
  only; alerts of other periods never move. This is the anti-"cook the books"
  guarantee: running April green leaves March's open case exactly as it was.

<a id="3-engine-health-alerts-stay-continuous"></a>
### 3. Meta-alerts live in the period `meta`

The meta-alerts are operational — "the check couldn't run", not "March didn't
reconcile" — so they are filed in the reserved period `meta`, whatever the rule's
period type:

- `evaluation.failed`: the sources could not be read or evaluated (resolver
  timeout, budget exceeded, unknown template kind).
- `alert.cap`: an evaluation planned more alert writes than the cap, or more
  metadata than one Ledger batch carries, so no data alert moved.

The next successful run resolves them. Being outside every reconciliation period,
they never count against a period's status. No evaluation can use the period
`meta`: the planner refuses it.

### 4. Period reconciliation status

The product's headline question — *"is March green?"* — is **green ⇔ zero
active (OPEN/ACKNOWLEDGED) alerts** in the period. Read it with `GET /alerts`, twice:
`periodID` with `status: OPEN`, then with `status: ACKNOWLEDGED` (the filter is in
[api.md](./api.md#get-alerts--list)). Filters support `$match` and `$and` only, so
there is no single `$or` query. The rules list's `alerts` tally does not answer it:
it counts every period of the rule. An accepted alert is not active.
Resolved/accepted alerts don't count against it but remain on record, so a
period that went green stays auditable: the resolved cases (and the
adjustments that justified them) are still there. If an adjustment later looks
questionable, the proof that there *was* an issue is preserved. (A dedicated
period-status endpoint can wrap this when a UI needs it — deferred until then
rather than shipping an unwired method.)

## Backwards compatibility

The default period type is `continuous`, whose `period_id` is the constant
`"continuous"`. Under it, `(rule_id, fingerprint, "continuous")` is exactly the
old `(rule_id, fingerprint)` dedup — so the migration is **behaviour-preserving**
for existing rules and rows. Periodic scoping is **opt-in per rule**.

> **Open product decision.** The default is `continuous` to keep this change
> additive. The product framing ("reconciliation is periodic") arguably wants
> `monthly` as the default for reconciliation rules — that's a one-line flip
> (`PortService.CreateRule`), deferred pending the team's call.

## Trade-offs & known edges

- **A `daily` period type churns persistent breaks.** A break that persists five days
  becomes five daily cases. For reconciliation that's *correct* — each day
  independently certifies — but it's a conscious choice, the opposite of what
  you'd want in ops monitoring (where it would be noise).
- **UTC period boundaries** (see above).
- **No cross-period rollup entity** — answered by query today; promote to an
  `issues` table if/when family-level management is needed.

## Interaction with webhooks

`periodID` rides on the alert in every [alert event](api.md#alert-events-on-the-broker)
payload (`OPENED_ALERT`, `UPDATED_ALERT`, `REOPENED_ALERT` and the others), so
consumers can route and aggregate by period. `REOPENED_ALERT` means a
*within-period* reopen; the same fingerprint failing in a new period is a fresh
`OPENED_ALERT`. Meta-alerts carry `periodID: "meta"`.

## Code map

| Concern | Location |
|---|---|
| `PeriodType` + `PeriodID` derivation | [internal/models/rule.go](../../internal/models/rule.go) |
| `period_id` on the alert | [internal/models/alert.go](../../internal/models/alert.go) |
| Period-scoped dedup, resolution, meta-alerts (`MetaPeriod`) | `AlertKey`, `Load`, `Plan` in [internal/controlstate/alertlife/plan.go](../../internal/controlstate/alertlife/plan.go) |
| Period derivation + threading | `PortService.run` in [internal/api/service/port_eval.go](../../internal/api/service/port_eval.go) |
| `periodType` on create | `PortService.CreateRule` in [internal/api/service/port_rule.go](../../internal/api/service/port_rule.go) |
| Storage | the period is a segment of the alert's control-ledger address, `alert:rule:{rule}:per:{period}:fp:{fp}` in [internal/controlstate/ledgerstate/layout.go](../../internal/controlstate/ledgerstate/layout.go) |
