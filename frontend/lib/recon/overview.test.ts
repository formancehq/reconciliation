import { test } from "node:test"
import assert from "node:assert/strict"
import { overviewFigures, rulesWithActiveAlerts } from "./overview.ts"
import type { Rule } from "./types"

const rule = (severity: string, alerts?: Rule["alerts"]) => ({ severity, alerts }) as unknown as Rule

test("figures add up the rules' counts", () => {
  const figures = overviewFigures([
    rule("low", { open: 2, acknowledged: 1, accepted: 0 }),
    rule("critical", { open: 0, acknowledged: 3, accepted: 1 }),
    rule("high", { open: 1, acknowledged: 0, accepted: 2 }),
  ])
  assert.deepEqual(figures, { open: 3, acknowledged: 4, accepted: 3, highestOpenSeverity: "high" })
})

test("a rule without its counts makes every figure unknown, never zero", () => {
  assert.deepEqual(overviewFigures([rule("low", { open: 2, acknowledged: 1 }), rule("high")]), {})
})

test("an older server without the accepted count leaves it unknown", () => {
  const figures = overviewFigures([rule("low", { open: 1, acknowledged: 0 })])
  assert.equal(figures.open, 1)
  assert.equal(figures.accepted, undefined)
})

test("no rules: every figure is zero", () => {
  assert.deepEqual(overviewFigures([]), { open: 0, acknowledged: 0, accepted: 0, highestOpenSeverity: undefined })
})

const ranked = (id: string, severity: string, open: number, acknowledged: number, lastEvaluatedAt?: string) =>
  ({ id, severity, lastEvaluatedAt, alerts: { open, acknowledged, accepted: 0 } }) as unknown as Rule

test("rules with active alerts: open first, then severity, then the latest run", () => {
  const got = rulesWithActiveAlerts([
    ranked("quiet", "critical", 0, 0, "2026-12-08T10:00:00Z"),
    ranked("ack-critical", "critical", 0, 2, "2026-12-08T10:00:00Z"),
    ranked("open-low", "low", 1, 0, "2026-12-08T10:00:00Z"),
    ranked("open-high-old", "high", 3, 0, "2026-12-01T10:00:00Z"),
    ranked("open-high-new", "high", 1, 1, "2026-12-08T09:00:00Z"),
    ranked("open-high-never", "high", 1, 0),
  ])
  assert.deepEqual(
    got?.rules.map((r) => r.id),
    ["open-high-new", "open-high-old", "open-high-never", "open-low", "ack-critical"],
    "a rule without alerts is left out"
  )
  assert.equal(got?.more, 0)
})

test("rules with active alerts: a recent rule is not crowded out, the rest are counted", () => {
  const rules = Array.from({ length: 8 }, (_, i) => ranked(`r${i}`, "low", 1, 0, `2026-12-0${i + 1}T00:00:00Z`))
  const got = rulesWithActiveAlerts(rules, 3)
  assert.deepEqual(got?.rules.map((r) => r.id), ["r7", "r6", "r5"])
  assert.equal(got?.more, 5)
})

test("rules with active alerts: unknown when a rule came without its counts", () => {
  assert.equal(rulesWithActiveAlerts([ranked("a", "low", 1, 0), rule("high")]), undefined)
})
