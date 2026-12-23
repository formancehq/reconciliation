import type { Alert, Capture, Rule } from "./types"
import { formatAmount, periodIDAt } from "./display.ts"

export interface CaptureEvidenceOutcome {
  fingerprint: string
  passed: boolean
  evidence: Record<string, unknown>
}

export interface AlertCaptureEvidenceSelection {
  capture: Capture | undefined
  outcome: CaptureEvidenceOutcome | undefined
  /** The alert's runs before that one, newest first. */
  older: Capture[]
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}

/**
 * Parse the fingerprint-scoped outcomes retained on a capture. Invalid entries
 * are ignored so a malformed payload cannot be mistaken for alert evidence.
 *
 * A capture on many assets keeps the result and the gap of each outcome in
 * place of its balances: the evidence is then those two facts.
 */
export function captureEvidenceOutcomes(
  evidence: unknown
): CaptureEvidenceOutcome[] {
  if (isRecord(evidence) && Array.isArray(evidence.outcomes)) {
    return captureEvidenceOutcomes(
      evidence.outcomes.map((entry) =>
        isRecord(entry)
          ? { ...entry, evidence: { evidenceTruncated: true, ...keptGap(entry.fingerprint, entry.amount) } }
          : entry
      )
    )
  }
  if (!Array.isArray(evidence)) return []

  return evidence.flatMap((entry) => {
    if (
      !isRecord(entry) ||
      typeof entry.fingerprint !== "string" ||
      typeof entry.passed !== "boolean" ||
      !isRecord(entry.evidence)
    ) {
      return []
    }

    return [
      {
        fingerprint: entry.fingerprint,
        passed: entry.passed,
        evidence: entry.evidence,
      },
    ]
  })
}

/** The asset is the one the fingerprint names, such as `asset:USD/2`. */
function keptGap(fingerprint: unknown, amount: unknown): Record<string, string> {
  if (typeof amount !== "string") return {}
  const asset = typeof fingerprint === "string" ? /^asset:(.+)$/.exec(fingerprint)?.[1] : undefined
  return { ...(asset ? { asset } : {}), gap: amount }
}

export function findCaptureEvidenceOutcome(
  capture: Capture,
  fingerprint: string
): CaptureEvidenceOutcome | undefined {
  return captureEvidenceOutcomes(capture.evidence).find(
    (outcome) => outcome.fingerprint === fingerprint
  )
}

/**
 * The run an alert's detail shows, among the captures read, newest first, its
 * outcome for the alert, and the runs before it. The capture can exist without
 * an outcome; callers must treat that as a neutral empty state rather than
 * falling back to the alert's older failure evidence.
 *
 * A run that finds the same gap again writes nothing on the alert, so an active
 * or accepted alert shows the newest run that failed for its fingerprint. A
 * failure after a resolution reopens the alert, so a resolved one shows the
 * first run that passed after the newest failure: the resolution check, or the
 * run that resolved it on its own. The runs after it are not about the alert.
 * Without an outcome to go by, the run that wrote the alert last.
 */
export function selectAlertCaptureEvidence(
  captures: Capture[],
  alert: Pick<
    Alert,
    "ruleID" | "periodID" | "lastEvaluationID" | "fingerprint"
  > &
    Partial<Pick<Alert, "status">>
): AlertCaptureEvidenceSelection {
  const runs = captures.filter((run) => run.ruleID === alert.ruleID && run.periodID === alert.periodID)
  const outcomeOf = (run: Capture) => findCaptureEvidenceOutcome(run, alert.fingerprint)
  const failed = runs.findIndex((run) => outcomeOf(run)?.passed === false)
  const passed =
    alert.status === "RESOLVED"
      ? runs.slice(0, Math.max(failed, 0)).findLastIndex((run) => outcomeOf(run)?.passed === true)
      : -1
  const shown = passed >= 0 ? passed : failed
  const capture = runs[shown] ?? runs.find((run) => run.evaluationID === alert.lastEvaluationID)
  return {
    capture,
    outcome: capture && outcomeOf(capture),
    older: shown < 0 ? [] : runs.slice(shown + 1).filter(outcomeOf),
  }
}

function text(value: unknown): string | undefined {
  return typeof value === "string" || typeof value === "number" ? String(value) : undefined
}

/** A gap in basis points, unsigned: "68 bps". */
export function formatBps(value: string): string {
  return `${value.replace(/^-/, "")} bps`
}

/**
 * One business sentence for an outcome: how far the checked value is from
 * what the rule allows, in major units. Undefined when the evidence does not
 * carry the figures.
 */
export function outcomeGap(evidence: Record<string, unknown>): string | undefined {
  const asset = text(evidence.asset)
  const kept = evidence.evidenceTruncated === true ? text(evidence.gap) : undefined
  if (kept !== undefined) return `Gap ${formatAmount(kept, asset)}`
  switch (evidence.operation) {
    case "balance_equation": {
      const off = text(evidence.absoluteResidual)
      if (off === undefined) return undefined
      return `Off by ${formatAmount(off, asset)} · tolerance ${formatAmount(text(evidence.tolerance), asset)}`
    }
    case "source_consensus": {
      const spread = text(evidence.spread)
      if (spread === undefined) return undefined
      return `Sources apart by ${formatAmount(spread, asset)} · tolerance ${formatAmount(text(evidence.tolerance), asset)}`
    }
    case "balance_bounds": {
      const excursion = text(evidence.excursion)
      const source = isRecord(evidence.source) ? evidence.source : undefined
      const balance = text(source?.balance)
      if (excursion && excursion !== "0") return `Outside the bounds by ${formatAmount(excursion, asset)}`
      return balance !== undefined ? `Balance ${formatAmount(balance, asset)}, within bounds` : undefined
    }
    case "coverage_ratio_bounds": {
      const why = text(evidence.undefinedReason)
      if (why === "source_missing") return "A source reports nothing"
      if (why === "denominator_total_negative") return "Ratio undefined: negative denominator"
      if (why) return "Ratio undefined: no denominator"
      const excursion = text(evidence.excursion)
      if (excursion === undefined || excursion === "0") return "Ratio within bounds"
      return excursion.startsWith("-")
        ? `Short of coverage by ${formatAmount(excursion.slice(1), asset)}`
        : `Over coverage by ${formatAmount(excursion, asset)}`
    }
    case "exchange_rate_bounds": {
      const why = text(evidence.undefinedReason)
      if (why === "base_source_missing") return "The base source reports nothing"
      if (why === "quote_source_missing") return "The quote source reports nothing"
      if (why) return "Rate undefined: no base balance"
      const bps = text(evidence.excursionBps)
      if (bps === undefined || bps === "0") return "Rate within the band"
      return `${bps.startsWith("-") ? "Below" : "Above"} the band by ${formatBps(bps)}`
    }
    case "account_differences": {
      const above = count(evidence.accountsAbove)
      const read = count(evidence.accountsRead)
      if (above === undefined || read === undefined) return undefined
      if (above === 0) return read === 0 ? "No account matched" : "Every account within its limit"
      const totals = [evidence.abovePositive, evidence.aboveNegative]
        .map(text)
        .filter((total): total is string => total !== undefined && total !== "0")
        .map((total) => formatAmount(total, asset))
      return `${above} of ${read} account${read === 1 ? "" : "s"} outside the limit${totals.length ? ` · ${totals.join(" and ")}` : ""}`
    }
    case "account_difference": {
      const balance = text(evidence.balance)
      if (balance === undefined) return undefined
      const reads = `Balance ${formatAmount(balance, asset)}`
      if (evidence.reason === "reported_amount_unreadable") return `${reads}, reported amount unreadable`
      return `${reads}, ${evidence.state === "above" ? "outside its limit" : "within its limit"}`
    }
    default:
      return undefined
  }
}

function count(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) ? value : undefined
}

/** The gap of a capture's most relevant outcome: the first failing one, else the first. */
export function captureGap(capture: Capture | null | undefined): string | undefined {
  return capture ? evidenceGap(capture.evidence) : undefined
}

/** The gap of an evidence list (a capture's or an evaluation activity's). */
export function evidenceGap(evidence: unknown): string | undefined {
  const outcomes = captureEvidenceOutcomes(evidence)
  const outcome = outcomes.find((o) => !o.passed) ?? outcomes[0]
  return outcome ? outcomeGap(outcome.evidence) : undefined
}

/** The gap an alert's latest evidence shows, as its inbox row does; on evaluation.failed, why the run failed. */
export function alertEvidenceGap(alert: Pick<Alert, "evidence" | "error">): string | undefined {
  if (alert.error) return alert.error
  const evidence = alert.evidence
  return evidence && typeof evidence === "object" && !Array.isArray(evidence)
    ? outcomeGap(evidence as unknown as Record<string, unknown>)
    : undefined
}

/**
 * The alert a rule's last evaluation left open or acknowledged: first one the
 * evaluation wrote, which names it. A run that finds the same gap again writes
 * nothing on the alert, so a failing rule falls back to its alert of the
 * period it last ran in, never to one of an older period. With several, the
 * one that changed last.
 */
export function lastRunAlert(
  rule: Pick<Rule, "id" | "lastEvaluationID" | "lastVerdict" | "lastEvaluatedAt" | "periodType">,
  alerts: Alert[]
): Alert | undefined {
  if (!rule.lastEvaluationID) return undefined
  const newest = (match: (alert: Alert) => boolean) =>
    alerts.reduce<Alert | undefined>((latest, alert) => {
      if (alert.ruleID !== rule.id || !match(alert)) return latest
      return !latest || alert.lastSeenAt > latest.lastSeenAt ? alert : latest
    }, undefined)
  const written = newest((alert) => alert.lastEvaluationID === rule.lastEvaluationID)
  if (written || rule.lastVerdict !== "fail" || !rule.lastEvaluatedAt) return written
  const period = periodIDAt(rule.periodType, rule.lastEvaluatedAt)
  return newest((alert) => alert.periodID === period)
}
