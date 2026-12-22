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

// eventNarrative pulls the human-readable detail out of the transition payload:
// the actor and note of a manual action, booking refs on a resolution, why the
// system closed or reopened the alert, and the occurrence count. The control
// ledger records these as flat fields (note, transactionRefs, resolution,
// reason); the nested ack / resolution / snooze objects of older payloads are
// still read.
export function eventNarrative(event: AlertEvent): string | undefined {
  const payload = event.payload
  if (!payload) return undefined
  const nested = [payload.ack, payload.resolution, payload.snooze].find(isRecord)
  const str = (v: unknown) => (typeof v === "string" && v !== "" ? v : undefined)
  const actor = str(nested?.by) ?? str(payload.by)
  const note = str(nested?.note) ?? str(payload.note)
  const count =
    typeof payload.occurrenceCount === "number"
      ? payload.occurrenceCount
      : undefined
  const refs = stringList(nested?.transactionRefs ?? payload.transactionRefs)
  const why = closingReason(eventResolution(event)) ?? reopenReason(str(payload.reason))
  return (
    [
      why,
      actor && actor !== "system" ? `by ${actor}` : undefined,
      count !== undefined ? `occurrence ${count}` : undefined,
      refs.length > 0 ? `booking refs ${refs.join(", ")}` : undefined,
      note,
    ]
      .filter(Boolean)
      .join(" · ") || undefined
  )
}

/** The resolution a closing event recorded: flat on the control ledger, nested on older payloads. */
export function eventResolution(event: AlertEvent): string | undefined {
  const payload = event.payload
  if (!payload) return undefined
  if (typeof payload.resolution === "string") return payload.resolution
  if (isRecord(payload.resolution) && typeof payload.resolution.kind === "string") {
    return payload.resolution.kind
  }
  return undefined
}

function closingReason(kind: string | undefined): string | undefined {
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

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}
