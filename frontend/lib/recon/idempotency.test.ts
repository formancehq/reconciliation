import { test } from "node:test"
import assert from "node:assert/strict"
import { IdempotencyKeys, newIdempotencyKey } from "./idempotency.ts"

test("a new key is a fresh UUID", () => {
  const a = newIdempotencyKey()
  assert.match(a, /^[0-9a-f-]{36}$/)
  assert.notEqual(a, newIdempotencyKey())
})

test("the same request keeps its key, so a retry is replayed", () => {
  const keys = new IdempotencyKeys()
  const first = keys.keyFor(["ack", "a1", { note: "x" }, "3"])
  assert.equal(keys.keyFor(["ack", "a1", { note: "x" }, "3"]), first)
})

test("a changed request gets a new key", () => {
  const keys = new IdempotencyKeys()
  const first = keys.keyFor(["ack", "a1", { note: "x" }, "3"])
  assert.notEqual(keys.keyFor(["ack", "a1", { note: "y" }, "3"]), first)
  assert.notEqual(keys.keyFor(["ack", "a1", { note: "x" }, "4"]), first)
  assert.notEqual(keys.keyFor(["ack", "a2", { note: "x" }, "3"]), first)
})
