# Drafts

V1.1+ ideas and EE+ "Finance Ops" notes. **Not committed scope.** Material here is exploratory — if it survives design-partner contact, it graduates into the PRD or a topical doc under [`technical/`](../technical/).

> Use this folder the way `ledger-v3-poc/docs/drafts/` is used: a working space for RFCs and forward-looking notes.

---

## V1.1 carve-outs

Documented in the main PRD ([§6.2 fast-follow catalog](../prd/README.md#62-v11-fast-follow-catalog)) but worth listing here as a working agenda:

| Item | What's needed |
|---|---|
| `account_inactivity` template       | `ledgerPostings(...)` source + `lastActivity(source)` builtin + `now()` |
| `posting_rate` template             | `postings(source).count` builtin |
| `metadata_invariant` template       | `accounts(source).all(a, has(a.metadata.X))` |
| `cross_account_ratio` template      | Per-account iteration + multi-source comparison |
| Flap suppression                    | Alert-layer feature. Snooze ships in v3.0.0 (RFC 0022, decided 2026-12-04); the spike branch serves it (snooze and unsnooze actions, `SNOOZED_ALERT` and `UNSNOOZED_ALERT`) |
| Daily digest                        | Per-recipient aggregation owned in-module |

The fctl `rules explain` command (pretty-print `rule.compiled_cel`) is moot: ADR-006 removed CEL, and rules no longer store a compiled formula.

---

## V2 — EE+ "Finance Ops" pack

The strategic vector for the engine kernel — see [PRD §2](../prd/README.md#2-context--opportunity). Continuous reconciliation against corporate GLs (NetSuite / Sage / Xero / SAP).

Open questions:

- **Adapter sequencing.** NetSuite first? QuickBooks? Sage? Driven by design-partner demand once V1 lands.
- **Period semantics.** GL accounting periods (month-close, fiscal year) are first-class — the engine needs `Period` as an object-model type with builtins like `lastMonth()`, `thisFiscalYear()`.
- **Multi-entity `forEach`.** Trial-balance reconciliation per legal entity is a common shape.
- **Cross-ledger (Ledger v3).** A single rule comparing balances across multiple Formance ledgers becomes natural once v3 ships. Kernel-side it's just `ledgerSet(ledgerA, q1) vs ledgerSet(ledgerB, q2)`.

---

## Open product questions

| Question | Notes |
|---|---|
| Product name — Ledger Clarity vs Ledger Transparency | Decided 2026-10-21: **Reconciliation** |
| ~~Acceptance expiry — auto-reopen the alert in place at `expiresAt`, or wait for the next eval to flip it?~~ | **Decided.** The scheduler reopens an expired acceptance in place at the rule's next tick, with the reason `acceptance_expired`, without waiting for a failure (`alertlife.ExpireAcceptances`) |
| Daily digest scope — per-recipient only, or per-team / per-ledger | Leaning per-recipient first |
| Scheduler host — in-process vs Temporal | Leaning Temporal (already in stack); needs architecture review |

---

## RFCs

| RFC | Status | Summary |
|---|---|---|
| [K/V store for control state](./rfc-kv-store-control-state.md) | Draft | What a planned Ledger 3.1 generic K/V store would change for mutable control state (safe concurrent rule updates for 2.4.1 parity, no more marker accounts). Reviewed 2026-10-07: the store is unspecified and unscheduled (EN-1426), so the defects found are fixed with today's Ledger v3 primitives, and the code hides compare-and-swap behind one storage port so the switch replaces an adapter. |
| [Reconciliation v3.0.0 API contract](./openapi-v3.yaml) | Draft | The public HTTP contract decided in RFC 0022: 15 operations and `/_info` in v3.0.0, snooze, unsnooze and the rule preview included, five templates plus `stale_holds` marked Phase 4, routes without a version prefix, `ETag` and `If-Match` (409 `CONFLICT` on a stale version), RFC-0016 error codes (no 422), `Idempotency-Key`, `X-Request-ID`, opaque cursors, integer tolerances in minor units (an asset without an entry is exact). The spike branch serves most of it through `openapi.yaml`; see [Where the spike differs](#where-the-spike-differs). S12 (EN-2762) closes the gaps and replaces `openapi.yaml`. |
| [Reconciliation v3 alert events](./events-v3/README.md) | Draft | The broker events of RFC 0022, as the spike's relay publishes them: the v2.5.0 types kept (snooze included), envelope `version` `v3`, payload `{alert, alertVersion, event}` with a JSON Schema, event ID = a persisted UUIDv7 used as `idempotency_key` and message UUID, at least once, `UPDATED_ALERT` on every occurrence. S13 (EN-2763) brings them to `main`. |

### Where the spike differs

The branch `spike/control-ledger-layout` serves the contract on the control ledger port. These gaps are deliberate: the target contract stays as written, and the slices close them. The code review of 2026-12-01 in [control-ledger-layout-spike.md](../technical/control-ledger-layout-spike.md#code-review-of-2026-12-01) lists those left for the slices.

| Target contract | What the spike does |
|---|---|
| `X-Request-ID` on every response | Not sent |
| `Idempotency-Key` with `Idempotent-Replay` | Served on the eight writes since 2026-12-07, with the marker transaction of RFC 0022 `895cd22`. The marker rides on the request's first commit and stores no response: a replay answers the success status with the entity as it is now; a recorded refusal replays word for word. See `../technical/control-ledger-layout-spike.md`, Idempotency-Key. Markers are kept for the life of the control ledger, beyond 24 hours |
| 503 `UNAVAILABLE` | 503 `SERVICE_UNAVAILABLE` |
| `version` an integer, `ETag` `"3"` | `version` a string, `ETag` `"3"` |
| Error codes `VALIDATION`, `NOT_FOUND`, `INTERNAL` | Also `INVALID_ID` and `MISSING_OR_INVALID_BODY`, which the target folds into `VALIDATION` |
| `GET /alerts` defaults to `OPEN` and `ACKNOWLEDGED` | Every status unless the query filters on `status` |
| Query parameters (`status`, `ruleID`, `periodID`, `severity`, `enabled`, `templateKind`, `verdict`) | A `query` filter DSL on lists, and `period` on captures |
| Lists ordered by `id` with opaque cursors | Alerts most recently seen first, offset cursors, paged in memory |
| No `by` in alert action bodies; the actor comes from the token | `by` accepted. With authentication on, the actor is the token's `sub`, else `client:<client_id>`; a token with neither is refused, never attributed to `by` |
| `resolution.transactionRefs` as `{ledger, transactionID \| reference}` | Strings `ledger#id` or `ledger@reference` |
| Evidence `schemaVersion` `3` | `2` |
| `POST /rules/preview` answers `verdict` (`pass`, `fail`, `error`), `failedStage`, `startedAt` and `endedAt`, like a capture | Answers `result` (`PASS`, `FAIL`, `ERROR`), `pit`, `startedAt` and `endedAt` |
| Later-minor routes | Still served: `/alerts/{id}/events` and `/rules/{id}/timeline`. They stay in phase 4, and S12 does not port them |

Archived on 2026-10-08: the [ledger-native storage RFC](../archive/rfc-ledger-native-storage.md) and the [migration dev log](../archive/ledger-v3-migration-log.md). See [archive](../archive/README.md).

---

## RFC-shaped placeholders

When one of the above grows enough teeth to merit its own RFC, add it here as a sibling markdown file. Suggested template:

```markdown
# RFC — <Short title>

**Status:** Draft / Under review / Accepted / Rejected
**Owner:** <Name>
**Date:** YYYY-MM-DD

## Problem
## Proposal
## Tradeoffs
## Alternatives considered
## Open questions
```

Same shape as `ledger-v3-poc/docs/drafts/`.
