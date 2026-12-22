import type { AlertEvent } from "./common"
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
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}

/**
 * Parse the fingerprint-scoped outcomes retained on a capture. Invalid entries
 * are ignored so a malformed payload cannot be mistaken for alert evidence.
 */
export function captureEvidenceOutcomes(
  evidence: unknown
): CaptureEvidenceOutcome[] {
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

export function findCaptureEvidenceOutcome(
  capture: Capture,
  fingerprint: string
): CaptureEvidenceOutcome | undefined {
  return captureEvidenceOutcomes(capture.evidence).find(
    (outcome) => outcome.fingerprint === fingerprint
  )
}

/**
 * Select evidence for the alert's exact evaluation context. The returned
 * capture can exist without an outcome; callers must treat that as a neutral
 * empty state rather than falling back to the alert's older failure evidence.
 *
 * A resolved alert keeps the evaluation and evidence of its last failure: a
 * resolution does not rewrite them. Its latest evaluation is then the first
 * run of the same rule and period that passed for its fingerprint after that
 * failure: the resolution check, or the run that resolved it on its own.
 *
 * Any other alert names the last run that wrote it. A run that finds the same
 * gap again writes nothing on it, so the latest evaluation is the newest run
 * that failed for its fingerprint, from that one on.
 */
export function selectAlertCaptureEvidence(
  captures: Capture[],
  alert: Pick<
    Alert,
    "ruleID" | "periodID" | "lastEvaluationID" | "fingerprint"
  > &
    Partial<Pick<Alert, "status">>
): AlertCaptureEvidenceSelection {
  const ownRun = (candidate: Capture) =>
    candidate.ruleID === alert.ruleID && candidate.periodID === alert.periodID
  const last = captures.find(
    (candidate) => ownRun(candidate) && candidate.evaluationID === alert.lastEvaluationID
  )
  if (alert.status === "RESOLVED" && last) {
    const closing = captures
      .filter(
        (candidate) =>
          ownRun(candidate) &&
          Date.parse(candidate.capturedAt) > Date.parse(last.capturedAt) &&
          findCaptureEvidenceOutcome(candidate, alert.fingerprint)?.passed === true
      )
      .sort((a, b) => Date.parse(a.capturedAt) - Date.parse(b.capturedAt))[0]
    if (closing)
      return { capture: closing, outcome: findCaptureEvidenceOutcome(closing, alert.fingerprint) }
  }

  if (last) {
    const failing = captures
      .filter(
        (candidate) =>
          ownRun(candidate) &&
          Date.parse(candidate.capturedAt) > Date.parse(last.capturedAt) &&
          findCaptureEvidenceOutcome(candidate, alert.fingerprint)?.passed === false
      )
      .sort((a, b) => Date.parse(b.capturedAt) - Date.parse(a.capturedAt))[0]
    if (failing)
      return { capture: failing, outcome: findCaptureEvidenceOutcome(failing, alert.fingerprint) }
  }

  return {
    capture: last,
    outcome: last ? findCaptureEvidenceOutcome(last, alert.fingerprint) : undefined,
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

/** The gap an alert's latest evidence shows, as its inbox row does; on an alert.cap, what was held back. */
export function alertEvidenceGap(alert: Pick<Alert, "evidence" | "cap">): string | undefined {
  if (alert.cap) return `${alert.cap.plannedTransitions} alert changes held back`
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

/** A transition of an alert, by the control-ledger transaction that wrote it. */
export interface AlertTransition {
  transactionID: bigint
  evaluationID?: string
}

/** One life of an alert: from its opening (or a reopening) to the resolution that follows. */
export interface AlertLife {
  opening: AlertTransition
  /** Absent while it lives, and on an accepted alert's last life: its acceptance still reads later runs. */
  closing?: AlertTransition
}

/**
 * Split an alert's transitions (the changes view, every page) into its lives,
 * oldest first. Undefined when a transition has no transaction ID, or when
 * there is none: the caller then reads the period unbounded rather than miss
 * a run.
 */
export function alertLives(
  events: Pick<AlertEvent, "transactionID" | "evaluationID" | "newStatus">[],
  alert: Pick<Alert, "status" | "resolution">
): AlertLife[] | undefined {
  if (events.length === 0) return undefined
  const transitions: (AlertTransition & { resolved: boolean })[] = []
  for (const event of events) {
    const id = event.transactionID
    if (id === undefined || !Number.isSafeInteger(id) || id < 0) return undefined
    transitions.push({
      transactionID: BigInt(id),
      evaluationID: event.evaluationID ?? undefined,
      resolved: event.newStatus === "RESOLVED",
    })
  }
  transitions.sort((a, b) => (a.transactionID < b.transactionID ? -1 : a.transactionID > b.transactionID ? 1 : 0))
  const lives: AlertLife[] = []
  let opening: AlertTransition | undefined
  for (const { resolved, ...transition } of transitions) {
    if (!opening && !resolved) opening = transition
    else if (opening && resolved) {
      lives.push({ opening, closing: transition })
      opening = undefined
    }
  }
  if (opening) lives.push({ opening })
  const last = lives.at(-1)
  if (last?.closing && alert.status === "RESOLVED" && alert.resolution?.kind === "accepted_by_business")
    delete last.closing
  return lives
}

export interface CaptureRange {
  afterTransactionID?: string
  beforeTransactionID?: string
}

/** Reads the first capture of the alert's period in a range: newest first, or oldest first with order "asc". */
export type FindCapture = (query: CaptureRange & { order?: "asc" }) => Promise<Capture | undefined>

/**
 * The control-ledger range that holds one life's captures. A transition and
 * the capture of the evaluation that made it land in the same batch, in an
 * order the API does not promise, so each bound reads the nearest capture
 * and compares its evaluation: the opening run is the last capture before
 * the opening transition when it is the same evaluation, or else comes after
 * it; the resolving run is the first capture after the resolution when it is
 * the same evaluation, or else came before it, or there is none (a person's
 * resolution, a deleted rule).
 */
export async function captureRangeOfLife(life: AlertLife, find: FindCapture): Promise<CaptureRange> {
  const range: CaptureRange = {}
  const open = life.opening
  let after = open.transactionID - 1n
  if (open.evaluationID && open.transactionID > 1n) {
    const before = await find({ beforeTransactionID: String(open.transactionID) })
    if (before?.evaluationID === open.evaluationID) after = BigInt(before.transactionID) - 1n
  }
  if (after > 0n) range.afterTransactionID = String(after)
  const close = life.closing
  if (close) {
    let end = close.transactionID + 1n
    if (close.evaluationID) {
      const next = await find({ afterTransactionID: String(close.transactionID), order: "asc" })
      if (next?.evaluationID === close.evaluationID) end = BigInt(next.transactionID) + 1n
    }
    range.beforeTransactionID = String(end)
  }
  return range
}
