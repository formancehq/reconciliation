# e2e

This tool uses Reconciliation through its HTTP API, as a customer would. It runs the real
`reconciliation serve` binary against a live Ledger v3 and reports every check that fails.

It is not part of the service, and CI does not run it. The unit and integration suites test the
code; this tool tests what a client sees across restarts, the scheduler and the event relay. A
run takes about three minutes, most of it waiting for a cron firing and an acceptance expiry.

It speaks gRPC to the Ledger through recon's vendored `internal/ledgerpb`, so it only builds from
inside this module. Each run creates two data ledgers and a control ledger with names of their
own, and leaves them on the Ledger.

**Never point it at a Ledger you care about.**

## 1. Start a Ledger

Use a plain Ledger (no auth, plaintext gRPC) on its own ports, never the daily-driver Ledger on
`:8888`. The integration suite's Ledger does: see "Tests" in [AGENTS.md](../../AGENTS.md). The
tool dials `127.0.0.1:38888` by default. Override it with `-ledger`.

## 2. Build the service and run

```bash
go build -o /tmp/recon-e2e/reconciliation .
```

```bash
go run ./tools/e2e -recon /tmp/recon-e2e/reconciliation -ledger 127.0.0.1:28888 -listen 127.0.0.1:38083 -logs /tmp/recon-e2e
```

| Flag | Default | Meaning |
|---|---|---|
| `-recon` | none, required | The `reconciliation` binary to run. |
| `-ledger` | `127.0.0.1:38888` | The Ledger's gRPC address. |
| `-listen` | `127.0.0.1:38081` | The address the service listens on. It must be free. |
| `-logs` | the system temporary directory | Where each `serve` writes its log, `e2e-serve-<n>.log`. |
| `-only` | none | Runs only the phases whose name contains this text. The seeding and the first `serve` always run. |

The tool prints one line per check, then a count. It exits `1` when a check fails, and `2` when it
cannot run, for example when `serve` does not come up.

## 3. What it covers

The phases run in this order:

1. Create one rule per template, previewing it first.
2. Alert lifecycle on a continuous rule: open, acknowledge, snooze, accept, resolve by booking.
3. Rule edits, `If-Match` and validation.
4. Lists, filters and cursors.
5. `Idempotency-Key`.
6. The error contract.
7. A limit on each account (`account_differences`): a positive, a negative, a settled and an
   unreadable account, then their write-offs.
8. A restart with the scheduler and a broker: every event written so far is published.
9. The scheduler: a cron firing, and an acceptance that expires.
10. A rule deletion: the sweep, a crash in the middle of it, and the end of the sweep at startup.

The broker is an HTTP sink started by the tool (`--publisher-http-enabled`).
