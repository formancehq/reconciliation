/**
 * The resource seam the panels talk to.
 *
 * There is one contract, one client and one code path; the seam is kept
 * because the panels are written against it.
 */
import { reconClient, type AlertPageOptions, type CaptureListOptions } from "./client.ts"
import { collectReconPages } from "./pagination.ts"
import { alertLives, captureRangeOfLife, type FindCapture } from "./captureEvidence.ts"
import type { AlertEventsView, RuleTimelineFilters } from "./timelineFilters.ts"
import type {
  AcceptAlertRequest,
  AckAlertRequest,
  AlertEvent,
  ResolveAlertRequest,
  RuleActivity,
  Cursor,
  SnoozeAlertRequest,
  UnsnoozeAlertRequest,
} from "./common"
import type { Alert, Capture, Rule } from "./types"

export function resourceKey(resource: { id: string }): string {
  return resource.id
}

export function ruleResourceKey(resource: { ruleID: string }): string {
  return resource.ruleID
}

export async function listAllRules(signal?: AbortSignal): Promise<Rule[]> {
  return signal ? reconClient.listRules(signal) : reconClient.listRules()
}

/**
 * The active alerts (open, acknowledged); complete is false when there were
 * more than the console reads. Resolved alerts come a page at a time, from
 * listAlertsPage.
 */
export async function listActiveAlerts(
  signal?: AbortSignal
): Promise<{ alerts: Alert[]; complete: boolean }> {
  return reconClient.listActiveAlerts(signal)
}

export async function listAlertsPage(opts: AlertPageOptions): Promise<Cursor<Alert>> {
  return reconClient.listAlertsPage(opts)
}

/** The first pages of GET /alerts, as many as pages; next follows them. */
export async function listAlertPages(
  opts: AlertPageOptions & { pages: number }
): Promise<{ alerts: Alert[]; next?: string }> {
  return reconClient.listAlertPages(opts)
}

export async function getRule(
  id: string,
  signal?: AbortSignal
): Promise<Rule> {
  return signal ? reconClient.getRule(id, signal) : reconClient.getRule(id)
}

export async function getAlert(
  id: string,
  signal?: AbortSignal
): Promise<Alert> {
  return signal ? reconClient.getAlert(id, signal) : reconClient.getAlert(id)
}

export async function listCaptures(
  ruleId: string,
  opts?: CaptureListOptions
): Promise<Capture[]> {
  return reconClient.listCaptures(ruleId, opts)
}

/** The lives read back on an alert detail: a flapping alert shows its latest ones. */
const MAX_ALERT_LIVES = 10

/**
 * An alert's captures, newest first: one range per life of the alert (from
 * its opening to its resolution, captureRangeOfLife), instead of every
 * capture of its period, which on a continuous rule is the rule's whole
 * history. A life costs at most two single-capture reads for its bounds.
 */
export async function listAlertCaptures(
  alert: Pick<Alert, "id" | "ruleID" | "periodID" | "status" | "resolution">,
  signal?: AbortSignal
): Promise<Capture[]> {
  const base = { period: alert.periodID, signal }
  const lives = alertLives(await listAllAlertChanges(alert.id, signal), alert)
  if (!lives) return reconClient.listCaptures(alert.ruleID, base)
  const find: FindCapture = async (query) =>
    (await reconClient.listCaptures(alert.ruleID, { ...base, ...query, firstOnly: true }))[0]
  const byEvaluation = new Map<string, Capture>()
  for (const life of lives.slice(-MAX_ALERT_LIVES)) {
    const range = await captureRangeOfLife(life, find)
    for (const capture of await reconClient.listCaptures(alert.ruleID, { ...base, ...range }))
      byEvaluation.set(capture.evaluationID, capture)
  }
  return [...byEvaluation.values()].sort((a, b) => b.transactionID - a.transactionID)
}

/** Every event of an alert on the changes view (occurrences hidden), newest first. */
export async function listAllAlertChanges(
  alertId: string,
  signal?: AbortSignal
): Promise<AlertEvent[]> {
  return collectReconPages((cursor) => reconClient.listAlertEvents(alertId, cursor, signal, "changes"))
}

export function listRuleTimeline(
  ruleId: string,
  cursor?: string,
  signal?: AbortSignal,
  filters?: RuleTimelineFilters,
  pageSize?: number
): Promise<Cursor<RuleActivity>> {
  return reconClient.listRuleTimeline(ruleId, cursor, signal, filters, pageSize)
}

export function listAlertEvents(
  alertId: string,
  cursor?: string,
  signal?: AbortSignal,
  view?: AlertEventsView
): Promise<Cursor<AlertEvent>> {
  return reconClient.listAlertEvents(alertId, cursor, signal, view)
}

export async function evaluateRule(
  ruleId: string) {
  return reconClient.evaluateRule(ruleId)
}

export async function patchRuleEnabled(
  rule: Rule,
  enabled: boolean
): Promise<Rule> {
  return reconClient.patchRule(rule.id, { enabled }, ruleETag(rule))
}

export async function deleteRule(
  ruleId: string): Promise<void> {
  return reconClient.deleteRule(ruleId)
}

export function acknowledgeAlert(
  alertId: string,
  body: AckAlertRequest,
  version?: string,
  idempotencyKey?: string
): Promise<Alert> {
  return reconClient.ackAlert(alertId, body, version, idempotencyKey)
}

export function resolveAlert(
  alertId: string,
  body: ResolveAlertRequest,
  version?: string,
  idempotencyKey?: string
): Promise<Alert> {
  return reconClient.resolveAlert(alertId, body, version, idempotencyKey)
}

export function acceptAlert(
  alertId: string,
  body: AcceptAlertRequest,
  version?: string,
  idempotencyKey?: string
): Promise<Alert> {
  return reconClient.acceptAlert(alertId, body, version, idempotencyKey)
}

export function snoozeAlert(
  alertId: string,
  body: SnoozeAlertRequest,
  version?: string,
  idempotencyKey?: string
): Promise<Alert> {
  return reconClient.snoozeAlert(alertId, body, version, idempotencyKey)
}

export function unsnoozeAlert(
  alertId: string,
  body: UnsnoozeAlertRequest,
  version?: string,
  idempotencyKey?: string
): Promise<Alert> {
  return reconClient.unsnoozeAlert(alertId, body, version, idempotencyKey)
}

/** The tag a rule write sends as If-Match: the rule's version on the control ledger. */
export function ruleETag(rule: { version: string }): string {
  return rule.version
}
