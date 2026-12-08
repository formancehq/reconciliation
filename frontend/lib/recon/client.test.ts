import { afterEach, test } from "node:test"
import assert from "node:assert/strict"
import { ACTIVE_ALERT_PAGES, ReconError, reconClient } from "./client.ts"

interface Call {
  url: string
  method: string
  headers: Record<string, string>
  body: unknown
}

const realFetch = globalThis.fetch
let calls: Call[] = []

function stubFetch(status: number, body: unknown) {
  calls = []
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    calls.push({
      url: String(input),
      method: init?.method ?? "GET",
      headers: (init?.headers ?? {}) as Record<string, string>,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    })
    return new Response(body === undefined ? null : JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    })
  }) as typeof fetch
}

afterEach(() => {
  globalThis.fetch = realFetch
})

const alertActions = [
  ["ack", (v?: string) => reconClient.ackAlert("a/1", {}, v)],
  ["resolve", (v?: string) => reconClient.resolveAlert("a/1", {}, v)],
  ["accept", (v?: string) => reconClient.acceptAlert("a/1", { note: "known" }, v)],
  ["snooze", (v?: string) => reconClient.snoozeAlert("a/1", { until: "2030-01-01T00:00:00Z" }, v)],
  ["unsnooze", (v?: string) => reconClient.unsnoozeAlert("a/1", {}, v)],
] as const

for (const [name, call] of alertActions) {
  test(`${name} sends the version as a quoted If-Match`, async () => {
    stubFetch(200, { data: { id: "a/1" } })
    await call("7")
    assert.equal(calls.length, 1)
    assert.equal(calls[0].method, "POST")
    assert.equal(calls[0].url, `/api/recon/alerts/a%2F1/${name}`)
    assert.equal(calls[0].headers["If-Match"], '"7"')
    assert.equal(calls[0].headers["Content-Type"], "application/json")
  })

  test(`${name} sends a fresh Idempotency-Key`, async () => {
    stubFetch(200, { data: { id: "a/1" } })
    await call("7")
    assert.match(calls[0].headers["Idempotency-Key"], /^[0-9a-f-]{36}$/)
  })

  test(`${name} without a version sends no If-Match`, async () => {
    stubFetch(200, { data: { id: "a/1" } })
    await call()
    assert.equal(calls[0].headers["If-Match"], undefined)
  })
}

test("patchRule sends the version as a quoted If-Match", async () => {
  stubFetch(200, { data: { id: "r1" } })
  const rule = await reconClient.patchRule("r1", { name: "renamed" }, "12")
  assert.deepEqual(rule, { id: "r1" })
  assert.equal(calls[0].method, "PATCH")
  assert.equal(calls[0].url, "/api/recon/rules/r1")
  assert.equal(calls[0].headers["If-Match"], '"12"')
  assert.deepEqual(calls[0].body, { name: "renamed" })
})

test("rule writes send an Idempotency-Key, the caller's when given", async () => {
  stubFetch(200, { data: { id: "r1" } })
  await reconClient.createRule({ name: "n" } as never, "create-1")
  await reconClient.patchRule("r1", { name: "renamed" }, "12", "patch-1")
  await reconClient.evaluateRule("r1")
  assert.equal(calls[0].headers["Idempotency-Key"], "create-1")
  assert.equal(calls[1].headers["Idempotency-Key"], "patch-1")
  assert.match(calls[2].headers["Idempotency-Key"], /^[0-9a-f-]{36}$/)
})

test("an alert action sends the caller's Idempotency-Key", async () => {
  stubFetch(200, { data: { id: "a1" } })
  await reconClient.ackAlert("a1", {}, "3", "ack-1")
  assert.equal(calls[0].headers["Idempotency-Key"], "ack-1")
})

test("reads send no Idempotency-Key", async () => {
  stubFetch(200, { data: { id: "a1" } })
  await reconClient.getAlert("a1")
  assert.equal(calls[0].headers["Idempotency-Key"], undefined)
})

async function rejection(promise: Promise<unknown>): Promise<ReconError> {
  try {
    await promise
  } catch (err) {
    assert.ok(err instanceof ReconError)
    return err
  }
  assert.fail("expected a ReconError")
}

test("409 CONFLICT is a conflict, not an invalid transition", async () => {
  stubFetch(409, { errorCode: "CONFLICT", errorMessage: "alert changed" })
  const err = await rejection(reconClient.ackAlert("a1", {}, "3"))
  assert.equal(err.status, 409)
  assert.equal(err.message, "alert changed")
  assert.equal(err.isConflict, true)
  assert.equal(err.isInvalidTransition, false)
})

test("409 INVALID_TRANSITION is an invalid transition, not a conflict", async () => {
  stubFetch(409, { errorCode: "INVALID_TRANSITION", errorMessage: "gap still there" })
  const err = await rejection(reconClient.resolveAlert("a1", {}, "3"))
  assert.equal(err.isInvalidTransition, true)
  assert.equal(err.isConflict, false)
})

test("a 503 reads as try again later, the server's text kept for the logs", async () => {
  stubFetch(503, { errorCode: "SERVICE_UNAVAILABLE", errorMessage: "ledger unavailable: rpc error" })
  const err = await rejection(reconClient.getRule("r1"))
  assert.equal(err.isUnavailable, true)
  assert.equal(err.isUnreachable, false)
  assert.match(err.message, /try again in a moment/)
  assert.equal(err.serverMessage, "ledger unavailable: rpc error")
})

test("a body-less error still throws a ReconError with the status", async () => {
  stubFetch(502, undefined)
  const err = await rejection(reconClient.getRule("r1"))
  assert.equal(err.errorCode, "UNKNOWN")
  assert.equal(err.isUnreachable, true)
})

test("listAlertsPage sends the filters on the first page and the cursor alone after", async () => {
  stubFetch(200, { cursor: { pageSize: 100, hasMore: true, next: "c2", data: [] } })
  await reconClient.listAlertsPage({ status: "RESOLVED", ruleID: "r1", severity: "high" })
  const first = new URL(calls[0].url, "http://x")
  assert.equal(first.searchParams.get("pageSize"), "100")
  assert.deepEqual(JSON.parse(first.searchParams.get("query") ?? ""), {
    $and: [
      { $match: { status: "RESOLVED" } },
      { $match: { ruleID: "r1" } },
      { $match: { severity: "high" } },
    ],
  })

  stubFetch(200, { cursor: { pageSize: 100, hasMore: false, data: [] } })
  await reconClient.listAlertsPage({ status: "RESOLVED", cursor: "c2" })
  const next = new URL(calls[0].url, "http://x")
  assert.deepEqual([...next.searchParams.keys()], ["cursor"])
  assert.equal(next.searchParams.get("cursor"), "c2")
})

test("listAlertsPage with one filter sends a bare $match, with none no query", async () => {
  stubFetch(200, { cursor: { pageSize: 100, hasMore: false, data: [] } })
  await reconClient.listAlertsPage({ status: "RESOLVED" })
  assert.deepEqual(
    JSON.parse(new URL(calls[0].url, "http://x").searchParams.get("query") ?? ""),
    { $match: { status: "RESOLVED" } }
  )
  stubFetch(200, { cursor: { pageSize: 100, hasMore: false, data: [] } })
  await reconClient.listAlertsPage()
  assert.equal(new URL(calls[0].url, "http://x").searchParams.get("query"), null)
})

test("listActiveAlerts reads the active view only, and says when it stops short", async () => {
  let page = 0
  calls = []
  globalThis.fetch = (async (input: string | URL | Request) => {
    calls.push({ url: String(input), method: "GET", headers: {}, body: undefined })
    page++
    return new Response(
      JSON.stringify({ cursor: { pageSize: 100, hasMore: true, next: `c${page}`, data: [{ id: `a${page}` }] } }),
      { status: 200, headers: { "Content-Type": "application/json" } }
    )
  }) as typeof fetch
  const { alerts, complete } = await reconClient.listActiveAlerts()
  assert.equal(complete, false, "more pages than the budget: partial, not an error")
  assert.equal(alerts.length, ACTIVE_ALERT_PAGES)
  assert.equal(new URL(calls[0].url, "http://x").searchParams.get("query"), null, "the default view: open, then acknowledged")
})

test("listAlertPages re-reads the pages already loaded and returns the cursor after them", async () => {
  let page = 0
  calls = []
  globalThis.fetch = (async (input: string | URL | Request) => {
    calls.push({ url: String(input), method: "GET", headers: {}, body: undefined })
    page++
    return new Response(
      JSON.stringify({ cursor: { pageSize: 100, hasMore: true, next: `c${page}`, data: [{ id: `a${page}` }] } }),
      { status: 200, headers: { "Content-Type": "application/json" } }
    )
  }) as typeof fetch
  const { alerts, next } = await reconClient.listAlertPages({ status: "RESOLVED", ruleID: "r1", pages: 3 })
  assert.deepEqual(alerts.map((a) => a.id), ["a1", "a2", "a3"])
  assert.equal(next, "c3", "the next Load more starts after the third page")
  const first = new URL(calls[0].url, "http://x").searchParams
  assert.ok(first.get("query"), "the filters go on the first page")
  const second = new URL(calls[1].url, "http://x").searchParams
  assert.equal(second.get("cursor"), "c1")
  assert.equal(second.get("query"), null, "a later page sends the cursor alone")
})

test("listAlertPages has no cursor once the last page is read", async () => {
  stubFetch(200, { cursor: { pageSize: 100, hasMore: false, data: [{ id: "a1" }] } })
  const { alerts, next } = await reconClient.listAlertPages({ status: "RESOLVED", pages: 2 })
  assert.equal(alerts.length, 1)
  assert.equal(next, undefined)
})
