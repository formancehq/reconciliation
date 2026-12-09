import { test } from "node:test"
import assert from "node:assert/strict"
import { backendLedgerError, missingLedgerName, serverValidationSummary } from "./templates.ts"

const message = 'invalid template spec: data ledger not found: "treasury-eu"'

test("the 400 for a missing data ledger names the ledger", () => {
  assert.equal(missingLedgerName(message), "treasury-eu")
  assert.equal(missingLedgerName('data ledger not found: "a \\"quoted\\" name"'), 'a "quoted" name')
  assert.equal(missingLedgerName("invalid template spec: unindexed metadata key"), undefined)
  assert.equal(missingLedgerName(undefined), undefined)
})

test("the error lands on every source that reads that ledger, and only those", () => {
  assert.equal(backendLedgerError(message, "treasury-eu"), 'Ledger "treasury-eu" does not exist.')
  assert.equal(backendLedgerError(message, "main"), undefined)
  assert.equal(backendLedgerError(message, ""), undefined)
  assert.equal(backendLedgerError(undefined, "treasury-eu"), undefined)
})

test("the form's summary says which ledger is missing, without the server's wrapping", () => {
  assert.equal(
    serverValidationSummary('templates: invalid spec: data ledger not found: "ho-dta"'),
    'Ledger "ho-dta" does not exist.'
  )
  assert.equal(serverValidationSummary("templates: invalid spec: unindexed metadata key"), "templates: invalid spec: unindexed metadata key")
  assert.equal(serverValidationSummary(undefined), undefined)
})
