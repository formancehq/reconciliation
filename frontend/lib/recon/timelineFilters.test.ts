import { test } from "node:test"
import assert from "node:assert/strict"
import {
  DEFAULT_RULE_TIMELINE_FILTERS,
  MAX_RANGE_DAYS,
  boundDayRange,
  evaluationShownFromResponse,
  hiddenEvaluationNotice,
  invalidDateRange,
  narrowsTimeline,
  ruleTimelineQuery,
  unlistedTransitions,
} from "./timelineFilters.ts"
import type { EvaluationCompletedActivity, RuleActivity } from "./common"

test("the default view asks for the changes only", () => {
  assert.deepEqual(ruleTimelineQuery(DEFAULT_RULE_TIMELINE_FILTERS), {
    view: "changes",
    category: undefined,
    verdict: undefined,
    periodID: undefined,
    startTime: undefined,
    endTime: undefined,
  })
  assert.equal(ruleTimelineQuery({ view: "all" }).view, undefined, "all is the API default")
  assert.equal(narrowsTimeline(DEFAULT_RULE_TIMELINE_FILTERS), false)
})

test("a day range keeps the last day whole", () => {
  const q = ruleTimelineQuery({ view: "all", startDate: "2026-12-01", endDate: "2026-12-07" })
  assert.equal(q.startTime, new Date(2026, 11, 1).toISOString())
  assert.equal(q.endTime, new Date(2026, 11, 8).toISOString())
  assert.equal(invalidDateRange({ view: "all", startDate: "2026-12-07", endDate: "2026-12-01" }), true)
  assert.equal(invalidDateRange({ view: "all", startDate: "2026-12-07", endDate: "2026-12-07" }), false)
  assert.equal(ruleTimelineQuery({ view: "all", startDate: "12/01/2026" }).startTime, undefined)
})

test("verdict and period filter evaluations, not rule changes", () => {
  const q = ruleTimelineQuery({ view: "all", category: "rule", verdict: "fail", period: "2026-12" })
  assert.equal(q.verdict, undefined)
  assert.equal(q.periodID, undefined)
  const e = ruleTimelineQuery({ view: "changes", verdict: "fail", period: " 2026-12 " })
  assert.equal(e.verdict, "fail")
  assert.equal(e.periodID, "2026-12")
  assert.equal(narrowsTimeline({ view: "changes", verdict: "fail" }), true)
})

test("an evaluation counts the transitions the timeline does not list", () => {
  const evaluation = {
    id: "9:0",
    kind: "evaluation.completed",
    category: "evaluation",
    correlationID: "ev-1",
    payload: { transitionCount: 53 },
  } as unknown as EvaluationCompletedActivity
  const alert = (i: number) =>
    ({ id: `9:${i}`, kind: "alert.opened", category: "alert", correlationID: "ev-1" }) as unknown as RuleActivity
  const listed = Array.from({ length: 50 }, (_, i) => alert(i + 1))
  assert.equal(unlistedTransitions(evaluation, [evaluation, ...listed]), 3)
  assert.equal(unlistedTransitions(evaluation, [evaluation, alert(1)]), 52)
  const none = { ...evaluation, payload: {} } as EvaluationCompletedActivity
  assert.equal(unlistedTransitions(none, [none]), 0)
})

test("an evaluation the filters hide says why", () => {
  assert.equal(hiddenEvaluationNotice(DEFAULT_RULE_TIMELINE_FILTERS, true), undefined)
  assert.equal(
    hiddenEvaluationNotice(DEFAULT_RULE_TIMELINE_FILTERS, false),
    "Routine evaluation: the Changes view hides it."
  )
  assert.equal(
    hiddenEvaluationNotice({ view: "changes", verdict: "fail" }, false),
    "The timeline's filters hide this evaluation."
  )
  assert.equal(
    hiddenEvaluationNotice({ view: "all", startDate: "2026-12-01" }, false),
    "The timeline's filters hide this evaluation."
  )
})

test("a day range stays within a month", () => {
  const today = "2026-12-08"
  // A last day alone gets its first day a month before.
  assert.deepEqual(boundDayRange({ view: "all", endDate: "2026-12-08" }, today), {
    view: "all",
    startDate: "2026-11-08",
    endDate: "2026-12-08",
  })
  // A recent first day alone runs to now.
  assert.deepEqual(boundDayRange({ view: "all", startDate: "2026-11-20" }, today), {
    view: "all",
    startDate: "2026-11-20",
  })
  // An old first day gets a last day a month later.
  assert.deepEqual(boundDayRange({ view: "all", startDate: "2026-06-01" }, today), {
    view: "all",
    startDate: "2026-06-01",
    endDate: "2026-07-01",
  })
  // A range longer than a month is cut.
  assert.equal(
    boundDayRange({ view: "all", startDate: "2026-01-15", endDate: "2026-03-01" }, today).endDate,
    "2026-02-14"
  )
  // A month fits, across the end of February too.
  assert.equal(
    boundDayRange({ view: "all", startDate: "2026-02-01", endDate: "2026-03-03" }, today).endDate,
    "2026-03-03"
  )
})

test("a month of days asks for at most a month of time", () => {
  const q = ruleTimelineQuery({ view: "all", startDate: "2026-10-01", endDate: "2026-10-31" })
  const span = new Date(q.endTime!).getTime() - new Date(q.startTime!).getTime()
  assert.ok(span <= MAX_RANGE_DAYS * 24 * 60 * 60 * 1000, `span ${span}`)
})

test("the evaluate response tells whether the views alone show the run", () => {
  const changes = DEFAULT_RULE_TIMELINE_FILTERS
  assert.equal(changes.view, "changes")
  assert.equal(evaluationShownFromResponse(changes, { notable: true }), true)
  assert.equal(evaluationShownFromResponse(changes, { notable: false }), false)
  assert.equal(evaluationShownFromResponse(changes, {}), undefined, "a response without notable needs a read")
  assert.equal(evaluationShownFromResponse({ ...changes, view: "all" }, { notable: false }), true)
  assert.equal(
    evaluationShownFromResponse({ ...changes, verdict: "fail" }, { notable: true }),
    undefined,
    "other filters need a read of the filtered timeline"
  )
})
