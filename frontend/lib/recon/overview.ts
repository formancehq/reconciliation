/**
 * The Overview's figures, read from the rules list: each rule carries its live
 * alert counts (RFC 0022 reads them from the rule's gauge account), so the
 * Overview never lists every alert to count them.
 */
import type { Alert, Rule } from "./types"
import type { Severity } from "./common"
import { SEVERITY_ORDER } from "./format.ts"

export interface OverviewFigures {
  /**
   * Alerts OPEN and ACKNOWLEDGED, and accepted, across every rule. Undefined
   * when a rule came without its counts: a figure that cannot be read is
   * unknown, never zero.
   */
  open?: number
  acknowledged?: number
  accepted?: number
  /** The highest severity among rules with an open alert; an alert takes its rule's severity. */
  highestOpenSeverity?: Severity
}

export function overviewFigures(rules: Rule[]): OverviewFigures {
  if (rules.some((rule) => !rule.alerts)) return {}
  let open = 0
  let acknowledged = 0
  let accepted: number | undefined = 0
  let highest: Severity | undefined
  for (const rule of rules) {
    const counts = rule.alerts!
    open += counts.open
    acknowledged += counts.acknowledged
    accepted = accepted === undefined || counts.accepted === undefined ? undefined : accepted + counts.accepted
    if (
      counts.open > 0 &&
      (!highest || SEVERITY_ORDER.indexOf(rule.severity) < SEVERITY_ORDER.indexOf(highest))
    )
      highest = rule.severity
  }
  return { open, acknowledged, accepted, highestOpenSeverity: highest }
}

/** The most recently seen active alerts, newest first. */
export function recentActiveAlerts(alerts: Alert[], limit = 6): Alert[] {
  return alerts
    .filter((alert) => alert.status !== "RESOLVED")
    .sort((a, b) => new Date(b.lastSeenAt).getTime() - new Date(a.lastSeenAt).getTime())
    .slice(0, limit)
}
