/**
 * The Overview's figures, read from the rules list: each rule carries its live
 * alert counts (RFC 0022 reads them from the rule's gauge account), so the
 * Overview never lists every alert to count them.
 */
import type { Rule } from "./types"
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
}

export function overviewFigures(rules: Rule[]): OverviewFigures {
  if (rules.some((rule) => !rule.alerts)) return {}
  let open = 0
  let acknowledged = 0
  let accepted: number | undefined = 0
  for (const rule of rules) {
    const counts = rule.alerts!
    open += counts.open
    acknowledged += counts.acknowledged
    accepted = accepted === undefined || counts.accepted === undefined ? undefined : accepted + counts.accepted
  }
  return { open, acknowledged, accepted }
}

/**
 * The highest severity among OPEN alerts. An alert keeps the severity its rule
 * had when it opened, so the rules' current severities cannot answer: a rule
 * raised from high to critical still holds high alerts. hasOpen asks the
 * server for one open alert of a severity; the levels are asked from the
 * highest down, and the first one that holds an alert answers.
 */
export async function highestOpenAlertSeverity(
  hasOpen: (severity: Severity) => Promise<boolean>
): Promise<Severity | undefined> {
  for (const severity of SEVERITY_ORDER) {
    if (await hasOpen(severity)) return severity
  }
  return undefined
}

/** The rules that hold active alerts, the first `limit` of them, and how many more. */
export interface RulesWithActiveAlerts {
  rules: Rule[]
  more: number
}

/**
 * The rules that hold open or acknowledged alerts, from the counts on the
 * rules list: no alert is read, and no rule is left out because its alerts
 * sort late. Rules with an open alert come first, then by severity, then the
 * most recently evaluated. Undefined when a rule came without its counts: an
 * unknown count is never read as zero.
 */
export function rulesWithActiveAlerts(rules: Rule[], limit = 6): RulesWithActiveAlerts | undefined {
  if (rules.some((rule) => !rule.alerts)) return undefined
  const active = rules
    .filter((rule) => rule.alerts!.open + rule.alerts!.acknowledged > 0)
    .sort(
      (a, b) =>
        Number(b.alerts!.open > 0) - Number(a.alerts!.open > 0) ||
        SEVERITY_ORDER.indexOf(a.severity) - SEVERITY_ORDER.indexOf(b.severity) ||
        (b.lastEvaluatedAt ?? "").localeCompare(a.lastEvaluatedAt ?? "")
    )
  return { rules: active.slice(0, limit), more: Math.max(0, active.length - limit) }
}
