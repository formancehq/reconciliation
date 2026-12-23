import { test } from "node:test"
import assert from "node:assert/strict"
import type { AlertEvent } from "./common.ts"
import { eventNarrative, groupRepeats, isRepeat, stringList } from "./timeline.ts"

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
    ...partial,
  }
}

const occurrence = () => ev({ type: "fail", prevStatus: "OPEN", payload: { action: "alert.occurred" } })

test("an occurrence is a failure on an open alert, not an open or a reopen", () => {
  assert.equal(isRepeat(occurrence()), true)
  assert.equal(isRepeat(ev({ type: "fail" })), false, "the open has no previous status")
  assert.equal(isRepeat(ev({ type: "fail", prevStatus: "RESOLVED", isReopen: true })), false)
  assert.equal(isRepeat(ev({ type: "fail", prevStatus: "ACCEPTED", newStatus: "ACCEPTED" })), true, "a failure an acceptance covers")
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

test("the narrative gives the terms of an acceptance and of a snooze", () => {
  const format = { gap: (v: string) => `<${v}>`, time: (v: string) => `<${v}>` }
  const accept = (payload: Record<string, unknown>) =>
    eventNarrative(ev({ type: "accept", payload: { by: "ops", note: "known", ...payload } }), format)
  assert.equal(
    accept({ acceptedAmount: "-50", acceptLimit: "-55", expiresAt: "2026-12-01T11:00:00Z" }),
    "by ops · up to <-55> · until <2026-12-01T11:00:00Z> · known"
  )
  assert.equal(accept({ acceptedAmount: "-50" }), "by ops · exactly <-50> · known", "a periodic acceptance has no date")
  assert.equal(accept({}), "by ops · known", "an acceptance recorded without its terms")
  assert.equal(
    eventNarrative(ev({ type: "snooze", payload: { snoozedUntil: "2026-12-01T10:30:00Z" } }), format),
    "until <2026-12-01T10:30:00Z>"
  )
})

test("the narrative says why the system closed or reopened the alert", () => {
  assert.equal(eventNarrative(ev({ type: "pass", payload: { resolution: "auto" } })), "the rule passed")
  assert.equal(eventNarrative(ev({ type: "pass", payload: { resolution: "not_reported" } })), "no longer reported by the rule")
  assert.equal(eventNarrative(ev({ type: "pass", payload: { resolution: "rule_deleted" } })), "the rule was deleted")
  assert.equal(
    eventNarrative(ev({ type: "fail", prevStatus: "ACCEPTED", isReopen: true, payload: { reason: "acceptance_expired" } })),
    "the acceptance expired"
  )
  assert.equal(
    eventNarrative(ev({ type: "fail", prevStatus: "ACCEPTED", isReopen: true, payload: { reason: "rule_changed" } })),
    "the rule now checks something else"
  )
  assert.equal(eventNarrative(ev({ type: "fail", payload: { reason: "something_new" } })), undefined, "an unknown reason adds nothing")
})

test("an empty payload has no narrative", () => {
  assert.equal(eventNarrative(ev({ type: "fail", payload: {} })), undefined)
  assert.equal(eventNarrative(ev({ type: "fail" })), undefined)
})

test("stringList takes a list, a JSON-encoded list or a bare string", () => {
  assert.deepEqual(stringList(["a", 1, "b"]), ["a", "b"])
  assert.deepEqual(stringList('["a","b"]'), ["a", "b"])
  assert.deepEqual(stringList("main#1"), ["main#1"])
  assert.deepEqual(stringList(undefined), [])
})
