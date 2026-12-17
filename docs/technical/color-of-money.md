# Color of money — what reconciliation sees

Ledger v3 segregates balances by `(account, asset, color)`. Every data-ledger balance
Reconciliation reads is the **sum across those buckets**. This page states what that costs and what it
does not cost. The design of a source that selects a bucket is in
[color-scoped-sources.md](./color-scoped-sources.md).

Verified against the ledger at `0b4676d97` (color landed in `59f7ce86c`,
`feat!: color of money — segregated balances per (account, asset, color)`) and the
vendored contract in [common.proto](../../proto/ledger/common.proto) /
[bucket.proto](../../proto/ledger/bucket.proto). The upstream reference is
`docs/technical/architecture/data-model/color-of-money.md` in `formancehq/ledger`.

## 1. What color is, upstream

Color is a **per-posting segregation key**. Two postings on the same `(account, asset)`
with different colors operate on strictly isolated balances. The parts that matter here:

| Property | Consequence for a control |
|---|---|
| Balance is tracked per `(account, asset, color)` | "the balance of `USD/2`" is a vector, not a scalar |
| `Color == ""` is the **uncolored bucket**, not an absence | an empty color is a first-class bucket that segregates like any other |
| Double-entry holds **per bucket** — for every `(asset, color)` the sum of all balances is zero | each bucket is its own conservation universe, and none of them is observable on its own today |
| Color is immutable; there is no re-coloring primitive | a conversion is two transactions — `X` → clearing account, then mint `Y` from `@world` |
| Charset `^[A-Z]*$`, no metadata of its own | it cannot carry an id, a date, or any lot identity (see [stale-holds.md §5 Q1](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md)) |
| Never derived from account metadata | a client's `kind: safeguarded` metadata convention and the ledger's color are unrelated axes |
| **No color filter on list queries** | `QueryFilter` has no color arm, and `account_has_asset` takes an asset base and a precision only |

The last row is the only upstream gap for this module.

## 2. What reconciliation does with it today

It removes the dimension at the wire, deliberately:

| Read path | Where | How the dimension goes away |
|---|---|---|
| `AggregateVolumes` | [client.go](../../internal/ledger/client.go) | sends `CollapseColors: true`; the result loop then keys by `GetAsset()` and adds, so buckets fold twice over |
| `GetAccount`, in tests only | [ledgertest.go](../../internal/ledger/ledgertest/ledgertest.go) | sends `CollapseColors: true` — a point read returns one entry per asset with `color = ""` |
| `ListAccounts` (streamed) | [resolver.go](../../internal/ledger/resolver.go) | **no collapse flag exists** on `ListAccountsRequest`, so rows arrive per `(asset, color)`. The `account_metadata` source reads addresses and metadata only, and `ledger.Account` carries no balance. `account_differences` reads the volumes: `holdingOf` ([holdings.go](../../internal/ledger/holdings.go)) adds every row of the asset, whatever its color (`TestListHoldings`) |
| Control ledger (`Load`, `Gauges`) | [ledgerstate.go](../../internal/controlstate/ledgerstate/ledgerstate.go) | not summed: `entryOf` and `Gauges` read only the uncolored bucket and skip any colored row (§4) |

The two server flags are locked by
[client_color_test.go](../../internal/ledger/client_color_test.go), which feeds an uncolored
and a `RESERVED` row for the same asset and asserts the single summed total. Every source
balance goes through `AggregateVolumes`, and the balance of each account of `account_differences`
through `holdingOf`. Both refuse a value they cannot read (`ledger.volumeBalance` in
[client.go](../../internal/ledger/client.go) for the first).

Above the client, nothing carries a bucket either:

- **The rule query DSL** admits exactly two leaves — `address` and `metadata[…]`
  (`dataLedgerLeaf` in [resolver.go](../../internal/ledger/resolver.go)). There is no third.
- **A source** is `(id, kind, ledger, query, asset[, metadataKey])`
  ([v2_source.go](../../internal/templates/v2_source.go)). One source, one declared asset amount.
- **A fingerprint** carries `asset` on five of the six templates, and
  `baseSource`/`quoteSource` on `exchange_rate_bounds`
  ([helpers.go](../../internal/templates/helpers.go)). No bucket axis exists.
- **The `asset: "*"` fan-out** discovers its universe from the asset keys of the aggregate
  result, so it enumerates currencies, never buckets.

Collapse is opt-in upstream precisely so that clients cannot aggregate across buckets by
accident. Reconciliation opts in on every data-ledger balance read.

## 3. What that costs

**The safeguarding control cannot be written.** Segregating client money is the flagship
use for color and the flagship use for a reconciliation product, and the two do not meet:
*"the `SAFEGUARDED` bucket on the trust account covers customer liabilities"* has no
expressible form. The nearest rule asserts the **total**, which passes when the safeguarded
bucket is short and the operating bucket is long by the same amount.

**Offsetting buckets satisfy a zero-tolerance equation.** `balance_equation` without
a tolerance is the natural way to write a control total. Because each `(asset, color)`
is its own conservation universe, a colored surplus nets against an uncolored deficit and
the control reports green. This compounds with the skew between separate reads of two ledgers
([workflows.md](./workflows.md#7-read-consistency--live-reads--tolerance)): tolerance absorbs timing,
collapse absorbs misallocation, and a rule that reads as exact is neither.

Both are **silent false passes**, which is the failure mode worth caring about — unlike the
accounts budget and the alert cap, nothing goes `ERROR` and no meta-alert opens.

What is *not* affected, and should not be over-claimed:

- **Totals are never wrong, only coarse.** Per-bucket conservation is a ledger invariant, so
  a collapsed sum is the arithmetically correct total of correct buckets.
- **The clearing account in a color conversion is already watchable.** "This account should
  be flat between the two legs" is a `balance_bounds` rule today — the account is selectable
  by address. What is not checkable is that the second leg minted the right amount into the
  right color.
- **`account_metadata` sources are bucket-less by nature.** The value is one integer under one
  key, standing for one declared asset. Color has no counterpart there, so any ledger↔metadata
  control is structurally asymmetric and the client must say which bucket the mirrored figure
  is supposed to represent.

## 4. What it does not cost — this module's own chart

Reconciliation's own state on the control ledger is unaffected:

- Every posting the v3 control store emits is **uncolored**. The layout is one account per
  entity: each rule, sequence and alert account holds `V` (its version), and an alert also
  holds its status unit (`OPEN`, `ACK` or `ACCEPTED`) and `OCC`, all posted from the rule's gauge `pool:rule:{id}`;
  record transactions post `CSR` from the gauge to itself. All of it lives in the `""` bucket
  (see [ledger-v3-storage.md](./ledger-v3-storage.md)).
- The control store reads **only the uncolored bucket**. `entryOf` and `Gauges` in
  [ledgerstate.go](../../internal/controlstate/ledgerstate/ledgerstate.go) skip any volume row
  with a color. A colored unit posted to a control account by someone else would therefore not
  change a version, a status or a count.
- The status guard reads only the **failure reason**. A transition that gives back a status unit
  the alert does not hold fails on insufficient funds, and `mapError` maps the Ledger reason
  `INSUFFICIENT_FUNDS` to `ErrConflict`. The
  upstream `ColorKnown` asymmetry, where a Numscript insufficient-funds error omits the `color`
  key while a direct-posting failure carries it, never reaches this logic.
- The streamed-account path for data ledgers reads no balance, so uncollapsed rows cannot be
  folded wrongly there. Should it read one again, the fold must **accumulate** per asset rather
  than assign: rows arrive sorted by `(asset, color)` ascending, which is exactly the shape that
  punishes an assigning fold. It must also refuse a value it cannot read, as
  `ledger.volumeBalance` does.
