# API Reference

Reconciliation exposes one API surface: `/rules` and `/alerts`, on the auth scopes
(`reconciliation:read`, `reconciliation:write`) and the `ErrorResponse` shape described below.
Beside it are read-only helpers: `/ledgers` (ledger introspection for the rule builder) and
`/audit` (the signed audit trail).

The service behind these routes is `PortService`
([internal/api/service/port.go](../../internal/api/service/port.go)). It stores everything on the
control ledger, one account per entity, and every write is one unit of work. The layout is in
[architecture.md](./architecture.md#the-control-ledger-data-model). Alert events go out through
an outbox relay (see [Events](#events)). There is no evaluation resource: each evaluation writes
an immutable capture, read from the rule's `/captures` endpoint. OpenAPI lives in
[openapi.yaml](../../openapi.yaml).

---

<a id="v1v2-coexistence"></a>
## The contract stamp

There were once two contracts: a positional one served unprefixed, and the named-source one under
`/v2`. V1 is retired and the prefix went with it — `/rules` and `/alerts` are the only routes, and
every template uses named sources. Clients never send `contractVersion`.

The stamp itself remains. It is persisted immutably on rules, alerts and captures, and their
responses expose the read-only value `"contractVersion": 2`. It stays on the wire rather than being
inferred because it is not re-derivable: the marker lives in signed control-ledger metadata, and a
record written before the stamp existed decodes as version 1.

Every template uses named sources. The positional V1 kinds — `ledger_invariant`,
`account_threshold`, `source_parity` — are retired, and a persisted rule naming one is not rewritten:
it evaluates to an ERROR with an `evaluation.failed` meta-alert saying the kind is unavailable. Captures,
alerts and accepted evidence snapshots keep the shape they were written with. See
[ADR-004](../prd/adr-004-multi-source-comparisons.md).

V1 validation messages present those inputs as **Source A** and **Source B**, while retaining the
stable machine path separately—for example, `Source A is missing an asset (field: left.asset)`.
This is a presentation-only change: request fields, stored specifications, and evidence keys remain
unchanged.

---

## V2 multi-source controls

Every template uses named sources. The examples below show each kind; the fields every rule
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

The `201` rule contains `contractVersion: 2`. Evaluation evidence uses
`schemaVersion: 2`, `operation: "balance_equation"`, named source values/contributions, residual,
absolute residual, and the tolerance applied to that asset.

**Tolerances.** `balance_equation` and `source_consensus` take `tolerances`, a map from an asset
code to an integer in that asset's minor units (`{"USD/2": "100"}` is $1.00). An asset without an
entry is checked exactly, and there is no default (RFC 0022). The key is never `*`; with a source
naming a fixed asset, a key for any other asset is refused. The former scalar `tolerance` is
refused with a message naming its replacement.

**Strict bodies.** Every request body and template spec refuses a field it does not know
(`400`), so a misspelled or retired field fails instead of being ignored. A body above 1 MiB is
refused too.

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
contribution, and the exact reduced ratio. A zero denominator is a typed failed outcome.

### V2 validation errors

Invalid specs return the existing `400 VALIDATION` envelope. Human wording uses the source label or
ID and retains a machine path in the detail:

```json
{
  "errorCode": "VALIDATION",
  "errorMessage": "templates: invalid spec",
  "details": "Source \"obligation\" is missing an asset (field: sources[2].asset)"
}
```

All source queries are validated before persistence. One invalid/unindexed query rejects the entire
rule; transient ledger failures remain server errors rather than being misclassified as validation.

See [templates.md](./templates.md#catalog) for the complete specs, arithmetic,
fingerprints, and evidence.

`GET /rules/{id}/captures` returns a cursor envelope with `contractVersion: 2` on each capture and
the evidence object preserved unchanged. Alert evidence and `resolution.evidenceSnapshot` preserve
that same object.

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
  `ETag`, so the caller can reload and retry.
- A weak tag (`W/"3"`) and a bare one (`3`) are accepted like `"3"`.
- `If-Match: *` or no header skips the check. A `PATCH` without `If-Match` still expects the
  version it was built on, so a concurrent change answers `409` and is never overwritten.
- A tag that is not a version never matches.
- An occurrence (a repeat failure) does not change an alert's version, so an action based on a
  read made before it still lands.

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

`$or`, `$not` and the comparisons (`$gt`, `$gte`, `$lt`, `$lte`) return `400 VALIDATION`, and so
do the datetime keys. To filter on two keys, put each in its own `$match` and join them with
`$and`.

The server returns `400 VALIDATION` for an unknown key. Each endpoint lists its keys below. Some
keys are matched on the control ledger (an indexed metadata field); the others are applied in
memory to that result. Either way the match is exact.

Lists read every match, then sort and page in memory. The `next` and `previous` cursors carry the
filter, so later pages stay filtered. When you pass `cursor`, the server ignores `query`,
`pageSize`, and the body. `pageSize` is at most 100.

### Rules

#### `POST /rules` — create

```json
{
  "name": "buildr-trust-integrity",
  "templateKind": "balance_equation",
  "templateSpec": {
    "sources": [
      { "id": "held",       "ledger": "buildr", "query": { "$match": { "metadata[trust]": "held" } },       "asset": "USD/2" },
      { "id": "obligation", "ledger": "buildr", "query": { "$match": { "metadata[trust]": "obligation" } }, "asset": "USD/2" }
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
`critical`, and `schedule.kind` is `on_demand` or `cron`, with a valid cron `expr`. A body that is
not JSON, or that names a field the rule does not have, returns `400 MISSING_OR_INVALID_BODY`.

The rule and its sequence (`eval:rule:{id}`) are created in one unit of work
(`rulelife.CreateWith`), with a `rule.created` record that carries the revision and a snapshot.

`periodType` (`continuous` *(default)* · `daily` · `weekly` · `monthly`) sets **how long a reconciliation period is**: it scopes each failing fingerprint into a period, so a March break and an April break are distinct, independently-closable cases and resolving April never rewrites March. `continuous` keeps a single ongoing case per fingerprint (live monitoring). It is not how often the rule runs — that is `schedule`, and the two are independent: an hourly `schedule` with a `monthly` `periodType` is normal. The period type determines the `periodID` an alert is filed under: `monthly` yields `2026-07`. See [alert-period-model.md](./alert-period-model.md).

See [templates.md](./templates.md) for per-template spec schemas.

#### `POST /rules/preview` — test a configuration

Takes the `templateKind` and `templateSpec` a create would send, validates them as a create does
(`400 VALIDATION`), and evaluates them on the current balances. It writes nothing: no rule, capture
or alert. It answers `200` with `result` (`PASS`, `FAIL` or `ERROR`), the `evidence` in the capture
format, `error` when the sources could not be read, `pit`, `startedAt` and `endedAt`.

#### `GET /rules` — cursor-paginated list

Deleted rules are left out. Rules are sorted newest first. Filter the list with the `query`
parameter (see [Filtering lists](#filtering-lists)). The rule keys are:

| Key | Matched | Value |
|---|---|---|
| `enabled` | on the ledger | `true` or `false`, as a JSON boolean. |
| `templateKind` | on the ledger | A template kind, for example `balance_equation`. |
| `id` | in memory | A rule id, exact. |
| `name` | in memory | A rule name, exact. |
| `lastVerdict` | in memory | `pass`, `fail`, or `error`. |

Labels, source ledgers and datetimes are not filter keys.

This filter returns the rules whose last evaluation ended in an error:

```json
{"$match": {"lastVerdict": "error"}}
```

##### Liveness: `lastEvaluatedAt` / `lastVerdict`

Every rule — in the list and in `GET /rules/{id}` — carries two **read-only** fields describing its
most recent evaluation, read from the rule's sequence:

| Field | Meaning |
|---|---|
| `lastEvaluatedAt` | When the rule last completed an evaluation (its last capture). |
| `lastVerdict` | `pass` · `fail` · `error` — `error` means the sources could not be read or evaluated (resolver timeout, budget exceeded), not a data break. |

**Both are absent until the rule has run at least once.** A rule with no `lastEvaluatedAt` has never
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
them. The whole page reads its gauges in one call (`ledgerstate.Store.Gauges`), whatever the number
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
`periodType` is not editable: the field is ignored. The rule as patched is checked as on create:
a new `templateKind` or `templateSpec`, an empty `name`, an unknown `severity` or a bad `schedule`
return `400 VALIDATION`. Turning a rule on or off is an edit like the others.

The edit is a rule change (`rulelife.Update`, option B): it writes the rule and claims the next
version of its sequence, with a `rule.updated` record that carries the new revision, the previous
one and a snapshot. An edit that changes nothing writes nothing. A stale `If-Match` returns
`409 CONFLICT`. Returns `200` and the rule as it now stands.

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
deleted runs the sweep again and returns `204`. After the deletion,
`GET /rules/{id}` returns `404` and the list leaves the rule out, but its captures, its timeline and
its alerts stay readable.

### Evaluations

#### `POST /rules/{id}/evaluate` — run now

The request has no body field. There is no `at` parameter (RFC 0022): the sources are read
**live** (ADR-003), so the evaluation is dated by the service's clock, which is its read time, and
belongs to that time's period. A body that names a field, such as the former `at`, returns
`400 MISSING_OR_INVALID_BODY`. Each source is one internally consistent aggregate, and the
template's per-asset `tolerances` absorb the skew between ledgers.

The evaluation commits its capture and every alert transition in one unit of work
(`alertlife.Evaluate`). It returns `200` and the capture it committed, in the shape of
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
  "contractVersion": 2,
  "ruleRevision":    "sha256:…",
  "pit":             "…",
  "startedAt":       "…",
  "result":          "PASS" | "FAIL" | "ERROR",
  "evidence":        [ { "fingerprint": "asset:USD/2", "passed": false, "evidence": {…} }, … ]
}
```

`evidence` lists every passing and failing fingerprint with the values used for its verdict.
`transactionID` is the control-ledger transaction of the capture. `startedAt` and `capturedAt` are
when the read of the sources started and ended (`readStartedAt`, `readEndedAt` on the record), so
their difference is the read's duration; `pit` is the run's time, which names the period. A capture
written before 2026-12-02 has only its run time in both. A failure to read or evaluate the
sources is not an HTTP error: the result is `ERROR`, the capture records `error` and
`failedStage`, and the `evaluation.failed` meta-alert opens.

A rule that is turned off returns `409 INVALID_TRANSITION`. A deleted rule returns `404`.

#### `GET /rules/{id}/captures` — evaluation history (captures)

The immutable capture each evaluation writes (ADR-003): a record on the rule's sequence, with the
verdict, the trigger (`scheduled`, `manual`, or `resolve` for the check of a resolution), the rule
revision, the PIT and each outcome's evidence, passes included. Newest first, cursor-paginated.
Optional `?period=` keeps one reconciliation period. A deleted rule's captures stay readable.

```json
{
  "cursor": {
    "pageSize": 15, "hasMore": false, "previous": "", "next": "",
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
        "contractVersion": 2,
        "ruleRevision":    "sha256:…",
        "pit":             "2026-03-01T00:00:00Z",
        "startedAt":       "2026-03-01T00:00:00Z",
        "result":          "FAIL",
        "evidence": [
          { "fingerprint": "asset:USD/2", "passed": false, "evidence": { "schemaVersion": 2, "…": "…" } }
        ]
      }
    ]
  }
}
```

`transactionID` is the control-ledger transaction of the capture. An outcome's evidence above
4 KiB is kept as a summary: `evidenceTruncated`, `evidenceDigest` (SHA-256 of the full evidence),
`evidenceBytes`, and the top-level values that fit. A capture of an `ERROR` evaluation carries
`error`, cut to 1 KiB (`alertlife.ErrorBytes`), and `failedStage`: `read` when a ledger read
failed, `commit` when the control ledger refused the result for good (for example past its
metadata limits; the result is then replaced by the capture of the refusal), `evaluate` otherwise,
including outcomes the planner cannot use. The `evaluation.failed` meta-alert records the same two
fields.

#### `GET /rules/{id}/timeline` — rule history

Every record on the rule's sequence, newest first, cursor-paginated: rule changes
(`rule.created`, `rule.updated`, `rule.deleted`), and each capture as `evaluation.completed`
followed by the alert transitions it lists (at most 50 per capture). See
[Rule timeline](#rule-timeline). A deleted rule's timeline stays readable and ends with
`rule.deleted`. Actions people take on an alert are on the alert's
[events](#get-alertsidevents--append-only-timeline), not here.

### Alerts

An **Alert** is the stable, deduplicated entity for one `(rule, fingerprint, period)` triple — at most one alert per triple. Within a period, a failure after RESOLVED flips status back to OPEN **in place** (same id); the same fingerprint failing in a *new* period is a fresh case (new id). For a rule with `periodType: continuous` there is a single ongoing period, so it behaves as one ongoing case per `(rule, fingerprint)`. The alert's `id` is a name-based UUID of its key, so it does not change on a reopen. See [alert-period-model.md](./alert-period-model.md).

Two **meta-alerts** per rule live in the period `meta`: `evaluation.failed` (the sources could not
be read or evaluated) and `alert.cap` (an evaluation planned too many alert transitions; see
[workflows.md §6b](./workflows.md#6b-the-alert-cap--withholding-a-runaway-plan)). The next
successful run resolves them. They are listed with the data alerts.

#### `GET /alerts` — list

Sorted by `lastSeenAt`, newest first. Filter the list with the `query` parameter (see
[Filtering lists](#filtering-lists)). The alert keys are:

| Key | Matched | Value |
|---|---|---|
| `id` | on the ledger | An alert id. |
| `ruleID` | on the ledger | A rule id. The key is `ruleID`, as in the response. The server rejects `ruleId` with `400 VALIDATION`. |
| `status` | on the ledger | `OPEN`, `ACKNOWLEDGED`, or `RESOLVED`. Values are case-sensitive. `RESOLVED` returns resolved and accepted alerts. |
| `fingerprint` | on the ledger | A fingerprint, for example `asset:USD/2`. |
| `periodID` | on the ledger | A period, for example `2026-03`, `continuous` or `meta`. |
| `severity` | in memory | `info`, `low`, `medium`, `high`, or `critical`. Another value returns `400 VALIDATION`. |

There is no datetime key. This filter returns the open alerts of March 2026:

```json
{"$and": [
  {"$match": {"periodID": "2026-03"}},
  {"$match": {"status": "OPEN"}}
]}
```

March 2026 is green when this filter and the same one with `ACKNOWLEDGED` both return nothing.
`$or` is not supported, so that takes two calls.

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
  "resolution":       null,
  "snooze":           { "until": "…", "by": "…", "at": "…", "note": "…" },
  "labels":           { "team": "treasury" },
  "createdAt":        "…",
  "updatedAt":        "…",
  "contractVersion":  2,
  "version":          "3"
}
```

- `version` is the alert's ETag. An occurrence does not change it.
- `occurrenceCount` counts the failures of this alert across its reopens **within its period**
  (for a `continuous` rule, its whole life).
- `evidence` is the latest failure's. Above 4 KiB it is a summary (`evidenceTruncated`,
  `evidenceDigest`, `evidenceBytes`, and the top-level values that fit).
- An accepted alert reads as `RESOLVED` with `resolution.kind = "accepted_by_business"`.
- `resolution.kind` is one of `auto` (a run passed), `not_reported` (a run no longer reports the
  fingerprint, for example after a rule change renamed a source), `fixed_by_booking` (a person
  resolved it), `accepted_by_business`, or `rule_deleted`.
- `snooze` is present only while the alert is snoozed.

#### `GET /alerts/{id}/events` — append-only timeline

The alert's history, newest first and cursor-paginated (`pageSize`, `cursor`): the activity
records written on the alert's account, each in the same unit of work as the change it describes.

Each event has an `id` (the event's UUIDv7, the same ID as the published message), a `type`, a
`prevStatus` / `newStatus`, the `evaluationID` that caused it when there is one, the record's
fields as `payload` (for example `reason` on a reopen, `resolution` on a resolve), and `at`.

| `type` | Records |
|---|---|
| `fail` | the alert opened, reopened (`isReopen: true`, `payload.reason`), or took an occurrence (`payload.action = "alert.occurred"`) |
| `pass` | an evaluation or a rule deletion resolved it (`payload.resolution`: `auto`, `not_reported`, `rule_deleted`) |
| `resolve` | a person resolved it |
| `ack`, `accept`, `snooze`, `unsnooze` | the action of that name |

Each event also carries the `transactionId` of the control-ledger write behind it. That write is
covered by the ledger's signed audit chain. To get its audit entry, call
`GET /audit/entries/by-transaction/{transactionId}`: the transaction id is not the bucket-wide audit
sequence that indexes `GET /audit/entries`. `notify` is always `true`.

#### `POST /alerts/{id}/ack`

```json
{ "by": "ops@buildr.com", "note": "investigating" }
```

`OPEN → ACKNOWLEDGED`. Any other status returns `409 INVALID_TRANSITION`. With auth on, the actor
is the token's subject and `by` is kept as declared. A token without `sub` falls back to its
`client_id`, as `client:<id>`; a token with neither is refused (`400 VALIDATION`), and the action
is never attributed to the declared `by`. Without auth, `by` is required (`400 VALIDATION`).

#### `POST /alerts/{id}/resolve`

```json
{
  "by": "ops@buildr.com",
  "note": "GBP corridor caught up",
  "transactionRefs": [
    { "ledger": "main", "transactionID": 4211 },
    { "ledger": "main", "reference": "settlement-2026-06-17" }
  ]
}
```

`note` is required. The alert must be open or acknowledged (`409 INVALID_TRANSITION` otherwise).
The result is `RESOLVED` with `resolution.kind = "fixed_by_booking"`.

**The check.** On a `continuous` rule that is on, the service first runs an evaluation. If the gap
is still there, nothing is written and the answer is `409 INVALID_TRANSITION`. Otherwise the capture
of that evaluation (trigger `resolve`) and the resolution land in one unit of work. If that
evaluation cannot read the sources, the answer is `503` and nothing is written. A periodic rule, a
rule that is turned off, a deleted rule and the meta-alerts are resolved without the check.

**Transaction references** are optional. Each is an object with a `ledger` and exactly one of
`transactionID` or `reference`. They are checked before anything is written:

| Case | Answer |
|---|---|
| Not an object of that shape, or a plain string | `400 VALIDATION` |
| The ledger is not one of the rule's sources | `409 TRANSACTION_REF_MISMATCH` |
| The transaction does not exist, or is reverted | `409 TRANSACTION_REF_MISMATCH` |
| It was committed before the alert's current episode opened (a reopened alert counts from its reopen) | `409 TRANSACTION_REF_MISMATCH` |
| Named by `reference` on a ledger with no reference index | `409 TRANSACTION_REF_MISMATCH` (cite the `transactionID`) |
| The ledgers cannot be read | `503 SERVICE_UNAVAILABLE` |

The resolution lists them as `ledger#id` or `ledger@reference`. For a deleted rule's alert the
ledger is not checked, only existence, revert and time.

#### `POST /alerts/{id}/accept` — business acceptance

```json
{
  "by":        "treasurer@buildr.com",
  "note":      "Settlement lag on GBP corridor — confirmed by treasury.",
  "expiresAt": "2026-07-17T00:00:00Z",
  "mode":      "up_to",
  "marginBps": 1000
}
```

`note` is required, and the alert must be open or acknowledged (`409 INVALID_TRANSITION`
otherwise). The alert reads as `RESOLVED` with `resolution.kind = "accepted_by_business"`. The
latest amount is kept as `resolution.acceptedAmount`, and the evidence as
`resolution.evidenceSnapshot`.

- **`mode`**: `exact` (default) holds for that amount only. `up_to` holds while a later gap keeps
  the same sign and is no larger in absolute value than a ceiling.
- **The ceiling** is the amount accepted, or `limit` (a signed integer in minor units, on the side
  of the gap and not below it), or the amount plus `marginBps` basis points (at most 10,000).
  Give `limit` or `marginBps`, not both; either implies `up_to`. The alert keeps `acceptLimit` and
  `acceptMarginBps`.
- **`expiresAt`** is required on a `continuous` rule, at most 90 days ahead. A periodic rule
  refuses it: its acceptance ends with the period. Both errors are `400 VALIDATION`.

While the acceptance holds, a failing run adds an occurrence and the alert stays accepted. A run
whose amount is outside it reopens the alert (reason `amount_changed`). A passing run resolves it
(`auto`). After `expiresAt`, the scheduler's next tick reopens it with the reason
`acceptance_expired`, whether the rule fails or not. A rule that is deleted returns `404`.

#### `POST /alerts/{id}/snooze` — mute notifications until a future instant

```json
{ "by": "ops@buildr.com", "until": "2026-06-25T18:00:00Z", "note": "migration in flight" }
```

Records a mute until `until`, which must be in the future (`400 VALIDATION` otherwise). The alert
keeps its status, keeps failing and **keeps counting against period-green**. A consumer honours the
window: Reconciliation still publishes the alert's events (see [Events](#events)). Re-snoozing
overwrites the window. Only an open or acknowledged alert can be snoozed: a resolved or accepted
one returns `409 INVALID_TRANSITION`.

Every transition that closes an alert clears its snooze: a resolution by a person or by a run, an
acceptance, and the deletion sweep. A reopened alert is never muted by an old snooze.

#### `POST /alerts/{id}/unsnooze` — lift a snooze early

```json
{ "by": "ops@buildr.com" }
```

Clears an active snooze before its window ends. Unsnoozing an alert that is not snoozed returns it
unchanged, writes nothing and publishes no event.

### Audit

The signed record of reconciliation's control-ledger writes. An auditor verifies it from the public key alone: see [audit-verification.md](./audit-verification.md) for the recipe and [audit-chain-v3.md](./audit-chain-v3.md) for the model.

#### `GET /audit/signing-keys` — the public keys

Each key has a `keyId`, a `publicKey` (base64 of the raw 32-byte Ed25519 key) and, after a rotation, a `parentKeyId`.

#### `GET /audit/entries` — the audit trail

The control ledger's audit entries, newest first.

| Parameter | Values | Default |
|---|---|---|
| `scope` | `actions`: reconciliation actions (rule changes, evaluations, alert transitions) · `system`: provisioning (the ledger, its chart of accounts, metadata types, indexes, numscripts) · `all` | `actions` |
| `limit` | 1–500 | 50 |

An unknown `scope`, a `limit` that is not a positive integer, or a parameter other than `scope`
and `limit`, returns `400 VALIDATION`. The ledger applies the scope, and a rejected write appears in the scope of what it tried to do.

Each entry carries:

- `sequence`: the ledger's bucket-wide audit sequence, shared with other ledgers, so numbers skip.
- `timestamp`, `orderCount`, `ledgers`.
- `outcome` (`success` or `failure`), with `failureReason` and `failureMessage` on a failure.
- `payload` and `signature` (base64), `keyId` and `signed`. The check is `ed25519.Verify(publicKey, payload, signature)`.
- `actions`, read from the signed payload: what the batch requested, for example `{"kind": "Create index", "detail": "transaction address"}`.
- `activity`, on an action only: what reconciliation recorded, read from the batch record in the signed payload. It has the `kind` (the rule timeline's kinds, for example `alert.acknowledged`), `ruleId`, `contractVersion`, `occurredAt`, `correlationId` and the kind's `payload`.

#### `GET /audit/entries/{sequence}` — one entry

The same fields. For an unsigned entry, `actions` come from the ledger's per-order items, which only this read carries. The sequence is bucket-wide, so an entry that does not touch the control ledger returns `404`: this route never serves another ledger's audit trail.

#### `GET /audit/entries/by-transaction/{transactionId}` — the proof of one write

The entry that committed a control-ledger transaction, such as an alert event's `transactionId`. Returns `404` when no entry matches. When the entry's signed payload does not carry that transaction, it returns `500 INTERNAL` and logs an error: that is an integrity anomaly, not a missing entry.

**Ledger errors.** The audit and introspection routes map a failed Ledger read: unavailable `503 SERVICE_UNAVAILABLE`, not found `404`, a query the Ledger refuses `400 VALIDATION`, anything else `500 INTERNAL` (the cause is in the logs). An outage never answers an empty `200` list, which an auditor would read as "no entries". See [audit-chain-v3.md §10](./audit-chain-v3.md#10-per-event-verification--resolving-an-alert-event-to-its-audit-entry).

---

## Ledger introspection

Read-only helpers for the rule builder, sourced through this module's Ledger gRPC connection
([ledger_meta.go](../../internal/api/ledger_meta.go)). They are not part of the rule and alert
contract.

| Route | Returns |
|---|---|
| `GET /ledgers` | The cluster's ledger names. An unreachable ledger gives an empty list. |
| `GET /ledgers/{ledger}/meta-fields` | The ledger's indexed account-metadata keys and their kinds. A failed read answers as in [Ledger errors](#get-auditentriesby-transactiontransactionid--the-proof-of-one-write). |
| `GET /ledgers/{ledger}/accounts` | Accounts with their balances per asset. Takes `prefix`, `limit` (default 50, at most 500; not a positive integer: `400 VALIDATION`) and `filter`. |

### Listing the accounts behind an alert

`GET /ledgers/{ledger}/accounts` takes an optional `filter` carrying this module's account-query
DSL — the shape a rule's `source.query` takes, and the shape a `stale_holds` alert records as
`effectiveQuery`. The predicate is pushed down to the ledger, so an aggregate alert can report a
count and a total while the set behind it stays one call away instead of being embedded in evidence.

```
GET /ledgers/mortgage/accounts?filter=%7B%22%24and%22%3A...%7D&limit=100
```

The parameter also changes the failure contract, deliberately. Without it this endpoint is the rule
builder's autosuggest, where an unreachable ledger degrades to an empty list; with it the caller
asked a specific question, so a malformed query, an unsupported predicate, or a read the ledger
rejects (an unindexed metadata key, most often) all return `400` with the reason — a silent empty
answer would read as "nothing matched". An unavailable ledger returns `503`.

It does not reproduce the evaluation that recorded the query: a deadline cutoff inside a stored
query is a literal and stays fixed, but balances are always read live (ADR-003), so the answer is
the current set matching that fixed predicate.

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
  "sequence": "8941",
  "kind": "evaluation.completed",
  "category": "evaluation",
  "ruleID": "…",
  "contractVersion": 2,
  "ruleRevision": "sha256:…",
  "correlationID": "evaluation UUID",
  "occurredAt": "2026-07-18T10:30:00Z",
  "recordedAt": "2026-07-18T10:30:00Z",
  "payload": {}
}
```

| `category` | `kind` | `payload` |
|---|---|---|
| `rule` | `rule.created`, `rule.updated`, `rule.deleted` | `snapshot` of the rule, `previousRevision` on an update |
| `evaluation` | `evaluation.completed` | the capture |
| `alert` | `alert.opened`, `alert.occurred`, `alert.reopened`, `alert.auto_resolved`, `alert.resolved` | `alertID`, `prevStatus`, `newStatus`, `fingerprint`, `periodID`, `resolution` on a resolution |

`sequence` is the control-ledger transaction of the record. The alert items of one evaluation
share its `correlationID` and `sequence`. A resolution that lands with a capture is
`alert.resolved` when it is a person's checked resolution (`resolution: "manual"`), and
`alert.auto_resolved` otherwise. A capture lists at most 50 transitions; the alert's own
events list them all. `revision` on the current rule and `ruleRevision` on an evaluation identify
the configuration it ran.

### Alert events on the broker

Reconciliation publishes each alert transition on the Stack broker through an outbox relay
(`service.EventRelay`, [port_events.go](../../internal/api/service/port_events.go)). It does not
use the Ledger events sink. Why is in
[control-ledger-layout-spike.md](./control-ledger-layout-spike.md#alert-events).

- **Topic** `reconciliation`, app `reconciliation`, payload version `v3`.
- **The relay** reads the control ledger's record feed after its cursor (`relay:events`, an entity
  of the control ledger), publishes each alert transition, then moves the cursor. A commit nudges
  it, and it also polls every 2 seconds.
- **Identity.** Each transition stores a UUIDv7 event ID when it is written. The message UUID and
  the idempotency key are that ID, so a re-send keeps it, even after a restore.
- **A bad record.** An event whose alert cannot be read into the API model is skipped and
  reported in the logs. It does not block the events after it.
- **At least once.** A broker failure, or a crash between publish and cursor, publishes the same
  events again with the same IDs. Webhooks deduplicates on the message UUID.
- **Where it runs.** On the replica that runs the scheduler (`--scheduler-enabled`), and only with
  a broker configured (`--publisher-http-enabled`, NATS, Kafka or SNS). Without a broker the relay stays off and the events wait in the control
  ledger; they go out, from the first one, once a broker is configured.

| Type | Fires when |
|---|---|
| `OPENED_ALERT` | The first failure of a fingerprint in a period. |
| `UPDATED_ALERT` | An occurrence: a repeat failure on an open, acknowledged or accepted alert. |
| `REOPENED_ALERT` | A resolved or accepted alert fails again (`reason`: `failed_again`, `amount_changed`, `acceptance_expired`). |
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
    "transactionId": "4219"
  }
}
```

Order an alert's events by `alertVersion`; the event ID is for identity only. An occurrence does
not change the version. Reconciliation does not suppress repeats or honour snoozes when it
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
| 400 | `VALIDATION`                | Unknown templateKind, invalid spec, invalid list filter, unknown query parameter, a missing note, a missing `by` (auth off) or a token that names no subject, an invalid `expiresAt`, `until` or transaction reference, or a value past its bound (below) |
| 400 | `MISSING_OR_INVALID_BODY`   | The request body is missing, is not valid JSON, names an unknown field, or is above 1 MiB |
| 400 | `INVALID_ID`                | Path UUID malformed |
| 401 | `UNAUTHORIZED`              | Missing/invalid token |
| 403 | `FORBIDDEN`                 | Token lacks the required scope |
| 404 | `NOT_FOUND`                 | Resource doesn't exist, or the rule is deleted |
| 409 | `CONFLICT`                  | A stale `If-Match`, or a write that lost a race to a concurrent one |
| 409 | `INVALID_TRANSITION`        | The entity's state forbids the action: evaluating a rule that is off, acknowledging an alert that is not open, resolving, accepting or snoozing a closed alert, resolving a continuous rule's alert that still fails |
| 409 | `TRANSACTION_REF_MISMATCH`  | A transaction reference does not back the resolution |
| 503 | `SERVICE_UNAVAILABLE`       | The control ledger or the data ledgers cannot be read; the check of a resolution could not run |
| 500 | `INTERNAL`                  | Anything else. The message is generic; the cause is in the logs |

**Bounds on what people type.** An alert keeps its fields in one control-ledger value of at most
16 KiB, next to its evidence, so the text a person adds is bounded and refused with `400
VALIDATION` past it: a `note` (ack, resolve, accept, snooze) is at most 1024 bytes, `by` and the
token subject at most 256, a rule's `labels` at most 32 entries and 1024 bytes as JSON, and a
resolution at most 10 `transactionRefs`, each `ledger` and `reference` at most 128 bytes. Behind
them, `alertlife.FitAlert` keeps every alert write under 14 KiB: past it, the evidence the alert
was accepted on, then its current evidence, become their summary (`evidenceTruncated`,
`evidenceDigest`); the captures keep them whole.

A `503` message is generic too: retry the request. Two cases have their own message. An action
that was recorded but whose result could not be read back says so: reload the alert, do not repeat
the action. A rule deleted whose alert sweep did not finish says so: send the `DELETE` again.

A failure to read or evaluate a rule's sources is not an HTTP error: the evaluation answers `200`
with `result: "ERROR"` and the `evaluation.failed` meta-alert opens.

Every list endpoint rejects a query parameter that it does not read. The server returns
`400 VALIDATION`, and the message names the parameters that the endpoint reads, for example
`unknown query parameter "status": this endpoint reads only cursor, pageSize, and query`. A
malformed query string, such as `status=%ZZ` or a `;` separator, also returns `400 VALIDATION`.

An evaluation that plans more alert transitions than the cap (200) succeeds normally (`200`) but
moves no data alert and opens the `alert.cap` meta-alert instead — see
[workflows.md §6b](./workflows.md#6b-the-alert-cap--withholding-a-runaway-plan).
