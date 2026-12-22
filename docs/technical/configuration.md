# Configuration

This page lists every setting of the `reconciliation serve` command.

## How a setting is read

Every flag has an environment variable: the flag's name in capitals, with `_` for `-`. So
`--ledger-grpc-address` is `LEDGER_GRPC_ADDRESS`. Two flags differ: `--debug` has no variable, because
`DEBUG` is often set by other tools, and `--ui-url` reads `RECONCILIATION_UI_URL` when `UI_URL` is not set.

The command line wins over the environment, and the environment over the default. An empty variable counts
as absent. A value that does not parse stops the startup with the name of the variable. A list is separated
by commas or spaces.

## I want to...

| Goal | Settings |
|---|---|
| Run it on my machine | `--ledger-grpc-address`, `--ledger-insecure` |
| Connect to a Ledger with TLS and authentication | [Ledger connection](#ledger-connection) |
| Run scheduled rules | `--scheduler-enabled`, on one replica |
| Receive alert events | A broker, and `--scheduler-enabled` on the same replica ([Events](#events)) |
| Sign what Reconciliation writes | [Signature of the control ledger](#signature-of-the-control-ledger) |
| Protect the API | [API access](#api-access) |

No limit of the product is a setting of the server. An `account_differences` rule sets how many alerts one
evaluation may open (`maxAlerts`), and may lower how many accounts it reads (`maxAccountsScanned`):
[templates.md](./templates.md#6-account_differences). The ceiling of 50,000 accounts (`engine.MaxAccountsScanned`)
and the five minutes of an evaluation (`service.EvaluationTimeout`) are constants.

## Server

| Flag | Default | Effect |
|---|---|---|
| `--listen` | `:8080` | The address of the HTTP API |
| `--ui-url` | empty | Where the business UI is served. `/_info` advertises it for the console to embed; empty advertises none |
| `--audit-enabled` | `false` | Publishes an audit message for each HTTP request, on the topic `audit-events` of the broker. It is not the audit trail of rules and alerts, which is always on the control ledger |
| `--grace-period` | `0s` | How long the process waits before it stops, so the load balancer stops sending requests. This time counts in `--total-stop-timeout` |
| `--total-stop-timeout` | `25s` | How long the whole stop may take, `--grace-period` included. The scheduler drains its evaluations for at most 10 seconds of it ([scheduler.md](./scheduler.md#shutdown-evaluations-drain-they-are-not-canceled)) |
| `--json-formatting-logger` | `false` | Logs in JSON |
| `--debug` | `false` | Debug logs |

Raise `--total-stop-timeout` with `--grace-period`: a grace period as long as the timeout leaves nothing to
stop the server and the scheduler. The Pod's termination grace period must be longer than
`--total-stop-timeout`.

## Ledger connection

One Ledger v3 cluster holds the control ledger and the data ledgers.

| Flag | Default | Effect |
|---|---|---|
| `--ledger-grpc-address` | `127.0.0.1:8888` | The gRPC address of the Ledger |
| `--ledger-control-v3-name` | `recon-control` | The control ledger. Startup creates it when it is absent, and refuses a ledger that Reconciliation did not create |
| `--ledger-tls-ca-file` | empty | The CA bundle that verifies the Ledger's certificate |
| `--ledger-tls-cert-file`, `--ledger-tls-key-file` | empty | The client certificate and its key, for mutual TLS. Each new connection reads them again, so a renewed certificate needs no restart. The CA bundle is read at startup only |
| `--ledger-tls-server-name` | empty | The server name to verify, when it differs from the address |
| `--ledger-tls-insecure-skip-verify` | `false` | Skips the verification of the certificate. Development only |
| `--ledger-insecure` | `false` | Allows a connection with no TLS. Development only: without it and without TLS, startup fails (`ledgerauth.ErrInsecureTransport`) |
| `--ledger-auth-key-id` | empty | The ID of the key that signs the access tokens, as the Ledger knows it |
| `--ledger-auth-key-file` | empty | The file of that key's Ed25519 seed |
| `--ledger-auth-subject` | `reconciliation` | The subject of the tokens |
| `--ledger-auth-scopes` | ten scopes | The scopes the tokens claim. The key must allow them on the Ledger |
| `--ledger-auth-superuser` | `false` | Claims superuser mode instead of scopes. For local setups |

The default scopes are the least a service needs that creates its own control ledger
(`ledgerauth.DefaultScopes`):

- at any time (`RuntimeScopes`): `ledger:ReadLedger`, `ledger:ReadTransaction`, `ledger:WriteTransaction`,
  `ledger:ReadAccount`, `ledger:ReadOps`;
- at startup (`ProvisioningScopes`): `ledger:WriteLedger`, `ledger:WriteMetadata`, `ledger:ReadIndexes`,
  `ledger:WriteIndexes`, `ledger:WriteOps`.

## Signature of the control ledger

Signing is optional. Without a seed, writes are unsigned, and startup stops on a Ledger that requires
signatures.

| Flag | Default | Effect |
|---|---|---|
| `--audit-signing-key-seed-file` | empty | The file of the Ed25519 seed, in base64 or hexadecimal, that signs every write |
| `--audit-signing-key-seed` | empty | The seed itself. Prefer the file, or the variable `AUDIT_SIGNING_KEY_SEED`: a command line is visible to other processes. Setting both the seed and the file is refused |
| `--audit-signing-key-ephemeral` | `false` | Signs with a key made at startup. Development only: after a restart, nothing verifies the earlier signatures |

Startup registers the public key when the Ledger does not know it. The Ledger accepts that registration only while
it has no key at all. On a cluster that has keys, its operator registers this one first. Replicas that start together with
one seed all start.

## Scheduler

| Flag | Default | Effect |
|---|---|---|
| `--scheduler-enabled` | `false` | Runs the scheduled rules, the sweep of expired acceptances and, with a broker, the alert events. Several replicas are safe, but each one publishes the same events: turn it on for one |
| `--scheduler-interval` | `1m` | How late a new or changed rule is seen, and how often expired acceptances are swept. A cron firing is on time whatever the interval |

See [scheduler.md](./scheduler.md).

## Events

Alert events go to the topic `reconciliation` of one broker. Without a broker, or on a replica without the
scheduler, they wait in the control ledger and go out later
([Event delivery](./architecture.md#event-delivery)).

| Broker | Flags |
|---|---|
| Kafka | `--publisher-kafka-enabled`, `--publisher-kafka-broker` (default `localhost:9092`), `--publisher-kafka-tls-enabled`, `--publisher-kafka-sasl-*` |
| NATS | `--publisher-nats-enabled`, `--publisher-nats-url`, `--publisher-nats-client-id`, `--publisher-nats-nkey-file`, `--publisher-nats-auto-provision` (default `true`), `--publisher-nats-max-reconnect`, `--publisher-nats-reconnect-wait` |
| SNS | `--publisher-sns-enabled`, `--publisher-sns-endpoint-override` |
| HTTP | `--publisher-http-enabled` |

`--publisher-topic-mapping` renames a topic (`reconciliation:my-topic`). go-libs also registers
`--publisher-queue-group`, `--publisher-circuit-breaker-*` and `--subscriber-sqs-*`. Reconciliation consumes no message.

## API access

| Flag | Default | Effect |
|---|---|---|
| `--auth-enabled` | `false` | Requires an access token. Without it anyone may call the API, and the actor of every change is `anonymous` |
| `--auth-issuers`, `--auth-issuer` | empty | The issuers whose tokens are accepted |
| `--auth-check-scopes` | `false` | Checks the scopes of the token: a read needs `reconciliation:read` or `reconciliation:write`, any other call `reconciliation:write` |
| `--auth-service` | empty | The prefix of those scopes: `reconciliation` |
| `--auth-read-key-set-max-retries` | `10` | How many times the issuer's keys are read again after a failure |

`GET /_healthcheck` and `GET /_info` need no token.

## Telemetry and licence

Traces and metrics are each on when their exporter is named, `stdout` or `otlp`:

| Flag | Default |
|---|---|
| `--otel-service-name`, `--otel-resource-attributes` | empty |
| `--otel-traces-exporter`, `--otel-traces-exporter-otlp-endpoint`, `--otel-traces-exporter-otlp-insecure` | empty, empty, `false` |
| `--otel-metrics-exporter`, `--otel-metrics-exporter-otlp-endpoint`, `--otel-metrics-exporter-otlp-insecure` | empty, empty, `false` |
| `--otel-traces-exporter-otlp-mode`, `--otel-metrics-exporter-otlp-mode` | `grpc` |
| `--otel-metrics-runtime`, `--otel-metrics-exporter-push-interval` | `false`, `10s` |

Only a build with the `production` tag checks a licence. Its flags are `--licence-token`, `--licence-cluster-id`, `--licence-issuer` and
`--licence-validate-tick` (default `2m`). `reconciliation serve --help` lists the few remaining go-libs flags.
