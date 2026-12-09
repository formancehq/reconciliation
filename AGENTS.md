# AGENTS.md

## Agent skills

This repository uses the Formance skills plugin (`formancehq/internal-skills`) for Formance conventions, architecture and workflows.
It also depends on mattpocock-skills (tdd, code-review, diagnosing-bugs, pr, research, grilling, writing-for-agents) for generic engineering discipline; run `/formance-setup` after cloning if they are missing.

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

A behaviour change updates `docs/technical/` in the same change:

| Change | Doc |
|---|---|
| API, errors, events | `api.md` and `openapi.yaml` |
| Control-ledger accounts, assets, indexes | `ledger-v3-storage.md` |
| Rule or alert lifecycle | `workflows.md` |
| Scheduler | `scheduler.md` |
| Status of a release claim | `v3-handover.md` |
