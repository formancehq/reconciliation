# API Reference

Reconciliation exposes one API surface: `/rules` and `/alerts`, on the auth scopes
(`reconciliation:read`, `reconciliation:write`) and the `ErrorResponse` shape described below. It
serves no audit route and no route on the data ledgers: a UI reads those through the Ledger API,
with the user's own token.

The scope follows the HTTP method: a `GET` needs `reconciliation:read` or `reconciliation:write`,
any other method needs `reconciliation:write`, `POST /rules/preview` included although it writes
nothing. go-libs checks it when `--auth-check-scopes` is set, which the Operator does by default in
a Stack with Auth (`AUTH_CHECK_SCOPES=true`, `AUTH_SERVICE=reconciliation`); without it, any valid
token reaches every route. `openapi.yaml` declares the scope of every operation, and
`TestContractScopesMatchTheMethodRule` keeps it equal to the method rule. `/_healthcheck` and
`/_info` need no token.

The service behind these routes is `PortService`
([internal/api/service/port.go](../../internal/api/service/port.go)). It stores everything on the
control ledger, one account per entity, and every write is one unit of work. The layout is in
[architecture.md](./architecture.md#the-control-ledger-data-model). Alert events go out through
an outbox relay (see [Events](#events)). There is no evaluation resource: each evaluation writes
an immutable capture, read from the rule's `/captures` endpoint. OpenAPI lives in
[openapi.yaml](../../openapi.yaml).

An answer about one rule, alert or preview comes as `{"data": {…}}`; a list comes as
`{"cursor": {"pageSize", "hasMore", "next", "data": […]}}` (see [Filtering lists](#filtering-lists)). The
examples below show what is inside `data`.

---

<a id="v1v2-coexistence"></a>
## One contract

`/rules` and `/alerts` are the only routes, with no version prefix, and no resource carries a
contract version. Every template uses named sources.

A persisted rule that names a template kind this build does not have is not rewritten: it evaluates
to an ERROR whose capture says in `error` that the kind is unavailable, and the `evaluation.failed` meta-alert opens. This covers the
positional kinds `ledger_invariant`, `account_threshold` and `source_parity`. Captures, alerts and
accepted evidence snapshots keep the shape they were written with. See
[ADR-004](../prd/adr-004-multi-source-comparisons.md).

---

## Creating a rule, by template

The examples below show each multi-source kind; the fields every rule
shares (severity, period type, schedule) are in [Rules](#rules).

### Create a balance equation

`POST /rules`

```json
{
  "name": "cash-plus-receivable-equals-obligation",
  "templateKind": "balance_equation",
  "templateSpec": {
    "sources": [
      { "id": "cash", "ledger": "main", "query": { "$match": { "address": "cash:*" } }, "asset": "USD/2" },
      { "id": "receivable", "ledger": "main", "query": { "$match": { "address": "receivable:*" } }, "asset": "USD/2" },
      { "id": "obligation", "ledger": "control", "query": { "$match": { "address": "liability:*" } }, "asset": "USD/2" }
    ],
    "terms": [
      { "source": "cash", "coefficient": 1 },
      { "source": "receivable", "coefficient": 1 },
      { "source": "obligation", "coefficient": -1 }
    ]
  },
  "severity": "high",
  "periodType": "daily"
}
```

Evaluation evidence uses
`schemaVersion: 2`, `operation: "balance_equation"`, named source values/contributions, residual,
absolute residual, and the tolerance applied to that asset.

**Tolerances.** `balance_equation` and `source_consensus` take `tolerances`, a map from an asset
code to an integer in that asset's minor units (`{"USD/2": "100"}` is $1.00). An asset without an
entry is checked exactly, and there is no default (RFC 0022). The key is never `*`; with a source
naming a fixed asset, a key for any other asset is refused. A scalar `tolerance` is refused with a
message that names `tolerances`.

**Strict bodies.** Every request body and template spec refuses a field it does not know
(`400`), so a misspelled or retired field fails instead of being ignored. A body above 1 MiB is
refused too. A request without a body reads as
`{}`, so it is refused only when the operation requires a field.

### Create exchange-rate bounds

`POST /rules`

```json
{
  "name": "eur-usd-valuation-band",
  "templateKind": "exchange_rate_bounds",
  "templateSpec": {
    "sources": [
      { "id": "eur", "ledger": "treasury", "query": { "$match": { "address": "position:eur" } }, "asset": "EUR/2" },
      { "id": "usd", "ledger": "treasury", "query": { "$match": { "address": "valuation:usd" } }, "asset": "USD/2" }
    ],
    "baseSource": "eur",
    "quoteSource": "usd",
    "rate": { "target": "1.10", "toleranceBps": 25 }
  }
}
```

The observed rate means quote major units per base major unit. Bounds are inclusive and evaluated by
exact `big.Int` / `big.Rat` arithmetic; JSON decimal strings are never
converted to binary floating point. A zero base produces a normal failed outcome with
`undefinedReason: "base_balance_zero"`.

### Create source consensus

`POST /rules`

```json
{
  "name": "usd-record-consensus",
  "templateKind": "source_consensus",
  "templateSpec": {
    "sources": [
      { "id": "subledger", "ledger": "main", "query": { "$match": { "address": "customers:total" } }, "asset": "USD/2" },
      { "id": "processor", "kind": "account_metadata", "ledger": "processor", "query": { "$match": { "address": "reported:balance" } }, "metadataKey": "reported_balance", "asset": "USD/2" },
      { "id": "bank", "kind": "account_metadata", "ledger": "bank", "query": { "$match": { "address": "statement:closing" } }, "metadataKey": "closing_balance", "asset": "USD/2" }
    ],
    "tolerances": { "USD/2": "100" }
  }
}
```

Consensus passes only when every declared source is present and the widest balance spread is within
tolerance of its asset. Evidence names the minimum and maximum sources and lists missing source IDs.

### Create portfolio coverage bounds

`POST /rules`

```json
{
  "name": "liquid-reserve-coverage",
  "templateKind": "coverage_ratio_bounds",
  "templateSpec": {
    "sources": [
      { "id": "cash", "ledger": "treasury", "query": { "$match": { "address": "assets:cash:*" } }, "asset": "USD/2" },
      { "id": "securities", "ledger": "treasury", "query": { "$match": { "address": "assets:securities:*" } }, "asset": "USD/2" },
      { "id": "liabilities", "ledger": "main", "query": { "$match": { "address": "liabilities:customers:*" } }, "asset": "USD/2" }
    ],
    "numeratorTerms": [
      { "source": "cash", "coefficient": 1 },
      { "source": "securities", "coefficient": 1 }
    ],
    "denominatorTerms": [
      { "source": "liabilities", "coefficient": 1 }
    ],
    "ratio": { "min": "1.00", "max": "1.20" }
  }
}
```

Every source is assigned exactly once to a signed portfolio. Evidence preserves both totals, every
contribution, and the exact reduced ratio. A zero or negative denominator, or a source that
reports nothing, is a typed failed outcome.

### Account differences

```json
{
  "name": "Settled batches are at zero",
  "templateKind": "account_differences",
  "templateSpec": {
    "accounts": {
      "id": "batches",
      "ledger": "settlement",
      "query": { "$match": { "address": "batch:*" } },
      "asset": "EUR/2"
    },
    "limit": { "bps": 10, "of": "reportedAmount" },
    "alertPer": "account",
    "contextKeys": ["network"]
  }
}
```

Each account is checked alone, so two opposite differences never cancel out. By default
(`"alertPer": "rule"`) the rule opens one alert, which carries figures and names no account. With `"account"`,
as here, each account above its limit has its own alert, which names it.

### Validation errors

Invalid specs return the `400 VALIDATION` envelope. Human wording uses the source label or
ID, and the message ends with the machine path of the field:

```json
{
  "errorCode": "VALIDATION",
  "errorMessage": "invalid spec: Source \"obligation\" is missing an asset (field: sources[2].asset)"
}
```

All source queries are validated before persistence, on create, on `PATCH` and on preview. One
empty, invalid or unindexed query, or a source on a data ledger that does not exist, rejects the entire
rule with `400 VALIDATION`, and the message names the ledger. A Ledger that stays unavailable
through the client's retries answers `503 UNAVAILABLE`, which can be retried; any other read
failure is `500 INTERNAL`. The Ledger's refusal is classified by its `ErrorInfo` reason, never by its
gRPC code alone: `INDEX_NOT_FOUND` and `FILTER_COMPILATION_ERROR` blame the query, `LEDGER_NOT_FOUND`
and `LEDGER_DELETED` the ledger, as does a bare `NotFound` (what the Ledger answers an account read
on a ledger that does not exist), and a refusal with another reason or none (a Ledger behind the
protocol gate) is a `500 INTERNAL`.

See [templates.md](./templates.md#catalog) for the complete specs, arithmetic,
fingerprints, and evidence.

Captures, alerts and `resolution.evidenceSnapshot` carry the evidence object as the template wrote
it, or its summary when it is too large to store (see
[templates.md](./templates.md#evidence-size)).

---

## Endpoints

The routes are in [`internal/api/router.go`](../../internal/api/router.go) and
[`openapi.yaml`](../../openapi.yaml). The models are in [models/rule.go](../../internal/models/rule.go),
[models/capture.go](../../internal/models/capture.go) and
[models/alert.go](../../internal/models/alert.go).

> Handler tests are in [handlers_test.go](../../internal/api/handlers_test.go). The service tests
> on the port are in [port_test.go](../../internal/api/service/port_test.go) and
> [port_coverage_test.go](../../internal/api/service/port_coverage_test.go); they cover the
> open, occurrence, auto-resolve and reopen flow these endpoints drive.

### Versions, ETags and If-Match

Rules and alerts carry a `version`: their version on the control ledger, an integer as a string.
It is also the `ETag` of `POST /rules`, `GET`, `PATCH` and every alert action, quoted (`"7"`).
Send it back in `If-Match` on `PATCH /rules/{id}`, `DELETE /rules/{id}` and the alert actions.

- Only the service checks `If-Match`, inside the write: the handlers do not check it first. A stale
  tag, or a write that lost a race to a concurrent one, answers `409 CONFLICT` with the current
  `ETag`, so the caller can reload and retry. A `409 CONFLICT` from `POST /rules/{id}/evaluate`
  carries no `ETag`.
- A weak tag (`W/"3"`) and a bare one (`3`) are accepted like `"3"`.
- `If-Match: *` (a bare star) or no header skips the check. A quoted `"*"` and an empty tag
  (`""`, `W/""`), such as a client's lost `ETag`, match no version: they answer `409 CONFLICT`
  with the current `ETag`, like any stale tag (RFC 9110, section 13.1.1). A `PATCH` without `If-Match` still expects the
  version it was built on, so a concurrent change answers `409` and is never overwritten.
- `If-Match` stays optional on the alert actions too, by choice. Without it, an
  action applies to the alert as the service reads it at that moment: it still expects that
  version, so a concurrent write answers `409`, and the alert's status still has to allow the
  action (`409 INVALID_TRANSITION`). What it does not check is that the alert is still the one
  the caller saw: a resolve sent for an alert that was resolved and reopened in between, with a
  new amount, resolves the reopened alert. A client that acts on what it displayed, the console
  included, sends the version it read in `If-Match`.
- A tag that is not a version never matches.
- An evaluation that finds the same gap again writes nothing on the alert, so its version stays. One
  that finds another gap (the evidence or the amount changed) is an occurrence and takes a new
  version: an action based on the previous read answers `409`, so nobody accepts an amount they did
  not see. The client reads the alert again and decides on the current gap. A meta-alert has no gap to
  compare: every run that fails the same way takes a new version of it.

### Idempotency-Key

`POST /rules`, `PATCH /rules/{id}`, `POST /rules/{id}/evaluate` and the five alert actions take an
`Idempotency-Key` header: one value of 1 to 256 visible ASCII characters, or `400 VALIDATION`.
Preview writes nothing and `DELETE` is idempotent by itself, so neither takes one. The key is
scoped by caller (the token subject) and operation; the request it guards is its path, query,
`If-Match` and body, the JSON body by content (key order and spacing do not count).

- The same key with the same request runs nothing again, even after a lost response. It answers
  with `Idempotent-Replay: true` and the operation's success status (`201` for `POST /rules`,
  `200` otherwise), with what the request acted on as it is now, read like a `GET`: the rule
  with its `ETag`, the alert with its `ETag`, or the capture of that evaluation. If the entity
  changed since, the replay shows the change; if it is gone, the replay answers `404`. The same
  key with another request answers `409 IDEMPOTENCY_KEY_REUSED`.
- A success with nothing to change (a `PATCH` equal to the rule, an unsnooze of an alert not
  snoozed) is replayed like a write.
- A refusal or an error keeps nothing: the same request with the same key runs again, on the state
  it finds. A resolution refused because the gap is still there succeeds once the correction is
  booked. A client that must act only on the version it read sends `If-Match`: a stale one is
  refused again.
- Two requests with one key at once run once: the second writes nothing and answers as a
  replay of the first.
- Keys are kept as long as the control ledger, at least the 24 hours the contract promises.

How it is stored is in [ledger-v3-storage.md](./ledger-v3-storage.md#idempotency-key-markers).

### Filtering lists

`GET /rules` and `GET /alerts` take one filter, as JSON in the `query` parameter. They read only
`query`, `pageSize`, and `cursor`. Any other parameter returns `400 VALIDATION`, so
`GET /alerts?status=OPEN` fails instead of returning every alert.

URL-encode the filter:

```bash
curl -G "${RECON_URL:-http://localhost:8081}/alerts" --data-urlencode 'query={"$match":{"status":"OPEN"}}'
```

You can also send the filter as the JSON body of the `GET`. When the body is not empty, the server
reads the body and ignores `query`.

A filter is exact matches joined by `$and`. Nothing else is supported
([`matchConditions`](../../internal/api/service/port_rule.go)):

| Operator | Meaning | Example |
|---|---|---|
| `$match` | The key equals the value. | `{"$match": {"status": "OPEN"}}` |
| `$and` | All of a list of filters. | `{"$and": [{"$match": {"ruleID": "…"}}, {"$match": {"status": "OPEN"}}]}` |

An `$and` that matches one key against two different values matches nothing: the list is empty.
At most 10 `$and` nest inside one another; a deeper filter answers `400 VALIDATION`.
The same value twice is one filter. Every key is still checked, so an unknown key returns
`400 VALIDATION` even then.

`$or`, `$not` and the comparisons (`$gt`, `$gte`, `$lt`, `$lte`) return `400 VALIDATION`, and so
do the datetime keys. To filter on two keys, put each in its own `$match` and join them with
`$and`.

The server returns `400 VALIDATION` for an unknown key. Each endpoint lists its keys below. The
match is exact, on an indexed metadata field of the control ledger.

Every list pages on the control ledger: a request reads one ledger page, never the whole list, and
`next` carries the ledger's own cursor. A list pages forward only: a client that shows a previous
page keeps the cursors it used. `next` is absent on the last page. The `next` cursor carries the filter, so later
pages stay filtered. When you pass `cursor`, the server ignores `query`, `pageSize`, and the body;
a cursor the ledger cannot read returns `400 VALIDATION`. A cursor belongs to the list that returned
it, for one rule or alert: any other list refuses it with `400 VALIDATION`. `pageSize` is 15 by default and at most 100: a larger
value reads as 100, and the page's `pageSize` says so, as in go-libs and the Ledger. `0`, or a
value that is not a positive integer, returns `400 VALIDATION`.

### Rules

#### `POST /rules` — create

```json
{
  "name": "trust-account-integrity",
  "templateKind": "balance_equation",
  "templateSpec": {
    "sources": [
      { "id": "held",       "ledger": "main", "query": { "$match": { "metadata[trust]": "held" } },       "asset": "USD/2" },
      { "id": "obligation", "ledger": "main", "query": { "$match": { "metadata[trust]": "obligation" } }, "asset": "USD/2" }
    ],
    "terms": [
      { "source": "held",       "coefficient":  1 },
      { "source": "obligation", "coefficient": -1 }
    ]
  },
  "schedule": { "kind": "on_demand" },
  "severity": "high",
  "periodType": "monthly",
  "labels": { "team": "treasury", "env": "prod" }
}
```

Returns `201` and the rule, with its `id` (a UUIDv7), its `version` and its `ETag`. A rule is on
unless `enabled` is `false`. `severity` defaults to `medium`. Validation failures return
`400 VALIDATION`, for example an unknown `templateKind` or an invalid spec. Create and `PATCH`
share the rule checks: `name` is not empty, `severity` is one of `info`, `low`, `medium`, `high`,
`critical`, and `schedule.kind` is `on_demand` or `cron`, with a valid cron `expr` that fires
(`0 0 30 2 *`, February 30th, never does): five fields or a calendar descriptor such as `@daily`,
never `@every`. A `tz` is an IANA time zone, UTC when empty, read apart from `expr`: `Local`, the
host's zone, is refused, and `expr` may not name a zone of its own (`CRON_TZ=`, `TZ=`). A cron at a
fixed hour fires once a day across its clock changes (see `scheduler.md`). A body that is
not JSON, or that names a field the rule does not have, returns `400 VALIDATION` with `details`
`body`.

The rule and its sequence (`eval:rule:{id}`) are created in one unit of work
(`rulelife.Create`), with a `rule.created` record that carries the revision and a snapshot.

`periodType` (`continuous` *(default)* · `daily` · `weekly` · `monthly`) sets **how long a reconciliation period is**: it scopes each failing fingerprint into a period, so a March break and an April break are distinct, independently-closable cases and resolving April never rewrites March. `continuous` keeps a single ongoing case per fingerprint (live monitoring). It is not how often the rule runs — that is `schedule`, and the two are independent: an hourly `schedule` with a `monthly` `periodType` is normal. The period type determines the `periodID` an alert is filed under: `monthly` yields `2026-07`. See [alert-period-model.md](./alert-period-model.md).

See [templates.md](./templates.md) for per-template spec schemas.

#### `POST /rules/preview` — test a configuration

Takes the `templateKind` and `templateSpec` a create would send, validates them as a create does
(`400 VALIDATION`, a data ledger that does not exist included; `503 UNAVAILABLE` when the Ledger
cannot be reached), and evaluates them on the current balances. It writes nothing: no rule, capture
or alert. It answers `200` with `result` (`PASS`, `FAIL` or `ERROR`), the `evidence` in the capture
format, `error` when the sources could not be read, `pit`, `startedAt` and `endedAt`. For
`account_differences`, a preview names no account with one alert per rule; with one alert per account, `evidence`
holds the summary, then one outcome per account above its limit.

#### `GET /rules` — cursor-paginated list

Deleted rules are left out. Rules are sorted newest first. Filter the list with the `query`
parameter (see [Filtering lists](#filtering-lists)). The rule keys are:

| Key | Value |
|---|---|
| `enabled` | `true` or `false`, as a JSON boolean. |
| `templateKind` | A template kind, for example `balance_equation`. |
| `id` | A rule id, exact. |

Names, labels, last verdicts, source ledgers and datetimes are not filter keys. The rules that need
attention are those with an active alert: list the alerts. An evaluation that ended in an error
opens the alert `evaluation.failed`.

This filter returns the rules that are on:

```json
{"$match": {"enabled": true}}
```

##### Liveness: `lastEvaluatedAt` / `lastVerdict` / `lastEvaluationID`

Every rule — in the list and in `GET /rules/{id}` — carries three **read-only** fields describing its
most recent evaluation, read from the rule's sequence:

| Field | Meaning |
|---|---|
| `lastEvaluatedAt` | The time of the rule's last evaluation: the `pit` of its last capture. |
| `lastVerdict` | `pass` · `fail` · `error` — `error` means the sources could not be read or evaluated (resolver timeout, budget exceeded), not a data break. |
| `lastEvaluationID` | That evaluation's ID. Its capture (`evaluationID`) and the alerts it opened, reopened or recorded an occurrence on (`lastEvaluationID`) carry the same one. An alert it resolved or found unchanged keeps the ID of its last recorded failure. |

A rule also carries `runningEvaluation` while an evaluation writes more alerts than one batch holds:
`evaluationID`, `since` (when it finished reading its sources), `alertCount`, and `interrupted`, true two
minutes later. Its alerts appear as they are written, and its capture comes last. See
[workflows.md](./workflows.md#6b-what-one-evaluation-writes).

**The three liveness fields are absent until the rule has run at least once.** A rule with no `lastEvaluatedAt` has never
been evaluated, which is *not* the same as a rule that evaluated and passed — a consumer that renders
the absence as green reports a dead scheduler as a clean book.

They exist so a caller can answer "did this rule actually run, and what did it say?" from the rules
list alone, instead of one [`GET /rules/{id}/captures`](#get-rulesidcaptures--evaluation-history-captures)
call per rule. A stack whose scheduler is down raises no alerts and otherwise looks reconciled.
`lastEvaluatedAt` is not a filter key: to find the rules that have not run since a cutoff, read
the list and compare on the client.

##### Live alert tally: `alerts`

`GET /rules` — the list only — also carries each rule's live alert counts:

```json
"alerts": { "open": 3, "acknowledged": 1, "accepted": 2 }
```

The figures span every period of the rule, meta-alerts included. They come from the rule's gauge
`pool:rule:{id}`: every status unit posted to the rule's alerts comes from it, so its balances count
them. The whole page reads its gauges in one call (`Load` on `controlstate.CountsOf`), whatever the number
of alerts. An accepted alert is still live (it reopens when its gap moves or its acceptance expires)
and counts as `accepted`; a resolved alert is in no figure.

`alerts` is **absent from `GET /rules/{id}`**, where it would buy a round trip for a number
`GET /alerts` filtered on `ruleID` already answers. Absent therefore means *not asked for* — never
zero. A rule with nothing live appears in the list with explicit zeroes. `POST /rules` and
`PATCH /rules/{id}` neither accept nor modify them.

#### `GET /rules/{id}` — fetch one

Returns the rule with its `ETag`. A deleted rule returns `404`.

#### `PATCH /rules/{id}` — partial update

Changes `name`, `templateKind`, `templateSpec`, `enabled`, `severity`, `schedule` or `labels`.
`periodType` is not editable: a `PATCH` that sends it returns `400 VALIDATION` (`unknown field`),
as the body is decoded strictly. The rule as patched is checked as on create:
a new `templateKind` or `templateSpec`, an empty `name`, an unknown `severity` or a bad `schedule`
return `400 VALIDATION`. Turning a rule on or off is an edit like the others. A new `severity` or
new `labels` reach the rule's alerts when they next open, not the alerts already open (see
[Alerts](#alerts)). A new check ends the acceptances of the rule's alerts at the next failure (see
[Business acceptance](#post-alertsidaccept--business-acceptance)).

The edit is a rule change (`rulelife.Update`, option B): it writes the rule and claims the next
version of its sequence, with a `rule.updated` record that carries the new revision, the previous
one, a snapshot and who made the change. An edit that changes nothing writes nothing. A stale `If-Match` returns
`409 CONFLICT`. Returns `200` and the rule as written, with the `ETag` of its new version: the
service reads the rule once, writes from that read, and reads again only when an evaluation moved
the rule's sequence in between (then the write is retried). The response's last evaluation is the
one read before the write; one that committed meanwhile shows on the next `GET`.

A rule that is off is not evaluated, on a schedule or on demand. Its open alerts stay open and keep
counting.

#### `DELETE /rules/{id}`

Returns `204`. The deletion is a rule change (`rulelife.Delete`): the rule and its sequence get
`state=deleted` and a `rule.deleted` record, and evaluations stop. Then a sweep
(`rulelife.CloseAlerts`) resolves the rule's open and acknowledged alerts with the resolution
`rule_deleted`, in batches of 100, and clears their snooze. Accepted and resolved alerts stay as
they are. A sweep cut short answers `503`, with a message that says the rule is deleted: send the
`DELETE` again to finish the sweep. The next startup finishes it too (`PortService.Recover`).

`DELETE` takes `If-Match`. Deleting an unknown rule returns `404`. Deleting a rule that is already
deleted returns `204` and finishes a sweep left pending. The sweep lists only the rule's open and
acknowledged alerts (a `status` filter on the Ledger), so the rule's resolved and accepted alerts
are never read. Before it, the rule's gauge (`pool:rule:{id}`) tells in one read whether any alert
is still active: a `DELETE` repeated after a finished sweep lists no alert. A `DELETE` that deletes
the rule reads it once: the deletion starts from that read and the sweep does not read it again. After the deletion,
`GET /rules/{id}` returns `404` and the list leaves the rule out, but its captures, its timeline and
its alerts stay readable.

### Evaluations

#### `POST /rules/{id}/evaluate` — run now

The request has no body field. There is no `at` parameter (RFC 0022): the sources are read
**live** (ADR-003), so the evaluation is dated by the service's clock, which is its read time, and
belongs to that time's period. A body that names a field, `at` included, returns
`400 VALIDATION` with `details` `body`. Each source is one internally consistent aggregate, and the
template's per-asset `tolerances` absorb the skew between ledgers.

The evaluation commits every alert transition, then its capture (`alertlife.Evaluate`): in one unit of
work, or in several when it moves hundreds of alerts
([workflows.md](./workflows.md#6b-what-one-evaluation-writes)). It returns `200` and the capture it committed, in the shape of
[`GET /rules/{id}/captures`](#get-rulesidcaptures--evaluation-history-captures):

```json
{
  "transactionID":   4213,
  "ruleID":          "…",
  "periodID":        "2026-06",
  "evaluationID":    "0193…",
  "templateKind":    "balance_equation",
  "verdict":         "fail",
  "trigger":         "manual",
  "capturedAt":      "…",
  "ruleRevision":    "sha256:…",
  "pit":             "…",
  "startedAt":       "…",
  "transitionCount": 1,
  "notable":         true,
  "evidence":        [ { "fingerprint": "asset:USD/2", "passed": false, "evidence": {…} }, … ]
}
```

The response is the capture as stored, so a later read and a replay under the same
`Idempotency-Key` give the same one. `evidence` lists every passing and failing fingerprint with the
values used for its verdict; a large one is kept as a summary
([templates.md](./templates.md#evidence-size)), and on an error it is `{"error": "…"}`. On an
`account_differences` rule it holds the figures of the run and names no account
([templates.md](./templates.md#6-account_differences)).
`transactionID` is the control-ledger transaction of the capture. `startedAt` and `capturedAt` are
when the read of the sources started and ended (`readStartedAt`, `readEndedAt` on the record), so
their difference is the read's duration; `pit` is the run's time, which names the period. A failure to read or evaluate the
sources is not an HTTP error: the verdict is `error`, the capture records `error` and
`failedStage`, and the `evaluation.failed` meta-alert opens. An evaluation that does not read its sources and compute within
five minutes fails the same way (`failedStage` is `read`). `verdict` is the outcome; the
capture has no separate `result`. `transitionCount` is how many alert transitions the evaluation
made, `0` when it moved none. `occurrencesUnchanged` counts the failing alerts whose evidence did not
change, which record no occurrence and send no event; it is absent when zero. `actor` is who asked for the
evaluation, absent on a scheduled one.
`notable` is true when the evaluation changed the verdict, or opened,
reopened or resolved an alert: the evaluations the timeline keeps on `view=changes`. A client knows
from the response whether that view shows the run, with no read of the timeline.

A rule that is turned off returns `409 INVALID_TRANSITION`. A deleted rule returns `404`. When another
evaluation of the rule starts before this one is complete, it replaces it: the answer is `409 CONFLICT`,
and the rule's last evaluation has the result.

#### `GET /rules/{id}/captures` — evaluation history (captures)

The immutable capture each evaluation writes (ADR-003): a record on the rule's sequence, with the
verdict, the trigger (`scheduled`, `manual`, or `resolve` for the check of a resolution), the rule
revision, the PIT and each outcome's evidence, passes included (the summary only with one alert per account). Newest first, cursor-paginated on
the control ledger. Optional `?periodID=` keeps one reconciliation period and `?verdict=` (`pass`,
`fail` or `error`) one verdict; both are filtered by the ledger, so every page is full.
`?afterTransactionID=` and `?beforeTransactionID=` keep the captures recorded strictly between two
control-ledger transactions, and `?order=asc` lists them oldest first (`desc` is the default). A
range of transaction IDs needs no index and has no window cap, unlike the timeline's dates:

- an alert's captures lie in its lives, each from an opening (or a reopening) to the resolution that
  follows. A transition and the capture of the evaluation that made it share a batch, in no promised
  order, or the capture lands in a later batch, so each bound reads the nearest capture and compares its `evaluationID`: the opening run is
  the last capture before the opening transition when it is the same evaluation, else it comes
  after; the resolving run is the first capture after the resolution when it is the same evaluation,
  else the range ends one above the resolution (a person's resolution, a deleted rule). An accepted
  alert's last life keeps the open end. The console reads its alert detail so (`listAlertCaptures`),
  instead of a continuous rule's whole history;
- a client syncs incrementally with `afterTransactionID` set to the last `transactionID` it read
  and `order=asc`.

`beforeTransactionID` must exceed `afterTransactionID` plus one (so at least 2), or the request
answers `400 VALIDATION`; `afterTransactionID=0` keeps every capture, since no capture is the
ledger's first transaction. The cursor carries every filter and the order, and its range is
checked like the query's. A deleted rule's captures stay
readable.

```json
{
  "cursor": {
    "pageSize": 15, "hasMore": false,
    "data": [
      {
        "transactionID":   4213,
        "ruleID":          "…",
        "periodID":        "2026-03",
        "evaluationID":    "0193…",
        "templateKind":    "balance_equation",
        "verdict":         "fail",
        "trigger":         "scheduled",
        "capturedAt":      "2026-03-01T00:00:00Z",
        "ruleRevision":    "sha256:…",
        "pit":             "2026-03-01T00:00:00Z",
        "startedAt":       "2026-03-01T00:00:00Z",
        "transitionCount": 1,
        "notable":         true,
        "evidence": [
          { "fingerprint": "asset:USD/2", "passed": false, "evidence": { "schemaVersion": 2, "…": "…" } }
        ]
      }
    ]
  }
}
```

An outcome's evidence above 4 KiB, and the evidence of a capture above 12 KiB, is a summary (see
[templates.md](./templates.md#evidence-size)). A capture of an `ERROR` evaluation carries
`error`, cut to 1 KiB (`alertlife.ErrorBytes`; whole in the response of the evaluation), and `failedStage`: `read` when a ledger read
failed, `commit` when the evaluation found too many alerts to open, or the control ledger refused the
result for good (for example past its metadata limits; the result is then replaced by the capture of the
refusal), `evaluate` otherwise, including outcomes the planner cannot use. The `evaluation.failed`
meta-alert returns the same `error`; the stage is on the capture whose `evaluationID` is the alert's
`lastEvaluationID`.

#### `GET /rules/{id}/timeline` — rule history

Every record on the rule's sequence, newest first, cursor-paginated on the control ledger: rule
changes (`rule.created`, `rule.updated`, `rule.deleted`), and each capture as
`evaluation.completed` followed by the alert transitions it lists (at most 50 per capture).
`pageSize` counts records, so a page with captures holds more items than that. See
[Rule timeline](#rule-timeline). A deleted rule's timeline stays readable and ends with
`rule.deleted`.

Filters, all applied on the control ledger and carried by the cursor:

| Parameter | Keeps |
|---|---|
| `view` | `all` (default) or `changes`: every rule change, and the evaluations whose verdict differs from the previous evaluation's (the first one included) or that opened, reopened or resolved an alert. A repeated pass, or a repeated failure that only adds occurrences, is hidden |
| `category` | `rule` (the rule changes) or `evaluation` (the evaluations and their alert transitions) |
| `periodID`, `verdict` | The evaluations of one period, with one verdict (`pass`, `fail`, `error`). Either one implies `category=evaluation`; with `category=rule` it answers `400` |
| `startTime`, `endTime` | What was recorded in [`startTime`, `endTime`), RFC 3339, on the control ledger's commit time. `endTime` must follow `startTime`, and needs it. A window spans 31 days at most (`api.MaxTimelineWindow`); without `endTime` it runs to the first page's time, which the cursor keeps, so `startTime` is at most 31 days old and every page reads the same window. A wider window answers `400`, and so does a cursor whose filters fail these checks: the Ledger reads the whole window of the control ledger, every rule's records included |

An unknown value answers `400 VALIDATION`. The timeline holds only the alert transitions committed
with a capture, a checked resolution included. Every other change of an alert (an acknowledgment, an
acceptance, a snooze, a resolution without a check, an expired acceptance, a deletion sweep) is on the alert's
[events](#get-alertsidevents--append-only-timeline), not here.

### Alerts

An **Alert** is the stable, deduplicated entity for one `(rule, fingerprint, period)` triple — at most one alert per triple. Within a period, a failure after RESOLVED flips status back to OPEN **in place** (same id); the same fingerprint failing in a *new* period is a fresh case (new id). For a rule with `periodType: continuous` there is a single ongoing period, so it behaves as one ongoing case per `(rule, fingerprint)`. The alert's `id` is a name-based UUID of its key, so it does not change on a reopen. See [alert-period-model.md](./alert-period-model.md).

One **meta-alert** per rule, `evaluation.failed`, lives in the period `meta`: the last evaluation gave no
verdict. Its `error` says why, for example `too many alerts to open: 230, the maximum is 200 per
evaluation`; a data alert has no `error`. The next run that completes resolves it. It is listed with the
data alerts.

#### `GET /alerts` — list

Without a `status` key, the list is the active view: the open alerts, then the acknowledged
ones. Within a status, the order is the control ledger's: by rule, then period, then
fingerprint, not by time; sort by `lastSeenAt` on the client, since the Ledger does not order a list
by a field. A page may run from the open alerts into the
acknowledged ones. Filter the list with the `query` parameter (see
[Filtering lists](#filtering-lists)). The alert keys are:

| Key | Matched | Value |
|---|---|---|
| `id` | on the ledger | An alert id. |
| `ruleID` | on the ledger | A rule id. The key is `ruleID`, as in the response. The server rejects `ruleId` with `400 VALIDATION`. |
| `status` | on the ledger | `OPEN`, `ACKNOWLEDGED`, or `RESOLVED`. Values are case-sensitive. `RESOLVED` returns resolved, then accepted alerts. Absent, the open then acknowledged alerts. |
| `fingerprint` | on the ledger | A fingerprint, for example `asset:USD/2`. |
| `periodID` | on the ledger | A period, for example `2026-03`, `continuous` or `meta`. |
| `severity` | on the ledger | `info`, `low`, `medium`, `high`, or `critical`. Another value returns `400 VALIDATION`. |
| `accepted` | on the ledger | `true` or `false`, as a JSON boolean or a string. `true` returns the alerts whose acceptance still holds: they read as `RESOLVED` with `resolution.kind = "accepted_by_business"`. With a `status` key other than `RESOLVED`, it returns nothing. `false` leaves them out, so `RESOLVED` returns the resolved alerts only. Another value returns `400 VALIDATION`. |

`accepted` lists the accepted alerts of a rule without reading every resolved alert, whose number
only grows:

```json
{"$and": [
  {"$match": {"ruleID": "…"}},
  {"$match": {"accepted": true}}
]}
```

There is no datetime key. This filter returns the open alerts of March 2026:

```json
{"$and": [
  {"$match": {"periodID": "2026-03"}},
  {"$match": {"status": "OPEN"}}
]}
```

March 2026 is green when the same filter without `status` returns nothing: that is the active
view, open and acknowledged.

#### `GET /alerts/{id}` — fetch

```json
{
  "id":               "…",
  "ruleID":           "…",
  "fingerprint":      "asset:USD/2",
  "periodID":         "2026-03",
  "status":           "OPEN" | "ACKNOWLEDGED" | "RESOLVED",
  "severity":         "high",
  "firstSeenAt":      "…",
  "lastSeenAt":       "…",
  "occurrenceCount":  4,
  "lastEvaluationID": "0193…",
  "evidence":         { … },
  "ack":              { "by": "…", "at": "…", "note": "…", "actor": { … } },
  "snooze":           { "until": "…", "by": "…", "at": "…", "note": "…", "actor": { … } },
  "labels":           { "team": "treasury" },
  "createdAt":        "…",
  "updatedAt":        "…",
  "version":          "3"
}
```

- `version` is the alert's ETag. Every change takes a new one, an occurrence included.
- `evidence`, `ack`, `resolution`, `snooze` and `labels` are absent when the alert has none, never
  `null`. A meta-alert has no `evidence`: read the capture its `lastEvaluationID` names.
- `occurrenceCount` counts the failures recorded on this alert **within its period** (for a `continuous`
  rule, its whole life): its opening, its reopenings on a failure and its occurrences. A run that finds
  the same evidence and amount changes neither it, nor `lastSeenAt`, nor `lastEvaluationID`.
- `evidence` is the latest recorded failure's, or its summary above 4 KiB.
- `severity` and `labels` are the rule's when the alert opened, or last reopened. A `PATCH` of the
  rule's severity or labels reaches an alert when it next opens: an alert that stays open keeps
  them, and the `severity` filter of `GET /alerts` reads them too. A reopen on
  `acceptance_expired` keeps the alert's previous values, since no evaluation ran. A meta-alert is
  always `high`.
- An accepted alert reads as `RESOLVED` with `resolution.kind = "accepted_by_business"`.
- `resolution.kind` is one of `auto` (a run passed), `not_reported` (a run no longer reports the
  fingerprint, for example after a rule change renamed a source), `fixed_by_booking` (a person
  resolved it), `accepted_by_business`, or `rule_deleted`.
- `snooze` stays on the alert after `until` passes, until an unsnooze or a transition that closes the
  alert: compare `until` with the current time to know whether the alert is muted.

#### `GET /alerts/{id}/events` — append-only timeline

The alert's history, newest first and cursor-paginated on the control ledger (`pageSize`, `cursor`): the activity
records written on the alert's account, each in the same unit of work as the change it describes.

Each event has an `id` (the event's UUIDv7, the same ID as the published message), a `type`, a
`prevStatus` / `newStatus`, the `evaluationID` that caused it when there is one, the record's
fields as `payload` (for example `reason` on a reopen, `resolution` when an evaluation or a rule deletion resolved it), and `at`.

| `type` | Records |
|---|---|
| `fail` | the alert opened, reopened (`isReopen: true`, `payload.reason`), or took an occurrence (`payload.action = "alert.occurred"`). An occurrence on an accepted alert goes from `RESOLVED` to `RESOLVED`, with `isReopen: false` |
| `pass` | an evaluation or a rule deletion resolved it (`payload.resolution`: `auto`, `not_reported`, `rule_deleted`) |
| `resolve` | a person resolved it |
| `ack`, `accept`, `snooze`, `unsnooze` | the action of that name |

Each event also carries the `transactionID` of the control-ledger write behind it, an integer like
every transaction ID the API returns. `notify` is always
`true`.

`view=changes` keeps the transitions and hides the occurrences (`payload.action = "alert.occurred"`),
on the control ledger: every transition record carries `notable=true`, an occurrence does not. A
long-open alert takes one occurrence each time its gap moves, so its changes stay on the first page;
the alert's `occurrenceCount` still counts them. The cursor carries the view. Any other `view`
answers `400`.

#### `POST /alerts/{id}/ack`

```json
{ "note": "investigating" }
```

`OPEN → ACKNOWLEDGED`. Any other status returns `409 INVALID_TRANSITION`. The body is optional.

**Which version.** Every alert action takes `If-Match`, optional: with it, the action applies only
to the version read; without it, to the alert's current state (see
[Versions, ETags and If-Match](#versions-etags-and-if-match)).

**Who acts.** Alert actions name no actor: a body with `by` answers `400 VALIDATION`
(unknown field, `details` `body`). With auth on, the actor is the token's subject; a token without `sub` falls back to
its `client_id`, as `client:<id>`, and a token with neither is refused (`400 VALIDATION`). Without
auth, the action is recorded as `anonymous`, with `actor.source = "anonymous"`.

#### `POST /alerts/{id}/resolve`

```json
{
  "note": "GBP corridor caught up",
  "transactionRefs": [
    { "ledger": "main", "transactionID": 4211 },
    { "ledger": "main", "reference": "settlement-2026-06-17" }
  ]
}
```

The body and its fields are optional. The alert must be open or acknowledged (`409 INVALID_TRANSITION` otherwise).
The result is `RESOLVED` with `resolution.kind = "fixed_by_booking"`.

**The check.** On a `continuous` rule that is on, the service first runs an evaluation. It is recorded
like any other, with the trigger `resolve`, whatever it finds:

- the gap is gone: the evaluation closes the alert, and the resolution is this person's;
- the gap is still there: the alert stays open and the answer is `409 INVALID_TRANSITION`;
- the evaluation failed: the alert stays as it was and the answer is `503`. The `evaluation.failed`
  meta-alert opens, as after any failed run;
- someone else changed or closed the alert meanwhile: the answer is `409 CONFLICT`.

A refused request can be sent again under the same `Idempotency-Key`: it runs the check again. A
periodic rule, a rule that is turned off, a deleted rule and the meta-alerts are resolved without the
check.

**Transaction references** are optional. Each is an object with a `ledger` and exactly one of
`transactionID` or `reference`. They are checked before anything is written:

| Case | Answer |
|---|---|
| Not an object of that shape, or a plain string | `400 VALIDATION` |
| The ledger is not one of the rule's sources | `409 TRANSACTION_REF_MISMATCH` |
| The transaction does not exist, or is reverted | `409 TRANSACTION_REF_MISMATCH` |
| It was committed before the alert's current episode opened (a reopened alert counts from its reopen) | `409 TRANSACTION_REF_MISMATCH` |
| Named by `reference` on a ledger with no reference index | `409 TRANSACTION_REF_MISMATCH` (cite the `transactionID`) |
| The ledgers cannot be read | `503 UNAVAILABLE` |

The resolution lists them as `ledger#id` or `ledger@reference`. For a deleted rule's alert the
ledger is not checked, only existence, revert and time. The transactions are read in parallel, one read per
reference; when several fail, the answer names the first in the request's order.

#### `POST /alerts/{id}/accept` — business acceptance

```json
{
  "note":      "Settlement lag on GBP corridor — confirmed by treasury.",
  "expiresAt": "2026-07-17T00:00:00Z",
  "mode":      "up_to",
  "marginBps": 1000
}
```

`note` is required, and the alert must be open or acknowledged (`409 INVALID_TRANSITION`
otherwise). An alert whose rule is deleted, before the deletion sweep resolves it, cannot be accepted
either (`409 INVALID_TRANSITION`, not `404`): an acceptance on a rule no scheduler visits would
never expire. An acceptance that crosses
the deletion counts as given just before it: it lands, and the alert stays accepted, as every accepted
alert of a deleted rule does. Nor can the
alert of an `account_differences` rule with one alert per rule be accepted (`409 INVALID_TRANSITION`):
no list of accounts is stored, so nothing says what the acceptance covers. Its `evaluation.failed`
alert can, and so can each alert of a rule with one alert per account, which covers that account's
balance. The alert reads as `RESOLVED` with `resolution.kind = "accepted_by_business"`. The
latest amount is kept as `resolution.acceptedAmount`, and the evidence as
`resolution.evidenceSnapshot`.

- **`mode`**: `exact` (default) holds for that amount only. `up_to` holds while a later gap keeps
  the same sign and is no larger in absolute value than a ceiling.
- **The ceiling** is the amount accepted, or `limit` (a string holding a signed integer in the gap's unit, on the
  side of the gap and not below it), or the amount plus `marginBps` basis points of that amount (at
  most 10,000). Give `limit` or `marginBps`, not both; either implies `up_to`. The alert keeps
  `resolution.acceptLimit` and `resolution.acceptMarginBps`.
- **The gap's unit** is minor units of the asset, except for `exchange_rate_bounds`, whose gap is
  `excursionBps`, in basis points: there `acceptedAmount` and `limit` are basis points too. Which
  evidence value is the gap, and whether it includes the rule's tolerance, is in
  [templates.md](./templates.md#tolerance-and-acceptance).
- **`expiresAt`** is required on a `continuous` rule, at most 90 days ahead. A periodic rule
  refuses it: its acceptance ends with the period.

Each of these mistakes answers `400 VALIDATION`, with a message that names it (for example
`give a limit or a margin, not both`), and nothing is written.

While the acceptance holds, the alert stays accepted. A failing run whose evidence or amount changed adds an
occurrence; one that finds the same gap writes nothing on the alert. A run
whose amount is outside it reopens the alert (reason `amount_changed`). So does a failing run once the
rule checks something else than when the gap accepted was found, whatever its amount (reason
`rule_changed`): another `templateKind`, or another `templateSpec` apart from `maxAlerts`,
`contextKeys` and `maxAccountsScanned`. An edit of the name, severity, labels or schedule ends no
acceptance. A passing run resolves it
(`auto`). After `expiresAt`, the scheduler's next wake reopens it with the reason
`acceptance_expired`, whether the rule fails or not. An evaluation that runs before that wake reopens it when it
fails and resolves it when it passes. Deleting the rule leaves an accepted alert as it
is (see [`DELETE /rules/{id}`](#delete-rulesid)).

#### `POST /alerts/{id}/snooze` — mute notifications until a future instant

```json
{ "until": "2026-06-25T18:00:00Z", "note": "migration in flight" }
```

Records a mute until `until`, which must be in the future, 90 days ahead at most (`400 VALIDATION`
otherwise). The alert keeps its status, keeps failing and **keeps counting against period-green**. A
consumer honors the window: Reconciliation still publishes the alert's events (see [Events](#events)). Re-snoozing
overwrites the window. Only an open or acknowledged alert can be snoozed: a resolved or accepted
one returns `409 INVALID_TRANSITION`.

Every transition that closes an alert clears its snooze: a resolution by a person or by a run, an
acceptance, and the deletion sweep. A reopened alert is never muted by an old snooze.

#### `POST /alerts/{id}/unsnooze` — lift a snooze early

The body may be absent, or `{}`.

Clears the alert's snooze. A snooze whose `until` has passed is still on the alert, so clearing it
writes and publishes too. Unsnoozing an alert with no `snooze` returns it unchanged, writes nothing
and publishes no event.

---

<a id="events"></a>
## Events

### Rule timeline

`GET /rules/{ruleID}/timeline` returns one newest-first, cursor-paginated history of the rule's
sequence: rule changes, and each evaluation followed by the alert transitions its capture lists.
Every item uses a common envelope:

```json
{
  "id": "8941:0",
  "transactionID": 8941,
  "kind": "evaluation.completed",
  "category": "evaluation",
  "ruleID": "…",
  "ruleRevision": "sha256:…",
  "correlationID": "evaluation UUID",
  "occurredAt": "2026-07-18T10:30:00Z",
  "recordedAt": "2026-07-18T10:30:00Z",
  "payload": {}
}
```

| `category` | `kind` | `payload` |
|---|---|---|
| `rule` | `rule.created`, `rule.updated`, `rule.deleted` | `snapshot` of the rule, `actor` (who made the change), `previousRevision` on an update |
| `evaluation` | `evaluation.completed` | the capture |
| `alert` | `alert.opened`, `alert.occurred`, `alert.reopened`, `alert.auto_resolved`, `alert.resolved` | `alertID`, `prevStatus`, `newStatus`, and a nested `payload` with `fingerprint`, `periodID` and `resolution` (empty when the transition is not a resolution) |

`transactionID` is the control-ledger transaction of the record. The alert items of one evaluation
share its `correlationID` and `transactionID`. A resolution that lands with a capture is
`alert.resolved` when it is a person's checked resolution (`resolution: "manual"`), and
`alert.auto_resolved` otherwise. A capture lists at most 50 transitions, and `transitionCount` in
its payload counts them all; the alert's own events list them all. `revision` on the current rule and `ruleRevision` on an evaluation identify
the configuration it ran.

### Alert events on the broker

Reconciliation publishes each alert transition on the Stack broker through an outbox relay
(`service.EventRelay`, [port_events.go](../../internal/api/service/port_events.go)). It does not
use the Ledger events sink, for the reasons in
[architecture.md](./architecture.md#why-not-the-ledger-events-sink).

- **Topic** `reconciliation`, app `reconciliation`, payload version `v3`.
- **The relay** reads the control ledger's records and publishes each alert transition. How it
  works is in [architecture.md](./architecture.md#event-delivery).
- **Identity.** Each transition stores a UUIDv7 event ID when it is written. The message UUID and
  the idempotency key are that ID, so a re-send keeps it, even after a restore.
- **A bad record.** An event whose alert cannot be read into the API model is skipped and
  reported in the logs. It does not block the events after it. `GET /alerts` fails on
  such an alert.
- **At least once.** A broker failure, or a crash between publish and cursor, publishes the same
  events again with the same IDs. Webhooks deduplicates on the message UUID.
- **After a restore of the control ledger.** The records, their event IDs and the relay's cursor
  come back together, as they were in the backup. The relay publishes again, under the same IDs,
  the events it had published after the backup's cursor. Events published after the backup was
  taken are gone from the control ledger, but subscribers have already received them: no event
  retracts them. A later transition gets a new ID.
- **Where it runs.** On the replica that runs the scheduler (`--scheduler-enabled`), and only with
  a broker configured (`--publisher-http-enabled`, NATS, Kafka or SNS). Without a broker the relay stays off and the events wait in the control
  ledger; they go out, from the first one, once a broker is configured.

| Type | Fires when |
|---|---|
| `OPENED_ALERT` | The first failure of a fingerprint in a period. |
| `UPDATED_ALERT` | An occurrence: a repeat failure on an open, acknowledged or accepted alert, whose evidence, amount or check changed. A meta-alert has no evidence, so each repeat counts. |
| `REOPENED_ALERT` | A resolved or accepted alert fails again (`reason`: `failed_again`, `amount_changed`, `rule_changed`, `acceptance_expired`). |
| `ACKNOWLEDGED_ALERT` | A person acknowledged it. |
| `RESOLVED_ALERT` | A run passed, a run no longer reports it, a person resolved it, or the rule was deleted. |
| `ACCEPTED_ALERT` | A person accepted it. |
| `SNOOZED_ALERT` / `UNSNOOZED_ALERT` | A person snoozed it, or lifted the snooze. |

The payload holds the alert as it stands when the event is published, its version, and the event
as [`GET /alerts/{id}/events`](#get-alertsidevents--append-only-timeline) shows it (with `createdAt`,
without `isReopen`). `payload` holds the raw record, whose statuses are the stored ones (`open`,
`ack`, `accepted`, `resolved`):

```json
{
  "alert": { "id": "…", "ruleID": "…", "periodID": "2026-03", "status": "RESOLVED", "…": "…" },
  "alertVersion": 4,
  "event": {
    "id": "0193…",
    "alertID": "…",
    "type": "resolve",
    "prevStatus": "ACKNOWLEDGED",
    "newStatus": "RESOLVED",
    "payload": { "action": "alert.resolved", "actor": "…", "by": "…", "note": "…", "fromStatus": "ack", "toStatus": "resolved", "…": "…" },
    "at": "2026-06-22T10:00:00Z",
    "createdAt": "2026-06-22T10:00:00Z",
    "notify": true,
    "transactionID": 4219
  }
}
```

Order an alert's events by `event.transactionID`; the event ID is for identity only. `alertVersion`
is the version when the event was published, not when it happened: two events published together
carry the same one. Reconciliation does not suppress repeats or honor snoozes when it
publishes: a consumer does, from the `UPDATED_ALERT` events and the alert's `snooze` (see
[notification-suppression.md](../archive/notification-suppression.md)).

---

## Error responses

All endpoints share the `ErrorResponse` shape. The mapping is in
[module.go](../../internal/api/module.go) (`handleServiceErrors`):

```json
{ "errorCode": "VALIDATION", "errorMessage": "…", "details": "…" }
```

| HTTP | `errorCode` | When |
|---|---|---|
| 400 | `VALIDATION`                | Unknown templateKind, invalid spec, invalid list filter, unknown query parameter, a missing note on an acceptance, a token that names no subject, an invalid `expiresAt`, `until` or transaction reference, or a value past its bound (below). Also a path ID that is not a UUID (`details` names the parameter, `ruleID` or `alertID`) and a body that is missing, is not valid JSON, names an unknown field, or is above 1 MiB (`details` is `body`) |
| 401 | none                        | Missing or invalid token, or a token without the `reconciliation:read` or `reconciliation:write` scope the method needs. The go-libs auth middleware answers before the service, with no body: there is no 403 |
| 404 | `NOT_FOUND`                 | Resource doesn't exist, or the rule is deleted. Also a path no route serves (`no route GET /path`), answered before auth |
| 405 | `VALIDATION`                | A method the path does not take (`method PUT is not allowed on /rules`), answered before auth. The `Allow` header lists the methods it takes. The enum has no code of its own for it |
| 409 | `CONFLICT`                  | A stale `If-Match`, or a write that lost a race to a concurrent one |
| 409 | `INVALID_TRANSITION`        | The entity's state forbids the action: evaluating a rule that is off, acknowledging an alert that is not open, resolving, accepting or snoozing a closed alert, accepting the alert of a deleted rule or the one alert of an `account_differences` rule, resolving a continuous rule's alert that still fails |
| 409 | `TRANSACTION_REF_MISMATCH`  | A transaction reference does not back the resolution |
| 409 | `IDEMPOTENCY_KEY_REUSED`    | The `Idempotency-Key` was used for another request on the same operation |
| 503 | `UNAVAILABLE`               | The control ledger or the data ledgers cannot be read; the check of a resolution could not run |
| 500 | `INTERNAL`                  | Anything else, including a stored value that does not read back (a date, an ID, a count, a JSON field): it is an error, never shown as a zero or year 1, and a list page that holds it fails whole. The message is generic; the cause is in the logs, written by the application logger (JSON with `--json-formatting-logger`, with the request's `trace_id` and `span_id` when a traces exporter is set) |

**Bounds on what people type.** The Ledger refuses a metadata value above
16 KiB, and more than 64 KiB on one account, so the text a person adds is bounded and refused with `400
VALIDATION` past it: a `note` (ack, resolve, accept, snooze) is at most 1024 bytes, the
token subject at most 256, a rule's `labels` at most 32 entries and 1024 bytes as JSON, and a
resolution at most 10 `transactionRefs`, each `ledger` and `reference` at most 128 bytes.

A `503` message is generic: retry the request. Three cases have their own message:

- a rule is deleted but its alert sweep did not finish: send the `DELETE` again;
- a resolution could not be checked against the ledgers: retry it;
- the marker of an `Idempotency-Key` could not be read: retry with the same key.

A `409 CONFLICT` and a `503` never name a control-ledger key or version, nor quote the Ledger: that
goes to the logs. A `400` on a spec is different: it starts with `invalid spec`, and for a query
the Ledger refuses it carries the Ledger's message, which says what to fix.

- `409 CONFLICT` names the entity from the path and what to do: `the alert changed since it was
  read: read it again, then retry with its current ETag` (the last words only when the request
  sent `If-Match`). The `ETag` header, on the rule and alert writes, gives the current version.
- `409 INVALID_TRANSITION` from an alert action names the API status: `an alert that is
  ACKNOWLEDGED cannot be acknowledged`.
- A unit of work the control ledger refuses as it stands, past one of its limits, answers `400
  VALIDATION` with `the control ledger cannot store this request as it stands` and logs the cause
  at error level: the bounds above keep what people type under those limits, so it is a bug.

A failure to read or evaluate a rule's sources is not an HTTP error: the evaluation answers `200`
with `verdict: "error"` and the `evaluation.failed` meta-alert opens.

Every list endpoint rejects a query parameter that it does not read. The server returns
`400 VALIDATION`, and the message names the parameters that the endpoint reads, for example
`unknown query parameter "status": this endpoint reads only cursor, pageSize, and query`. A
malformed query string, such as `status=%ZZ` or a `;` separator, also returns `400 VALIDATION`.

An evaluation that finds more alerts to open or reopen than the rule allows (`maxAlerts`, 200 by default) fails the same way: it answers `200` with
`verdict: "error"` and moves no data alert
([workflows.md §6b](./workflows.md#6b-what-one-evaluation-writes)).
