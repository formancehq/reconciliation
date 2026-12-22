import { test } from "node:test"
import assert from "node:assert/strict"
import type { AlertEvent } from "./common.ts"
import { eventNarrative, eventResolution, groupRepeats, isRepeat, stringList } from "./timeline.ts"

let seq = 0
function ev(partial: Partial<AlertEvent>): AlertEvent {
  seq++
  return {
    id: `e${seq}`,
    alertID: "a",
    type: "fail",
    newStatus: "OPEN",
    at: `2026-12-01T10:${String(seq).padStart(2, "0")}:00Z`,
    isReopen: false,
    notify: true,
    ...partial,
  }
}

const occurrence = () => ev({ type: "fail", prevStatus: "OPEN", payload: { action: "alert.occurred" } })

test("an occurrence is a failure on an open alert, not an open or a reopen", () => {
  assert.equal(isRepeat(occurrence()), true)
  assert.equal(isRepeat(ev({ type: "fail" })), false, "the open has no previous status")
  assert.equal(isRepeat(ev({ type: "fail", prevStatus: "RESOLVED", isReopen: true })), false)
  assert.equal(isRepeat(ev({ type: "fail", prevStatus: "RESOLVED", newStatus: "RESOLVED" })), true, "a failure an acceptance covers")
  assert.equal(isRepeat(ev({ type: "ack", prevStatus: "OPEN" })), false)
})

test("consecutive occurrences fold into one item; anything else breaks the run", () => {
  const a = occurrence(), b = occurrence(), snooze = ev({ type: "snooze", prevStatus: "OPEN" })
  const c = occurrence(), d = occurrence(), e = occurrence(), opened = ev({ type: "fail" })
  const items = groupRepeats([a, b, snooze, c, d, e, opened])
  assert.deepEqual(items.map((i) => i.map((x) => x.id)), [[a.id, b.id], [snooze.id], [c.id, d.id, e.id], [opened.id]])
})

test("a single occurrence stays a single item, and an empty list gives none", () => {
  const a = occurrence()
  assert.deepEqual(groupRepeats([a]), [[a]])
  assert.deepEqual(groupRepeats([]), [])
})

test("the narrative reads the control ledger's flat payload", () => {
  const snooze = ev({ type: "snooze", payload: { action: "alert.snoozed", by: "arnaud", note: "waiting on the bank file" } })
  assert.equal(eventNarrative(snooze), "by arnaud · waiting on the bank file")

  const resolve = ev({
    type: "resolve",
    payload: { by: "ops", note: "booked", transactionRefs: '["main#42","psp@ref-7"]' },
  })
  assert.equal(eventNarrative(resolve), "by ops · booking refs main#42, psp@ref-7 · booked")
})

test("the narrative says why the system closed or reopened the alert", () => {
  assert.equal(eventNarrative(ev({ type: "pass", payload: { resolution: "auto" } })), "the rule passed")
  assert.equal(eventNarrative(ev({ type: "pass", payload: { resolution: "not_reported" } })), "no longer reported by the rule")
  assert.equal(eventNarrative(ev({ type: "pass", payload: { resolution: "rule_deleted" } })), "the rule was deleted")
  assert.equal(
    eventNarrative(ev({ type: "fail", prevStatus: "RESOLVED", isReopen: true, payload: { reason: "acceptance_expired" } })),
    "the acceptance expired"
  )
  assert.equal(
    eventNarrative(ev({ type: "fail", prevStatus: "RESOLVED", isReopen: true, payload: { reason: "rule_changed" } })),
    "the rule now checks something else"
  )
  assert.equal(eventNarrative(ev({ type: "fail", payload: { reason: "something_new" } })), undefined, "an unknown reason adds nothing")
})

test("the system actor is not named, and an empty payload has no narrative", () => {
  assert.equal(eventNarrative(ev({ type: "pass", payload: { by: "system", resolution: "auto" } })), "the rule passed")
  assert.equal(eventNarrative(ev({ type: "fail", payload: {} })), undefined)
  assert.equal(eventNarrative(ev({ type: "fail" })), undefined)
})

test("older nested payloads still read", () => {
  const nested = ev({
    type: "resolve",
    payload: { resolution: { kind: "auto", by: "ops", note: "n", transactionRefs: ["main#1"] } },
  })
  assert.equal(eventResolution(nested), "auto")
  assert.equal(eventNarrative(nested), "the rule passed · by ops · booking refs main#1 · n")
})

test("stringList takes a list, a JSON-encoded list or a bare string", () => {
  assert.deepEqual(stringList(["a", 1, "b"]), ["a", "b"])
  assert.deepEqual(stringList('["a","b"]'), ["a", "b"])
  assert.deepEqual(stringList("main#1"), ["main#1"])
  assert.deepEqual(stringList(undefined), [])
})
