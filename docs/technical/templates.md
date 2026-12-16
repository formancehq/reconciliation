# Template Catalog

Templates are the public rule surface. They are typed Go, with no expression language behind them
(see [ADR-006](../prd/adr-006-templates-without-cel.md)). Each template is a typed spec, a
validator, and an end-to-end evaluator that produces one `Outcome` per fingerprint axis.

> Status: five templates, all ✅ implemented, all on the named-source model. The three positional V1
> templates were retired — see the note under Catalog. `stale_holds` was removed on 2026-12-04 and
> comes back with phase 4 (P7) — see [`stale_holds`, phase 4](#stale_holds-phase-4).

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
4. **Returns `[]Outcome`** — one per asset, with fingerprint, pass/fail, and evidence.

Golden cases in [testdata/golden](../../internal/templates/testdata/golden) describe the expected
verdicts independently of the code, and [golden_test.go](../../internal/templates/golden_test.go)
runs them against the templates.

Balance reads are centralised in a shared **Source** primitive ([source.go](../../internal/templates/source.go)): a ledger account-set descriptor (`ledger` + `query`) that knows how to resolve to per-asset balances. Every shipped template composes its sources through it, so there is one code path for "read a balance source".

Every template uses **named aggregate sources**. Every source has a
stable `id` and one declared `asset`; operations refer to IDs rather than positional left/right
fields. The V2 shape and arithmetic are fixed by
[ADR-004](../prd/adr-004-multi-source-comparisons.md).

**Checking every asset.** A source may declare `asset: "*"` instead of a named denomination, and the
operation fans out to one outcome per asset — the shape a V1 rule with a per-asset tolerance map has
always had, and what makes a multi-asset V1 rule expressible as a *single* V2 rule rather than one
per asset. Alignment is by exact asset code; a spec must be wholly `*` or wholly named, since a mixed
one has no defined alignment. Available on `balance_equation`, `source_consensus` and
`coverage_ratio_bounds`; rejected on `account_metadata` sources (the key represents one declared
asset), and by `exchange_rate_bounds` (a rate names its pair).

> ⚠️ **A discovered universe can lose an asset.** Under `*` the universe is the assets the sources
> *hold*. An asset whose volume drains to zero can be evicted by the ledger, leave the union, and take
> its outcome with it — and an active alert whose fingerprint an evaluation stops emitting is
> auto-resolved by the disappearance sweep. For an equality check that is usually harmless (nothing on
> either side means the equation holds). For a **minimum** it is backwards, which is exactly why
> `balance_bounds` declares its universe instead of discovering it.

**One scope: aggregate.** A ledger source resolves to one balance per asset — the sum over the
matched account set. A query matching a single account is the degenerate case, so "single account"
and "set of accounts" differ only in the query, never in the read. There is no second scope: no spec
carries a `scope` field.

> **Per-account fan-out was retired, not parked.** It existed only as `account_threshold`'s
> `mode: "per_account"` and `source_parity`'s `scope: "per_account"` and went with those templates —
> a deliberate decision, recorded in the
> [ADR-004 amendment](../prd/adr-004-multi-source-comparisons.md): reviving it in the named-source
> model needs an explicit alignment key and missing-row semantics that no shipped rule asks for.
> The operator-facing consequence is worth stating plainly — **an aggregate break does not say which
> account drifted.**
> A design that checks each account alone, with one alert per rule that lists the accounts, is in
> [account-differences.md](./account-differences.md).

**Query selector.** A source's `query` is translated to a ledger account filter by `dataLedgerLeaf` ([resolver.go](../../internal/ledger/resolver.go)). A query with no predicate is never read as no filter: the reader refuses it (`ledgerschema.ErrEmptyQuery`), so a rule stored with one fails its evaluation instead of passing. Leaf keys `address` and `metadata[<key>]` combine with `$and`/`$or`/`$not`:
- `address` — `$match` only: trailing-`*` prefix, else exact.
- `metadata[<key>]` — `$match` (string / bool / integer equality), `$gt`/`$gte`/`$lt`/`$lte` (numeric or datetime-micros comparison), `$exists` (bool). `$like`/`$in` are not supported. A number is an integer in the `int64` range, written in digits: it reaches the Ledger exactly, never through a float, so `9007199254740993` filters on itself and not on `2^53`. A fraction (`1.5`, `2.0`), an exponent (`1e3`) or a value past `int64` is refused.

A `metadata[<key>]` filter needs the target ledger to have declared that key's type **and** built its accounts index; the ledger enforces this at query time. So rule create validates every query against its ledger up front (`Reader.ValidateQuery`, dry-run probe) — a query on an unindexed / type-incompatible key (Ledger reason `INDEX_NOT_FOUND`), or a condition the target refuses (`FILTER_COMPILATION_ERROR`), is rejected as `400 VALIDATION` naming the key, rather than left to ERROR at evaluation. A ledger that does not exist or was deleted (`LEDGER_NOT_FOUND`, `LEDGER_DELETED`, or a bare `NotFound`, which is what the Ledger answers an account read on a missing ledger) is a `400` too. The probe's refusal is classified by its `ErrorInfo` reason only: any other refusal, one without a reason included (a Ledger behind the protocol gate), is not the rule's fault and answers `500`. `address`-only queries need no index.

---

> The catalogue's first three entries — `ledger_invariant`, `account_threshold` and `source_parity` —
> were **retired** once `balance_bounds` gave the last of them a target. Their positional shapes are
> gone; every rule they expressed has an equivalent below (a signed `balance_equation` for the first
> two, `balance_bounds` for the third), and the one capability retirement dropped, per-account
> fan-out, is recorded in the [ADR-004 amendment](../prd/adr-004-multi-source-comparisons.md).


## Alert cap

One evaluation plans at most 200 alert writes (`alertlife.DefaultMaxTransitions`): each open,
reopen and resolve. Those writes must also fit one Ledger batch: the planner measures them against
a byte budget (`controlstate.MaxUnitBytes`, 768 KiB, under the Ledger's 1 MiB of metadata per
command). Above either bound the evaluation moves no data alert: the plan is withheld, the capture
is still recorded, and the meta-alert `alert.cap` opens, or takes an occurrence, with
`plannedTransitions`, `maxTransitions`, `plannedBytes` and `maxBytes` in its evidence. The next
evaluation under the cap resolves it. Occurrences do not count towards the cap: at most 200 are
recorded (`alertlife.DefaultMaxOccurrences`), within what is left of the byte budget, and the
others wait for a later run (`occurrencesSkipped` on the capture). A manual resolve that re-checks
the rule fails instead when that check is capped. See
[workflows.md §6b](./workflows.md#6b-the-alert-cap--withholding-a-runaway-plan).

## Evidence size

Evidence above 4 KiB per outcome (`alertlife.OutcomeEvidenceBytes`) is kept as a summary, in the
alert and in the capture. The summary holds:

- `evidenceTruncated`: `true`;
- `evidenceDigest`: `sha256:` and the hex SHA-256 of the full evidence;
- `evidenceBytes`: the size of the full evidence;
- the top-level scalar fields of the evidence (strings, booleans, numbers) that fit, in key order.
  Nested values are dropped.

The amount an alert compares is read from the full evidence first, so a summary never changes a
verdict. A capture stays within 12 KiB (`alertlife.CaptureBytes`): its evidence is summarised first,
then the transitions it lists are cut from the end. `transitionCount` still counts them all, and
each transition is also an activity record of its alert. The code is in
[evidence.go](../../internal/controlstate/alertlife/evidence.go).

## Assets and precision

Reconciliation compares amounts exactly, the way the Ledger keeps them. Checked against Ledger `main` `cb226484d`.

- **An asset is its code and its precision.** The Ledger stores every volume under (asset base, precision, color) and formats the asset as `USD/2`, or `USD` for precision 0 (`domain.FormatAsset`). Reconciliation validates asset codes with the same grammar (`engine.ValidAssetCode`, mirroring `github.com/formancehq/invariants` v0.11.0): base `[A-Z][A-Z0-9]{0,16}`, optional precision 1 to 255 without a leading zero.
- **Amounts are integers in minor units.** `150` of `USD/2` is $1.50. Every balance, tolerance, bound and gap of a minor-unit template is such an integer, compared with `math/big`. Nothing is converted to a float or rounded in a verdict.
- **Compared assets are identical.** `balance_equation`, `source_consensus` and `coverage_ratio_bounds` require every source to declare the same asset string: `USD/2` against `USD/4`, or `USD` against `USD/2`, is refused at rule creation. A wildcard source cannot be mixed with named assets, and under a wildcard each asset string gives its own outcome, so `USD/2` and `USD/4` are never summed. Only `exchange_rate_bounds` compares two different assets, by design, and it reads each precision from its asset to convert minor units to major units exactly.
- **No rescaling.** Reconciliation never asks the Ledger to merge precisions (`use_max_precision` stays off): a rule declares the precision it reconciles.
- **Colors are summed.** A Ledger color is a sub-bucket of the same asset. Reconciliation asks for `collapse_colors`, so an account's balance in `USD/2` includes all its colors.
- **A malformed amount stops the evaluation.** An aggregated volume whose input or output is not a canonical big integer, or which has no asset, makes the read fail (`ERROR`, meta-alert `evaluation.failed`). It is never read as zero.
- **Metadata sources** (`account_metadata`) sum integer metadata values that the source declares to be minor units of its asset. A missing or non-integer value is an error, not zero.
- **Tolerances are per asset.** `balance_equation` and `source_consensus` take `tolerances`, a map of asset code to a non-negative integer string in minor units of that asset: `{"USD/2": "5"}` tolerates 5 cents. An asset without an entry is checked exactly. There is no default tolerance and no `*` key: one number cannot mean the same amount on assets of different precision or value. With a fixed-asset source, an entry for any other asset is refused, so a mistyped key cannot leave the asset checked exactly. Under a wildcard, each outcome looks up its own asset, and its evidence reports the `tolerance` applied (`"0"` without an entry). The ratio templates keep their basis-point `toleranceBps`.
- **Specs are decoded strictly.** An unknown field, at the top level or inside a source, is refused at rule creation with `unknown field "<name>"`. The scalar `tolerance` of earlier specs is refused with `tolerance was replaced by tolerances, a map of asset to an integer in minor units`.

## Tolerance and acceptance

Two places say that a gap is fine, on purpose. A template's tolerance is part of the rule: it is
versioned with the spec and applies to every evaluation, and a gap within it passes. An acceptance
([api.md](./api.md#post-alertsidaccept--business-acceptance)) is a person's decision on one failing
alert: it carries a note, ends with `expiresAt` or the period, and never changes the verdict. A
failing run on an accepted alert still counts as an occurrence.

An acceptance compares the gap that the evidence reports (`templates.GapAmount`). It never reads the
rule's tolerance:

| Template | Tolerance in the spec | Gap the acceptance compares | Unit of the gap |
|---|---|---|---|
| `balance_equation` | `tolerances`: absolute, per asset | `residual`, whole: the tolerated part is included | minor units |
| `source_consensus` | `tolerances`: absolute, per asset | `spread`, whole, never negative | minor units |
| `balance_bounds` | none: the bounds are the limit | `excursion` beyond the bound crossed | minor units |
| `coverage_ratio_bounds` | `ratio`: relative to the target, `toleranceBps` or `{min,max}` | `excursion` of the numerator beyond the band | minor units |
| `exchange_rate_bounds` | `rate`: relative to the target, `toleranceBps` or `{min,max}` | `excursionBps` beyond the band | basis points of the bound crossed |

So, for a bank account 1,500.00 USD short of books, with 1,000.00 USD allowed:

- `balance_equation` reports `150000`. An acceptance with `marginBps: 1000` sets its ceiling at
  `165000`.
- A `balance_bounds` floor at 1,000.00 USD below the books reports `-50000`. The same margin gives
  `-55000`.

`marginBps` is a share of the gap accepted, not of the balances. `toleranceBps` is a share of the
target ratio or rate.

**A tolerance relative to volume.** `tolerances` is a fixed amount. To allow a gap that grows with
volume, such as books and bank within 0.1 %, compare the two sides with `coverage_ratio_bounds`:
`numeratorTerms` hold the bank, `denominatorTerms` hold the books, and `ratio` is
`{ "target": "1", "toleranceBps": 10 }`. At ten times the volume and a 0.09 % gap, this rule
passes, where a `balance_equation` with a tolerance sized for the first volume fails. The
denominator total must be positive, and every source must report the asset. The gap of a failing
ratio is still an amount, so an acceptance of it is absolute: the same ratio at ten times the
volume reports ten times the gap, and reopens the alert (`amount_changed`).

## Catalog

Every template is aggregate-only and uses the shared named-source shape below.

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
| `query` | Required, with at least one predicate; validated against the ledger before persistence. An empty query (`{}`, `""`) is refused as missing: it would read the whole ledger, whose balances sum to zero in double entry, so the rule would pass without checking anything. |
| `asset` | Required valid asset code. One V2 source produces one declared asset amount, summed across every Ledger color bucket (see below). |
| `metadataKey` | Required only for `account_metadata`; the matched accounts' integer values are summed. |

Each V2 spec accepts at most 32 sources and at least two unless the template is stricter;
`exchange_rate_bounds` requires exactly two. A ledger source whose declared asset is absent resolves to
`balance: "0"` and `present: false`. A missing or non-integer metadata value is an evaluation
`ERROR`, not a silent zero. Sources are aggregate-only — there is no per-account scope (see
[How templates work](#how-templates-work)).

> **A source balance is the sum across Ledger color buckets.** Ledger v3 segregates balances by
> `(account, asset, color)`, and a source declares an asset, never a bucket — so `asset: "USD/2"`
> resolves to the total of the uncolored bucket and every colored one. Two consequences worth
> knowing before writing a rule: a control over one segregated bucket (safeguarded client money,
> say) is **not expressible today**, and because each `(asset, color)` is its own conservation
> universe, an equation without tolerances is satisfied by a surplus in one bucket offsetting a
> deficit in another. Neither shows up as an `ERROR` — they pass. See
> [color-of-money.md](./color-of-money.md) for the read paths, what it does not affect, and what a
> bucket-aware source would take.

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
- `coefficient` is a non-zero signed integer.
- All sources declare the same asset.
- `tolerances` is optional. Each key is a valid asset code, never `*`, and is the declared asset unless the
  sources are wildcards; each value is a non-negative base-10 integer string of at most 78 digits, in that
  asset's minor units. At most 256 entries. An asset without an entry is checked exactly.
- Validation details identify the source for people and retain a machine path, for example:
  `Source "obligation" requires an asset (field: sources[2].asset)`.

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
  most 18 fractional digits.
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
  }
}
```

When the base balance is zero, evidence omits `observedRate` and adds
`"undefinedReason": "base_balance_zero"`.

V2 evidence is deliberately separate from V1: it carries `schemaVersion: 2`, an operation
discriminator, and named sources; it never emits `leftSource`, `leftBalance`, `rightSource`, or
`rightBalance`.

V2 templates use exact `big.Int` / `big.Rat` arithmetic; no binary floating point is used.

---

**Missing sources and limits.** A base or quote source that reports nothing for its asset fails the control (`undefinedReason: base_source_missing` or `quote_source_missing`) instead of reading as zero. Bounds are strictly positive, and `toleranceBps` is at most 9999: a tolerance of 100 % would make the minimum 0, so a missing quote would pass. Two short positions (both balances negative) keep the rate of their absolute values; a negative rate is below any band.

**Gap.** The evidence carries `excursionBps`: how far the observed rate is outside the band, in basis points of the bound it crossed, rounded away from zero; negative below the band, positive above, `"0"` inside. A base balance of zero leaves the rate undefined (`undefinedReason: base_balance_zero`) and reports no gap. An alert's acceptance compares this value (spike `control-ledger-layout`, golden cases in `testdata/golden/exchange_rate_bounds.json`).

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
- Both portfolios contain at least one term. Coefficients are non-zero signed integers.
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

**Gap.** The evidence carries `excursion`: how far the numerator total is from the value that puts the ratio on the bound it crossed, in minor units of the asset, rounded away from zero so that moving the numerator by it reaches the crossed bound; negative below the minimum (short of coverage), positive above the maximum, `"0"` inside. In a band narrower than one unit of the numerator, no integer numerator fits, and the move can overshoot the other bound. A denominator of zero leaves the ratio undefined (`undefinedReason: denominator_total_zero`) and reports no gap. An alert's acceptance compares this value (golden cases in `testdata/golden/coverage_ratio_bounds.json`).

### 5. `balance_bounds`

Asserts that one named source's balance stays inside inclusive per-asset limits, in minor units. The
V2 form of the retired `account_threshold`'s aggregate mode, and the template that makes the V1
catalogue *migratable* rather than merely re-implementable — an equation between sources cannot
express a bound on a single balance.

```json
{
  "source": {
    "id": "operating",
    "label": "Operating treasury",
    "ledger": "acme",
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

**Its asset universe is declared, not discovered — and that is the point.** Every other V2 template
builds its universe from the assets its sources hold. A bounds rule cannot: a floor of 100 000 USD on
a set that has drained to nothing must keep failing, and a zero-volume asset is absent from that
union — so the outcome would disappear and the disappearance sweep would auto-resolve the one alert
that matters. The keys of `bounds` are therefore exactly the assets checked, wildcard or not:

- An asset **named in `bounds` that the source does not hold** is checked as an explicit zero, with
  `source.present: false`. This is the drained-floor case, and it is load-bearing.
- An asset the source **holds but `bounds` does not name** is not this rule's business.
- `asset: "*"` on the source is what *permits* a multi-entry bounds table; it does not choose the
  assets. A source naming one denomination must bound exactly that one.

**Validation**

- Either side of a bound may be omitted, meaning **unbounded on that side — not zero**; at least one
  must be set. `min == max` is legal and means exact equality.
- Bounds are **signed** base-10 integer strings: a threshold on a liability or obligation set is
  negative (`{"min": "-500000", "max": "0"}`).
- Bounds keys must be valid asset codes, and `*` is rejected as a key — a bound is denominated. (V1
  validated neither, so an `account_threshold` rule keyed `"usd"` reads zero forever and always
  passes; migrating it surfaces the typo as a `400`.)
- At most 256 assets. This bounds the *spec*, not the alert stream. The alert cap does that (see
  [Alert cap](#alert-cap)).

**Fingerprint** — `asset:<asset>`, byte-identical to `account_threshold`'s aggregate fingerprint, so a
migrated rule keeps its dedup key and alert granularity. Outcomes are emitted in lexicographic asset
order.

Evidence carries `asset`, the shared `source` object (`id`, `kind`, `asset`, `balance`, `present`),
`effectiveBounds` (only the sides the spec declared — an unbounded side is an absent key, never a
null), `excursion` (signed distance outside the limits: negative below the floor, positive above the
ceiling, `"0"` inside), and `breachedBound` (`min`/`max`, **present only on a failing outcome**).

It remains separate from `balance_equation` because that is the *equality* statement across sources
and this is the *range* statement on one balance.

### `stale_holds`, phase 4

The time-based control, which flags held funds past their deadline, is not in `v3.0.0` (RFC 0022:
phase 4, P7). It was removed from the spike on 2026-12-04. Its last version, without CEL, is
[`stale_holds.go`](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/internal/templates/stale_holds.go) with its design in
[`stale-holds.md`](https://github.com/formancehq/reconciliation/blob/f2456dc41401f195666a2729378ee86072e0a01e/docs/technical/stale-holds.md), at `f2456dc4`.

The proposed successor is one generic template, `open_items`, for any per-item account still
holding funds past its deadline, with per-segment limits and business days. Its design, not built,
is in [open-items.md](./open-items.md).

A second design, also not built, checks the amount left on each account alone, with one alert per
rule that lists the accounts: [account-differences.md](./account-differences.md).

---

## Carve-outs (❌ not implemented)

The following templates are part of the spec roadmap but require work that isn't shipped yet:

| Template | Needed work |
|---|---|
| `account_inactivity`            | A postings source, plus the last activity of each account compared with the evaluation clock |
| `posting_rate`                  | A posting count per source |
| `metadata_invariant`            | A check that every account of a source carries a given metadata key |
| `cross_account_ratio`           | Per-account iteration + multi-source comparison |
| `lettering_match` ⏳ *(working name)* | Not an engine change: a cut per ledger at the business cut-off, a flow join on an indexed transaction key read with filtered `ListTransactions`, stock ageing of open holds rewound to the cut, an async job, and object storage for the detail — see [transaction-level-reconciliation.md](./transaction-level-reconciliation.md) and [ADR-005](../prd/adr-005-transaction-level-reconciliation.md). Supplies the alignment key and missing-row semantics whose absence retired per-account fan-out. |

See [PRD §6.2](../prd/README.md#62-v11-fast-follow-catalog) for the V1.1 catalog plan.

---

## Adding a new template

Each template is ~150 LOC + ~80 LOC of tests. The minimal contract:

```go
type MyTemplate struct{}

func (*MyTemplate) Kind() models.TemplateKind { return "my_template" }

func (*MyTemplate) Validate(spec json.RawMessage) error {
    // Parse + check required fields. Return ErrInvalidSpec on failure.
}

func (*MyTemplate) Queries(spec json.RawMessage) ([]SourceSpec, error) {
    // Return the (ledger, query) sources the spec reads, so the service can
    // validate each query against its ledger at rule-create time.
}

func (*MyTemplate) Evaluate(ctx, spec, eng, resolvers, in) ([]Outcome, error) {
    // 1. Scout asset/account universe via resolvers, capped by eng.MaxAccountsScanned().
    // 2. For each fingerprint axis value, compute the verdict with exact typed arithmetic.
    // 3. Return one Outcome per axis value.
}
```

Register it in `templates.DefaultRegistry()` ([internal/templates/template.go](../../internal/templates/template.go)) and add its `TemplateKind` constant in [internal/models/rule.go](../../internal/models/rule.go).

The test pattern is well-established: [harness_test.go](../../internal/templates/harness_test.go) holds the shared fakes and the `mustJSON` helper, and any per-template file — [balance_equation_test.go](../../internal/templates/balance_equation_test.go), say — shows the round-trip shape (validation table tests, exact-arithmetic cases, fingerprint and evidence assertions). [queries_test.go](../../internal/templates/queries_test.go) exercises `Queries()` for every registered template, so a new one is covered there the moment it is registered.
