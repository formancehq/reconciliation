import { test } from "node:test"
import assert from "node:assert/strict"
import { formatAccountLimit, formatAmount, periodIDAt } from "./display.ts"

test("formatAmount places the asset precision and groups thousands", () => {
  assert.equal(formatAmount("123456", "USD/2"), "1,234.56 USD")
  assert.equal(formatAmount("5", "USD/2"), "0.05 USD")
  assert.equal(formatAmount("0", "USD/2"), "0.00 USD")
  assert.equal(formatAmount("1000000", "JPY/0"), "1,000,000 JPY")
  assert.equal(formatAmount("150000000", "BTC/8"), "1.50000000 BTC")
  assert.equal(formatAmount(1234n, "EUR/2"), "12.34 EUR")
  assert.equal(formatAmount(42, undefined), "42")
})

test("formatAmount signs negatives with a minus sign and drops leading zeros", () => {
  assert.equal(formatAmount("-4500", "USD/2"), "−45.00 USD")
  assert.equal(formatAmount("-0012", "USD/2"), "−0.12 USD")
  assert.equal(formatAmount("-1234567", "COIN"), "−1,234,567 COIN")
})

test("formatAmount shows the raw value when it is not an integer", () => {
  assert.equal(formatAmount(undefined, "USD/2"), "—")
  assert.equal(formatAmount(null), "—")
  assert.equal(formatAmount("", "USD/2"), "—")
  assert.equal(formatAmount("1.5", "USD/2"), "1.5 USD")
  assert.equal(formatAmount("n/a"), "n/a")
})

test("periodIDAt: the UTC period of a time, weeks as ISO 8601", () => {
  assert.equal(periodIDAt("continuous", "2026-12-08T10:00:00Z"), "continuous")
  assert.equal(periodIDAt("daily", "2026-12-08T00:30:00+01:00"), "2026-12-07")
  assert.equal(periodIDAt("monthly", "2026-12-08T10:00:00Z"), "2026-12")
  assert.equal(periodIDAt("weekly", "2026-12-08T10:00:00Z"), "2026-W50")
  assert.equal(periodIDAt("weekly", "2027-01-03T10:00:00Z"), "2026-W53", "a Sunday belongs to the week before")
  assert.equal(periodIDAt("weekly", "2027-01-04T00:00:00Z"), "2027-W01")
  assert.equal(periodIDAt("daily", "not a date"), undefined)
})

test("formatAccountLimit: bounds in major units, or a share", () => {
  assert.equal(formatAccountLimit({ min: "-500", max: "500" }, "EUR/2"), "−5.00 EUR … 5.00 EUR")
  assert.equal(formatAccountLimit({ max: "500" }, "EUR/2"), "≤ 5.00 EUR")
  assert.equal(formatAccountLimit({ bps: 10, of: "reportedAmount" }, "EUR/2"), "10 bps of reportedAmount")
  assert.equal(formatAccountLimit({ bps: 10, ofVolume: "input" }, "EUR/2"), "10 bps of the total credited")
})
