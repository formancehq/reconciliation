import { test } from "node:test"
import assert from "node:assert/strict"
import { activityActor, activityDurationMs, evaluationActivityDetails, lastRecordedRule, transitionReason } from "./ruleActivity.ts"
import { runningNote, transitionsNote, verdictResult } from "./common.ts"
import type { EvaluationCompletedActivity, RuleActivity } from "./common.ts"

test("a duration under a millisecond is measured; the same instant twice is not", () => {
  assert.equal(activityDurationMs("2026-12-02T16:52:01.907Z", "2026-12-02T16:52:01.927Z"), 20)
  assert.equal(activityDurationMs("2026-12-23T16:54:29.067057Z", "2026-12-23T16:54:29.06751Z"), 0)
  assert.equal(activityDurationMs("2026-12-02T16:52:01.907Z", "2026-12-02T16:52:01.907Z"), undefined)
  assert.equal(activityDurationMs(undefined, "2026-12-02T16:52:01.907Z"), undefined)
})

test("a deleted rule reads from the change before its deletion", () => {
  const change = (kind: string, payload: unknown) => ({ id: kind, category: "rule", kind, payload }) as unknown as RuleActivity
  const snapshot = (name: string) => ({ snapshot: { id: "r", name, templateKind: "balance_equation", templateSpec: {} } })
  const deleted = change("rule.deleted", { actor: { source: "anonymous" } })
  assert.equal(lastRecordedRule([deleted, change("rule.updated", snapshot("second")), change("rule.created", snapshot("first"))])?.name, "second")
  assert.equal(lastRecordedRule([deleted]), undefined)
})

test("a transition says why the evaluation closed the alert", () => {
  assert.equal(transitionReason({ fingerprint: "asset:USD/2", periodID: "continuous", resolution: "not_reported" }), "no longer reported by the rule")
  assert.equal(transitionReason({ fingerprint: "asset:USD/2", periodID: "continuous", resolution: "" }), undefined)
  assert.equal(transitionReason(undefined), undefined)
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

test("a rule says that an evaluation writes, or was interrupted", () => {
  const running = { evaluationID: "e", since: "2026-12-22T10:00:00Z", alertCount: 750, interrupted: false }
  assert.equal(runningNote(undefined), undefined)
  assert.match(runningNote(running)!, /^An evaluation is updating 750 alerts\./)
  assert.match(runningNote({ ...running, alertCount: 1, interrupted: true })!, /^The last evaluation was interrupted while it updated 1 alert:/)
})

test("an activity names who acted, when the token named someone", () => {
  const by = (actor: unknown) => activityActor({ id: "1", category: "rule", kind: "rule.updated", payload: { actor } } as unknown as RuleActivity)
  assert.equal(by({ source: "token", subject: "alice" }), "alice")
  assert.equal(by({ source: "anonymous" }), undefined)
  assert.equal(by(undefined), undefined)
})
