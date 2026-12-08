/**
 * The filters of a rule's timeline and how they read as query parameters of
 * GET /rules/{id}/timeline. Kept free of React and of path aliases, so the
 * Node test runner loads it directly (timelineFilters.test.ts).
 */
import type { EvaluationCompletedActivity, RuleActivity, Verdict } from "./common"

/** changes hides the routine evaluations, all lists every one. */
export type RuleTimelineView = "changes" | "all"

export interface RuleTimelineFilters {
  view: RuleTimelineView
  /** rule keeps the rule changes, evaluation the evaluations and their alerts. */
  category?: "rule" | "evaluation"
  verdict?: Verdict
  period?: string
  /** First day kept, yyyy-mm-dd, in the browser's time zone. */
  startDate?: string
  /** Last day kept, yyyy-mm-dd, in the browser's time zone. */
  endDate?: string
}

/** The console opens a timeline on the changes: rule edits and evaluations that moved something. */
export const DEFAULT_RULE_TIMELINE_FILTERS: RuleTimelineFilters = { view: "changes" }

/** The timeline lists at most this many alert transitions per evaluation. */
export const LISTED_TRANSITIONS_CAP = 50

/**
 * The longest window the API reads, in days: one month (MaxTimelineWindow).
 * A day range covers this many days at most, first and last included.
 */
export const MAX_RANGE_DAYS = 31
const DAY_MS = 24 * 60 * 60 * 1000

/** A calendar day moved by some days, yyyy-mm-dd; time zones play no part. */
export function shiftDay(day: string, days: number): string {
  const date = new Date(`${day}T00:00:00Z`)
  date.setUTCDate(date.getUTCDate() + days)
  return date.toISOString().slice(0, 10)
}

/** Today in the browser's time zone, yyyy-mm-dd. */
export function localToday(now = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`
}

/**
 * Keeps a day range within a month, as the API requires: a last day alone
 * gets the first day a month before; a first day older than a month gets a
 * last day; a range longer than a month ends a month after its first day.
 */
export function boundDayRange(filters: RuleTimelineFilters, today: string): RuleTimelineFilters {
  const span = MAX_RANGE_DAYS - 1
  const { startDate, endDate } = filters
  if (endDate && !startDate) return { ...filters, startDate: shiftDay(endDate, -span) }
  if (startDate && !endDate && startDate < shiftDay(today, -span))
    return { ...filters, endDate: shiftDay(startDate, span) }
  if (startDate && endDate && endDate > shiftDay(startDate, span))
    return { ...filters, endDate: shiftDay(startDate, span) }
  return filters
}

/** Start of a local day as RFC 3339, or undefined for an empty or invalid day. */
function localDayStart(day: string | undefined, plusDays = 0): string | undefined {
  if (!day) return undefined
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day)
  if (!match) return undefined
  const date = new Date(Number(match[1]), Number(match[2]) - 1, Number(match[3]) + plusDays)
  return Number.isNaN(date.getTime()) ? undefined : date.toISOString()
}

/**
 * The query parameters of a filtered timeline. The end day is kept whole:
 * endTime is the start of the next day, which the API excludes.
 */
export function ruleTimelineQuery(filters: RuleTimelineFilters): Record<string, string | undefined> {
  const evaluationOnly = filters.category !== "rule"
  return {
    view: filters.view === "all" ? undefined : filters.view,
    category: filters.category,
    verdict: evaluationOnly ? filters.verdict : undefined,
    periodID: evaluationOnly ? filters.period?.trim() || undefined : undefined,
    startTime: localDayStart(filters.startDate),
    endTime: windowEnd(filters),
  }
}

// The start of the day after the last one, but never more than a month after
// the start: a day range of 31 days over a clock change lasts an hour longer.
function windowEnd(filters: RuleTimelineFilters): string | undefined {
  const end = localDayStart(filters.endDate, 1)
  const start = localDayStart(filters.startDate)
  if (!end || !start) return end
  const cap = new Date(new Date(start).getTime() + MAX_RANGE_DAYS * DAY_MS).toISOString()
  return end < cap ? end : cap
}

/** An alert's events: every one, or the transitions without the occurrences. */
export type AlertEventsView = "all" | "changes"

/** A day range the API would refuse: the last day before the first. */
export function invalidDateRange(filters: RuleTimelineFilters): boolean {
  return !!filters.startDate && !!filters.endDate && filters.endDate < filters.startDate
}

/** True when the timeline shows less than everything, beyond the default view. */
export function narrowsTimeline(filters: RuleTimelineFilters): boolean {
  return !!(filters.category || filters.verdict || filters.period?.trim() || filters.startDate || filters.endDate)
}

/**
 * Whether the timeline shows an evaluation that just returned, known from the
 * response alone: with no filter but the view, every evaluation shows on
 * "all", and on "changes" those the server marks notable. Undefined when
 * other filters narrow the timeline, or the response carries no notable:
 * read the filtered timeline then.
 */
export function evaluationShownFromResponse(
  filters: RuleTimelineFilters,
  evaluation: { notable?: boolean }
): boolean | undefined {
  if (narrowsTimeline(filters)) return undefined
  if (filters.view !== "changes") return true
  return typeof evaluation.notable === "boolean" ? evaluation.notable : undefined
}

/**
 * What to tell someone whose evaluation the timeline's filters hide: on the
 * changes view, a routine evaluation (same verdict, no alert opened, reopened
 * or resolved); otherwise the filters. Nothing when the timeline shows it.
 */
export function hiddenEvaluationNotice(filters: RuleTimelineFilters, shown: boolean): string | undefined {
  if (shown) return undefined
  if (filters.view === "changes" && !narrowsTimeline(filters))
    return "Routine evaluation: the Changes view hides it."
  return "The timeline's filters hide this evaluation."
}

/**
 * How many alert transitions an evaluation made beyond those the timeline
 * lists with it: the capture counts them all, the timeline lists 50 at most.
 */
export function unlistedTransitions(
  evaluation: EvaluationCompletedActivity,
  activities: RuleActivity[]
): number {
  const payload = (evaluation.payload ?? {}) as Record<string, unknown>
  const count = Number(payload.transitionCount ?? 0)
  if (!Number.isFinite(count) || count <= 0) return 0
  const listed = activities.filter(
    (activity) => activity.category === "alert" && activity.correlationID === evaluation.correlationID
  ).length
  return Math.max(count - listed, 0)
}
