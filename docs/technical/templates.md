# Template Catalog

Templates are the public rule surface. They are typed Go, with no expression language behind them
(see [ADR-006](../prd/adr-006-templates-without-cel.md)). Each template is a typed spec, a
validator, and an end-to-end evaluator that produces one `Outcome` per fingerprint axis.

The catalog holds six templates. All of them use the named-source model described below.

---

## How templates work

```mermaid
flowchart LR
    Spec[Typed Spec] --> Validate
    Spec --> Evaluate
    Evaluate --> Scout["Scout via resolvers (ledgers, live)"]
    Scout --> Universe["Determine fingerprint axis<br/>(asset universe)"]
    Universe --> Loop[For each axis value]
    Loop --> Math[Exact typed arithmetic]
    Math --> Outcome[Outcome: fingerprint + passed + evidence]
    Loop --> Outcomes[List of Outcome]
```

Every template:

1. **Validates** the spec in Go at rule-create and rule-patch time. Failures return `ErrInvalidSpec` (→ HTTP 400).
2. **Scouts** the asset universe at evaluation time (queries resolvers).
3. **Evaluates** with exact typed arithmetic.
4. **Returns `[]Outcome`** — one per asset, one per source pair for `exchange_rate_bounds`, or one for the whole account set for `account_differences` (plus one per account with `alertPer: account`), with fingerprint, pass/fail, and evidence.

Golden cases in [testdata/golden](../../internal/templates/testdata/golden) describe the expected
verdicts independently of the code, and [golden_test.go](../../internal/templates/golden_test.go)
runs them against the templates.

Balance reads are centralized in a shared **Source** primitive ([source.go](../../internal/templates/source.go)): a ledger account-set descriptor (`ledger` + `query`) that knows how to resolve to per-asset balances. Every aggregate read goes through it. `account_metadata` sources and `account_differences` list accounts instead.

Every template uses **named sources**. Every source has a
stable `id` and one declared `asset`; operations refer to IDs rather than positional left/right
fields. The shape and the arithmetic are fixed by
[ADR-004](../prd/adr-004-multi-source-comparisons.md).

**Checking every asset.** A source may declare `asset: "*"` instead of a named denomination, and the
operation fans out to one outcome per asset, so one rule covers every asset of its sources.
Alignment is by exact asset code; a spec must be wholly `*` or wholly named, since a mixed
one has no defined alignment. Available on `balance_equation`, `source_consensus` and
`coverage_ratio_bounds`; accepted by `balance_bounds`, which still checks
only the assets its `bounds` name. Rejected on `account_metadata` sources (the key represents one
declared asset), by `exchange_rate_bounds` (a rate names its pair), and by `account_differences` (a
limit in minor units means nothing across currencies).

> **A discovered universe can lose an asset.** Under `*` the universe is the assets the sources
> *hold*. An asset leaves the union when its accounts leave the query, a tag removed for instance, and takes
> its outcome with it — and an active alert whose fingerprint an evaluation stops emitting is
> resolved as `not_reported`. For an equality check that is usually harmless (nothing on
> either side means the equation holds). For a **minimum** it is backwards, which is exactly why
> `balance_bounds` declares its universe instead of discovering it.

**One scope: aggregate.** In every template but `account_differences`, a ledger source resolves to one
balance per asset — the sum over the matched account set. A query matching a single account is the degenerate case, so "single account"
and "set of accounts" differ only in the query, never in the read. There is no second scope: no spec
carries a `scope` field.

> **No per-account fan-out over an aggregate.** An aggregate break does not say which account drifted, and two opposite
> differences cancel out in it. [`account_differences`](#6-account_differences) checks each account of
> one source alone, with one outcome for the set or, with `alertPer: account`, one per account. Comparing two sources account by account
> would need an explicit alignment key and a rule for missing rows; the decision is in the
> [ADR-004 amendment](../prd/adr-004-multi-source-comparisons.md).

**Query selector.** A source's `query` is translated to a ledger account filter by `dataLedgerLeaf` ([resolver.go](../../internal/ledger/resolver.go)). Leaf keys `address` and `metadata[<key>]` combine with `$and`/`$or`/`$not`:
- `address` — `$match` only: trailing-`*` prefix, else exact. The accounts under `treasury` are `treasury:*`.
- `metadata[<key>]` — `$match` (string / bool / integer equality), `$gt`/`$gte`/`$lt`/`$lte` (numeric or datetime-micros comparison), `$exists` (bool). `$like`/`$in` are not supported. A number is an integer in the `int64` range, written in digits: it reaches the Ledger exactly, never through a float, so `9007199254740993` filters on itself and not on `2^53`. A fraction (`1.5`, `2.0`), an exponent (`1e3`) or a value past `int64` is refused.

A query that would check nothing is refused, because a rule on it passes whatever happens:
- no predicate, or a `$and` or a `$or` with no condition (`ledgerschema.ErrEmptyQuery`);
- an address no account can have, such as `treasury:` or `a b`, or conditions that exclude each other, such as a `$and` of `bank:*` and `psp:*` (`ErrMatchesNone`);
- every account, such as the address `*` (`ErrMatchesAll`): the balances of a whole ledger sum to zero. `account_differences` accepts it, because it checks each account alone.

A key written twice in one object of the spec, queries included, is refused too: JSON decoding would keep the last one and drop the other. Create, preview and a `PATCH` answer `400 VALIDATION`. A rule stored with such a query fails its evaluation instead of passing. A well-formed address that no account has yet is accepted: the account may come later, and reads as zero until then.

A `metadata[<key>]` filter needs the target ledger to have declared that key's type **and** built its accounts index; the ledger enforces this at query time. So create, preview and a `PATCH` that carries the template validate every query against its ledger up front (`Reader.ValidateQuery`, dry-run probe) — a query on an unindexed / type-incompatible key (Ledger reason `INDEX_NOT_FOUND`), or a condition the target refuses (`FILTER_COMPILATION_ERROR`), is rejected as `400 VALIDATION` naming the key, rather than left to ERROR at evaluation. A ledger that does not exist or was deleted (`LEDGER_NOT_FOUND`, `LEDGER_DELETED`, or a bare `NotFound`, which is what the Ledger answers an account read on a missing ledger) is a `400` too. A ledger that cannot be reached answers `503`. The refusal is classified by its `ErrorInfo` reason: any other refusal, one without a reason included (a Ledger behind the protocol gate), is not the rule's fault and answers `500`. `address`-only queries need no index, except in `account_differences`, whose read also needs the ledger's account-asset index (`Reader.ValidateHoldingsQuery` probes it).

---

## Too many alerts

An evaluation that finds more than 200 alerts to open or reopen fails: no data alert moves, and
`evaluation.failed` says how many there were. An alert that reopens because its acceptance ends does not
count. A rule that fans out over many assets, or with one alert per
account, can reach it. A rule with one alert per account can set another limit, `maxAlerts`. The reasons are in
[workflows.md §6b](./workflows.md#6b-what-one-evaluation-writes).

## Evidence size

Evidence above 4 KiB per outcome (`alertlife.OutcomeEvidenceBytes`) is kept as a summary, in the
alert and in the capture. The summary holds:

- `evidenceTruncated`: `true`;
- `evidenceDigest`: `sha256:` and the hex SHA-256 of the full evidence;
- `evidenceBytes`: the size of the full evidence;
- the top-level scalar fields of the evidence (strings, booleans, numbers) that fit, in key order.
  Nested values are dropped.

The amount an alert compares is read from the full evidence first, so a summary never changes a
verdict.

A capture has two more bounds, of 12 KiB each (`alertlife.CaptureFieldBytes`):

- **Its evidence** is a list with one entry per outcome. Above the bound, which a rule on two sources reaches at
  about 28 assets, it becomes a summary: the digest and the size, and in `outcomes` the
  `fingerprint`, the result (`passed`) and the gap (`amount`) of each outcome, the failures first. The balances
  are left out. About 180 outcomes fit; `outcomesOmitted` counts the rest. So a
  capture always proves what its run found.
- **Its transitions**, at most 50 (`alertlife.MaxCapturedTransitions`), are cut from the end above it.
  `transitionCount` still counts them all, and each transition is also an activity record of its
  alert.

The code is in
[evidence.go](../../internal/controlstate/alertlife/evidence.go).

## Assets and precision

Reconciliation compares amounts exactly, the way the Ledger keeps them. Checked against Ledger `main` `cb226484d`.

- **An asset is its code and its precision.** The Ledger stores every volume under (asset base, precision, color) and formats the asset as `USD/2`, or `USD` for precision 0 (`domain.FormatAsset`). Reconciliation validates asset codes with the same grammar (`engine.ValidAssetCode`, mirroring `github.com/formancehq/invariants` v0.11.0): base `[A-Z][A-Z0-9]{0,16}`, optional precision 1 to 255 without a leading zero.
- **Amounts are integers in minor units.** `150` of `USD/2` is $1.50. Every balance, tolerance, bound and gap of a minor-unit template is such an integer, compared with `math/big`. Nothing is converted to a float or rounded in a verdict.
- **Compared assets are identical.** `balance_equation`, `source_consensus` and `coverage_ratio_bounds` require every source to declare the same asset string: `USD/2` against `USD/4`, or `USD` against `USD/2`, is refused at rule creation. A wildcard source cannot be mixed with named assets, and under a wildcard each asset string gives its own outcome, so `USD/2` and `USD/4` are never summed. Only `exchange_rate_bounds` compares two different assets, by design, and it reads each precision from its asset to convert minor units to major units exactly.
- **No rescaling.** Reconciliation never asks the Ledger to merge precisions (`use_max_precision` stays off): a rule declares the precision it reconciles.
- **Colors are summed.** A Ledger color is a sub-bucket of the same asset. Reconciliation asks for `collapse_colors`, so an account's balance in `USD/2` includes all its colors.
- **A malformed amount stops the evaluation.** An aggregated volume whose input or output is not a canonical big integer, or which has no asset, makes the read fail (`ERROR`, meta-alert `evaluation.failed`). It is never read as zero.
- **Metadata sources** (`account_metadata`) sum integer metadata values that the source declares to be minor units of its asset. A missing or non-integer value on a matched account is an error, not zero. A source that matches no account reads `"0"` with `present: false`, like an absent asset.
- **Tolerances are per asset.** `balance_equation` and `source_consensus` take `tolerances`, a map of asset code to a non-negative integer string in minor units of that asset: `{"USD/2": "5"}` tolerates 5 cents. An asset without an entry is checked exactly. There is no default tolerance and no `*` key: one number cannot mean the same amount on assets of different precision or value. With a fixed-asset source, an entry for any other asset is refused, so a mistyped key cannot leave the asset checked exactly. Under a wildcard, each outcome looks up its own asset, and its evidence reports the `tolerance` applied (`"0"` without an entry). The ratio templates keep their basis-point `toleranceBps`.
- **Specs are decoded strictly.** An unknown field, at the top level or inside a source, is refused at rule creation with `unknown field "<name>"`, a scalar `tolerance` included.

## Tolerance and acceptance

Two places say that a gap is fine, on purpose. A template's tolerance is part of the rule: it is
versioned with the spec and applies to every evaluation, and a gap within it passes. An acceptance
([api.md](./api.md#post-alertsidaccept--business-acceptance)) is a person's decision on one failing
alert: it carries a note, ends with `expiresAt`, with the period or when the rule checks something else
(a new tolerance is one), and never changes the verdict. A
failing run on an accepted alert still records an occurrence when its gap changed.

An acceptance compares the gap that the template reports (`templates.Outcome.Gap`). It never reads the
rule's tolerance:

| Template | Tolerance in the spec | Gap the acceptance compares | Unit of the gap |
|---|---|---|---|
| `balance_equation` | `tolerances`: absolute, per asset | `residual`, whole: the tolerated part is included | minor units |
| `source_consensus` | `tolerances`: absolute, per asset | `spread`, whole, never negative | minor units |
| `balance_bounds` | none: the bounds are the limit | `excursion` beyond the bound crossed | minor units |
| `coverage_ratio_bounds` | `ratio`: relative to the target, `toleranceBps` or `{min,max}` | `excursion` of the numerator beyond the band | minor units |
| `exchange_rate_bounds` | `rate`: relative to the target, `toleranceBps` or `{min,max}` | `excursionBps` beyond the band | basis points of the bound crossed |
| `account_differences`, one alert per rule | none: `limit` applies to each account | none: its alert cannot be accepted | — |
| `account_differences`, one alert per account | none: `limit` applies to each account | `balance` of the account, whole | minor units |

With one alert per rule, the alert of an `account_differences` rule reports no single gap. A total would hide differences that
cancel out, so an acceptance has to cover named accounts with their balances, and no list of accounts
is stored. The service refuses it (`409 INVALID_TRANSITION`). Acknowledge and snooze work as on any
alert, and so does the acceptance of the rule's `evaluation.failed` alert.

So, for a bank account 1,500.00 USD short of books, with 1,000.00 USD allowed:

- `balance_equation` reports `150000`. To accept it with a margin of 10 %, send `limit: "165000"`.
- A `balance_bounds` floor at 1,000.00 USD below the books reports `-50000`. The same margin is
  `limit: "-55000"`.

A `limit` is an amount of the gap, not of the balances. `toleranceBps` is a share of the target ratio
or rate.

**A tolerance relative to volume.** `tolerances` is a fixed amount. To allow a gap that grows with
volume, such as books and bank within 0.1 %, compare the two sides with `coverage_ratio_bounds`:
`numeratorTerms` hold the bank, `denominatorTerms` hold the books, and `ratio` is
`{ "target": "1", "toleranceBps": 10 }`. At ten times the volume and a 0.09 % gap, this rule
passes, where a `balance_equation` with a tolerance sized for the first volume fails. The
denominator total must be positive, and every source must report the asset. The gap of a failing
ratio is still an amount, so an acceptance of it is absolute: the same ratio at ten times the
volume reports ten times the gap, and reopens the alert (`amount_changed`).

## Catalog

Every template uses the shared named-source shape below.

### Named source

```json
{
  "id": "book",
  "label": "Customer balance",
  "kind": "ledger",
  "ledger": "main",
  "query": { "$match": { "address": "accounts:customer:*" } },
  "asset": "USD/2"
}
```

| Field | Rules |
|---|---|
| `id` | Required, unique within the rule, `^[A-Za-z][A-Za-z0-9_-]{0,63}$`. This is the stable machine reference. |
| `label` | Optional operator-facing name. It does not replace `id` in machine references. |
| `kind` | Optional; defaults to `ledger`. Supported values are `ledger` and `account_metadata`. |
| `ledger` | Required ledger name. |
| `query` | Required, with at least one predicate; validated against the ledger before persistence. An empty query (`{}` or `null`) is refused as missing: it would read the whole ledger, whose balances sum to zero in double entry, so the rule would pass without checking anything. |
| `asset` | Required: a valid asset code, or `*` on a `ledger` source. With a code, one source produces one declared asset amount, summed across every Ledger color bucket (see below). |
| `metadataKey` | Required for `account_metadata`, refused on a `ledger` source; the matched accounts' integer values are summed. |

A spec with `sources` accepts 2 to 32 of them; `exchange_rate_bounds` requires exactly two,
`balance_bounds` takes a single `source`, and `account_differences` a single `accounts`. A ledger source whose declared asset is absent, or an
`account_metadata` source that matches no account, resolves to `balance: "0"` and `present: false`. On
a matched account, a missing or non-integer metadata value is an evaluation `ERROR`, not a silent
zero. Only `account_differences` looks at the accounts of a source one by one (see
[How templates work](#how-templates-work)).

> **A source balance is the sum across Ledger color buckets.** Ledger v3 segregates balances by
> `(account, asset, color)`, and a source declares an asset, never a bucket — so `asset: "USD/2"`
> resolves to the total of the uncolored bucket and every colored one. Two consequences worth
> knowing before writing a rule: a control over one segregated bucket (safeguarded client money,
> say) is **not expressible**, and because each `(asset, color)` is its own conservation
> universe, an equation without tolerances is satisfied by a surplus in one bucket offsetting a
> deficit in another. Neither shows up as an `ERROR` — they pass. See
> [color-of-money.md](./color-of-money.md) for the read paths, what it does not affect, and [color-scoped-sources.md](./color-scoped-sources.md)
> for the design of a bucket-aware source.

### 1. `balance_equation`

Asserts that a signed sum of named source balances is within the tolerance of its asset, in minor
units:

```text
abs(sum(coefficient_i * balance_i)) <= tolerances[asset]   (0 when the asset has no entry)
```

The following rule expresses `receivable + cash = obligation`:

```json
{
  "sources": [
    {
      "id": "receivable",
      "label": "Open receivables",
      "ledger": "main",
      "query": { "$match": { "address": "receivable:*" } },
      "asset": "USD/2"
    },
    {
      "id": "cash",
      "ledger": "main",
      "query": { "$match": { "address": "cash:settlement" } },
      "asset": "USD/2"
    },
    {
      "id": "obligation",
      "ledger": "control",
      "query": { "$match": { "address": "customer:liability:*" } },
      "asset": "USD/2"
    }
  ],
  "terms": [
    { "source": "receivable", "coefficient": 1 },
    { "source": "cash", "coefficient": 1 },
    { "source": "obligation", "coefficient": -1 }
  ],
  "tolerances": { "USD/2": "0" }
}
```

**Validation**

- Every source is referenced exactly once by `terms`; unknown, duplicate, or unused source IDs are rejected.
- `coefficient` is a non-zero signed 64-bit integer; the minimum, `-2^63`, is refused.
- All sources declare the same asset.
- `tolerances` is optional. Each key is a valid asset code, never `*`, and is the declared asset unless the
  sources are wildcards; each value is a non-negative base-10 integer string of at most 78 digits, in that
  asset's minor units. At most 256 entries. An asset without an entry is checked exactly.
- Validation details identify the source for people and retain a machine path, for example:
  `Source "obligation" is missing an asset (field: sources[2].asset)`.

**Fingerprint** — `asset:<asset>`

**Evidence**

```json
{
  "schemaVersion": 2,
  "operation": "balance_equation",
  "asset": "USD/2",
  "sources": [
    {
      "id": "receivable",
      "label": "Open receivables",
      "kind": "ledger",
      "asset": "USD/2",
      "balance": "7000",
      "present": true,
      "coefficient": 1,
      "contribution": "7000"
    },
    {
      "id": "cash",
      "kind": "ledger",
      "asset": "USD/2",
      "balance": "3000",
      "present": true,
      "coefficient": 1,
      "contribution": "3000"
    },
    {
      "id": "obligation",
      "kind": "ledger",
      "asset": "USD/2",
      "balance": "9950",
      "present": true,
      "coefficient": -1,
      "contribution": "-9950"
    }
  ],
  "residual": "50",
  "absoluteResidual": "50",
  "tolerance": "0"
}
```

`tolerance` in the evidence is the entry applied to this outcome's asset, `"0"` when it has none. A
wildcard equation tolerating 5 cents on `USD/2` and nothing on `JPY` reads:

```json
{
  "sources": [
    { "id": "book", "ledger": "main", "query": { "$match": { "address": "book:*" } }, "asset": "*" },
    { "id": "bank", "ledger": "bank", "query": { "$match": { "address": "statement:*" } }, "asset": "*" }
  ],
  "terms": [
    { "source": "book", "coefficient": 1 },
    { "source": "bank", "coefficient": -1 }
  ],
  "tolerances": { "USD/2": "5" }
}
```

Balances, contributions, and residuals are strings so JSON clients cannot lose integer precision.
The evidence source array keeps term order. The fingerprint and source IDs, not array positions, are
the stable identifiers.

### 2. `exchange_rate_bounds`

Compares two differently denominated balances using the convention **quote major units per one base
major unit**. Given minor-unit balances `B` and `Q`, and asset precisions `pB` and `pQ`:

```text
observed rate = (Q * 10^pB) / (B * 10^pQ)
```

The evaluator uses exact `big.Int` cross-multiplication; it never uses binary floating point or a
rounded display value.

```json
{
  "sources": [
    {
      "id": "eur",
      "label": "EUR position",
      "ledger": "treasury",
      "query": { "$match": { "address": "position:eur" } },
      "asset": "EUR/2"
    },
    {
      "id": "usd",
      "label": "USD valuation",
      "ledger": "treasury",
      "query": { "$match": { "address": "valuation:usd" } },
      "asset": "USD/2"
    }
  ],
  "baseSource": "eur",
  "quoteSource": "usd",
  "rate": {
    "target": "1.10",
    "toleranceBps": 25
  }
}
```

`rate` has exactly one of two shapes:

```json
{ "min": "1.075", "max": "1.125" }
```

```json
{ "target": "1.10", "toleranceBps": 25 }
```

**Validation and boundaries**

- `baseSource` and `quoteSource` refer to different declared source IDs.
- The source array contains exactly those two sources.
- `min`, `max`, and `target` are positive plain-decimal strings, with no sign or exponent and at
  most 18 fractional digits and 78 characters.
- Explicit bounds require both values and `min <= max`.
- Target mode requires `toleranceBps` from 0 through 9,999 (10,000 would make the minimum 0). Its exact inclusive bounds are
  `target × (10,000 ± toleranceBps) / 10,000`.
- A value exactly on either bound passes.
- Signs are preserved. Two negative balances yield a positive ratio; opposite signs yield a
  negative ratio and fail positive bounds.
- A zero quote balance is the defined rate zero. A zero base balance is undefined and produces a
  failed outcome with `undefinedReason: "base_balance_zero"`; it does not raise an engine error.

**Fingerprint** — `baseSource:<base-id>|quoteSource:<quote-id>`

**Evidence**

```json
{
  "schemaVersion": 2,
  "operation": "exchange_rate_bounds",
  "base": {
    "id": "eur",
    "label": "EUR position",
    "kind": "ledger",
    "asset": "EUR/2",
    "balance": "10000",
    "present": true
  },
  "quote": {
    "id": "usd",
    "label": "USD valuation",
    "kind": "ledger",
    "asset": "USD/2",
    "balance": "11000",
    "present": true
  },
  "observedRate": {
    "numerator": "11",
    "denominator": "10"
  },
  "effectiveBounds": {
    "min": "1.09725",
    "max": "1.10275"
  },
  "excursionBps": "0"
}
```

When `undefinedReason` is set (`base_balance_zero`, `base_source_missing` or `quote_source_missing`),
the evidence has no `observedRate` and no `excursionBps`.

Evidence carries `schemaVersion: 2`, an `operation` discriminator and named sources.

**Missing sources and limits.** A base or quote source that reports nothing for its asset fails the control (`undefinedReason: base_source_missing` or `quote_source_missing`) instead of reading as zero. Bounds are strictly positive, and `toleranceBps` is at most 9999: a tolerance of 100 % would make the minimum 0, so a missing quote would pass. Two short positions (both balances negative) keep the rate of their absolute values; a negative rate is below any band.

**Gap.** The evidence carries `excursionBps`: how far the observed rate is outside the band, in basis points of the bound it crossed, rounded away from zero; negative below the band, positive above, `"0"` inside. An undefined rate reports no gap. An alert's acceptance compares this value (golden cases in `testdata/golden/exchange_rate_bounds.json`).

### 3. `source_consensus`

Checks that several independent records of the same asset all exist and agree symmetrically:

```text
all sources present AND max(balance_i) - min(balance_i) <= tolerances[asset]   (0 without an entry)
```

This is useful for a subledger, custodian mirror, processor report, and bank-reported value that
should describe the same money. It is deliberately not “compare B, C, and D with A”: the verdict is
based on the widest disagreement across every source.

```json
{
  "sources": [
    { "id": "subledger", "label": "Customer subledger", "ledger": "main", "query": { "$match": { "address": "customers:total" } }, "asset": "USD/2" },
    { "id": "processor", "label": "Processor report", "kind": "account_metadata", "ledger": "processor", "query": { "$match": { "address": "reported:balance" } }, "metadataKey": "reported_balance", "asset": "USD/2" },
    { "id": "bank", "label": "Bank statement", "kind": "account_metadata", "ledger": "bank", "query": { "$match": { "address": "statement:closing" } }, "metadataKey": "closing_balance", "asset": "USD/2" }
  ],
  "tolerances": { "USD/2": "100" }
}
```

**Validation and verdict**

- Two through 32 sources, all declaring the same asset.
- `tolerances` follows the rule of `balance_equation`: per asset, in minor units, exact without an entry.
- A missing ledger asset is explicit evidence (`present: false`) and fails the outcome even when its
  zero value would otherwise fall inside the spread.
- There is no quorum or “ignore missing” mode. All declared records participate.
- Ties for minimum or maximum use the first source in request order, keeping evidence deterministic.

**Fingerprint** — `asset:<asset>`

Evidence includes the ordered source snapshots, `minimumSource`, `minimumBalance`, `maximumSource`,
`maximumBalance`, `spread`, `tolerance` (the entry applied to the outcome's asset), and `missingSources`.

### 4. `coverage_ratio_bounds`

Checks an exact ratio between two signed, multi-source portfolios of the same asset:

```text
minRatio <= sum(numerator contributions) / sum(denominator contributions) <= maxRatio
```

For example, liquid cash plus eligible securities can be compared with customer liabilities:

```json
{
  "sources": [
    { "id": "cash", "label": "Bank cash", "ledger": "treasury", "query": { "$match": { "address": "assets:cash:*" } }, "asset": "USD/2" },
    { "id": "securities", "label": "Eligible securities", "ledger": "treasury", "query": { "$match": { "address": "assets:securities:*" } }, "asset": "USD/2" },
    { "id": "encumbered", "label": "Encumbered reserves", "ledger": "treasury", "query": { "$match": { "address": "assets:encumbered:*" } }, "asset": "USD/2" },
    { "id": "liabilities", "label": "Customer liabilities", "ledger": "main", "query": { "$match": { "address": "liabilities:customers:*" } }, "asset": "USD/2" }
  ],
  "numeratorTerms": [
    { "source": "cash", "coefficient": 1 },
    { "source": "securities", "coefficient": 1 },
    { "source": "encumbered", "coefficient": -1 }
  ],
  "denominatorTerms": [
    { "source": "liabilities", "coefficient": 1 }
  ],
  "ratio": { "target": "1.10", "toleranceBps": 500 }
}
```

**Validation and boundaries**

- Every source declares the same asset and is assigned exactly once across `numeratorTerms` and
  `denominatorTerms`; unused, duplicated, and unknown IDs are rejected.
- Both portfolios contain at least one term. Coefficients are non-zero signed 64-bit integers; the minimum, `-2^63`, is refused.
- `ratio` accepts the same exact `{min,max}` or `{target,toleranceBps}` shapes as
  `exchange_rate_bounds`; bounds are inclusive and no binary floating point is used.
- A source that reports nothing for the asset appears in the evidence with `present: false` and
  counts as zero in the totals, but the control fails with `undefinedReason: source_missing` (see
  "Missing sources and limits" below).
- A denominator total of zero fails with `undefinedReason: "denominator_total_zero"` and no
  `observedRatio`; it is not an engine error.

**Fingerprint** — `asset:<asset>`

Evidence contains numerator and denominator portfolio totals, every signed contribution, the exact
reduced `observedRatio` numerator/denominator, and effective bounds.

This remains separate from `exchange_rate_bounds`: FX compares two differently denominated sources
with asset-precision conversion, while coverage compares two same-asset portfolios. It also remains
separate from `balance_equation`: a ratio bound is scale-invariant and cannot be represented by one
fixed residual tolerance.

**Missing sources and limits.** A source of either portfolio that reports nothing for the asset fails the control (`undefinedReason: source_missing`, with `missingSources`): read as zero, a missing liability or a missing encumbered reserve would raise the ratio and could make the rule pass. A negative denominator total fails as `denominator_total_negative`: coverage of a negative amount has no meaning. Bounds are strictly positive, and `toleranceBps` is at most 9999.

**Gap.** The evidence carries `excursion`: how far the numerator total is from the value that puts the ratio on the bound it crossed, in minor units of the asset, rounded away from zero so that moving the numerator by it reaches the crossed bound; negative below the minimum (short of coverage), positive above the maximum, `"0"` inside. In a band narrower than one unit of the numerator, no integer numerator fits, and the move can overshoot the other bound. An undefined ratio (any `undefinedReason`) has no `observedRatio` and reports no gap. An alert's acceptance compares this value (golden cases in `testdata/golden/coverage_ratio_bounds.json`).

### 5. `balance_bounds`

Asserts that one named source's balance stays inside inclusive per-asset limits, in minor units. An
equation between sources cannot express a bound on a single balance.

```json
{
  "source": {
    "id": "operating",
    "label": "Operating treasury",
    "ledger": "treasury",
    "query": { "$match": { "address": "treasury:operating:*" } },
    "asset": "*"
  },
  "bounds": {
    "USD/2": { "min": "100000", "max": "5000000" },
    "EUR/2": { "min": "50000" },
    "JPY": { "max": "0" }
  }
}
```

**Its asset universe is declared, not discovered — and that is the point.** Under `*`, the
other templates build their universe from the assets their sources hold. A bounds rule cannot: a floor
of 1,000.00 USD on a set that no longer matches any account must keep failing, and its asset is then
absent from that union — so the outcome would disappear, and the one alert that matters would resolve
as `not_reported`. The keys of `bounds` are therefore exactly the assets checked, wildcard or not:

- An asset **named in `bounds` that the source does not hold** is checked as an explicit zero, with
  `source.present: false`. This is the drained-floor case, and it is load-bearing.
- An asset the source **holds but `bounds` does not name** is not this rule's business.
- `asset: "*"` on the source is what *permits* a multi-entry bounds table; it does not choose the
  assets. A source naming one denomination must bound exactly that one.

**Validation**

- Either side of a bound may be omitted, meaning **unbounded on that side — not zero**; at least one
  must be set. `min == max` is legal and means exact equality.
- Bounds are **signed** base-10 integer strings of at most 78 digits: a threshold on a liability or obligation set is
  negative (`{"min": "-500000", "max": "0"}`).
- Bounds keys must be valid asset codes, and `*` is rejected as a key — a bound is denominated. A
  mistyped key such as `"usd"` is a `400`: accepted, it would read zero
  forever, and pass whenever zero is within the bound.
- At most 256 assets. This bounds the *spec*, not the alert stream. The limit of one evaluation does that (see
  [Too many alerts](#too-many-alerts)).

**Fingerprint** — `asset:<asset>`. Outcomes are emitted in lexicographic asset order.

Evidence carries `asset`, the shared `source` object (`id`, `kind`, `asset`, `balance`, `present`),
`effectiveBounds` (only the sides the spec declared — an unbounded side is an absent key, never a
null), `excursion` (signed distance outside the limits: negative below the floor, positive above the
ceiling, `"0"` inside), and `breachedBound` (`min`/`max`, **present only on a failing outcome**).

It remains separate from `balance_equation` because that is the *equality* statement across sources
and this is the *range* statement on one balance.

### 6. `account_differences`

Asserts that every account of one set is within its limit, **each one checked alone**. An account at
+2,500 and an account at -2,500 are two differences. Their sum, zero, proves nothing, so the totals are
kept by sign and never netted. On this page, "above its limit" means outside it, on either side.

```json
{
  "accounts": {
    "id": "batches",
    "ledger": "settlement",
    "query": { "$and": [
      { "$match": { "address": "batch:*" } },
      { "$match": { "metadata[status]": "completed" } }
    ] },
    "asset": "EUR/2"
  },
  "limit": { "min": "-500", "max": "500" },
  "contextKeys": ["network", "transferDate"],
  "maxAccountsScanned": 20000
}
```

`limit` has exactly one of two forms:

| Form | An account is within its limit when |
|---|---|
| `{"min": "-500", "max": "500"}`, either side optional | `min <= balance <= max` |
| `{"bps": 10, "of": "reportedAmount"}` or `{"bps": 10, "ofVolume": "input"}` | `abs(balance) * 10000 <= abs(amount) * bps` |

The comparison is exact, with no division and no rounding, and both limits are inclusive. The amount of
the second form is read on the same account:

- `of` names a metadata key that holds an integer in minor units of the asset;
- `ofVolume` takes the total credited to the account (`input`) or debited from it (`output`).

With basis points, a small amount has a small limit: 10 basis points of 10 euros is one cent.

**Validation**

- `accounts` is a `ledger` source with one named asset. `*` and `account_metadata` are refused.
- `min` is zero or less and `max` is zero or more. The read skips an account that holds nothing, so a
  limit that refuses zero would pass on an emptied account.
- `bps` is an integer from 0 to 10,000, with exactly one of `of` and `ofVolume`. The two forms are never
  combined: split the accounts between two rules, with a tag in each query.
- `contextKeys` holds at most 8 distinct metadata keys. Only the evidence of an account's alert copies
  them, with `alertPer: account`.
- `maxAccountsScanned` is from 1 to 50,000. It lowers the accounts budget of an evaluation for this rule.
- `alertPer` is `rule`, the default, or `account` ([one alert per account](#one-alert-per-account)).
- `maxAlerts` is from 1 to 5,000, 200 by default, and needs `alertPer: account`.

**The read** is one account list, live: the rule's query `and has asset <asset>`
(`Reader.ListHoldings`). `has asset` keeps the accounts that hold a volume of the asset now, a negative
balance included, and needs the account-asset index of the ledger. Amounts are summed across colors. A
large list takes several pages, each from its own snapshot: the figures of one account agree with each
other, and since no two accounts are compared, the skew between pages moves no verdict.

- More accounts than the budget fail the run (`evaluation.failed`). The list is never cut. A rule's
  query cannot filter on a balance, so the run reads every selected account that still holds the asset,
  within its limit or not.
- A query that matches no account passes, with `accountsRead: 0`. A wrong query looks the same: check that
  number in a preview.
- An account settled to zero stays in the Ledger and is read on every run. On a book with one account per
  batch, change the tag of a closed account and select on it, or the list grows until it passes the budget.

**Verdict of an account**

| Account | Counted in |
|---|---|
| Its balance is zero, always within its limit | `accountsOk` |
| Its balance is within its limit, not zero | `accountsOk` and `accountsWithin` |
| Its balance is outside its limit | `accountsAbove` |
| `of` is missing on it, is not a base-10 integer or is longer than 78 digits, and its balance is not zero | `accountsAbove` and `accountsUnreadable` |

An unreadable amount fails its own account and not the run: one badly tagged account must not hide the
differences of the others. A negative amount counts by its absolute value. An amount written in major
units makes the limit too small, so it raises false alerts and never a silent pass.

With `ofVolume`, every credit raises the limit, a correction or a reversed booking included. The total
counts since the account exists: on an account reused after it reached zero, it keeps growing and the limit
becomes too large.

**Fingerprint** — `accounts:<id>|asset:<asset>`. With `alertPer: rule`, the rule gives one outcome, and so
one alert per period, whatever the number of accounts. It fails when at least one account is above its
limit.

**Evidence** holds the figures and, with `alertPer: rule`, names no account, so neither the alert, nor its event, nor the capture
carries an address or a context value:

```json
{
  "schemaVersion": 2,
  "operation": "account_differences",
  "asset": "EUR/2",
  "source": { "id": "batches", "kind": "ledger", "ledger": "settlement", "asset": "EUR/2" },
  "limit": { "min": "-500", "max": "500" },
  "accountsRead": 214,
  "accountsOk": 211,
  "accountsWithin": 9,
  "accountsAbove": 3,
  "accountsUnreadable": 0,
  "withinPositive": "8120",
  "withinNegative": "-310",
  "abovePositive": "2500",
  "aboveNegative": "-4100"
}
```

**No answer lists the accounts.** Neither an evaluation nor a preview names an account with
`alertPer: rule`, and the evidence holds no filter: the rule at the capture's `ruleVersion` gives the
query and the asset. A read of those accounts on the Ledger gives them as they are now, not as the run
saw them. The file of a run will list them
([account-differences.md](./account-differences.md#the-file-of-a-run)).

#### One alert per account

With `"alertPer": "account"`, each account above its limit has an alert of its own, acknowledged, resolved,
accepted and snoozed alone. The read and the verdict of each account are the same.

**Outcomes.**

- **A summary**, fingerprint `accounts:<id>|asset:<asset>`, opens no alert. Its evidence is the evidence of
  the capture: the figures above and `"alertPer": "account"`, with no account named. Its size stays fixed
  whatever the number of accounts.
- **One outcome per account above its limit**, failing, fingerprint
  `ledger:<ledger>|asset:<asset>|account:<address>`. One function of the rule and the account builds it, so
  the same account above its limit again reopens the same alert (`failed_again`).
- **One outcome per account of an active alert** (open, acknowledged or accepted) that is read within its
  limit or at zero, passing: its alert resolves as `auto`.
- **An active alert whose account the query no longer returns** has its exact address read, 100 addresses
  per read. Zero, or no account returned, passes: the alert resolves as `auto`. Funds still on the account give no outcome: the account left the
  selection, a tag removed or a query edited, and the alert resolves as `not_reported`. A failed read fails
  the evaluation, and nothing moves. An active alert of another ledger or asset gives no outcome and resolves
  as `not_reported`.

**Evidence of an account's alert** aims at 1 KiB: the context values are cut shorter until it fits. `state` is
`above`, `within` or `zero`. An `above` account has a `reason`: `over_limit`, or `reported_amount_unreadable`.

```json
{
  "schemaVersion": 2,
  "operation": "account_difference",
  "ledger": "settlement",
  "account": "batch:2026-12-17:visa",
  "asset": "EUR/2",
  "balance": "2500",
  "state": "above",
  "reason": "over_limit",
  "limit": { "min": "-500", "max": "500" },
  "context": { "network": { "value": "visa" } }
}
```

With basis points it also holds `reported` and `limitApplied`, rounded down for display. A context
value is cut at 128 bytes and marked `cut`, and a missing key is marked `missing`. These values leave
the data ledger, so the context keys must not hold secrets or personal data. The amount of the alert is `balance`, so an acceptance compares the difference of
that account alone, and an evaluation records an occurrence only when that evidence changed: the balance, the
limit or a context value ([workflows.md](./workflows.md#3-alert-lifecycle)).

The account's address and its context values are in the alert, its events and the control ledger, which
keeps them for life. The address is also in the transitions a capture lists, so in the rule's timeline. Changing `alertPer` closes the alerts of the former mode as `not_reported` at the next
run.

**`maxAlerts`** is how many alerts one evaluation may open, 200 by default. An alert that opens again after a
resolution counts; one whose acceptance ends does not. Above it, no alert opens
and the evaluation fails: one alert, `evaluation.failed`, says how many accounts crossed their limit. Raise it
when a normal day can have more, and keep in mind that each alert sends an event. Resolutions have no limit
([workflows.md](./workflows.md#6b-what-one-evaluation-writes)).

---

## What the catalog does not cover

No template checks the age of a hold, the inactivity of an account, a posting rate or an account's
metadata, and none compares two sources account by account or transaction by transaction. The designs are kept
apart from this page:

- the time-based control on holds (`stale_holds`) is in the
  [release plan](./v3-slice-plan.md#documents-and-slices);
- items that still hold funds past a deadline are in [open-items.md](./open-items.md);
- the stored list of the accounts of an `account_differences` run is in
  [account-differences.md](./account-differences.md#the-file-of-a-run);
- transaction-level reconciliation is in
  [ADR-005](../prd/adr-005-transaction-level-reconciliation.md);
- the other candidates are in the [drafts](../drafts/README.md#v11-carve-outs).

---

## Adding a new template

A template implements this contract:

```go
type MyTemplate struct{}

func (*MyTemplate) Kind() models.TemplateKind { return "my_template" }

func (*MyTemplate) Validate(spec json.RawMessage) error {
    // Parse + check required fields. Return ErrInvalidSpec on failure.
}

func (*MyTemplate) Queries(spec json.RawMessage) ([]Source, error) {
    // Return the (ledger, query) sources the spec reads, so the service can
    // validate each query against its ledger before a rule is saved.
}

func (*MyTemplate) Evaluate(ctx, spec, ledger, active) ([]Outcome, error) {
    // 1. Scout asset/account universe through ledger, capped by engine.MaxAccountsScanned.
    // 2. For each fingerprint axis value, compute the verdict with exact typed arithmetic.
    // 3. Return one Outcome per axis value.
}
```

Register it in `templates.DefaultRegistry()` ([internal/templates/template.go](../../internal/templates/template.go)) and add its `TemplateKind` constant in [internal/models/rule.go](../../internal/models/rule.go).

The test pattern is well-established: [harness_test.go](../../internal/templates/harness_test.go) holds the shared fakes and the `mustJSON` helper, and any per-template file — [balance_equation_test.go](../../internal/templates/balance_equation_test.go), say — shows the round-trip shape (validation table tests, exact-arithmetic cases, fingerprint and evidence assertions). [queries_test.go](../../internal/templates/queries_test.go) exercises `Queries()` for every registered template, and fails until you add a case for the new one to `queriesCases`.
