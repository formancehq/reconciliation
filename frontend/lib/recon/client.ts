/**
 * Typed client for the Reconciliation REST API.
 *
 * Talks to the same-origin proxy at `/api/recon/*` (see
 * app/api/recon/[[...path]]/route.ts), which forwards to `RECON_API_URL`. This
 * keeps CORS + upstream config server-side.
 *
 * Envelope handling (per recon-api/RECON-API.md):
 *   - single object   → `{ data: T }`      → returns `T`
 *   - list            → `{ cursor: {...} }` → returns `T[]` (recon sends
 *                        `data: null` for an empty page; normalized to `[]`)
 *   - any non-2xx     → `{ errorCode, errorMessage, details }` → throws ReconError
 */
import { getReconEndpoint } from "./endpoint.ts"
import { collectReconPages, collectReconPagesUpTo } from "./pagination.ts"

import { newIdempotencyKey } from "./idempotency.ts"
import { ruleTimelineQuery, type AlertEventsView, type RuleTimelineFilters } from "./timelineFilters.ts"
import type {
  AcceptAlertRequest,
  AckAlertRequest,
  AlertStatus,
  Cursor,
  ResolveAlertRequest,
  SnoozeAlertRequest,
  UnsnoozeAlertRequest,
} from "./common"
import type {
  AlertEventsResponse,
  AlertResponse,
  AlertsResponse,
  CapturesResponse,
  EvaluationResponse,
  RuleActivitiesResponse,
  RulePatchRequest,
  RulePreviewRequest,
  RulePreviewResponse,
  RuleRequest,
  RuleResponse,
  RulesResponse,
} from "./types"

export interface CaptureListOptions {
  period?: string
  afterTransactionID?: string
  beforeTransactionID?: string
  /** "asc" lists the oldest first; the default is the newest first. */
  order?: "asc" | "desc"
  /** Reads one capture: the first in the order asked. */
  firstOnly?: boolean
  signal?: AbortSignal
}

export interface AlertPageOptions {
  status?: AlertStatus
  ruleID?: string
  severity?: string
  /** A later page: the cursor carries the filters and the page size. */
  cursor?: string
  pageSize?: number
  signal?: AbortSignal
}

/** The alerts on one page of GET /alerts the console asks for. */
export const ALERT_PAGE_SIZE = 100

/** ACTIVE_ALERT_PAGES pages of ALERT_PAGE_SIZE: the active alerts the console reads at most. */
export const ACTIVE_ALERT_PAGES = 100

const BASE = "/api/recon"

/** What a person reads on a 503: the Ledger could not be read, nothing changed. */
export const UNAVAILABLE_MESSAGE =
  "The Ledger cannot be reached right now. Nothing was changed: try again in a moment."

/**
 * A recon API error carrying the server's error envelope + HTTP status.
 *
 * A 503 (the Ledger stayed unavailable through the server's retries) gets
 * UNAVAILABLE_MESSAGE as its message, so every screen shows "try again
 * later"; the server's own text stays in serverMessage for the logs.
 */
export class ReconError extends Error {
  readonly errorCode: string
  readonly details?: string
  readonly status: number
  /** The server's errorMessage, as sent. */
  readonly serverMessage: string

  constructor(
    status: number,
    errorCode: string,
    errorMessage: string,
    details?: string
  ) {
    super(
      status === 503
        ? UNAVAILABLE_MESSAGE
        : errorMessage || `Reconciliation request failed (${status})`
    )
    this.name = "ReconError"
    this.status = status
    this.errorCode = errorCode
    this.details = details
    this.serverMessage = errorMessage
  }

  /**
   * The Ledger could not be read (503). Nothing was written, and the same
   * request, with the same Idempotency-Key, can be sent again.
   */
  get isUnavailable(): boolean {
    return this.status === 503
  }

  /** The entity changed since it was read (If-Match no longer matches). */
  get isConflict(): boolean {
    return this.status === 409 && this.errorCode === "CONFLICT"
  }

  /**
   * The entity's state forbids the action: evaluating a rule that is off, or
   * resolving an alert whose gap is still there.
   */
  get isInvalidTransition(): boolean {
    return this.status === 409 && this.errorCode === "INVALID_TRANSITION"
  }

  /** True when the recon server (or its proxy) could not be reached at all. */
  get isUnreachable(): boolean {
    return this.status === 502 || this.status === 0
  }
}

export type ReconQuery = Record<
  string,
  string | number | boolean | undefined | null
>

function buildPath(path: string, query?: ReconQuery): string {
  if (!query) return `${BASE}${path}`
  const qs = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== null && v !== "") qs.set(k, String(v))
  }
  const s = qs.toString()
  return s ? `${BASE}${path}?${s}` : `${BASE}${path}`
}

export async function reconRequest<T>(
  method: string,
  path: string,
  opts?: {
    body?: unknown
    query?: ReconQuery
    signal?: AbortSignal
    ifMatch?: string
    /** Sent as Idempotency-Key: the server replays a request it already ran. */
    idempotencyKey?: string
  }
): Promise<T> {
  // Per-request headers, incl. the optional recon endpoint override + token
  // (see lib/recon/endpoint.ts; the proxy validates X-Recon-Url via its SSRF guard).
  const headers: Record<string, string> = {}
  if (opts?.body !== undefined) headers["Content-Type"] = "application/json"
  const ep = getReconEndpoint()
  if (ep.url) headers["X-Recon-Url"] = ep.url
  if (ep.token) headers["Authorization"] = `Bearer ${ep.token}`
  if (opts?.ifMatch) headers["If-Match"] = opts.ifMatch
  if (opts?.idempotencyKey) headers["Idempotency-Key"] = opts.idempotencyKey

  let res: Response
  try {
    res = await fetch(buildPath(path, opts?.query), {
      method,
      headers,
      body: opts?.body !== undefined ? JSON.stringify(opts.body) : undefined,
      signal: opts?.signal,
    })
  } catch (err) {
    if (
      opts?.signal?.aborted ||
      (err instanceof Error && err.name === "AbortError")
    )
      throw err
    // Network-level failure (offline, proxy crash): surface as unreachable.
    throw new ReconError(
      0,
      "NETWORK",
      err instanceof Error ? err.message : "Network error"
    )
  }

  if (res.status === 204) return undefined as T

  const text = await res.text()
  const json = text ? safeParse(text) : undefined

  if (!res.ok) {
    const env = (json ?? {}) as Partial<{
      errorCode: string
      errorMessage: string
      details: string
    }>
    throw new ReconError(
      res.status,
      env.errorCode ?? "UNKNOWN",
      env.errorMessage ?? `Request failed (${res.status})`,
      env.details
    )
  }
  return json as T
}

function safeParse(text: string): unknown {
  try {
    return JSON.parse(text)
  } catch {
    return undefined
  }
}

/** Normalize a cursor page (recon sends `data: null` when empty). */
export function cursorItems<T>(cursor: Cursor<T>): T[] {
  return cursor.data ?? []
}

export const reconClient = {
  // --- health -------------------------------------------------------------
  async health(signal?: AbortSignal): Promise<boolean> {
    try {
      await reconRequest<unknown>("GET", "/_healthcheck", { signal })
      return true
    } catch {
      return false
    }
  },

  // --- rules, alerts and captures -----------------------------------------
  async listRules(signal?: AbortSignal) {
    return collectReconPages(async (cursor) => {
      const response = await reconRequest<RulesResponse>(
        "GET",
        "/rules",
        { query: { pageSize: 1000, cursor }, signal }
      )
      return response.cursor
    })
  },
  async getRule(id: string, signal?: AbortSignal) {
    const response = await reconRequest<RuleResponse>(
      "GET",
      `/rules/${encodeURIComponent(id)}`,
      { signal }
    )
    return response.data
  },
  /**
   * Every write sends an Idempotency-Key: the caller's, to retry a request
   * without running it twice (see IdempotencyKeys), or a fresh one.
   */
  async createRule(body: RuleRequest, idempotencyKey = newIdempotencyKey()) {
    const response = await reconRequest<RuleResponse>(
      "POST",
      "/rules",
      { body, idempotencyKey }
    )
    return response.data
  },
  /**
   * Patch a rule. Pass the version the caller last read: the server answers
   * 409 (ReconError.isConflict) when the rule changed since.
   */
  async patchRule(
    id: string,
    body: RulePatchRequest,
    version?: string,
    idempotencyKey = newIdempotencyKey()
  ) {
    const response = await reconRequest<RuleResponse>(
      "PATCH",
      `/rules/${encodeURIComponent(id)}`,
      { body, ifMatch: version ? `"${version}"` : undefined, idempotencyKey }
    )
    return response.data
  },
  async deleteRule(id: string) {
    await reconRequest<void>("DELETE", `/rules/${encodeURIComponent(id)}`)
  },
  /** Dry run of a configuration on the current balances; nothing is saved. */
  async previewRule(body: RulePreviewRequest) {
    const response = await reconRequest<RulePreviewResponse>(
      "POST",
      "/rules/preview",
      { body }
    )
    return response.data
  },
  /** Evaluates the rule now and returns the capture it committed. */
  async evaluateRule(id: string, idempotencyKey = newIdempotencyKey()) {
    const response = await reconRequest<EvaluationResponse>(
      "POST",
      `/rules/${encodeURIComponent(id)}/evaluate`,
      { idempotencyKey }
    )
    return response.data
  },
  /**
   * One page of a rule's timeline, newest first. The filters apply to the
   * first page; the cursor of a later page carries them.
   */
  async listRuleTimeline(
    ruleId: string,
    cursor?: string,
    signal?: AbortSignal,
    filters?: RuleTimelineFilters,
    pageSize = 15
  ) {
    const query = cursor
      ? { cursor }
      : { pageSize, ...(filters ? ruleTimelineQuery(filters) : {}) }
    const response = await reconRequest<RuleActivitiesResponse>(
      "GET",
      `/rules/${encodeURIComponent(ruleId)}/timeline`,
      { query, signal }
    )
    return {
      ...response.cursor,
      data: cursorItems(response.cursor),
    }
  },
  /**
   * One page of an alert's append-only event log, newest-first. Backed by a
   * projection of the control-ledger activity stream; each event carries the
   * `transactionID` of its ledger write. Page with the cursor, which carries
   * the view. `changes` keeps the transitions and hides the occurrences.
   */
  async listAlertEvents(
    alertId: string,
    cursor?: string,
    signal?: AbortSignal,
    view: AlertEventsView = "all"
  ) {
    const query = cursor
      ? { cursor }
      : { pageSize: 50, view: view === "changes" ? view : undefined }
    const response = await reconRequest<AlertEventsResponse>(
      "GET",
      `/alerts/${encodeURIComponent(alertId)}/events`,
      { query, signal }
    )
    return { ...response.cursor, data: cursorItems(response.cursor) }
  },
  // A rule's captures, newest first unless order is "asc". The range bounds
  // them by control-ledger transaction (both exclusive); the cursor carries
  // every filter, so later pages send it alone.
  async listCaptures(ruleId: string, opts?: CaptureListOptions) {
    const first = {
      pageSize: opts?.firstOnly ? 1 : 1000,
      periodID: opts?.period,
      afterTransactionID: opts?.afterTransactionID,
      beforeTransactionID: opts?.beforeTransactionID,
      order: opts?.order === "asc" ? "asc" : undefined,
    }
    const page = async (cursor?: string) => {
      const response = await reconRequest<CapturesResponse>(
        "GET",
        `/rules/${encodeURIComponent(ruleId)}/captures`,
        { query: cursor ? { cursor } : first, signal: opts?.signal }
      )
      return response.cursor
    }
    if (opts?.firstOnly) return (await page()).data ?? []
    return collectReconPages(page)
  },
  /**
   * The active alerts: the default view of GET /alerts, open then
   * acknowledged. At most ACTIVE_ALERT_PAGES pages; complete is false
   * past that. Resolved alerts only accumulate, so the console never reads
   * them whole: see listAlertsPage.
   */
  async listActiveAlerts(signal?: AbortSignal) {
    const { items, complete } = await collectReconPagesUpTo(
      (cursor) => reconClient.listAlertsPage({ cursor, signal }),
      ACTIVE_ALERT_PAGES
    )
    return { alerts: items, complete }
  },
  /**
   * One page of GET /alerts. The filters go on the first page; the cursor
   * carries them, so a later page sends it alone. The server lists each
   * status in address order (rule, period, fingerprint), not by time.
   */
  async listAlertsPage(opts: AlertPageOptions = {}) {
    const match: { $match: Record<string, string> }[] = []
    if (opts.status) match.push({ $match: { status: opts.status } })
    if (opts.ruleID) match.push({ $match: { ruleID: opts.ruleID } })
    if (opts.severity) match.push({ $match: { severity: opts.severity } })
    const query =
      match.length === 0
        ? undefined
        : JSON.stringify(match.length === 1 ? match[0] : { $and: match })
    const response = await reconRequest<AlertsResponse>(
      "GET",
      "/alerts",
      {
        query: opts.cursor
          ? { cursor: opts.cursor }
          : { pageSize: opts.pageSize ?? ALERT_PAGE_SIZE, query },
        signal: opts.signal,
      }
    )
    return response.cursor
  },
  /**
   * The first pages of GET /alerts with these filters, as many as were read
   * before: a refresh keeps the "Load more" pages. next is the cursor of the
   * page after them.
   */
  async listAlertPages(opts: AlertPageOptions & { pages: number }) {
    const { items, complete, next } = await collectReconPagesUpTo(
      (cursor) =>
        reconClient.listAlertsPage(cursor ? { cursor, signal: opts.signal } : opts),
      opts.pages
    )
    return { alerts: items, next: complete ? undefined : next }
  },
  async getAlert(id: string, signal?: AbortSignal) {
    const response = await reconRequest<AlertResponse>(
      "GET",
      `/alerts/${encodeURIComponent(id)}`,
      { signal }
    )
    return response.data
  },
  async ackAlert(
    id: string,
    body: AckAlertRequest,
    version?: string,
    idempotencyKey = newIdempotencyKey()
  ) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/ack`,
      { body, ifMatch: version ? `"${version}"` : undefined, idempotencyKey }
    )
    return response.data
  },
  async resolveAlert(
    id: string,
    body: ResolveAlertRequest,
    version?: string,
    idempotencyKey = newIdempotencyKey()
  ) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/resolve`,
      { body, ifMatch: version ? `"${version}"` : undefined, idempotencyKey }
    )
    return response.data
  },
  async acceptAlert(
    id: string,
    body: AcceptAlertRequest,
    version?: string,
    idempotencyKey = newIdempotencyKey()
  ) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/accept`,
      { body, ifMatch: version ? `"${version}"` : undefined, idempotencyKey }
    )
    return response.data
  },
  async snoozeAlert(
    id: string,
    body: SnoozeAlertRequest,
    version?: string,
    idempotencyKey = newIdempotencyKey()
  ) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/snooze`,
      { body, ifMatch: version ? `"${version}"` : undefined, idempotencyKey }
    )
    return response.data
  },
  async unsnoozeAlert(
    id: string,
    body: UnsnoozeAlertRequest,
    version?: string,
    idempotencyKey = newIdempotencyKey()
  ) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/unsnooze`,
      { body, ifMatch: version ? `"${version}"` : undefined, idempotencyKey }
    )
    return response.data
  },
}
