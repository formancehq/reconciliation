import { test } from "node:test"
import assert from "node:assert/strict"
import { formatAmount } from "./display.ts"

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
