import { test } from "node:test"
import assert from "node:assert/strict"
import { evidenceEntries, evidenceLabel, isTruncatedEvidence } from "./format.ts"

// The summary alertlife.TruncateEvidence keeps in place of evidence above
// 4 KiB: the top-level scalars, the digest and the size of the full evidence.
const summarised = {
  asset: "USD/2",
  residual: "-4000",
  evidenceBytes: 41230,
  evidenceDigest: "sha256:ab12",
  evidenceTruncated: true,
  operation: "balance_equation",
}

test("a summarised evidence is recognised, a full one is not", () => {
  assert.equal(isTruncatedEvidence(summarised), true)
  assert.equal(isTruncatedEvidence({ asset: "USD/2", residual: "1" }), false)
  assert.equal(isTruncatedEvidence({ evidenceTruncated: "true" }), false, "only the boolean the server writes")
  assert.equal(isTruncatedEvidence(null), false)
})

test("the truncation notice comes first, then the size and digest, then the kept values", () => {
  const entries = evidenceEntries(summarised)
  assert.deepEqual(
    entries.slice(0, 3).map((e) => e.key).sort(),
    ["evidenceBytes", "evidenceDigest", "evidenceTruncated"].sort()
  )
  assert.equal(entries[0].key, "evidenceTruncated")
  assert.equal(entries[0].value, "Yes: too large to keep in full, top-level values shown")
  assert.equal(entries.find((e) => e.key === "evidenceBytes")?.value, "41230 bytes")
  assert.equal(
    entries.find((e) => e.key === "residual")?.value,
    "−40.00 USD (-4000 in minor units)",
    "an amount reads in the asset's unit, with the exact integer kept"
  )
  assert.equal(entries.find((e) => e.key === "operation")?.value, "balance_equation", "other values as they are")
})

test("a ratio template's summary keeps its basis points as they are", () => {
  const entries = evidenceEntries({ ...summarised, operation: "exchange_rate_bounds", tolerance: "50" })
  assert.equal(entries.find((e) => e.key === "tolerance")?.value, "50")
})

test("a full evidence's amounts are left to the typed view", () => {
  const entries = evidenceEntries({ asset: "USD/2", residual: "-4000", operation: "balance_equation" })
  assert.equal(entries.find((e) => e.key === "residual")?.value, "-4000")
})

test("the truncation keys have readable labels", () => {
  assert.equal(evidenceLabel("evidenceTruncated"), "Evidence summarised")
  assert.equal(evidenceLabel("evidenceDigest"), "Full evidence digest")
  assert.equal(evidenceLabel("evidenceBytes"), "Full evidence size")
})

test("a full evidence keeps its order", () => {
  const entries = evidenceEntries({ asset: "USD/2", residual: "1", tolerance: "0" })
  assert.deepEqual(entries.map((e) => e.key), ["asset", "residual", "tolerance"])
})
