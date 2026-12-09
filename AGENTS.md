# AGENTS.md

## Agent skills

This repository uses the Formance skills plugin (`formancehq/internal-skills`) for Formance conventions, architecture and workflows.
It also depends on mattpocock-skills (tdd, code-review, diagnosing-bugs, pr, research, grilling, writing-for-agents) for generic engineering discipline; run `/formance-setup` after cloning if they are missing.

## Before editing

Read the docs of the area you touch, and keep its invariants. An area with no row still has rules: find the area that owns its callers and read that row.

| Area | Read | Invariants |
|---|---|---|
| `internal/controlstate` (the port, `memstate`, `controlstatetest`) | `architecture.md`: "The control-ledger data model", "Concurrency and consistency" | A unit of work commits whole in one `Commit`, or not at all. Every adapter passes `controlstatetest`; `memstate` is the reference behaviour. |
| `internal/controlstate/ledgerstate` | `ledger-v3-storage.md`, then `control-ledger-layout-spike.md` | One account per entity, for life; its balance in `V` is its version. Every asset has precision zero: a unit counts, never money. |
| `internal/controlstate/alertlife`, `rulelife`, `tick` | `workflows.md`; `alert-period-model.md` for alert periods | `alertlife.Plan` is pure: it reads and writes nothing. A rule change claims the next version of the rule's sequence (RFC 0022, option B). |
| `internal/api`, `openapi.yaml` | `api.md` | A handler and `openapi.yaml` change together. Every operation declares its scope (`TestContractScopesMatchTheMethodRule`). Errors answer the v3 contract codes ("Error responses"). ETags, `If-Match` and `Idempotency-Key` follow `api.md`. A change to `backend.Service` needs `just generate`. |
| `internal/ledger`, `ledgerauth`, `ledgerpb`, `ledgerresolver`, `ledgerschema` | `architecture.md`, `ledger-grpc-audit.md`, `proto/ledger/README.md` | Calls only tests make live in `internal/ledger/ledgertest`. The transport retries `UNAVAILABLE` only, 5 attempts at most (`ledger.GRPCRetryPolicy`). A plaintext connection needs `--ledger-insecure`. The token claims the scopes the service calls, no more (`ledgerauth/token.go`). |
| `internal/scheduler` | `scheduler.md` | One capture per tick, whatever the number of replicas: `tick` claims the rule's sequence. The Lease is an optimization only. |
| `internal/templates`, `internal/engine` | `templates.md`, ADR-004, ADR-006, `color-of-money.md` | Templates are typed Go, with no expression language. A verdict change comes with a golden case in `internal/templates/testdata/golden`. |
| `cmd` | `ledger-v3-storage.md` (startup and provisioning), `v3-handover.md` §6 | The Operator passes environment variables only. Check a renamed or removed flag against the Operator checkout before it lands. |

Docs live under `docs/technical/`, ADRs under `docs/prd/`. When sources disagree, trust them in this order:

1. The code and its tests.
2. `openapi.yaml`.
3. `docs/technical/`.
4. The ADRs: they record intent, and an accepted ADR does not prove the code follows it. `docs/prd/adr-index.md` gives the status and implementation of each.

`docs/drafts/` and `docs/archive/` describe no current behaviour. Fix a doc that drifts from the code in the same change.

## Money and counts

- Amounts are integers in minor units (`big.Int`), end to end. Floating point never touches an amount.
- A value that cannot be read is an error, never a zero. A silent zero passes a check or skips a sweep.

## Ledger v3

- State lives on a control ledger (RFC 0022). Start with `docs/technical/architecture.md`, then `docs/technical/control-ledger-layout-spike.md`.
- Ledger facts drift between revisions. Check each one on a Ledger main checkout and cite the SHA and `path:line`.
- Classify Ledger refusals by their `ErrorInfo` reason, never by message text. A refusal without a reason is a rejection (`ledgerstate.mapError`).
- The vendored protos and `internal/ledgerpb/grpcprotocol.Version` are one contract. Move them together with `just sync-ledger-proto`.

## Tests

- `just tests` runs the unit suite with `-race`.
- Integration tests carry the `it` build tag and run against a live Ledger:
  - `RECON_LEDGER_ADDR` points at a plain ledger;
  - `RECON_LEDGER_AUTH_ADDR` and `RECON_LEDGER_AUTH_DIR` point at a ledger with auth.
  - `just tests-integration-ephemeral` starts its own Ledger, pinned by `ledger_it_image`. Point the tests at a Ledger of their own.
- A store concurrency fix comes with a race test: a wrapper store that commits the competing write right before the next commit (`alertlife/race_test.go`).

## Generated code

- `just generate` regenerates protos and mocks. `just pre-commit` runs it first, and CI's Dirty job fails when the committed files differ from its output.
- Generate inside the Nix shell (`nix develop --impure --command just generate`). Tools on your own `PATH` write other version headers.
- `protoc` comes from the stable channel. The generators come from `nixpkgs-unstable`, locked to the Ledger's revision. A `flake.lock` bump that moves them comes with the regenerated files in the same commit.

## Docs

A behaviour change updates its doc in the same change:

| Change | Doc |
|---|---|
| API, errors, events | `docs/technical/api.md` and `openapi.yaml` |
| Control-ledger accounts, assets, indexes | `docs/technical/ledger-v3-storage.md` |
| Rule or alert lifecycle | `docs/technical/workflows.md` |
| Scheduler | `docs/technical/scheduler.md` |
| Status of a release claim | `docs/technical/v3-handover.md` |
| An ADR accepted, superseded, amended or implemented | `docs/prd/adr-index.md` |
