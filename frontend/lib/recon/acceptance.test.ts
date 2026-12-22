import { test } from "node:test"
import assert from "node:assert/strict"
import { absAtLeast, alertGap, assetOfFingerprint, canAccept, ceilingFromMargin, majorToMinor, parseLimit, withSignOf } from "./acceptance.ts"

test("majorToMinor scales to the asset precision", () => {
  assert.equal(majorToMinor("100", "JPY/0"), "100")
  assert.equal(majorToMinor("100", "USD/2"), "10000")
  assert.equal(majorToMinor("100.5", "USD/2"), "10050")
  assert.equal(majorToMinor("100.50", "USD/2"), "10050")
  assert.equal(majorToMinor("0.00000001", "BTC/8"), "1")
  assert.equal(majorToMinor("1.5", "BTC/8"), "150000000")
  assert.equal(majorToMinor("7", undefined), "7", "no precision suffix reads as 0")
})

test("majorToMinor refuses more decimals than the asset has", () => {
  assert.equal(majorToMinor("1.5", "JPY/0"), undefined)
  assert.equal(majorToMinor("1.005", "USD/2"), undefined)
  assert.equal(majorToMinor("0.000000001", "BTC/8"), undefined)
})

test("majorToMinor strips commas and leading zeros, refuses the malformed", () => {
  assert.equal(majorToMinor("1,234.56", "USD/2"), "123456")
  assert.equal(majorToMinor(" 1,000 ", "JPY/0"), "1000")
  assert.equal(majorToMinor("007", "JPY/0"), "7")
  assert.equal(majorToMinor("0.05", "USD/2"), "5")
  assert.equal(majorToMinor("0", "USD/2"), "0")
  for (const bad of ["", "-1", "1.", ".5", "1e3", "abc", "1.2.3"]) {
    assert.equal(majorToMinor(bad, "USD/2"), undefined, bad)
  }
})

// Mirrors the ceilings of TestAcceptCeiling in
// internal/controlstate/alertlife/alertlife_test.go.
const ceilingCases: { name: string; gap: string; marginBps: number; ceiling: string }[] = [
  { name: "margin: 10 % on -50 gives -55", gap: "-50", marginBps: 1000, ceiling: "-55" },
  { name: "margin: rounded towards the gap", gap: "-5005", marginBps: 1000, ceiling: "-5505" },
  { name: "margin on a positive gap", gap: "200", marginBps: 2500, ceiling: "250" },
]

for (const tc of ceilingCases) {
  test(`ceilingFromMargin: ${tc.name}`, () => {
    assert.equal(ceilingFromMargin(tc.gap, tc.marginBps), tc.ceiling)
  })
}

test("ceilingFromMargin rounds towards the amount accepted on both sides", () => {
  assert.equal(ceilingFromMargin("5005", 1000), "5505")
  assert.equal(ceilingFromMargin("-1", 1), "-1")
  assert.equal(ceilingFromMargin("0", 1000), "0")
  assert.equal(ceilingFromMargin("-50", 0), "-50")
})

// The kept/reopened rows of the same Go table where the next gap is on the
// gap's side: kept while |next| <= |ceiling|.
const keptCases: { ceiling: string; next: string; kept: boolean }[] = [
  { ceiling: "-100", next: "-80", kept: true },
  { ceiling: "-100", next: "-120", kept: false },
  { ceiling: "-55", next: "-55", kept: true },
  { ceiling: "-55", next: "-56", kept: false },
  { ceiling: "-5505", next: "-5506", kept: false },
  { ceiling: "250", next: "250", kept: true },
]

for (const tc of keptCases) {
  test(`absAtLeast(${tc.ceiling}, ${tc.next}) = ${tc.kept}`, () => {
    assert.equal(absAtLeast(tc.ceiling, tc.next), tc.kept)
  })
}

test("withSignOf gives the magnitude the gap's sign", () => {
  assert.equal(withSignOf("100", "-50"), "-100")
  assert.equal(withSignOf("100", "50"), "100")
  assert.equal(withSignOf("0", "-50"), "0", "never a negative zero")
})

test("parseLimit reads minor units through the asset, bps as integers", () => {
  assert.equal(parseLimit("1.50", "minor", "USD/2"), "150")
  assert.equal(parseLimit("1.505", "minor", "USD/2"), undefined)
  assert.equal(parseLimit("68", "bps", undefined), "68")
  assert.equal(parseLimit(" 007 ", "bps", "EUR/2"), "7", "bps ignore the asset precision")
  assert.equal(parseLimit("0", "bps", undefined), "0")
  assert.equal(parseLimit("6.8", "bps", undefined), undefined)
  assert.equal(parseLimit("-5", "bps", undefined), undefined)
  assert.equal(parseLimit("1,000", "bps", undefined), undefined, "no grouping in bps")
})

test("alertGap and canAccept: one account's alert accepts its balance, the alert of a whole set refuses", () => {
  const account = { operation: "account_difference", balance: "-2500" }
  assert.equal(alertGap(account), "-2500")
  assert.equal(canAccept({ evidence: account }), true)
  assert.equal(canAccept({ evidence: { operation: "account_differences" } }), false)
  assert.equal(canAccept({ evidence: { operation: "balance_equation" } }), true)
  assert.equal(canAccept({}), true, "an alert about the check carries no evidence")
  assert.equal(alertGap({ operation: "balance_bounds", balance: "7" }), undefined, "a balance is a gap for one account only")
  assert.equal(assetOfFingerprint("ledger:main|asset:EUR/2|account:bank:eur"), "EUR/2")
})
