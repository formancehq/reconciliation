import { test } from "node:test"
import assert from "node:assert/strict"
import { isActive, resolutionChecked, showsResolved, statusCountLabels } from "./alertInbox.ts"
import type { Alert } from "./types"

const alert = (status: Alert["status"]) => ({ status }) as Alert

test("statusCountLabels: exact active figures, no resolved figure before a page is read", () => {
  const labels = statusCountLabels([alert("OPEN"), alert("OPEN"), alert("ACKNOWLEDGED"), alert("ACCEPTED")], true, null)
  assert.deepEqual(labels, {
    ALL: "All statuses",
    ACTIVE: "Active (3)",
    OPEN: "Open (2)",
    ACKNOWLEDGED: "Acknowledged (1)",
    ACCEPTED: "Accepted (1)",
    RESOLVED: "Resolved",
  })
})

test("statusCountLabels: '+' while resolved pages or active alerts remain", () => {
  const resolved = { alerts: [alert("RESOLVED"), alert("RESOLVED")], next: "c2" }
  assert.equal(statusCountLabels([alert("OPEN")], true, resolved).RESOLVED, "Resolved (2+)")
  assert.equal(statusCountLabels([alert("OPEN")], true, resolved).ALL, "All statuses (3+)")
  assert.equal(statusCountLabels([alert("OPEN")], true, { alerts: resolved.alerts }).ALL, "All statuses (3)")
  const partial = statusCountLabels([alert("OPEN")], false, { alerts: [] })
  assert.equal(partial.ACTIVE, "Active (1+)")
  assert.equal(partial.ALL, "All statuses (1+)")
})

test("showsResolved: only the resolved and all filters read resolved alerts", () => {
  assert.equal(showsResolved("RESOLVED"), true)
  assert.equal(showsResolved("ALL"), true)
  assert.equal(showsResolved("ACTIVE"), false)
  assert.equal(showsResolved("OPEN"), false)
})

test("isActive: an accepted alert waits for nobody", () => {
  assert.deepEqual((["OPEN", "ACKNOWLEDGED", "ACCEPTED", "RESOLVED"] as const).filter((s) => isActive(alert(s))), ["OPEN", "ACKNOWLEDGED"])
})

test("resolutionChecked: only a continuous rule that is on runs again", () => {
  assert.equal(resolutionChecked({ periodID: "continuous" }, true), true)
  assert.equal(resolutionChecked({ periodID: "continuous" }, false), false, "turned off")
  assert.equal(resolutionChecked({ periodID: "continuous" }, undefined), false, "deleted")
  assert.equal(resolutionChecked({ periodID: "2026-12" }, true), false, "periodic")
  assert.equal(resolutionChecked({ periodID: "meta" }, true), false, "an alert about the check")
})
