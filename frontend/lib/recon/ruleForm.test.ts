import { test } from "node:test"
import assert from "node:assert/strict"
import type { FormRule } from "./types.ts"
import {
  createRuleFormDraft,
  minorToMajor,
  serializeRuleForm,
  serializeTolerances,
  setAllAssets,
  setDeclaredToleranceAmount,
  validateRuleForm,
  type RuleFormDraft,
} from "./ruleForm.ts"
import { formatTolerances } from "./display.ts"

function draftFor(kind: "balance_equation" | "source_consensus"): RuleFormDraft {
  const draft = createRuleFormDraft({ kind, activeLedger: "main" })
  return {
    ...draft,
    name: "rule",
    sources: draft.sources.map((source, index) => ({
      ...source,
      query: { $match: { address: `s${index}:*` } },
    })),
  }
}

function specOf(draft: RuleFormDraft): Record<string, unknown> {
  return serializeRuleForm(draft).templateSpec as unknown as Record<string, unknown>
}

test("a named-asset tolerance is typed in major units and sent in minor units", () => {
  for (const kind of ["balance_equation", "source_consensus"] as const) {
    const draft = setDeclaredToleranceAmount(draftFor(kind), "0.05")
    assert.deepEqual(specOf(draft).tolerances, { "USD/2": "5" })
    assert.equal("tolerance" in specOf(draft), false, "the scalar is gone")
    assert.deepEqual(validateRuleForm(draft), [])
  }
})

test("the conversion is exact string arithmetic at any precision", () => {
  const withAsset = (asset: string, amount: string) => {
    const draft = draftFor("balance_equation")
    return setDeclaredToleranceAmount(
      { ...draft, sources: draft.sources.map((s) => ({ ...s, asset })) },
      amount
    )
  }
  assert.deepEqual(serializeTolerances(withAsset("USD/2", "1,000.5")), { "USD/2": "100050" })
  assert.deepEqual(serializeTolerances(withAsset("JPY", "100")), { JPY: "100" })
  assert.deepEqual(serializeTolerances(withAsset("BTC/18", "0.000000000000000001")), { "BTC/18": "1" })
  assert.deepEqual(serializeTolerances(withAsset("ETH/18", "123456789012345678.9")), {
    "ETH/18": "123456789012345678900000000000000000",
  })
  assert.deepEqual(serializeTolerances(withAsset("USD/2", "0")), { "USD/2": "0" })
  assert.deepEqual(serializeTolerances(withAsset("USD/2", "0.00")), { "USD/2": "0" })
})

test("an empty tolerance is no entry: the asset is checked exactly", () => {
  const draft = draftFor("balance_equation")
  assert.equal(serializeTolerances(draft), undefined)
  assert.equal("tolerances" in specOf(draft), false)
  assert.equal("tolerances" in specOf(setDeclaredToleranceAmount(draft, "  ")), false)
})

test("a malformed amount is refused and never sent as zero", () => {
  for (const [asset, amount] of [
    ["USD/2", "0.001"],
    ["USD/2", "-1"],
    ["USD/2", "1e3"],
    ["JPY", "1.5"],
  ] as const) {
    const base = draftFor("source_consensus")
    const draft = setDeclaredToleranceAmount(
      { ...base, sources: base.sources.map((s) => ({ ...s, asset })) },
      amount
    )
    const issues = validateRuleForm(draft)
    assert.equal(issues.length, 1, `${asset} ${amount}`)
    assert.equal(issues[0]?.path, `tolerances[${JSON.stringify(asset)}]`)
    assert.notEqual(serializeTolerances(draft)?.[asset], "0")
    assert.equal(serializeTolerances(draft)?.[asset], amount)
  }
})

test("under every asset each row is its own asset, in its own precision", () => {
  const draft = {
    ...setAllAssets(draftFor("balance_equation"), true),
    tolerances: [
      { asset: "USD/2", amount: "0.05" },
      { asset: "JPY", amount: "10" },
      { asset: "BTC/8", amount: "" }, // no entry: exact
    ],
  }
  assert.deepEqual(validateRuleForm(draft), [])
  assert.deepEqual(specOf(draft).tolerances, { "USD/2": "5", JPY: "10" })
})

test("an address that ends with a colon is refused: no account has one", () => {
  const draft = draftFor("balance_equation")
  draft.sources[0].query = { $match: { address: "treasury:" } }
  assert.deepEqual(
    validateRuleForm(draft).map((issue) => [issue.path, issue.message]),
    [["sources[0].query", 'No account ends with ":". Write "treasury:*" for the accounts under it.']]
  )
})

test("under every asset, a wildcard, invalid or duplicate key is refused", () => {
  const base = setAllAssets(draftFor("source_consensus"), true)
  const paths = (tolerances: { asset: string; amount: string }[]) =>
    validateRuleForm({ ...base, tolerances }).map((issue) => issue.path)
  assert.deepEqual(paths([{ asset: "*", amount: "1" }]), ['tolerances["*"]'])
  assert.deepEqual(paths([{ asset: "usd/2", amount: "1" }]), ['tolerances["usd/2"]'])
  assert.deepEqual(paths([{ asset: "USD/0", amount: "1" }]), ['tolerances["USD/0"]'])
  assert.deepEqual(
    paths([
      { asset: "USD/2", amount: "1" },
      { asset: "USD/2", amount: "2" },
    ]),
    ['tolerances["USD/2"]']
  )
  assert.deepEqual(paths([{ asset: "", amount: "1" }]), ["tolerances"])
})

test("a named-asset rule sends only its declared asset, and toggling keeps the rows", () => {
  const draft = {
    ...draftFor("balance_equation"),
    tolerances: [
      { asset: "USD/2", amount: "1.00" },
      { asset: "JPY", amount: "10" },
    ],
  }
  assert.deepEqual(specOf(draft).tolerances, { "USD/2": "100" })
  const everyAsset = setAllAssets(draft, true)
  assert.deepEqual(specOf(everyAsset).tolerances, { "USD/2": "100", JPY: "10" })
  assert.deepEqual(specOf(setAllAssets(everyAsset, false)).tolerances, { "USD/2": "100" })
})

test("a saved rule's tolerances load back in major units and round-trip", () => {
  const rule = {
    id: "r",
    name: "rule",
    templateKind: "balance_equation",
    templateSpec: {
      sources: draftFor("balance_equation").sources.map((s) => ({ ...s, asset: "*" })),
      terms: [
        { source: "source1", coefficient: 1 },
        { source: "source2", coefficient: 1 },
        { source: "source3", coefficient: -1 },
      ],
      tolerances: { "USD/2": "5", JPY: "10", "BTC/8": "1" },
    },
    severity: "medium",
    periodType: "continuous",
    enabled: true,
  } as unknown as FormRule
  const draft = createRuleFormDraft({ rule })
  assert.deepEqual(draft.tolerances, [
    { asset: "BTC/8", amount: "0.00000001" },
    { asset: "JPY", amount: "10" },
    { asset: "USD/2", amount: "0.05" },
  ])
  assert.deepEqual(specOf(draft).tolerances, { "USD/2": "5", JPY: "10", "BTC/8": "1" })
})

test("minorToMajor is the exact inverse at the asset precision", () => {
  assert.equal(minorToMajor("5", "USD/2"), "0.05")
  assert.equal(minorToMajor("0", "USD/2"), "0.00")
  assert.equal(minorToMajor("123456", "USD/2"), "1234.56")
  assert.equal(minorToMajor("10", "JPY"), "10")
  assert.equal(minorToMajor("1", "BTC/18"), "0.000000000000000001")
})

test("formatTolerances shows each tolerance in its asset's major units", () => {
  assert.equal(formatTolerances(undefined), "exact")
  assert.equal(formatTolerances({}), "exact")
  assert.equal(formatTolerances({ "USD/2": "5" }), "tolerance 0.05 USD")
  assert.equal(
    formatTolerances({ JPY: "10", "USD/2": "150" }, true),
    "tolerance 10 JPY, 1.50 USD · other assets exact"
  )
})
