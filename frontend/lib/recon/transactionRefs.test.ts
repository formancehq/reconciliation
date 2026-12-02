import { test } from "node:test"
import assert from "node:assert/strict"
import { parseTransactionRefs } from "./transactionRefs.ts"

test("transaction IDs and references are parsed by their notation", () => {
  assert.deepEqual(parseTransactionRefs("main#42, psp@ref-7"), [
    { ledger: "main", transactionID: 42 },
    { ledger: "psp", reference: "ref-7" },
  ])
})

test("a reference keeps everything after the first @", () => {
  assert.deepEqual(parseTransactionRefs("psp@a@b#1"), [{ ledger: "psp", reference: "a@b#1" }])
})

test("empty entries are dropped, unknown notations are sent as typed", () => {
  assert.deepEqual(parseTransactionRefs(""), [])
  assert.deepEqual(parseTransactionRefs(" , ,"), [])
  assert.deepEqual(parseTransactionRefs("txn-1, main#x, #3, main#"), ["txn-1", "main#x", "#3", "main#"])
})
