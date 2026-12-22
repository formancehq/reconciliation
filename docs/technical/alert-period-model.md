# Alert period model

This page explains why an alert belongs to a reconciliation **period**, and how the period is
derived, stored and read.

## Why alerts have a period

An alert is identified by its rule, its fingerprint and its period:

```text
identity = (rule, fingerprint, period)
```

The fingerprint says *what* is wrong, for example `asset:USD/2` (see [api.md](api.md#alerts)). An
identity of `(rule, fingerprint)` alone, with one alert that reopens in place forever, fails
reconciliation in two ways:

1. **It masks past issues.** "March is reconciled" is a permanent claim about a closed accounting
   period. If a discrepancy existed in March, that fact must survive when the same fingerprint passes
   later. With a single alert, a later pass hides that an earlier period failed: a book can look
   clean for the duration of an audit and fail again afterwards.
2. **It conflates distinct incidents.** A USD/2 break in March and an unrelated USD/2 break in
   November have different causes. One timeline for both blurs ownership and per-incident metrics.

Three properties follow from the identity:

- The period is a field of its own, not part of the fingerprint. A client can still group alerts by
  fingerprint across periods.
- A new period opens a **new alert**, with a new ID. An evaluation never moves the alerts of another
  period. A person's action, the expiry of an acceptance or the rule's deletion still can.
- A reopen in place happens within a period only. The period bounds flapping, so there is no separate
  reopen timer.

### Alternatives not chosen

- **A parent entity per `(rule, fingerprint)`, with one episode per period.** It deduplicates the same
  way, and adds an entity that is only useful when the family needs state of its own, such as an owner
  or a mute across periods. Today the family is a way to group alerts, not a record.
- **A taxonomy of scopes** (instant, run, rolling window). One derivation from the period type covers
  every template.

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
timezone or fiscal calendar: a late-March instant in a western zone belongs to April.

### 2. Evaluation derives and threads the period

`alertlife.Load` ([plan.go](../../internal/controlstate/alertlife/plan.go)) computes
`PeriodType.PeriodID(at)` from the rule it reads, on each attempt of the
evaluation, on demand (`alertlife.Evaluate`) and on a scheduled tick
(`alertlife.EvaluateTick`). `at` is the service's clock when the evaluation runs,
which is its **read time**: the ledger reads are **live** (see
[ADR-003](../prd/adr-003-checkpoint-anchor-and-crosscheck.md)), so `at` buckets
the period and stamps the capture. A caller cannot choose it:
`POST /rules/{id}/evaluate` has no `at` parameter (RFC 0022). A scheduled run keeps the
cron instant it came due at only as the tick's name (`lastTick`); its capture
belongs to the period of its read time, even when a late tick runs after a
cut-off. A re-plan after a conflict reads the rule and the sources again and keeps `at`, so the
period is the same unless the rule's period type changed; the capture's `readStartedAt` and `readEndedAt` give the actual read.

`alertlife.Load` reads the rule's active alerts **of that period** only (open, acknowledged or accepted), and
none when the rule's gauge counts none. `alertlife.LoadFailing` adds the resolved alerts that fail again, and
`alertlife.Plan` plans against them:

- **Identity.** The alert's key is `(rule, period, fingerprint)`, so its account is
  `alert:rule:{id}:per:{period}:fp:{hash}`. The period is a segment of the address
  and a projected field (`periodID` in the API).
- **Open / occurrence / reopen.** The first failure in a period opens the alert
  (`OPENED_ALERT`); a later one is an occurrence (`UPDATED_ALERT`) when its evidence or
  amount changed, and records nothing otherwise; a failure after
  a resolution *in the same period* reopens it (`REOPENED_ALERT`, reason
  `failed_again`). An accepted alert reopens with `amount_changed` or `acceptance_expired`. A failure in a *new* period opens a fresh alert.
- **Resolution is scoped to the period.** A passing fingerprint, or one the
  evaluation no longer reports (`not_reported`), closes its case for *this* period
  only; an evaluation never moves the alerts of other periods. This is the anti-"cook the books"
  guarantee: running April green leaves March's open case exactly as it was.

<a id="3-engine-health-alerts-stay-continuous"></a>
### 3. Meta-alerts live in the period `meta`

The meta-alerts are operational — "the check couldn't run", not "March didn't
reconcile" — so they are filed in the reserved period `meta`, whatever the rule's
period type:

- `evaluation.failed`: the sources could not be read or evaluated (resolver
  timeout, budget exceeded, unknown template kind), the planner cannot use the outcomes (a fingerprint
  reported twice, an amount that is not an integer), or the control ledger refused the result for good.
- `alert.cap`: an evaluation planned more opens and reopens than the cap, or more
  metadata than the planner's byte budget, so no data alert moved.

The next run that completes resolves `evaluation.failed`, whatever its verdict. The
next run under the cap resolves `alert.cap`. Being outside every reconciliation period,
they never count against a period's status. No evaluation can use the period
`meta`: the planner refuses it.

### 4. Period reconciliation status

A period is **green** when it has no active alert, open or acknowledged. Read it with one
`GET /alerts` filtered on `periodID`: without a `status` key, the list is the active view (the filter
is in [api.md](./api.md#get-alerts--list)). Add `ruleID` for one rule. The rules list's `alerts` tally does not answer the
question, since it counts every period of the rule.

Green does not prove that a check ran: a period that was never evaluated, or whose runs all failed or
were capped, has no active alert either. Read the period's last capture
(`GET /rules/{id}/captures` filtered on `periodID`) and the rule's alerts in `meta`.

Resolved and accepted alerts do not count against a period, and they stay on record with the
resolution that closed them. A period that went green stays auditable.

## The default period type

The default is `continuous`, whose period is the constant `continuous`: one alert per
`(rule, fingerprint)`, which reopens in place. Periodic scoping is chosen per rule, with `periodType`
at creation.

## Trade-offs

- **A `daily` period type repeats a persistent break.** A break that lasts five days gives five
  alerts. Each day is certified on its own, which is right for reconciliation and noisy for
  operational monitoring.
- **Period boundaries are in UTC**, as described above.
- **No entity spans periods.** A question across periods is answered by a query.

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
| Period-scoped dedup, resolution, meta-alerts (`MetaPeriod`) | `AlertKey`, `Load`, `LoadFailing`, `Plan` in [internal/controlstate/alertlife/plan.go](../../internal/controlstate/alertlife/plan.go) |
| Period derivation + threading | `alertlife.Load` in [internal/controlstate/alertlife/plan.go](../../internal/controlstate/alertlife/plan.go) |
| `periodType` on create | `PortService.CreateRule` in [internal/api/service/port_rule.go](../../internal/api/service/port_rule.go) |
| Storage | the period is a segment of the alert's control-ledger address, `alert:rule:{rule}:per:{period}:fp:{fp}` in [internal/controlstate/ledgerstate/layout.go](../../internal/controlstate/ledgerstate/layout.go) |
