import { test } from "node:test"
import assert from "node:assert/strict"
import type { Capture } from "./types.ts"
import { evidenceGap, outcomeGap, selectAlertCaptureEvidence } from "./captureEvidence.ts"

test("balance_equation: off by the absolute residual, with the tolerance", () => {
  assert.equal(
    outcomeGap({ operation: "balance_equation", asset: "USD/2", absoluteResidual: "4500", tolerance: "100" }),
    "Off by 45.00 USD · tolerance 1.00 USD"
  )
  assert.equal(outcomeGap({ operation: "balance_equation", asset: "USD/2" }), undefined)
})

test("source_consensus: sources apart by the spread", () => {
  assert.equal(
    outcomeGap({ operation: "source_consensus", asset: "EUR/2", spread: "250", tolerance: "0" }),
    "Sources apart by 2.50 EUR · tolerance 0.00 EUR"
  )
  assert.equal(outcomeGap({ operation: "source_consensus", asset: "EUR/2" }), undefined)
})

test("balance_bounds: outside by the excursion, else the balance", () => {
  assert.equal(
    outcomeGap({ operation: "balance_bounds", asset: "USD/2", excursion: "-1200" }),
    "Outside the bounds by −12.00 USD"
  )
  assert.equal(
    outcomeGap({ operation: "balance_bounds", asset: "USD/2", excursion: "0", source: { balance: "99900" } }),
    "Balance 999.00 USD, within bounds"
  )
  assert.equal(outcomeGap({ operation: "balance_bounds", asset: "USD/2", excursion: "0" }), undefined)
})

test("coverage_ratio_bounds: short or over coverage, or why the ratio is undefined", () => {
  const base = { operation: "coverage_ratio_bounds", asset: "USD/2" }
  assert.equal(outcomeGap({ ...base, excursion: "-5000" }), "Short of coverage by 50.00 USD")
  assert.equal(outcomeGap({ ...base, excursion: "5000" }), "Over coverage by 50.00 USD")
  assert.equal(outcomeGap({ ...base, excursion: "0" }), "Ratio within bounds")
  assert.equal(outcomeGap(base), "Ratio within bounds")
  assert.equal(outcomeGap({ ...base, undefinedReason: "source_missing" }), "A source reports nothing")
  assert.equal(outcomeGap({ ...base, undefinedReason: "denominator_total_negative" }), "Ratio undefined: negative denominator")
  assert.equal(outcomeGap({ ...base, undefinedReason: "denominator_total_zero" }), "Ratio undefined: no denominator")
})

test("exchange_rate_bounds: below or above the band in bps, or why the rate is undefined", () => {
  const base = { operation: "exchange_rate_bounds" }
  assert.equal(outcomeGap({ ...base, excursionBps: "-68" }), "Below the band by 68 bps")
  assert.equal(outcomeGap({ ...base, excursionBps: "12" }), "Above the band by 12 bps")
  assert.equal(outcomeGap({ ...base, excursionBps: "0" }), "Rate within the band")
  assert.equal(outcomeGap({ ...base, undefinedReason: "base_source_missing" }), "The base source reports nothing")
  assert.equal(outcomeGap({ ...base, undefinedReason: "quote_source_missing" }), "The quote source reports nothing")
  assert.equal(outcomeGap({ ...base, undefinedReason: "base_balance_zero" }), "Rate undefined: no base balance")
})

test("an unknown operation has no gap sentence", () => {
  assert.equal(outcomeGap({ operation: "retired_template", asset: "USD/2", residual: "1" }), undefined)
  assert.equal(outcomeGap({}), undefined)
})

test("evidenceGap reads the first failing outcome, else the first, and skips malformed ones", () => {
  const evidence = [
    { fingerprint: "bad" },
    { fingerprint: "asset:USD/2", passed: true, evidence: { operation: "balance_bounds", asset: "USD/2", excursion: "0", source: { balance: "100" } } },
    { fingerprint: "asset:EUR/2", passed: false, evidence: { operation: "balance_bounds", asset: "EUR/2", excursion: "300" } },
  ]
  assert.equal(evidenceGap(evidence), "Outside the bounds by 3.00 EUR")
  assert.equal(evidenceGap(evidence.slice(0, 2)), "Balance 1.00 USD, within bounds")
  assert.equal(evidenceGap({ operation: "balance_bounds" }), undefined, "a single object is not an outcome list")
  assert.equal(evidenceGap(undefined), undefined)
})

// Evidence fixtures carry only the fields the helpers read.
function capture(over: Omit<Partial<Capture>, "evidence"> & { evidence?: unknown }): Capture {
  return {
    transactionID: 1,
    contractVersion: 2,
    ruleID: "r1",
    periodID: "p1",
    evaluationID: "e1",
    templateKind: "balance_equation",
    verdict: "fail",
    trigger: "scheduled",
    capturedAt: "2026-12-01T00:00:00Z",
    ...over,
  } as unknown as Capture
}

const alert = { ruleID: "r1", periodID: "p1", lastEvaluationID: "e2", fingerprint: "asset:USD/2" }

const templates: { kind: Capture["templateKind"]; evidence: Record<string, unknown> }[] = [
  { kind: "balance_equation", evidence: { operation: "balance_equation", asset: "USD/2", absoluteResidual: "10", tolerance: "0" } },
  { kind: "source_consensus", evidence: { operation: "source_consensus", asset: "USD/2", spread: "10", tolerance: "0" } },
  { kind: "balance_bounds", evidence: { operation: "balance_bounds", asset: "USD/2", excursion: "10" } },
  { kind: "coverage_ratio_bounds", evidence: { operation: "coverage_ratio_bounds", asset: "USD/2", excursion: "10" } },
  { kind: "exchange_rate_bounds", evidence: { operation: "exchange_rate_bounds", excursionBps: "10" } },
]

for (const t of templates) {
  test(`selectAlertCaptureEvidence (${t.kind}) picks the alert's evaluation and fingerprint`, () => {
    const outcomes = [
      { fingerprint: "asset:EUR/2", passed: true, evidence: { operation: t.evidence.operation } },
      { fingerprint: "asset:USD/2", passed: false, evidence: t.evidence },
    ]
    const older = capture({ templateKind: t.kind, evaluationID: "e1", evidence: outcomes })
    const current = capture({ templateKind: t.kind, evaluationID: "e2", evidence: outcomes })
    const otherRule = capture({ templateKind: t.kind, ruleID: "r2", evaluationID: "e2", evidence: outcomes })
    const otherPeriod = capture({ templateKind: t.kind, periodID: "p0", evaluationID: "e2", evidence: outcomes })

    const picked = selectAlertCaptureEvidence([otherRule, otherPeriod, older, current], alert)
    assert.equal(picked.capture, current)
    assert.deepEqual(picked.outcome, { fingerprint: "asset:USD/2", passed: false, evidence: t.evidence })
    assert.ok(outcomeGap(picked.outcome!.evidence), "every V1 template has a gap sentence")
  })
}

test("selectAlertCaptureEvidence keeps a capture without the alert's outcome, never falls back", () => {
  const current = capture({ evaluationID: "e2", evidence: [{ fingerprint: "asset:EUR/2", passed: false, evidence: {} }] })
  const picked = selectAlertCaptureEvidence([current], alert)
  assert.equal(picked.capture, current)
  assert.equal(picked.outcome, undefined)
  assert.deepEqual(selectAlertCaptureEvidence([capture({ evaluationID: "e1" })], alert), {
    capture: undefined,
    outcome: undefined,
  })
})

test("selectAlertCaptureEvidence matches the contract version", () => {
  const v1 = { ...capture({ evaluationID: "e2" }), contractVersion: 1 } as unknown as Capture
  assert.equal(selectAlertCaptureEvidence([v1], alert).capture, undefined)
})
