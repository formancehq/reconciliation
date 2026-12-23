/**
 * Pure helpers of the alert timeline: how events group, and the narrative
 * each one reads as. Kept free of React and of path aliases, so the Node test
 * runner loads it directly (timeline.test.ts).
 */
import type { AlertEvent } from "./common"

/** An occurrence: a failure on an alert that is open, acknowledged or accepted, not a reopen. */
export function isRepeat(event: AlertEvent): boolean {
  return event.type === "fail" && !!event.prevStatus && !event.isReopen
}

/**
 * groupRepeats folds each run of consecutive occurrences into one item, so a
 * rule that keeps failing on every tick reads as one line, not one per tick.
 * Every other event stays an item of its own.
 */
export function groupRepeats(events: AlertEvent[]): AlertEvent[][] {
  const items: AlertEvent[][] = []
  for (const event of events) {
    const last = items[items.length - 1]
    if (last && isRepeat(event) && isRepeat(last[last.length - 1])) {
      last.push(event)
    } else {
      items.push([event])
    }
  }
  return items
}

/** How the caller shows a gap, in its unit, and a date. */
export interface TermFormat {
  gap: (value: string) => string
  time: (value: string) => string
}

// eventNarrative pulls the human-readable detail out of the transition payload:
// why the system closed or reopened the alert, the actor and note of a manual
// action, what an acceptance covered, when it or a snooze ends, and the booking
// refs of a resolution.
export function eventNarrative(event: AlertEvent, format?: TermFormat): string | undefined {
  const payload = event.payload
  if (!payload) return undefined
  const str = (v: unknown) => (typeof v === "string" && v !== "" ? v : undefined)
  const actor = str(payload.by)
  const refs = stringList(payload.transactionRefs)
  const limit = str(payload.acceptLimit)
  const accepted = str(payload.acceptedAmount)
  const until = str(payload.expiresAt) ?? str(payload.snoozedUntil)
  return (
    [
      closingReason(eventResolution(event)) ?? reopenReason(str(payload.reason)),
      actor ? `by ${actor}` : undefined,
      format && limit ? `up to ${format.gap(limit)}` : undefined,
      format && accepted && !limit ? `exactly ${format.gap(accepted)}` : undefined,
      format && until ? `until ${format.time(until)}` : undefined,
      refs.length > 0 ? `booking refs ${refs.join(", ")}` : undefined,
      str(payload.note),
    ]
      .filter(Boolean)
      .join(" · ") || undefined
  )
}

/** The resolution a closing event recorded. */
export function eventResolution(event: AlertEvent): string | undefined {
  const resolution = event.payload?.resolution
  return typeof resolution === "string" ? resolution : undefined
}

export function closingReason(kind: string | undefined): string | undefined {
  switch (kind) {
    case "auto":
      return "the rule passed"
    case "not_reported":
      return "no longer reported by the rule"
    case "rule_deleted":
      return "the rule was deleted"
  }
  return undefined
}

function reopenReason(reason: string | undefined): string | undefined {
  switch (reason) {
    case "acceptance_expired":
      return "the acceptance expired"
    case "amount_changed":
      return "the gap moved outside what was accepted"
    case "rule_changed":
      return "the rule now checks something else"
    case "failed_again":
      return "the rule failed again"
  }
  return undefined
}

/** A list of strings, or a JSON-encoded one, as the control ledger stores lists in a field. */
export function stringList(value: unknown): string[] {
  let v = value
  if (typeof v === "string") {
    try {
      v = JSON.parse(v)
    } catch {
      return [v as string]
    }
  }
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []
}
