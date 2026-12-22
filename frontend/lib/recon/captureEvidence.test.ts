import { test } from "node:test"
import assert from "node:assert/strict"
import type { Alert, Capture } from "./types.ts"
import { alertEvidenceGap, alertLives, captureRangeOfLife, type FindCapture, evidenceGap, lastRunAlert, outcomeGap, selectAlertCaptureEvidence } from "./captureEvidence.ts"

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

test("selectAlertCaptureEvidence: a resolved alert's latest evaluation is the passing run that closed it", () => {
  // A resolution keeps the alert's last failing evaluation and evidence; the
  // run that checked it (or resolved it on its own) passed after it.
  const fail = { fingerprint: "asset:USD/2", passed: false, evidence: { operation: "balance_equation" } }
  const pass = { fingerprint: "asset:USD/2", passed: true, evidence: { operation: "balance_equation" } }
  const failed = capture({ evaluationID: "e2", capturedAt: "2026-12-01T10:00:00Z", evidence: [fail] })
  const check = capture({ evaluationID: "e3", trigger: "resolve", verdict: "pass", capturedAt: "2026-12-01T11:00:00Z", evidence: [pass] })
  const later = capture({ evaluationID: "e4", capturedAt: "2026-12-01T12:00:00Z", evidence: [pass] })
  const resolved = { ...alert, status: "RESOLVED" as const }

  const picked = selectAlertCaptureEvidence([later, check, failed], resolved)
  assert.equal(picked.capture, check, "the first passing run after the last failure, not a later one")
  assert.equal(picked.outcome?.passed, true)
  assert.equal(selectAlertCaptureEvidence([later, check, failed], { ...alert, status: "OPEN" }).capture, failed, "an active alert keeps its last evaluation")
  assert.equal(selectAlertCaptureEvidence([failed], resolved).capture, failed, "no passing run loaded: the last evaluation")
})

const ev = (transactionID: number | undefined, newStatus: "OPEN" | "ACKNOWLEDGED" | "RESOLVED", evaluationID?: string) => ({
  transactionID,
  newStatus,
  evaluationID,
})

test("alertLives: one life per opening, closed by the resolution that follows", () => {
  const lives = alertLives(
    [ev(300, "OPEN", "e3"), ev(120, "RESOLVED", "e2"), ev(90, "ACKNOWLEDGED"), ev(57, "OPEN", "e1")],
    { status: "OPEN" }
  )
  assert.deepEqual(lives, [
    { opening: { transactionID: 57n, evaluationID: "e1" }, closing: { transactionID: 120n, evaluationID: "e2" } },
    { opening: { transactionID: 300n, evaluationID: "e3" } },
  ])
})

test("alertLives: an accepted alert's last life keeps the open end", () => {
  const lives = alertLives([ev(120, "RESOLVED"), ev(57, "OPEN", "e1")], {
    status: "RESOLVED",
    resolution: { kind: "accepted_by_business", by: "", at: "" },
  })
  assert.deepEqual(lives, [{ opening: { transactionID: 57n, evaluationID: "e1" } }])
})

test("alertLives: undefined without every transaction ID, or without transitions", () => {
  assert.equal(alertLives([ev(57, "OPEN"), ev(undefined, "RESOLVED")], { status: "RESOLVED" }), undefined)
  assert.equal(alertLives([ev(1.5, "OPEN")], { status: "OPEN" }), undefined)
  assert.equal(alertLives([], { status: "OPEN" }), undefined)
})

const run = (transactionID: number, evaluationID: string) => ({ transactionID, evaluationID }) as Capture
const finder = (before: Capture | undefined, after: Capture | undefined): FindCapture =>
  async (q) => (q.order === "asc" ? after : before)

test("captureRangeOfLife: the runs land after their transitions", async () => {
  const life = { opening: { transactionID: 57n, evaluationID: "e1" }, closing: { transactionID: 120n, evaluationID: "e2" } }
  assert.deepEqual(await captureRangeOfLife(life, finder(run(40, "e0"), run(123, "e2"))), {
    afterTransactionID: "56",
    beforeTransactionID: "124",
  })
})

test("captureRangeOfLife: the runs land before their transitions", async () => {
  const life = { opening: { transactionID: 57n, evaluationID: "e1" }, closing: { transactionID: 120n, evaluationID: "e2" } }
  assert.deepEqual(await captureRangeOfLife(life, finder(run(55, "e1"), run(200, "e9"))), {
    afterTransactionID: "54",
    beforeTransactionID: "121",
  })
})

test("captureRangeOfLife: a resolution without a run ends at the resolution", async () => {
  const life = { opening: { transactionID: 57n, evaluationID: "e1" }, closing: { transactionID: 120n } }
  let asked = 0
  const range = await captureRangeOfLife(life, async (q) => {
    asked++
    return q.order === "asc" ? run(200, "e9") : run(40, "e0")
  })
  assert.deepEqual(range, { afterTransactionID: "56", beforeTransactionID: "121" })
  assert.equal(asked, 1, "no lookup after a resolution that names no evaluation")
})

test("captureRangeOfLife: a living alert keeps the open end", async () => {
  const life = { opening: { transactionID: 1n, evaluationID: "e1" } }
  assert.deepEqual(await captureRangeOfLife(life, finder(undefined, undefined)), {})
})

const runAlert = (ruleID: string, lastEvaluationID: string, lastSeenAt: string, id = lastSeenAt) =>
  ({ id, ruleID, lastEvaluationID, lastSeenAt }) as Alert

test("lastRunAlert: the alert the rule's last evaluation moved, never one of an older run", () => {
  const alerts = [
    runAlert("r1", "e1", "2026-12-08T10:00:00Z"),
    runAlert("r1", "e2", "2026-12-08T11:00:00Z"),
    runAlert("r1", "e2", "2026-12-08T11:00:05Z"),
    runAlert("r2", "e2", "2026-12-08T12:00:00Z"),
  ]
  const rule = { id: "r1", periodType: "continuous" as const }
  assert.equal(lastRunAlert({ ...rule, lastEvaluationID: "e2" }, alerts)?.id, "2026-12-08T11:00:05Z")
  assert.equal(lastRunAlert({ ...rule, lastEvaluationID: "e3" }, alerts), undefined, "a run that left no alert open")
  assert.equal(lastRunAlert(rule, alerts), undefined, "a rule that names no run is never linked by rule alone")
})

test("lastRunAlert: a run that found the same gap again keeps the link to the alert it did not write", () => {
  const alerts = [
    { ...runAlert("r1", "e1", "2026-12-07T10:00:00Z", "yesterday"), periodID: "2026-12-07" },
    { ...runAlert("r1", "e2", "2026-12-08T10:00:00Z", "today"), periodID: "2026-12-08" },
    { ...runAlert("r2", "e2", "2026-12-08T12:00:00Z", "other"), periodID: "2026-12-08" },
  ] as Alert[]
  const rule = {
    id: "r1",
    periodType: "daily" as const,
    lastEvaluationID: "e3",
    lastVerdict: "fail" as const,
    lastEvaluatedAt: "2026-12-08T10:15:00Z",
  }
  assert.equal(lastRunAlert(rule, alerts)?.id, "today")
  assert.equal(lastRunAlert(rule, alerts.slice(0, 1)), undefined, "never an alert of an older period")
  assert.equal(lastRunAlert({ ...rule, lastVerdict: "pass" }, alerts), undefined, "a passing run has no alert")
  assert.equal(
    lastRunAlert({ ...rule, periodType: "continuous" }, [{ ...alerts[1]!, periodID: "continuous" }])?.id,
    "today"
  )
})

test("selectAlertCaptureEvidence: the latest run that found the same gap, not the last one that wrote the alert", () => {
  const fail = { fingerprint: "asset:USD/2", passed: false, evidence: { operation: "balance_equation" } }
  const run = (evaluationID: string, minute: string, evidence: unknown = [fail]) =>
    capture({ evaluationID, capturedAt: `2026-12-01T10:${minute}:00Z`, evidence })
  const before = run("e1", "00")
  const wrote = run("e2", "15")
  const same = run("e3", "30")
  const newest = run("e4", "45")
  const failedToRun = run("e5", "50", { error: "timeout" })
  const picked = selectAlertCaptureEvidence([failedToRun, newest, same, wrote, before], { ...alert, status: "OPEN" })
  assert.equal(picked.capture, newest)
  assert.equal(picked.outcome?.passed, false)
})

test("account_differences: the totals by sign, never netted, and one account's own balance", () => {
  const set = { operation: "account_differences", asset: "EUR/2", accountsRead: 4, accountsAbove: 3, abovePositive: "2501", aboveNegative: "-2500" }
  assert.equal(outcomeGap(set), "3 of 4 accounts outside the limit · 25.01 EUR and −25.00 EUR")
  assert.equal(outcomeGap({ ...set, accountsAbove: 0 }), "Every account within its limit")
  assert.equal(outcomeGap({ ...set, accountsRead: 0, accountsAbove: 0 }), "No account matched")
  const one = { operation: "account_difference", asset: "EUR/2", balance: "-2500", state: "above", reason: "over_limit" }
  assert.equal(outcomeGap(one), "Balance −25.00 EUR, outside its limit")
  assert.equal(outcomeGap({ ...one, state: "zero", balance: "0" }), "Balance 0.00 EUR, within its limit")
  assert.equal(
    outcomeGap({ ...one, reason: "reported_amount_unreadable" }),
    "Balance −25.00 EUR, reported amount unreadable"
  )
})

test("alertEvidenceGap: an alert.cap says what was held back", () => {
  const cap = { plannedTransitions: 250, maxTransitions: 200, plannedBytes: 10, maxBytes: 100 }
  assert.equal(alertEvidenceGap({ cap }), "250 alert changes held back")
})

test("alertEvidenceGap: the gap of the alert's latest evidence", () => {
  assert.equal(
    alertEvidenceGap({ evidence: { operation: "balance_equation", asset: "USD/2", absoluteResidual: "1250", tolerance: "0" } } as unknown as Alert),
    outcomeGap({ operation: "balance_equation", asset: "USD/2", absoluteResidual: "1250", tolerance: "0" })
  )
  assert.equal(alertEvidenceGap({ evidence: undefined } as unknown as Alert), undefined)
  assert.equal(alertEvidenceGap({ evidence: [1] } as unknown as Alert), undefined)
})
