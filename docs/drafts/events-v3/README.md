# Reconciliation v3 alert events

Status: **draft**, decided in RFC 0022 "Reconciliation v3 on Ledger v3" (formancehq/internal-rfcs#37, event identity settled in `8d32db6`). The branch `spike/control-ledger-layout` publishes them: `service.EventRelay` in `internal/api/service/port_events.go`. The Webhooks module consumes them. The payload schema is [alert-event.schema.json](./alert-event.schema.json), derived from the Go types the relay publishes.

## Envelope

Reconciliation publishes on the Stack broker through the go-libs publisher, on the topic `reconciliation`, like v2.5.0. Every message uses the go-libs `publish.EventMessage` envelope:

```json
{
  "idempotency_key": "0193a1c4-7e2b-7c41-9d0e-5b8f2a6c1d34",
  "date": "2026-12-01T14:05:12Z",
  "app": "reconciliation",
  "version": "v3",
  "type": "RESOLVED_ALERT",
  "payload": { "alert": {}, "event": {} }
}
```

- `version` is `v3`, the payload version. v2.5.0 published `v1`.
- `idempotency_key` is the **event ID**: a UUIDv7 drawn when the transition is planned and stored with it in the control ledger. The broker message UUID is the same value.
- `date` is the time of the transition.
- Webhooks lowercases `app` and `type` and joins them: subscribers match `reconciliation.resolved_alert`.

The event ID survives a cluster restore, because it is written with the transition. An event re-sent after a restore keeps its ID, and a transition written after the restore gets a new one. A control ledger transaction ID or log sequence would not: a restore reuses them.

## Event types

The types are the v2.5.0 ones, so existing webhook subscriptions keep matching.

| Type | Record action | Published when | `event.type` |
|---|---|---|---|
| `OPENED_ALERT` | `alert.opened` | An evaluation fails a check that has no alert yet in the period | `fail` |
| `UPDATED_ALERT` | `alert.occurred` | A later evaluation finds another gap or another evidence on an open, acknowledged or accepted alert: an occurrence | `fail` |
| `ACKNOWLEDGED_ALERT` | `alert.acknowledged` | A person acknowledges an `OPEN` alert | `ack` |
| `RESOLVED_ALERT` | `alert.resolved` | A passing evaluation (`auto`), a person (`fixed_by_booking`), an evaluation that no longer reports the fingerprint (`not_reported`) or a rule deletion (`rule_deleted`) closes the alert | `pass`, or `resolve` for a person |
| `ACCEPTED_ALERT` | `alert.accepted` | A person accepts the discrepancy | `accept` |
| `REOPENED_ALERT` | `alert.reopened` | A closed alert fails again. `event.payload.reason` is `failed_again` after a resolution, `amount_changed`, `rule_changed` or `acceptance_expired` after an acceptance | `fail` |
| `SNOOZED_ALERT` | `alert.snoozed` | A person snoozes an `OPEN` or `ACKNOWLEDGED` alert | `snooze` |
| `UNSNOOZED_ALERT` | `alert.unsnoozed` | A person lifts a snooze | `unsnooze` |

- **Every occurrence publishes `UPDATED_ALERT`** and takes the alert's next version. An evaluation that finds the same gap writes nothing on the alert and publishes nothing, even when the balances behind the gap moved. `evaluation.failed` follows the same rule with its error: the same one, run after run, publishes once.
- **A snoozed alert still publishes.** The consumer holds the notifications of an alert whose `snooze.until` is ahead. Every transition that closes an alert clears its snooze.
- **An acceptance past its `expiresAt` ends at the next evaluation.** It publishes `REOPENED_ALERT` with `acceptance_expired` when the gap is still there, `RESOLVED_ALERT` when it is gone. Nothing is published at the date itself.
- **Meta-alerts** use the same types. Their `alert.fingerprint` is `evaluation.failed` (an evaluation could not read, evaluate or write, or found more alerts to open than the rule allows; `alert.error` says why), and their `periodID` is `meta`. A consumer that only wants business discrepancies filters them out by fingerprint.

## Payload

The payload carries the alert and the event as the API answers them, so a consumer reads one shape and can act without an API call:

- `alert`: the alert as it stands **when the event is published**, in the shape of `GET /alerts/{alertID}`. The relay reads it at publish time, so it can already show a later transition. `alert.version` is the alert's version at that time.
- `event`: the transition, as `GET /alerts/{alertID}/events` returns it. `event.id` is the event ID. `event.payload` holds the fields of the transition's record: `action`, `at`, `event`, `fromVersion`, `fromStatus`, `toStatus`, and, depending on the transition, `evaluation`, `reason`, `resolution`, `amount`, `notable`, `actor`, `by` and `note`. A person's action also carries the fields it writes on the alert, such as `transactionRefs`. A field may be added: read those you need and ignore the others.

Example `RESOLVED_ALERT` payload, after a corrective booking:

```json
{
  "alert": {
    "id": "6f0d6c1e-2a4b-4c8e-9f51-0b7c2d3e4f50",
    "ruleID": "0b5e2f7a-1c3d-4e5f-8a9b-1c2d3e4f5a6b",
    "fingerprint": "asset:USD/2",
    "periodID": "2026-12",
    "status": "RESOLVED",
    "severity": "high",
    "firstSeenAt": "2026-12-01T09:00:00Z",
    "openedAt": "2026-12-01T09:00:00Z",
    "lastSeenAt": "2026-12-01T13:00:00Z",
    "occurrenceCount": 5,
    "lastEvaluationID": "0193a0f2-1b3c-7d4e-8f50-6a7b8c9d0e1f",
    "resolution": {
      "kind": "fixed_by_booking",
      "by": "ops@example.com",
      "at": "2026-12-01T14:05:12Z",
      "note": "Booked the missing transfer",
      "transactionRefs": ["client-funds#4182"],
      "actor": { "subject": "ops@example.com", "source": "token" }
    },
    "labels": { "team": "treasury" },
    "updatedAt": "2026-12-01T14:05:12Z",
    "version": 7
  },
  "event": {
    "id": "0193a1c4-7e2b-7c41-9d0e-5b8f2a6c1d34",
    "alertID": "6f0d6c1e-2a4b-4c8e-9f51-0b7c2d3e4f50",
    "type": "resolve",
    "prevStatus": "ACKNOWLEDGED",
    "newStatus": "RESOLVED",
    "payload": {
      "action": "alert.resolved",
      "at": "2026-12-01T14:05:12Z",
      "event": "0193a1c4-7e2b-7c41-9d0e-5b8f2a6c1d34",
      "fromVersion": "6",
      "fromStatus": "ack",
      "toStatus": "resolved",
      "resolution": "manual",
      "notable": "true",
      "transactionRefs": "[\"client-funds#4182\"]",
      "actor": "ops@example.com",
      "by": "ops@example.com",
      "note": "Booked the missing transfer"
    },
    "at": "2026-12-01T14:05:12Z",
    "isReopen": false,
    "transactionID": 4182
  }
}
```

## Delivery

- **After the commit, through one relay.** No request publishes. `EventRelay` reads the control ledger's record feed after a cursor, publishes each alert transition in commit order, then moves the cursor. An evaluation or an action nudges it, and it also polls every 2 seconds. For an evaluation, the transitions commit in the same atomic batch as the capture, or, when hundreds of alerts move, in batches before it.
- **At least once.** The cursor is an entity of the control ledger (`relay:events`), moved with compare-and-swap. A broker failure, or a crash between publish and cursor, publishes the same events again with the same IDs. A restore rewinds the cursor with the records, so the relay never republishes what the restore removed.
- **No duplicate webhook deliveries.** Webhooks deduplicates on the broker message UUID, which is the event ID.
- **One relay per Stack.** The relay runs on the replica that runs the scheduler, and only with a broker configured. Without a broker, the events wait in the control ledger and go out, from the first one, once a broker is configured.
- **Ordering.** One relay publishes in commit order. After a retry, two events of one alert may arrive out of order. Keep the `alert` with the highest `version`, and deduplicate on `event.id`. Several events can carry the same `alert.version`: `alert` is read when the event is published, so events published from one page see the same state. `event.payload.fromVersion` is the version each transition started from.
- **No Ledger events sink.** The sink filters on event types only, publishes ledger log events, and identifies them by a log sequence that a restore reuses. Reconciliation does not use it (Jira EN-2724 is not needed).

## Evolution

Within v3 the payload only grows. Later minors add fields and enum values, such as new template kinds, and keep `version` at `v3`. A consumer ignores fields and values it does not know.

## Changes from v2.5.0

| | v2.5.0 | v3 |
|---|---|---|
| Envelope `version` | `v1` | `v3` |
| Payload | `{alert, event}`, with the v2 alert event row | `{alert, event}`, as the API answers them. `event.notify`, which was `true` on every message sent, and the two `createdAt` (now `event.at` and `alert.firstSeenAt`) are gone |
| `idempotency_key` | The alert event row ID | The event ID, a UUIDv7 stored with the transition; also the message UUID |
| Snooze events | Published | Published (snooze ships in v3.0.0) |
| Repeat failure | `UPDATED_ALERT` on every failing run | `UPDATED_ALERT` when the gap changed; the alert takes a new version |
| Status of an accepted alert | `RESOLVED` | `ACCEPTED`, in the alert and in `prevStatus` and `newStatus` |
| Reopen reasons | None | `failed_again`, `amount_changed`, `rule_changed`, `acceptance_expired` |

When the events slice (S13, EN-2763) lands on `main`, the schema is generated from the Go types into `docs/events/`, as Ledger does with `docs events --write-dir docs/events`, and this draft moves there.
