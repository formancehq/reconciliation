import { test } from "node:test"
import assert from "node:assert/strict"
import { overviewFigures, recentActiveAlerts } from "./overview.ts"
import type { Alert, Rule } from "./types"

const rule = (severity: string, alerts?: Rule["alerts"]) => ({ severity, alerts }) as unknown as Rule
const alert = (id: string, status: string, lastSeenAt: string) => ({ id, status, lastSeenAt }) as unknown as Alert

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

test("recent active alerts: newest first, resolved left out, at most the limit", () => {
  const recent = recentActiveAlerts(
    [
      alert("a", "OPEN", "2026-12-01T00:00:00Z"),
      alert("b", "RESOLVED", "2026-12-05T00:00:00Z"),
      alert("c", "ACKNOWLEDGED", "2026-12-03T00:00:00Z"),
      alert("d", "OPEN", "2026-12-04T00:00:00Z"),
    ],
    2
  )
  assert.deepEqual(recent.map((a) => a.id), ["d", "c"])
})
