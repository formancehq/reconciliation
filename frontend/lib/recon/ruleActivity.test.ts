import { test } from "node:test"
import assert from "node:assert/strict"
import { activityDurationMs, activityLabel, describeAlertPayload, evaluationActivityDetails } from "./ruleActivity.ts"
import { deferredNote, transitionsNote, verdictResult } from "./common.ts"
import type { EvaluationCompletedActivity } from "./common.ts"

test("an audit row reads the control ledger's flat activity record", () => {
  assert.equal(
    describeAlertPayload({ action: "alert.resolved", actor: "ops@acme", note: "booked", transactionRefs: '["main#42"]' }),
    "by ops@acme · booking refs main#42 · booked"
  )
  assert.equal(describeAlertPayload({ action: "alert.acknowledged", actor: "ops@acme" }), "by ops@acme")
})

test("older nested payloads still read", () => {
  assert.equal(
    describeAlertPayload({ resolution: { by: "ops", note: "n", transactionRefs: ["main#1"] } }),
    "by ops · booking refs main#1 · n"
  )
})

test("the relay's cursor move has a label", () => {
  assert.equal(activityLabel("events.published"), "Alert events published")
})

test("a capture without read times has an unknown duration, not 0 ms", () => {
  assert.equal(activityDurationMs("2026-12-02T16:52:01.907Z", "2026-12-02T16:52:01.927Z"), 20)
  assert.equal(activityDurationMs("2026-12-02T16:52:01.907Z", "2026-12-02T16:52:01.907Z"), undefined)
})

test("an evaluation's badge comes from the contract's verdict", () => {
  assert.equal(verdictResult("pass"), "PASS")
  assert.equal(verdictResult("fail"), "FAIL")
  assert.equal(verdictResult("error"), "ERROR")
  assert.equal(verdictResult(undefined), "ERROR", "an unreadable verdict is no pass")
  const activity = {
    id: "1", category: "evaluation", type: "evaluation.completed", occurredAt: "2026-12-08T10:00:00Z",
    payload: { verdict: "fail", transitionCount: 2 },
  } as unknown as EvaluationCompletedActivity
  assert.equal(evaluationActivityDetails(activity).result, "FAIL")
})

test("the transitions note names only a moved alert", () => {
  assert.equal(transitionsNote(undefined), undefined)
  assert.equal(transitionsNote(0), undefined)
  assert.equal(transitionsNote(1), "1 alert updated")
  assert.equal(transitionsNote(3), "3 alerts updated")
})

test("a run that leaves alerts for the next ones says so", () => {
  assert.equal(deferredNote(undefined), undefined)
  assert.equal(deferredNote(0), undefined)
  assert.equal(deferredNote(1), "1 more alert is left for the next evaluation to update.")
  assert.equal(deferredNote(100), "100 more alerts are left for the next evaluations to update.")
  const activity = {
    id: "1", category: "evaluation", type: "evaluation.completed", occurredAt: "2026-12-22T10:00:00Z",
    payload: { verdict: "pass", transitionCount: 200, changesDeferred: 100 },
  } as unknown as EvaluationCompletedActivity
  assert.equal(evaluationActivityDetails(activity).changesDeferred, 100)
})
