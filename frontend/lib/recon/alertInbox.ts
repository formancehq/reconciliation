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
  RESOLVED: string
}

/**
 * The status menu's labels. The active figures are exact: the inbox reads
 * every active alert. Resolved alerts are read a page at a time, so their
 * figure is what was read, with "+" while more remain, and no figure before
 * the first page.
 */
export function statusCountLabels(
  active: Alert[],
  activeComplete: boolean,
  resolved: ResolvedAlerts | null | undefined
): StatusCountLabels {
  const more = (complete: boolean) => (complete ? "" : "+")
  const open = active.filter((a) => a.status === "OPEN").length
  const ack = active.filter((a) => a.status === "ACKNOWLEDGED").length
  const activeMore = more(activeComplete)
  const resolvedLabel = resolved
    ? `Resolved (${resolved.alerts.length}${more(!resolved.next)})`
    : "Resolved"
  const allLabel = resolved
    ? `All statuses (${active.length + resolved.alerts.length}${more(activeComplete && !resolved.next)})`
    : "All statuses"
  return {
    ALL: allLabel,
    ACTIVE: `Active (${active.length}${activeMore})`,
    OPEN: `Open (${open}${activeMore})`,
    ACKNOWLEDGED: `Acknowledged (${ack}${activeMore})`,
    RESOLVED: resolvedLabel,
  }
}

/** Whether a status filter shows resolved alerts, which are read on demand. */
export function showsResolved(filter: string): boolean {
  return filter === "ALL" || filter === "RESOLVED"
}
