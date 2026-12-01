# API Reference

Reconciliation exposes one API surface: `/rules` and `/alerts`, on the auth scopes
(`reconciliation:read`, `reconciliation:write`) and the `ErrorResponse` shape described below.

> Status: ✅ shipped. Alert-transition events are delivered via the ledger's native events sink
> (see [Events](#events) below). Evaluations have no standalone evaluation resource, but their
> immutable captures are available from each rule's `/captures` endpoint.
> OpenAPI lives in [openapi.yaml](../../openapi.yaml).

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
it evaluates to an ERROR with an `engine.error` meta-alert saying the kind is unavailable. Captures,
alerts and accepted evidence snapshots keep the shape they were written with. See
[ADR-004](../prd/adr-004-multi-source-comparisons.md).

V1 validation messages present those inputs as **Source A** and **Source B**, while retaining the
stable machine path separately—for example, `Source A is missing an asset (field: left.asset)`.
This is a presentation-only change: request fields, stored specifications, and evidence keys remain
unchanged.

---

## V2 multi-source controls

The lifecycle, periodType, severity, scheduling, pagination, alert actions, and auth scopes match V1;
only the versioned route, typed template catalog, and evidence contracts differ.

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
    ],
    "tolerance": "0"
  },
  "severity": "high",
  "periodType": "daily"
}
```

The `201` rule contains `contractVersion: 2`. Evaluation evidence uses
`schemaVersion: 2`, `operation: "balance_equation"`, named source values/contributions, residual,
absolute residual, and tolerance.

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
    "tolerance": "100"
  }
}
```

Consensus passes only when every declared source is present and the widest balance spread is within
tolerance. Evidence names the minimum and maximum sources and lists missing source IDs.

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

## V1 Ledger Clarity (✅ shipped)

EE-gated. The contracts below match what's wired in [`internal/api/router.go`](../../internal/api/router.go) and exposed via [`openapi.yaml`](../../openapi.yaml). Underlying models live in [models/rule.go](../../internal/models/rule.go), [models/evaluation.go](../../internal/models/evaluation.go), [models/alert.go](../../internal/models/alert.go).

> Handler-level tests live in [handlers_test.go](../../internal/api/handlers_test.go); the end-to-end orchestration test ([v1_orchestration_test.go](../../internal/api/service/v1_orchestration_test.go)) is the canonical reference for the open/update/auto-resolve/re-open flow these endpoints drive.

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

A filter is a tree of these operators:

| Operator | Meaning | Example |
|---|---|---|
| `$match` | The key equals the value. | `{"$match": {"status": "OPEN"}}` |
| `$gt`, `$gte`, `$lt`, `$lte` | Compares a datetime key with the value. | `{"$gte": {"lastSeenAt": "2026-06-01T00:00:00Z"}}` |
| `$and`, `$or` | All or any of a list of filters. | `{"$and": [{…}, {…}]}` |
| `$not` | The opposite of one filter. | `{"$not": {"$match": {"status": "RESOLVED"}}}` |

`$match` and each comparison take exactly one key. To filter on two keys, combine them with `$and`.
Datetimes are RFC 3339 strings. A record with no value for a key never matches a comparison on that
key, but `$not` returns it.

The server returns `400 VALIDATION` for an unknown key or for an operator that the key does not
support. Each endpoint lists its keys below.

The `next` and `previous` cursors carry the filter, so later pages stay filtered. When you pass
`cursor`, the server ignores `query`, `pageSize`, and the body.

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
    ],
    "tolerance": "0"
  },
  "schedule": { "kind": "on_demand" },
  "severity": "high",
  "periodType": "monthly",
  "notifications": ["wh_xyz", "email:ops@buildr.com"],
  "labels": { "team": "treasury", "env": "prod" }
}
```

Returns `201` + the rule with `id`. Validation failures return `400 VALIDATION` (e.g. unknown `templateKind`, invalid spec).

`periodType` (`continuous` *(default)* · `daily` · `weekly` · `monthly`) sets **how long a reconciliation period is**: it scopes each failing fingerprint into a period, so a March break and an April break are distinct, independently-closable cases and resolving April never rewrites March. `continuous` keeps a single ongoing case per fingerprint (live monitoring). It is not how often the rule runs — that is `schedule`, and the two are independent: an hourly `schedule` with a `monthly` `periodType` is normal. The period type determines the `periodID` an alert is filed under: `monthly` yields `2026-07`. See [alert-period-model.md](./alert-period-model.md).

See [templates.md](./templates.md) for per-template spec schemas.

#### `GET /rules` — cursor-paginated list

Filter the list with the `query` parameter (see [Filtering lists](#filtering-lists)). The rule keys
are:

| Key | Operators | Value |
|---|---|---|
| `id` | `$match` | A rule id. The match is on a prefix: `"3f"` returns every rule whose id starts with `3f`. |
| `name` | `$match` | A rule name. |
| `templateKind` | `$match` | A template kind, for example `balance_equation`. |
| `enabled` | `$match` | `true` or `false`, as a JSON boolean. |
| `lastVerdict` | `$match` | `pass`, `fail`, or `error`. |
| `createdAt`, `updatedAt`, `lastEvaluatedAt` | `$match`, `$gt`, `$gte`, `$lt`, `$lte` | An RFC 3339 datetime. |

Labels and source ledgers are not filter keys.

This filter returns the rules whose last evaluation failed with an engine error:

```json
{"$match": {"lastVerdict": "error"}}
```

##### Liveness: `lastEvaluatedAt` / `lastVerdict`

Every rule — in the list and in `GET /rules/{id}` — carries two **read-only** fields describing its
most recent evaluation:

| Field | Meaning |
|---|---|
| `lastEvaluatedAt` | When the rule last completed an evaluation (the capture's `capturedAt`). |
| `lastVerdict` | `pass` · `fail` · `error` — `error` is an engine-side failure (resolver timeout, budget exceeded), not a data break. |

**Both are absent until the rule has run at least once.** A rule with no `lastEvaluatedAt` has never
been evaluated, which is *not* the same as a rule that evaluated and passed — a consumer that renders
the absence as green reports a dead scheduler as a clean book.

They exist so a caller can answer "did this rule actually run, and what did it say?" from the rules
list alone, instead of one [`GET /rules/{id}/captures`](#get-rulesidcaptures--evaluation-history-captures)
call per rule — the read shape a multi-stack collector needs, since a stack whose scheduler is down
raises no alerts and otherwise looks reconciled.

To separate *green* from *silent*, pair two filters. On `GET /alerts`, filter on
`{"$match": {"status": "OPEN"}}`. On `GET /rules`, list the rules that have not run since a cutoff:

```json
{"$not": {"$gte": {"lastEvaluatedAt": "2026-09-17T06:00:00Z"}}}
```

Use `$not` here, not `$lt`. A rule that has never run has no `lastEvaluatedAt`, so `$lt` does not
return it, but `$not` returns it.

##### Live alert tally: `alerts`

`GET /rules` — the list only — also carries each rule's live alert counts:

```json
"alerts": { "open": 3, "acknowledged": 1 }
```

Both figures span every period of the rule. Resolved and accepted alerts are in neither: they hold no
lifecycle marker, and the tally is an aggregate of those markers rather than a scan of alerts, so the
whole page costs **one** control-ledger call regardless of how many alerts exist (see
[ledger-v3-storage.md](./ledger-v3-storage.md#counting-alerts-one-grouped-aggregate-not-a-scan)).

`alerts` is **absent from `GET /rules/{id}`**, where it would buy a round trip for a number
`GET /alerts` filtered on `ruleID` already answers. Absent therefore means *not asked for* — never zero. A rule
with nothing live appears in the list with explicit zeroes.

They are a projection, not a new record: each evaluation stamps them onto the rule's control-ledger
account as account metadata riding its capture transaction, so they cost no extra write and no extra
round-trip. The capture remains the audit record ([ADR-003 §6](../prd/adr-003-checkpoint-anchor-and-crosscheck.md));
these two keys are last-write-wins derived state and do not move the rule's `revision`. `POST /rules`
and `PATCH /rules/{id}` neither accept nor modify them.

#### `GET /rules/{id}` — fetch one

#### `PATCH /rules/{id}` — partial update

Toggle `enabled`, change `severity`, edit `schedule`, replace `notifications` / `labels`. `templateSpec` edits require re-validation; the API rejects changes that would invalidate active alerts.

#### `DELETE /rules/{id}`

Removes the rule (its `rule:{id}` account metadata). Alerts already raised persist as their own
accounts — there is no relational cascade.

### Evaluations

#### `POST /rules/{id}/evaluate` — force-run

```json
{
  "at": "2026-06-17T15:00:00Z"
}
```

`at` is optional (defaults to now) — the nominal instant used to derive the reconciliation period.
Reconciliation is strictly **ledger↔ledger**: each source is read **live** at evaluation time (a
single aggregate is an internally consistent snapshot, ADR-003), and cross-ledger skew is absorbed by
the template's `tolerance`. Returns `200` + the evaluation result (not persisted — see the status note):

```json
{
  "id":        "ev_…",
  "ruleID":    "rul_…",
  "startedAt": "…",
  "endedAt":   "…",
  "result":    "PASS" | "FAIL" | "ERROR",
  "evidence":  [ { "fingerprint": "asset:USD/2", "passed": false, "evidence": {…} }, … ],
  "costUnits": 0,
  "error":     ""
}
```

`evidence` records every passing and failing fingerprint and the exact values used for its verdict.
This complete roster documents both breaks and successful reconciliations, including passes that do
not mutate an alert. The evaluation object itself is **not** a durable entity (a deterministic
projection, RFC §4.4.2) — but each run's
**capture** is (ADR-003), queryable via `GET /rules/{id}/captures` below.

#### `GET /rules/{id}/captures` — evaluation history (captures)

The immutable capture recorded per evaluation (ADR-003): positive assurance on a pass, evidence for
every break, and successful evidence when a pass resolves an active alert. Evidence retention is
planned per fingerprint, so an overall `FAIL` capture can contain both failing and successful
resolution evidence. **Captures are first-class ledger transactions**, queried **live**, with no
event sink required. The alert-transition timeline (`/alerts/{id}/events`) is also served live, as
a projection over the rule's activity stream. Cursor-paginated, most-recent-first. Optional
`?period=` scopes to one reconciliation period.

```json
{
  "cursor": {
    "pageSize": 15, "hasMore": false, "previous": "", "next": "",
    "data": [
      {
        "transactionID": 4213,
        "ruleID":        "rul_…",
        "periodID":      "2026-03",
        "evaluationID":  "ev_…",
        "templateKind":  "balance_equation",
        "verdict":       "fail",
        "trigger":       "scheduled",
        "capturedAt":    "2026-03-01T00:00:00Z",
        "evidence": {
          "asset": "USD/2",
          "leftSource": "ledger:main",
          "leftBalance": "100",
          "rightSource": "ledger:control",
          "rightBalance": "95",
          "difference": "5",
          "signedDiff": "5",
          "tolerance": 0
        }
      }
    ]
  }
}
```

`transactionID` is the ledger-local id of the underlying capture transaction. Read path: the store
lists transactions on the rule's capture bucket address (`capture:rule:{ruleId}:per:*`) — which is why
provisioning declares the transaction address index. Bounded to one rule's captures; a native
`ListTransactions` cursor is the follow-up for very high-volume continuous rules (F23-class).

### Alerts

An **Alert** is the stable, dedup'd entity for one `(rule, fingerprint, period)` triple — at most one alert per triple. Within a period, reopens after RESOLVED flip status back to OPEN **in place** (same id); the same fingerprint failing in a *new* period is a fresh case (new id). For a rule with `periodType: continuous` there is a single ongoing period, so it behaves as one immortal case per `(rule, fingerprint)`. The transition history is the control-ledger's append-only log (see [Events](#events)). See [alert-period-model.md](./alert-period-model.md).

#### `GET /alerts` — list

Filter the list with the `query` parameter (see [Filtering lists](#filtering-lists)). The alert keys
are:

| Key | Operators | Value |
|---|---|---|
| `id` | `$match` | An alert id. |
| `ruleID` | `$match` | A rule id. The key is `ruleID`, as in the response. The server rejects `ruleId` with `400 VALIDATION`. |
| `status` | `$match` | `OPEN`, `ACKNOWLEDGED`, or `RESOLVED`. Values are case-sensitive. |
| `severity` | `$match` | `info`, `low`, `medium`, `high`, or `critical`. |
| `fingerprint` | `$match` | A fingerprint, for example `asset:USD/2`. |
| `periodID` | `$match` | A period, for example `2026-03` or `continuous`. |
| `firstSeenAt`, `lastSeenAt` | `$match`, `$gt`, `$gte`, `$lt`, `$lte` | An RFC 3339 datetime. |

There is no `since` key. This filter returns the alerts seen since 1 June 2026:

```json
{"$gte": {"lastSeenAt": "2026-06-01T00:00:00Z"}}
```

This filter returns the active alerts of March 2026. When it returns none, March 2026 is green:

```json
{"$and": [
  {"$match": {"periodID": "2026-03"}},
  {"$or": [{"$match": {"status": "OPEN"}}, {"$match": {"status": "ACKNOWLEDGED"}}]}
]}
```

#### `GET /alerts/{id}` — fetch

```json
{
  "id":               "alr_…",
  "ruleID":           "rul_…",
  "fingerprint":      "asset:USD/2",
  "periodID":         "2026-03",
  "status":           "OPEN" | "ACKNOWLEDGED" | "RESOLVED",
  "severity":         "high",
  "firstSeenAt":      "…",
  "lastSeenAt":       "…",
  "occurrenceCount":  4,
  "lastEvaluationID": "ev_…",
  "evidence":         { … },
  "ack":              { "by": "…", "at": "…", "note": "…" },
  "resolution":       null,
  "labels":           { "team": "treasury" }
}
```

`occurrenceCount` is the count of FAIL events on this alert across its reopen cycles **within its period** (for a rule with `periodType: continuous`, that's the lifetime count, since there is one unbounded period). Finer per-episode counts can be derived from `/events`.

#### `GET /alerts/{id}/events` — append-only timeline

The alert's lifecycle history, newest first and cursor-paginated (`pageSize`, `cursor`). It is a
**projection** over the rule's activity stream on the control ledger: the same committed transition
transactions `GET /rules/{id}/timeline` is built from, filtered to this alert. No external sink is
involved.

Each event has a `type` (`fail`, `pass`, `ack`, `resolve`, `accept`, `snooze`, `unsnooze`), a
`prevStatus` / `newStatus`, the `evaluationID` that caused it when there is one, the transition
`payload`, `at` (when the transition happened) and `createdAt` (when the ledger recorded it). A
reopen is a `fail` whose `prevStatus` is `RESOLVED`, not a separate type.

Each event also carries the `transactionId` of the control-ledger write behind it. That write is
covered by the ledger's signed audit chain. To get its audit entry, call
`GET /audit/entries/by-transaction/{transactionId}`: the transaction id is not the bucket-wide audit
sequence that indexes `GET /audit/entries`.

`notify` is always `true` on this read path. Write-time notification suppression is not replayed
here (see [notification-suppression.md](../archive/notification-suppression.md)): a consumer that suppresses
repeats decides what to publish.

**Cost:** a page scans the rule's whole activity account, so it is O(rule history), like the rule
timeline. An alert-keyed index would make it O(alert history); that is a deferred follow-up.

#### `POST /alerts/{id}/ack`

```json
{ "by": "ops@buildr.com", "note": "investigating" }
```

Idempotent. Status transitions `OPEN → ACKNOWLEDGED`.

#### `POST /alerts/{id}/resolve`

Two body shapes — distinguished by presence of `transactionRefs`:

```json
// auto / fixed-by-booking
{ "by": "ops@buildr.com", "note": "GBP corridor caught up", "transactionRefs": ["tx_…"] }
```

Status transitions to `RESOLVED` with `resolution.kind = "fixed_by_booking"` (or `"auto"` if the system path closed it).

#### `POST /alerts/{id}/accept` — business acceptance

```json
{
  "by":        "treasurer@buildr.com",
  "note":      "Settlement lag on GBP corridor — confirmed by treasury.",
  "expiresAt": "2026-07-17T00:00:00Z"
}
```

Note is **required**. Evidence at acceptance time is frozen onto `resolution.evidenceSnapshot`. If `expiresAt` is set and the rule still fails at expiry, the alert reopens in place (same id) — the prior resolution is preserved in the ledger log, the item's current `resolution` is cleared.

#### `POST /alerts/{id}/snooze` — mute notifications until a future instant

```json
{ "by": "ops@buildr.com", "until": "2026-06-25T18:00:00Z", "note": "migration in flight" }
```

Records a mute intent until `until` (which must be in the future): the alert keeps failing, keeps its status, and **keeps counting against period-green**. The `snooze` metadata + a `snoozed` transition are written; a consumer honours the window — recon no longer gates delivery itself (see [notification-suppression.md](../archive/notification-suppression.md) and [workflows.md §5](./workflows.md)). Re-snoozing overwrites the window; resolving the alert clears it. Rejects a RESOLVED alert and a non-future `until`. The current snooze is exposed on the alert as `snooze`.

#### `POST /alerts/{id}/unsnooze` — lift a snooze early

```json
{ "by": "ops@buildr.com" }
```

Clears an active snooze before its window elapses. Idempotent — unsnoozing an alert that isn't snoozed returns it unchanged and emits no event.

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

An unknown `scope`, or a parameter other than `scope` and `limit`, returns `400 VALIDATION`. The ledger applies the scope, and a rejected write appears in the scope of what it tried to do.

Each entry carries:

- `sequence`: the ledger's bucket-wide audit sequence, shared with other ledgers, so numbers skip.
- `timestamp`, `orderCount`, `ledgers`.
- `outcome` (`success` or `failure`), with `failureReason` and `failureMessage` on a failure.
- `payload` and `signature` (base64), `keyId` and `signed`. The check is `ed25519.Verify(publicKey, payload, signature)`.
- `actions`, read from the signed payload: what the batch requested, for example `{"kind": "Create index", "detail": "transaction address"}`.
- `activity`, on an action only: what reconciliation recorded, read from the signed payload. It has the `kind` (the rule timeline's kinds, for example `alert.acknowledged`), `ruleId`, `contractVersion`, `occurredAt`, `correlationId` and the kind's `payload`.

#### `GET /audit/entries/{sequence}` — one entry

The same fields. For an unsigned entry, `actions` come from the ledger's per-order items, which only this read carries.

#### `GET /audit/entries/by-transaction/{transactionId}` — the proof of one write

The entry that committed a control-ledger transaction, such as an alert event's `transactionId`. Returns `404` when no entry matches. It also returns `404`, and logs an error, when the entry's signed payload does not carry that transaction. See [audit-chain-v3.md §10](./audit-chain-v3.md#10-per-event-verification--resolving-an-alert-event-to-its-audit-entry).

---

<a id="events"></a>
## Listing the accounts behind an alert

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
answer would read as "nothing matched".

It does not reproduce the evaluation that recorded the query: a deadline cutoff inside a stored
query is a literal and stays fixed, but balances are always read live (ADR-003), so the answer is
the current set matching that fixed predicate.

## Events

### Rule timeline

`GET /rules/{ruleID}/timeline` returns one
newest-first, cursor-paginated history containing rule revisions, evaluation
observations, and alert lifecycle activity. Every item uses a common envelope:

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
  "recordedAt": "2026-07-18T10:30:00.042Z",
  "payload": {}
}
```

Read the current rule with `GET /rules/{id}` and page the
timeline independently below it. `revision` on the current rule and
`ruleRevision` on an evaluation identify the exact effective configuration.
The journal is forward-only: pre-rollout state is not presented as invented
lifecycle activity.

Reconciliation runs **no message bus of its own**. Every alert transition writes a self-describing
`last_transition` envelope into the `alert:item` metadata in the same atomic batch as the state
change, so the control-ledger's log entry for that write carries "what happened":
`COMMITTED_TRANSACTION` for lifecycle moves and status-neutral snooze/unsnooze interactions.

> **Superseded on 2026-12-01.** The events sink below was the prototype's; it is removed. Alert events are published on the Stack broker by an outbox relay: see "Alert events" in `control-ledger-layout-spike.md`.

Delivery is the **ledger's native events sink**. When the operator sets `--events-sink-url`,
reconciliation provisions an HTTP webhook sink at boot (name `reconciliation`, event types
`[COMMITTED_TRANSACTION, SAVED_METADATA, DELETED_METADATA]`, optional `--events-sink-secret` for the
`X-Webhook-Signature` HMAC). The ledger delivers each matching committed log entry to the endpoint
(e.g. the Webhooks module). The metadata types remain subscribed for compatibility with older or
direct metadata writers. Sink filtering is by event *type*, not ledger, so consumers filter on the
configured control-ledger name (default `reconciliation`).

| Transition (`type`) | Fires when |
|---|---|
| `reconciliation.alert.opened`        | first failing eval for a fingerprint |
| `reconciliation.alert.occurred`      | repeat failure while OPEN/ACK (OCC bump) |
| `reconciliation.alert.reopened`      | same fingerprint fails after RESOLVED (status → OPEN) |
| `reconciliation.alert.acknowledged`  | human ack'd |
| `reconciliation.alert.resolved`      | `fixed_by_booking` closure |
| `reconciliation.alert.accepted`      | business acceptance |
| `reconciliation.alert.auto_resolved` | next eval passes (system close) |
| `reconciliation.alert.snoozed` / `.unsnoozed` | operator mute / lift |

**Envelope** (the `last_transition` metadata value, carried in the log entry's `account_metadata`
or `saved_metadata` payload):

```json
{
  "type": "reconciliation.alert.resolved",
  "subject": "alert:{ruleID}:{fingerprint}",
  "alertID": "…",
  "prevStatus": "ACKNOWLEDGED",
  "newStatus": "RESOLVED",
  "occurredAt": "2026-06-22T10:00:00Z",
  "correlationID": "{evaluationID}",
  "payload": { "resolution": { "kind": "fixed_by_booking", "by": "…", "note": "…" } }
}
```

`correlationID` is the evaluation id for eval-driven transitions (opened/occurred/reopened/
auto_resolved), empty for operator actions. **No recon-side notify gate** — the ledger emits an
event per committed write; repeat-suppression and snooze *muting* are a **consumer** concern (the
Webhooks module / a future digest), driven by the `occurred` bumps and the `snooze` metadata (see
[notification-suppression.md](../archive/notification-suppression.md)). This is a deliberate deferral (RFC §4.4);
the write-side `notify` flag and the watermill publisher were removed with Postgres.

The events sink remains delivery infrastructure. Product history reads use the
rule-scoped activity account and do not scan the global Ledger log.

---

## Error responses

All endpoints share the existing `ErrorResponse` shape:

```json
{ "errorCode": "VALIDATION", "errorMessage": "…", "details": "…" }
```

| HTTP | `errorCode` | When |
|---|---|---|
| 400 | `VALIDATION`         | Bad request body, unknown templateKind, invalid spec, invalid list filter, unknown query parameter on a list endpoint |
| 400 | `INVALID_ID`         | Path UUID malformed |
| 401 | `UNAUTHORIZED`       | Missing/invalid token |
| 403 | `FORBIDDEN`          | Token lacks the required scope |
| 404 | `NOT_FOUND`          | Resource doesn't exist |
| 409 | `CONFLICT`           | Concurrent transition lost the ledger marker guard (compare-and-swap); low-concurrency control-plane, rare (see F22 in the migration log) |
| 422 | `BUSINESS_RULE`      | E.g. accept-without-note, resolve-on-already-resolved |
| 500 | `INTERNAL`           | Engine error, resolver timeout — also raises an `engine.error` meta-alert |

Every list endpoint rejects a query parameter that it does not read. The server returns
`400 VALIDATION`, and the message names the parameters that the endpoint reads, for example
`unknown query parameter "status": this endpoint reads only cursor, pageSize, and query`. A
malformed query string, such as `status=%ZZ` or a `;` separator, also returns `400 VALIDATION`.

An evaluation that would open more new alerts than the service permits succeeds normally (200) but
withholds its alert transitions and raises an `alert.cap` meta-alert instead — see
[workflows.md §6b](./workflows.md).
