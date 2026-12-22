# Ledger v3 gRPC: what Reconciliation uses, what it could use

Audit of 2026-12-01. It compares three things:
- what the Reconciliation v3 spike calls on the Ledger;
- what the Ledger gRPC API offers, on `main` at `547874fe3` (protocol 40);
- what Connectivity v1 does, on `main` at `f2d47af5`.

Ledger facts were read in the Ledger source, at the files cited. Measurements were taken on Ledger `main` at `1b606067c`, one local node.

## Transports, to start with

- **Reconciliation to the Ledger is already gRPC.** `internal/ledger.Client` wraps `ledger.BucketService` on vendored protos (protocol 40). Every write is one `Apply` of a `SignedApplyBatch` with an idempotency key; reads use `ListAccounts`, `ListTransactions`, `AggregateVolumes`, `GetTransaction`, `GetLog` and the audit RPCs.
- **HTTP is only Reconciliation's own API**, served to the console and to customers (chi, `openapi.yaml`). It has no gRPC twin.

## 1. What the Ledger gRPC API gives, and how the spike uses it

The "Spike before R1–R7" column describes the spike when the audit was made. Section 4 lists what
changed since, and supersedes this column where they differ.

| Feature | What the Ledger does | Spike before R1–R7 | Verdict |
|---|---|---|---|
| Atomic batch | One `Apply` is one Raft proposal, all or nothing, and may span ledgers. Orders run in sequence, and later orders see earlier ones (`internal/infra/state/machine.go:1613-1677`, `internal/domain/processing/processor.go:280`) | One unit of work = one `ApplyBatch` | **Used as intended** |
| Idempotency key | `ApplyBatch.idempotency_key`: one per batch, 256 bytes at most, **global to the cluster, not per ledger** (`docs/technical/architecture/subsystems/admission/idempotency.md:13-14`). The TTL is a cluster policy, 24 h by default. A replay returns the original logs and the trailer `ledger-apply-replayed: true`. A rejected batch freezes its key when the failure is deterministic (`internal/domain/errors.go:305-312`) | Key = `cs2:` + SHA-256 of the unit's key, which derives from the business identity and the versions read | Used. **Gaps:** the key does not name the control ledger, although the scope is global; the TTL is assumed, not read; the replay trailer is ignored |
| Transaction reference | Unique per ledger, 4096 bytes at most. A second writer gets `TRANSACTION_REFERENCE_CONFLICT` (`ALREADY_EXISTS`), with `existingTransactionId` in the details (`internal/domain/processing/processor_transaction.go:72-92`) | `{kind}:{id}:v{n+1}` is the version lock; bumps and records carry a reference derived from the unit's key | **Used as intended** |
| `skippable_reasons` | An order can ask to be skipped instead of failing the batch on a whitelisted reason. For `create_transaction`, the only one is `TRANSACTION_REFERENCE_CONFLICT`. The skip writes an `OrderSkippedLog` and the batch succeeds (`misc/proto/bucket.proto:643-660`) | Not used | Not for version locks: a conflict must abort the whole unit. A possible use: making a late replay of a capture's record a no-op. Low value |
| TRANSIENT accounts | Never stored, and must be at zero at the end of the batch, across ledgers (`internal/infra/state/write_set.go:1162-1250`) | Guard without a write; occurrence hold since 2026-12-01 | **No longer used** (2026-12-21): formancehq/ledger#2842 removes them, and the guard without a write and the occurrence hold are gone (2026-12-22) |
| Numscript `balance()` / `meta()` | Available, with feature flags per script; `balance()` refuses a negative balance (numscript v0.1.3) | Not used: the guards are postings | Not needed; postings suffice and stay readable |
| Stored Numscript | `SaveNumscript` through `Apply`, with immutable versions; run by `ScriptReference{name, version}`. `latest` may answer `STALE_PROPOSAL` | The prototype used them; `ledgerstate` sends plain scripts | Optional: smaller batches and a named script in the audit. Pin an exact version, never `latest` |
| What `Apply` returns | `ApplyResponse.logs`: for each transaction, its ID, reference, `inserted_at` and `post_commit_volumes`, plus an optional server-signed envelope (`bucket.proto:293-295`; common.proto:139-157) | **Ignored.** `Commit` recomputes the versions; every action re-reads the alert afterwards | **To use** (R3) |
| Read consistency | Reads are linearizable by default. An `Apply` returns once applied, so a read that follows sees it. Filtered reads also wait for the read index to catch up (`internal/query/aligned_snapshot.go`, `internal/adapter/grpc/consistency.go`). `x-consistency: stale` opts out | **A `Barrier` before every list and every record read** | **To drop** (R1) |
| `Barrier` | A no-op Raft *proposal*; requires the `ops:read` scope (`bucket.proto:184-191`) | Called before `List`, `ListPage` and `Records` | Measured: 14.5 ms, the cost of a write, which doubles a list (26 ms against 12). 80 of 80 lists saw the write before them without it |
| `Discovery` | Public, outside the protocol check: server protocol, `cluster_policy` (metadata limits, idempotency TTL), response-signing key | Called only in a test | **To use at startup** (R4) |
| Metadata limits | 128 entries, 256-byte keys, 16 KiB values, 64 KiB per entity, 1 MiB per command; exceeding them answers `METADATA_LIMIT_EXCEEDED` (`internal/domain/metadata_limits.go:39-44`) | Not checked before the commit (a known risk) | Check against `cluster_policy` (R4) |
| Precondition on balance, metadata or version | **Does not exist** | Replaced by the reference, the move and the hold, all plain postings | Nothing to adopt. The K/V draft (#2487) has no compare-and-swap either |
| Batched multi-read | **Does not exist**. `ExecutePreparedQuery` is the closest | — | Remains EN-1480 |
| Read horizon | No response field gives the sequence a read reflects | — | Remains EN-2329 |
| Event tail | No streaming subscription. `ListLogs` and `ListAuditEntries` are finite pages to poll; sinks are cluster-wide, at least once, deduplicated on `log_sequence` | Publisher planned on the broker (RFC 0022) | Unchanged. The catch-up loop polls `ListTransactions` / `ListLogs` from a cursor |
| Errors | `ErrorInfo{domain="ledger", reason}`; kind to gRPC code mapping in `internal/adapter/grpcerr/errors.go:103-125`. `MAINTENANCE_MODE` sends `grpc-retry-pushback-ms: -1` | `mapError` classifies the reasons that mean a conflict | To extend with Connectivity's table (R5) |
| Scopes | Each inner request of an `Apply` has its scope checked | **The token carries `god=true`** (`internal/ledgerauth/token.go:25`), which bypasses every scope | **Contrary to RFC 0022 UQ2** (R6) |
| Protocol | `ledger-protocol-version: 40` on every call; a mismatch answers `FAILED_PRECONDITION` (`internal/adapter/grpc/protocol_interceptor.go`) | Header sent; checked by an IT | Add a preflight (R4) |
| Go client | No `pkg/client`: the stubs are `internal`, so every consumer vendors the protos (EN-2813) | Vendored, re-synced by hand | Same situation as Connectivity |

## 2. What Connectivity v1 does

| Topic | Connectivity | Lesson for Reconciliation |
|---|---|---|
| Ledger client | One wrapper, `internal/infra/ledger/client.go`. Protocol header through `PerRPCCredentials`, which survive retries and reconnects. `Discovery` preflight before every `Apply`, which fails fast as `FAILED_PRECONDITION` on a protocol mismatch. Redial on `UNAVAILABLE`; vtproto codec | Take the preflight and the redial. Both are `internal`, so they must be copied or moved to a shared library |
| Idempotency | **Uses no `idempotency_key`.** Exactly once comes from committing the data and the cursor in the same `Apply`; after an error, the stored cursor is read back to tell a lost commit from a committed one; plugin transaction references plus `skippable_reasons: TRANSACTION_REFERENCE_CONFLICT` act as a second net | Reconciliation's units have no cursor: the key, the reference and the hash of the versions read already play that part. Nothing to change |
| `skip_response` | `ApplyFireAndForget` sets `skip_response=true`, since ingestion needs nothing back | Reconciliation needs the response (R3), so not this |
| Errors | `internal/application/engine/classify.go`: terminal reasons (validation, Numscript, chart, metadata limits…); retryable ones (`INSUFFICIENT_FUNDS`, `STALE_PROPOSAL`…); `LEDGER_NOT_FOUND` = re-provision; an unknown reason counts as retryable | A good basis for R5. Note: for Reconciliation, `INSUFFICIENT_FUNDS` is a version conflict, not something to retry blindly |
| Auth to the Ledger | Ed25519 JWT with five granular scopes, a fresh token per RPC, a "bundle" `{signingKey, keyId, scopes, subject}` checked at startup | The model for R6 |
| Protos | Copied from the pinned tag plus commit SHA (`justfile:201-224`), generated with protoc, no buf. Contrary to RFC-0012, which forbids copying | Same as us. Align the sync recipe (tag + SHA) until EN-2813 |
| Reads | No `Barrier`; the settlement read relies on the default consistency | Confirms R1 |

## 3. Reconciliation's own API: HTTP and gRPC

**What RFC-0012 asks.** A customer-facing API exposes HTTP and gRPC, with the same authentication and audit on both, and ships a `pkg/client` (`docs/rfcs/0012…:96-98, 176-197` in Connectivity's copy). RFC 0022 UQ1 proposes HTTP only for `v3.0.0` and asks for an exception, with the gRPC twin estimated at 16 to 21 days.

**What Connectivity actually does.** It does not offer the same API on both transports:
- the core serves **gRPC only** (`IngestService`), unauthenticated, for the operator;
- the customer API is a **separate HTTP-only process** (`misc/connectivity-api`, chi, hand-written OpenAPI, no transcoding).

Its ADR 0005 is "Implementation: Partial": the public gRPC contract, the gRPC `pkg/client` and gRPC authentication are all still to do. So **Connectivity is not a model for the dual transport.** It is a model for the Ledger client.

**Options for Reconciliation**

| Option | How | Pros | Cons |
|---|---|---|---|
| A. HTTP only in `v3.0.0` (RFC 0022 UQ1) | As today | Nothing to build | Needs the RFC-0012 exception; gRPC later |
| **B. Contract in Protobuf, `connect-go`** | `reconciliation/v3/*.proto` as the source; one handler serves gRPC, gRPC-Web and HTTP/JSON (Connect protocol) on one port; OpenAPI generated from the protos | One contract and one auth/audit interceptor on all transports; streaming possible; small generated client (`pkg/client`) | The HTTP shape is Connect's (`POST /reconciliation.v3.RuleService/GetRule`) unless REST routes are added by hand; the console changes client |
| C. Contract in Protobuf, gRPC + `grpc-gateway` | `google.api.http` annotations generate the REST routes and the OpenAPI | REST paths like today's (`GET /v3/rules/{id}`), standard gRPC | A gateway process or handler to run; ETag / If-Match and RFC-0016 errors to map in the gateway |

**Recommendation.** Option C if RFC-0012 is to be met without the exception. It keeps the REST paths the console uses, and the gateway's transcoding carries the `If-Match` / `ETag` contract, the 409 codes and the cursors through gRPC metadata. Keep option A for `v3.0.0` if the Decision Meeting grants UQ1, and design the service methods now so that they map one to one onto a proto service (they already do: `backend.Service`).

## 4. Recommendations, and what was done (2026-12-01)

R1 to R7 are implemented on the spike, committed in `ff009bd2` (code) and `dd9654c8` (docs). R8 is
set aside: its usefulness is still to be shown.

| # | Change | Done | Checked |
|---|---|---|---|
| R1 | No `Barrier` before lists and record reads | `ledgerstate.List`, `ListPage` and `Records` rely on linearizable reads and on the index alignment of filtered reads | Measured: a `Barrier` costs 14.5 ms (a Raft proposal), a list 12 ms; 80 of 80 lists saw the write before them without it. The contract suite (32 scenarios, many listing right after a commit) passes on Ledger `main` `60ea68347` and `1b606067c` |
| R2 | The control ledger's name in the idempotency key | The hashed key is `ledger name + NUL + unit key`. Since 2026-12-22 the unit key is the hash of the unit's content (`UnitOfWork.ContentKey`) | Unit and contract tests |
| R3 | Read the `Apply` response | `ControlState.Commit` returns `Receipt{Versions, Records, Replayed, Claim}` (one method since 2026-12-22, before an optional `ReceiptCommitter`): the record transaction IDs come from `ApplyResponse.logs` (one per request, in order) and `Replayed` from the `ledger-apply-replayed` trailer. The evaluation API returns the capture, with its `transactionID`; an alert action reads the alert back by its exact address, not through the index | Contract scenario `ReceiptNamesTheRecords` on memory and on Ledger `main`: the IDs equal what `Records` reads back, and a replay says so |
| R4 | `Discovery` at startup | `ledgerstate.Store.Discover`: a protocol other than 40 fails startup with a clear message; the cluster policy (metadata limits, idempotency TTL) is logged and every unit of work is checked against the limits before the commit (`ErrInvalid`, key kept) | `TestIntegration_Discover`; `TestCommitChecksMetadataLimitsFirst` |
| R5 | Classify every Ledger reason | The port gains `ErrUnavailable` (transient: maintenance, stale proposal, unhealthy cluster, `UNAVAILABLE`, deadline… retry with the same key) and `ErrRejected` (deterministic: chart, limits, Numscript, scopes… never retried). The API answers `503` for the first | `TestMapErrorClassifiesEveryKind` (21 cases) |
| R6 | Least-privilege scopes instead of `god=true` | The token claims `ledger:ReadLedger ReadTransaction WriteTransaction ReadAccount ReadOps` (runtime; `ReadAudit` until 2026-12-04) plus `WriteLedger WriteMetadata ReadIndexes WriteIndexes WriteOps` (provisioning; the index scopes since Ledger `cb000799a`, #2680, which took `CreateIndex` and `ListIndexes` out of `WriteLedger`, added 2026-12-03); `--ledger-auth-scopes` changes the set; superuser mode is an explicit opt-in (`--ledger-auth-superuser`) | On a Ledger `main` started with `--auth-enabled`, TLS required and three Ed25519 keys (`TestIntegration_LeastPrivilegeScopes`, plus the server and an API cycle): the default scopes run provisioning, evaluation, lists, records and the audit trail; the runtime scopes evaluate but cannot create a ledger; a token claiming more than its key allows is refused; **the former `god` token is refused, even for a read** |
| R7 | Stored Numscript | Two programs since 2026-12-22, `cs_write` and `cs_record` (five before: `cs_bump`, `cs_bump_hold` and `cs_guard` are gone), saved in the ledger at provisioning and run by reference. The two other modes, inline scripts and constant text with variables, and the flag `--control-scripts`, are gone since 2026-12-22: `stored` was the default and the smallest | On 2026-12-01, with the three modes, the contract suite passed in each. Throughput (16 rules in parallel, 20 occurrences and one transition per evaluation): no measurable difference, 725 to 837 evaluations/s in every mode across two runs. **Batch size of a typical evaluation: inline 15.0 KB, vars 17.8 KB, stored 9.6 KB (−36 %)**; the ledger keeps every byte, so `stored` is the default |
| R8 | Reconciliation's own gRPC API | Not done: usefulness to be shown (decision 2026-12-01) | — |

`TestIntegration_LeastPrivilegeScopes` runs when `RECON_LEDGER_AUTH_ADDR` and `RECON_LEDGER_AUTH_DIR` name a ledger started with auth (`--auth-enabled --tls-mode required --cluster-secret … --auth-ed25519-keys …`); the CI's throwaway ledger has no auth, so it skips there. `TestIntegration_SignedServeOnAClusterThatRequiresSignatures` runs when `RECON_LEDGER_SIGNING_ADDR` names a plain ledger no other test uses; `just tests-integration-ephemeral` starts one, so it runs in CI.

Two facts found on the way:

- **Registering a signing key unsigned works only on a ledger that has no key yet** (`internal/application/admission/admission.go`, `authorizeUnsignedBatch`). On a shared cluster, the platform registers Reconciliation's key (RFC 0022, UQ5); the startup error now says so. Startup also registers the key before the first signed batch: with auth on, provisioning failed with `unknown key ID`, because the hook that registered it ran later.
- **The former token never worked with auth on.** A local ledger without auth hid it: every call of a scope-checking ledger was refused.

Nothing in the Ledger API changes the core of the design: no compare-and-swap, no batched read, no horizon, no tail. The asks EN-1480, EN-2329 and EN-2813 stand.
