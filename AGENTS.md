# AGENTS.md

## Agent skills

This repository uses the Formance skills plugin (`formancehq/internal-skills`) for Formance conventions, architecture and workflows.
It also depends on mattpocock-skills (tdd, code-review, diagnosing-bugs, pr, research, grilling, writing-for-agents) for generic engineering discipline; run `/formance-setup` after cloning if they are missing.

## Before editing

State lives on a control ledger (RFC 0022): start with `docs/technical/architecture.md`, then `docs/technical/ledger-v3-storage.md`. Read the docs of the area you touch, and keep its invariants. An area with no row still has rules: find the area that owns its callers and read that row.

| Area | Read | Invariants |
|---|---|---|
| `internal/controlstate` (the port, `memstate`, `controlstatetest`) | `architecture.md`: "The control-ledger data model", "Concurrency and consistency" | A unit of work commits whole in one `Commit`, or not at all. Every adapter passes `controlstatetest`; `memstate` is the reference behavior. |
| `internal/controlstate/ledgerstate` | `ledger-v3-storage.md` | One account per entity, for life; its balance in `V` is its version. Every asset has precision zero: a unit counts, never money. |
| `internal/controlstate/alertlife`, `rulelife` | `workflows.md`; `alert-period-model.md` for alert periods | `alertlife.Plan` is pure: it reads and writes nothing. A rule change claims the next version of the rule's sequence (RFC 0022, option B). |
| `internal/api`, `openapi.yaml` | `api.md` | A handler and `openapi.yaml` change together. Every operation declares its scope (`TestContractScopesMatchTheMethodRule`). Errors answer the v3 contract codes ("Error responses"). ETags, `If-Match` and `Idempotency-Key` follow `api.md`. A change to `backend.Service` needs `just generate`. |
| `internal/ledger`, `ledgerauth`, `ledgerpb`, `ledgerschema` | `architecture.md`, `ledger-grpc-audit.md`, `proto/ledger/README.md` | Calls only tests and `tools/` make live in `internal/ledger/ledgertest`. The transport retries `UNAVAILABLE` only, 5 attempts at most (`ledger.GRPCRetryPolicy`). A plaintext connection needs `--ledger-insecure`. The token claims the scopes the service calls, no more (`ledgerauth/token.go`). |
| `internal/scheduler` | `scheduler.md` | One capture per tick, whatever the number of replicas: `alertlife.EvaluateTick` claims the rule's sequence. The Lease is an optimization only. |
| `internal/templates`, `internal/engine` | `templates.md`, ADR-004, ADR-006, `color-of-money.md` | Templates are typed Go, with no expression language. A verdict change comes with a golden case in `internal/templates/testdata/golden`. |
| `cmd` | `configuration.md`, `ledger-v3-storage.md` (startup and provisioning), `v3-handover.md` §6 | The Operator passes environment variables only. Check a renamed or removed flag against the Operator checkout before it lands. |

Docs live under `docs/technical/`, ADRs under `docs/prd/`. When sources disagree, trust them in this order:

1. The code and its tests.
2. `openapi.yaml`.
3. `docs/technical/`, the pages its README lists under "Current behavior".
4. The ADRs: they record intent, and an accepted ADR does not prove the code follows it. `docs/prd/adr-index.md` gives the status and implementation of each.

`docs/drafts/`, `docs/archive/`, and the release records and designs of `docs/technical/` are not evidence of current behavior. Fix a doc that drifts from the code in the same change.

## Invariants

Numbered so a review can cite them. Each area's own invariants are in the table above.

1. Amounts are integers in minor units (`big.Int`), end to end. Floating point never touches an amount.
2. A value that cannot be read is an error, never a zero. A silent zero passes a check or skips a sweep.
3. Ledger refusals are classified by their `ErrorInfo` reason (`ledger.ErrorReason`), never by message text. A refusal without a reason is a rejection (`ledgerstate.mapError`).
4. The vendored protos and `internal/ledgerpb/grpcprotocol.Version` are one contract. They move together, with `just sync-ledger-proto`.
5. Data ledgers are read live, with no query checkpoint (ADR-003). The Ledger caps live query checkpoints for the whole cluster (`--query-checkpoint-limit`, 10 by default).
6. A Ledger fact is checked on a Ledger `main` checkout and cited with its SHA and `path:line`. Facts drift between revisions.

## Tests

- `just tests` runs the unit suite with `-race`.
- Integration tests carry the `it` build tag and run against a live Ledger:
  - `RECON_LEDGER_ADDR` points at a plain ledger;
  - `RECON_LEDGER_AUTH_ADDR` and `RECON_LEDGER_AUTH_DIR` point at a ledger with auth;
  - `RECON_LEDGER_SIGNING_ADDR` points at a plain ledger no other test uses: the signing test registers a key and turns `require_signatures` on, both cluster-wide.
  - `just tests-integration-ephemeral` starts its own Ledgers, plain and signing, pinned by `ledger_it_image`. Point the tests at Ledgers of their own.
- `tools/e2e` runs the built binary against a plain Ledger and uses the HTTP API as a client would (`tools/e2e/README.md`). CI does not run it. Run it after a change to the API, the scheduler or the event relay.
- A store concurrency fix comes with a race test: a wrapper store that commits the competing write right before the next commit (`alertlife/race_test.go`).

## Generated code

- `just generate` regenerates protos and mocks. `just pre-commit` runs it first, and CI's Dirty job fails when the committed files differ from its output.
- Generate inside the Nix shell (`nix develop --impure --command just generate`). Tools on your own `PATH` write other version headers.
- `protoc` comes from the stable channel. The generators come from `nixpkgs-unstable`, locked to the Ledger's revision. A `flake.lock` bump that moves them comes with the regenerated files in the same commit.

## Docs

A behavior change updates its doc in the same change:

| Change | Doc |
|---|---|
| API, errors, event types and payloads | `docs/technical/api.md` and `openapi.yaml` |
| Control-ledger accounts, assets, indexes | `docs/technical/ledger-v3-storage.md` |
| Rule or alert lifecycle | `docs/technical/workflows.md` |
| Scheduler | `docs/technical/scheduler.md` |
| A flag of `serve` added, renamed or removed, or its default | `docs/technical/configuration.md` (`TestEveryOwnFlagIsDocumented`) |
| Status of a release claim | `docs/technical/v3-handover.md` |
| An ADR accepted, superseded, amended or implemented | `docs/prd/adr-index.md` |

Before you write or review a page under `docs/`, read `.claude/skills/write-docs/SKILL.md` (the `write-docs` skill): it holds the writing rules, taken from the Ledger's standard, and the checker for links and current-behavior pages.

## Definition of done

1. The change and its docs, per the table above.
2. `docs/technical/v3-handover.md` in the same commit: its "Code" line names the previous commit plus the one that follows, and its "Last integration run" line says what was tested. Both lines replace the former text: `git log` keeps the history.
3. No path added for a rare case without looking first for what can be removed so that the case no longer exists. The commit message says why nothing could go.
4. `just tests` passes.
5. `nix develop --impure --command just pre-commit` leaves no diff: it generates, tidies and lints with the `it` tag, as CI's Dirty job does.
6. The integration suite passes when the change touches `internal/ledger*`, `internal/controlstate/ledgerstate`, `internal/api/service` or `cmd` (see Tests).
7. The final diff holds only the change. A check you could not run is reported as not run.

## Known traps

- The Ledger renumbers its protos without always bumping the protocol revision: rc.6 and the RC.7 line both announce `40`. The build follows `main` `33b01bc66`; `serve` refuses an rc.6 Ledger only because its `Discovery` answer decodes without a version. Move `ledger_it_image` only with `just sync-ledger-proto`, then the integration suite. RC.7 needs fresh storage: after it, `serve` provisions a new, empty control ledger at startup (`provisionV3`), so every rule, alert and record is gone, with no error.
- grpc-go caps `maxAttempts` at 5 unless the dial sets `grpc.WithMaxCallAttempts`. Raising it in `ledger.GRPCRetryPolicy` alone changes nothing (`TestRetryPolicyAttemptsPerCall`).
- Ledger lists come in entity order only: accounts by address, transactions newest first. There is no server sort by a field (EN-1351), so `GET /alerts` lists in address order and clients sort what they load.
- golangci-lint shares its cache across worktrees of the module. A finding on a path that does not exist here comes from another worktree: run `golangci-lint cache clean`, then lint again.
