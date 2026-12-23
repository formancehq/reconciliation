import type { Alert } from "./types"

/**
 * The resolved alerts the inbox has read so far: one page of GET /alerts at a
 * time, filtered on the server by status, rule and severity. next is the
 * cursor of the following page, when there is one.
 */
export interface ResolvedAlerts {
  alerts: Alert[]
  next?: string
}

export interface StatusCountLabels {
  ALL: string
  ACTIVE: string
  OPEN: string
  ACKNOWLEDGED: string
  ACCEPTED: string
  RESOLVED: string
}

/**
 * The status menu's labels. The figures of the live alerts (active, and
 * accepted while the acceptance holds) are exact: the inbox reads them all.
 * Resolved alerts are read a page at a time, so their figure is what was read,
 * with "+" while more remain, and no figure before the first page.
 */
export function statusCountLabels(
  live: Alert[],
  liveComplete: boolean,
  resolved: ResolvedAlerts | null | undefined
): StatusCountLabels {
  const more = (complete: boolean) => (complete ? "" : "+")
  const count = (status: Alert["status"]) => live.filter((a) => a.status === status).length
  const liveMore = more(liveComplete)
  const resolvedLabel = resolved
    ? `Resolved (${resolved.alerts.length}${more(!resolved.next)})`
    : "Resolved"
  const allLabel = resolved
    ? `All statuses (${live.length + resolved.alerts.length}${more(liveComplete && !resolved.next)})`
    : "All statuses"
  return {
    ALL: allLabel,
    ACTIVE: `Active (${live.filter(isActive).length}${liveMore})`,
    OPEN: `Open (${count("OPEN")}${liveMore})`,
    ACKNOWLEDGED: `Acknowledged (${count("ACKNOWLEDGED")}${liveMore})`,
    ACCEPTED: `Accepted (${count("ACCEPTED")}${liveMore})`,
    RESOLVED: resolvedLabel,
  }
}

/** Whether a person still has to act on the alert. */
export const isActive = (alert: Pick<Alert, "status">) =>
  alert.status === "OPEN" || alert.status === "ACKNOWLEDGED"

/** Whether a status filter shows resolved alerts, which are read on demand. */
export function showsResolved(filter: string): boolean {
  return filter === "ALL" || filter === "RESOLVED"
}

/**
 * Whether a run checks the resolution of the alert: its rule is continuous and
 * on. Without one, the server asks for a note or a transaction reference.
 */
export function resolutionChecked(alert: Pick<Alert, "periodID">, ruleOn: boolean | undefined): boolean {
  return alert.periodID === "continuous" && ruleOn === true
}
