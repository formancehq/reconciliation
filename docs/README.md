# Reconciliation documentation

Reconciliation continuously checks invariants on Ledger v3 ledgers. It reads balances live, records each evaluation as an immutable capture, and raises an alert when a check fails. A person resolves the alert with a corrective booking or accepts it with a note. All state lives on a Ledger v3 control ledger.

## Documentation authority

Documents have different roles. For engineering work, do not treat every directory as equally authoritative. When sources disagree, the order in [AGENTS.md](../AGENTS.md#before-editing) decides: the code and its tests, then `openapi.yaml`, then the current-behavior pages.

1. **`technical/`**: engineering documentation. Its [index](./technical/README.md) separates the pages that describe current behavior, which are authoritative, from the release records and from the designs that are not implemented.
2. **`prd/`**: product requirements and architecture decision records. They record intent. An accepted ADR does not prove that the code follows it: the [decision index](./prd/adr-index.md) gives the implementation of each.
3. **`drafts/`**: proposals and target contracts. Non-authoritative unless a task targets one of them.
4. **`archive/`**: historical documents. Not maintained.

## Keeping docs current

A change to a behavior updates the page that owns it, in the same change. [AGENTS.md](../AGENTS.md#docs) lists the owner of each kind of change. The [`write-docs` skill](../.claude/skills/write-docs/SKILL.md) holds the writing rules and the checker.

## Quick links

| Topic | Link |
|-------|------|
| Architecture overview | [technical/architecture.md](./technical/architecture.md) |
| API reference | [technical/api.md](./technical/api.md), [openapi.yaml](../openapi.yaml) |
| Rule and alert lifecycle | [technical/workflows.md](./technical/workflows.md) |
| Templates | [technical/templates.md](./technical/templates.md) |
| Control ledger storage model | [technical/ledger-v3-storage.md](./technical/ledger-v3-storage.md) |
| Scheduler | [technical/scheduler.md](./technical/scheduler.md) |
| Configuration | [technical/configuration.md](./technical/configuration.md) |
| Status of the v3.0.0 release | [technical/v3-handover.md](./technical/v3-handover.md) |
| Decision index | [prd/adr-index.md](./prd/adr-index.md) |
| Product requirements | [prd/README.md](./prd/README.md) |
| Console | [frontend/](../frontend/) |
