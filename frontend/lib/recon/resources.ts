/**
 * The resource seam the panels talk to.
 *
 * There is one contract, one client and one code path; the seam is kept
 * because the panels are written against it.
 */
import { reconClient } from "./client.ts"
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

export async function listAllAlerts(signal?: AbortSignal): Promise<Alert[]> {
  return signal ? reconClient.listAlerts(signal) : reconClient.listAlerts()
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
  opts?: { period?: string; signal?: AbortSignal }
): Promise<Capture[]> {
  return reconClient.listCaptures(ruleId, opts)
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

export async function listAlerts(
  signal?: AbortSignal
): Promise<Alert[]> {
  return signal ? reconClient.listAlerts(signal) : reconClient.listAlerts()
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
