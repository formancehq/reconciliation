# Color-scoped sources

**Not implemented.** No source can select a color: every data-ledger balance is the sum of its color
buckets. What that costs is in [color-of-money.md](./color-of-money.md). This page describes what a
source that selects one bucket would take.

## What it would take

**Most of it is in Reconciliation.** `AggregateVolumes` returns **one row per `(asset, color)`**
by default; `AggregatedVolume.color` is populated on every entry. Per-bucket totals are
therefore reachable today, against a shipped ledger, with no new RPC:

1. Stop collapsing on the `AggregateVolumes` call, and key balances by `(asset, color)`. For
   `account_differences`, stop adding the colors of each account in `holdingOf`.
2. Add an optional `color` to the source spec, and thread it into `resolvedV2Source`.
3. Append a `color:` axis to the fingerprint of the templates that fan out.
4. Carry the bucket in the evidence, so the operator sees which universe broke.
5. Generalize the `asset: "*"` fan-out from per-asset to per-bucket.

The genuine upstream gap is **selection**: there is no way to ask for "every account holding
`GRANTS`", because `QueryFilter` has no color arm and color is not an account property. In
practice that is the lesser half — a source selects an account set by address or metadata,
and the bucket is a dimension of the *result*, not of the selection.

Two blast-radius notes for whoever picks this up: a per-bucket fan-out multiplies outcomes per
rule, so a rule reaches the limit of alerts one evaluation opens (`alertlife.DefaultMaxAlerts`) sooner; and step 5 interacts with the wildcard union logic in
`evaluatePerAsset`, not just the source resolver.

## The trap: unset is not `""`

This is the one decision to get right **before** any of it is written, because it is a
persisted public contract.

| `color` on a source | Must mean |
|---|---|
| **absent** | every bucket, collapsed — today's meaning, and the only safe default for rules written before the field existed |
| `""` | the **uncolored bucket specifically** — a real, narrower control |
| `"GRANTS"` | that bucket |

Taking the zero value of a Go string as "uncolored" would silently convert every existing
rule into a different control. The ledger hit this exact ambiguity on its error path and
solved it with an explicit `ColorKnown` flag rather than a sentinel; this module needs the
same distinction — an optional/pointer field, or a separate `colorScope` discriminator — not
a zero-value default.

The rest of the migration is clean: appending a `color:` axis only for rules that declare one
leaves every existing fingerprint byte-identical, so adding buckets later causes **no alert
churn** on upgrade.
