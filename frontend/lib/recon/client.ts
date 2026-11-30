/**
 * Typed client for the Reconciliation ("Ledger Clarity") REST API.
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
import { getReconEndpoint } from "./endpoint"
import { collectReconPages } from "./pagination"
import type {
  AcceptAlertRequest,
  AckAlertRequest,
  AuditEntriesResponse,
  AuditEntry,
  AuditEntryResponse,
  AuditScope,
  Cursor,
  EvaluateRuleRequest,
  ResolveAlertRequest,
  SigningKey,
  SigningKeysResponse,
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

const BASE = "/api/recon"

/** A recon API error carrying the server's error envelope + HTTP status. */
export class ReconError extends Error {
  readonly errorCode: string
  readonly details?: string
  readonly status: number

  constructor(
    status: number,
    errorCode: string,
    errorMessage: string,
    details?: string
  ) {
    super(errorMessage || `Reconciliation request failed (${status})`)
    this.name = "ReconError"
    this.status = status
    this.errorCode = errorCode
    this.details = details
  }

  /** True when the entity changed since the caller read it (If-Match stale). */
  /** The entity changed since it was read (If-Match no longer matches). */
  get isConflict(): boolean {
    return this.status === 409 && this.errorCode !== "INVALID_TRANSITION"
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

  // --- audit --------------------------------------------------------------
  async getSigningKeys(signal?: AbortSignal): Promise<SigningKey[]> {
    const r = await reconRequest<SigningKeysResponse>(
      "GET",
      "/audit/signing-keys",
      { signal }
    )
    return r.data.keys ?? []
  },
  async getAuditEntries(
    limit = 50,
    scope: AuditScope = "actions",
    signal?: AbortSignal
  ): Promise<AuditEntry[]> {
    const r = await reconRequest<AuditEntriesResponse>(
      "GET",
      "/audit/entries",
      { query: { limit, scope }, signal }
    )
    return r.data.entries ?? []
  },
  async getAuditEntry(sequence: number, signal?: AbortSignal): Promise<AuditEntry> {
    const r = await reconRequest<AuditEntryResponse>(
      "GET",
      `/audit/entries/${sequence}`,
      { signal }
    )
    return r.data
  },
  /**
   * Resolve a control-ledger transaction id (an alert event's `transactionId`)
   * to its signed audit entry — bridging a business action to its cryptographic
   * proof. Throws ReconError with status 404 when no entry matches.
   */
  async getAuditEntryByTransaction(
    transactionId: string,
    signal?: AbortSignal
  ): Promise<AuditEntry> {
    const r = await reconRequest<AuditEntryResponse>(
      "GET",
      `/audit/entries/by-transaction/${encodeURIComponent(transactionId)}`,
      { signal }
    )
    return r.data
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
  async createRule(body: RuleRequest) {
    const response = await reconRequest<RuleResponse>(
      "POST",
      "/rules",
      { body }
    )
    return response.data
  },
  /**
   * Patch a rule. Pass the revision the caller last read: the server answers
   * 409 (ReconError.isConflict) when the rule changed since.
   */
  async patchRule(id: string, body: RulePatchRequest, revision?: string) {
    const response = await reconRequest<RuleResponse>(
      "PATCH",
      `/rules/${encodeURIComponent(id)}`,
      { body, ifMatch: revision ? `"${revision}"` : undefined }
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
  async evaluateRule(id: string, body?: EvaluateRuleRequest) {
    const response = await reconRequest<EvaluationResponse>(
      "POST",
      `/rules/${encodeURIComponent(id)}/evaluate`,
      { body: body ?? {} }
    )
    return response.data
  },
  async listRuleTimeline(
    ruleId: string,
    cursor?: string,
    signal?: AbortSignal
  ) {
    const response = await reconRequest<RuleActivitiesResponse>(
      "GET",
      `/rules/${encodeURIComponent(ruleId)}/timeline`,
      { query: { pageSize: 15, cursor }, signal }
    )
    return {
      ...response.cursor,
      data: cursorItems(response.cursor),
    }
  },
  /**
   * One page of an alert's append-only event log, newest-first. Backed by a
   * projection of the control-ledger activity stream; each event carries the
   * `transactionId` of its ledger write. Page with the cursor.
   */
  async listAlertEvents(alertId: string, cursor?: string, signal?: AbortSignal) {
    const response = await reconRequest<AlertEventsResponse>(
      "GET",
      `/alerts/${encodeURIComponent(alertId)}/events`,
      { query: { pageSize: 50, cursor }, signal }
    )
    return { ...response.cursor, data: cursorItems(response.cursor) }
  },
  async listCaptures(
    ruleId: string,
    opts?: { period?: string; signal?: AbortSignal }
  ) {
    return collectReconPages(async (cursor) => {
      const response = await reconRequest<CapturesResponse>(
        "GET",
        `/rules/${encodeURIComponent(ruleId)}/captures`,
        {
          query: { pageSize: 1000, cursor, period: opts?.period },
          signal: opts?.signal,
        }
      )
      return response.cursor
    })
  },
  async listAlerts(signal?: AbortSignal) {
    return collectReconPages(async (cursor) => {
      const response = await reconRequest<AlertsResponse>(
        "GET",
        "/alerts",
        { query: { pageSize: 1000, cursor }, signal }
      )
      return response.cursor
    })
  },
  async getAlert(id: string, signal?: AbortSignal) {
    const response = await reconRequest<AlertResponse>(
      "GET",
      `/alerts/${encodeURIComponent(id)}`,
      { signal }
    )
    return response.data
  },
  async ackAlert(id: string, body: AckAlertRequest, version?: string) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/ack`,
      { body, ifMatch: version ? `"${version}"` : undefined }
    )
    return response.data
  },
  async resolveAlert(id: string, body: ResolveAlertRequest, version?: string) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/resolve`,
      { body, ifMatch: version ? `"${version}"` : undefined }
    )
    return response.data
  },
  async acceptAlert(id: string, body: AcceptAlertRequest, version?: string) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/accept`,
      { body, ifMatch: version ? `"${version}"` : undefined }
    )
    return response.data
  },
  async snoozeAlert(id: string, body: SnoozeAlertRequest, version?: string) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/snooze`,
      { body, ifMatch: version ? `"${version}"` : undefined }
    )
    return response.data
  },
  async unsnoozeAlert(id: string, body: UnsnoozeAlertRequest, version?: string) {
    const response = await reconRequest<AlertResponse>(
      "POST",
      `/alerts/${encodeURIComponent(id)}/unsnooze`,
      { body, ifMatch: version ? `"${version}"` : undefined }
    )
    return response.data
  },
}

export type ReconClient = typeof reconClient
