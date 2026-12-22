<p align="center">
  <img src="https://formance01.b-cdn.net/Github-Attachements/banners/reconciliation-readme-banner.webp" alt="reconciliation" width="100%" />
</p>

# Formance Reconciliation

Formance Reconciliation continuously checks the invariants you define on your Formance ledgers: that two sets of accounts balance, that independent records of the same funds agree, or that a balance stays within bounds. When a check fails, it records the evidence and raises an alert that your team acknowledges, then resolves with a corrective booking or accepts with a note. Every evaluation and every alert transition is recorded in a Ledger v3 control ledger, so the history is auditable.

This branch is the spike of reconciliation v3 on the RFC 0022 control ledger layout. The design is in [docs/](./docs/README.md) and in RFC 0022.


# Repository profile

This repository follows the **HTTP API** and **worker** profiles of RFC-0015. One binary, `reconciliation serve`, serves the API and, with `--scheduler-enabled`, runs the scheduler and the alert event relay. It has no database: its state is on a Ledger v3 ledger. [configuration.md](./docs/technical/configuration.md) lists every setting.

The requirements of the Formance standards below are not met. The Reconciliation team owns these exceptions.

| Requirement | What the service does | Reason and consequence | Review when |
|---|---|---|---|
| Routes under `/v3/` | `/rules` and `/alerts`, with no prefix | Left for a later minor (RFC 0022). Adding the prefix changes every client's URLs, so both forms must be served for a time | A minor adds the prefix |
| A readiness check, switched off first at shutdown | `/_healthcheck` checks the process only | It is safe as a liveness probe: a Ledger outage does not restart the service. No probe reports the outage, and requests answer `503` | A deployment needs a readiness probe |
| 401 and 403 with the error envelope | A 401 with no body, for a bad token and for a missing scope | The go-libs middleware answers before the service. A client cannot tell the two cases apart | go-libs types the missing scope |
| `X-Request-ID` on answers, in logs and on Ledger calls | Missing. Logs carry the trace ID when traces are on | Planned for v3.0.0. Without traces, nothing links a request to its logs | Before v3.0.0 |
| `Retry-After` on a 503 | Missing | Left out of v3.0.0 (RFC 0022). A client chooses its own delay | A client asks for it |
| `/_info` from the go-libs handler | A handler of its own, with four more fields: `name`, `label`, `icon`, `uiUrl` | The console needs them to embed the UI. `version` and `debug` keep their names | go-libs accepts extra fields |
| Major version in the module path | `github.com/formancehq/reconciliation`, without `/v3` | The module has no public package. Go cannot import a v3 release of it as a library | A package under `pkg/` is published |

# Documentation

- [Documentation](https://docs.formance.com/modules/reconciliation)
- [API Reference](https://docs.formance.com/api-reference/introduction)