"use client"

import { useState } from "react"
import {
  AlertCircle,
  Bell,
  BellOff,
  CheckCircle2,
  ChevronDown,
  CircleAlert,
  FileClock,
  History,
  Loader2,
  RefreshCw,
  ShieldCheck,
  XCircle,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { cn } from "@workspace/ui/lib/utils"
import { formatDateTime, formatRelative, type AlertEvent } from "@/lib/recon"
import { EventAuditProof } from "./EventAuditProof"

/**
 * The alert's own append-only event log, straight from GET /alerts/{id}/events
 * (a projection of the control-ledger activity stream). One row per transition,
 * newest-first, cursor-paginated — so a long-lived alert loads a page at a time
 * instead of scanning the whole rule history client-side.
 */
export function AlertEventsTimeline({
  events,
  hasMore,
  loading,
  loadingMore,
  error,
  onRetry,
  onLoadMore,
  heading = "Timeline",
  hasEvidence,
  renderEvidence,
}: {
  events: AlertEvent[]
  hasMore: boolean
  loading: boolean
  loadingMore: boolean
  error?: unknown
  onRetry?: () => void
  onLoadMore: () => void
  heading?: string
  /** True when the event's evaluation has retained evidence to expand. */
  hasEvidence?: (evaluationID?: string) => boolean
  /** The evaluation's evidence for this alert, rendered lazily on expand. */
  renderEvidence?: (evaluationID?: string) => React.ReactNode
}) {
  return (
    <section aria-labelledby="alert-events-heading" className="min-w-0">
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <History className="h-4 w-4 text-muted-foreground" />
        <h3 id="alert-events-heading" className="text-sm font-semibold">
          {heading}
        </h3>
        <span className="text-xs text-muted-foreground">
          {events.length} event{events.length === 1 ? "" : "s"}
          {hasMore ? "+" : ""}
        </span>
      </div>

      {loading && events.length === 0 ? (
        <div className="flex min-h-32 items-center justify-center gap-2 rounded-md border border-dashed text-sm text-muted-foreground">
          <Loader2 className="h-4 w-4 animate-spin" /> Loading timeline…
        </div>
      ) : error && events.length === 0 ? (
        <div role="alert" className="rounded-md border p-4 text-sm">
          <div className="flex items-center gap-2 font-medium">
            <AlertCircle className="h-4 w-4 text-destructive-foreground" />
            Timeline could not be loaded
          </div>
          <p className="mt-1 text-xs text-muted-foreground">
            {error instanceof Error ? error.message : String(error)}
          </p>
          {onRetry && (
            <Button className="mt-3" size="sm" variant="outline" onClick={onRetry}>
              <RefreshCw className="mr-1.5 h-3.5 w-3.5" /> Retry
            </Button>
          )}
        </div>
      ) : events.length === 0 ? (
        <div className="rounded-md border border-dashed px-4 py-8 text-center">
          <FileClock className="mx-auto h-6 w-6 text-muted-foreground" />
          <p className="mt-2 text-sm font-medium">No events recorded yet</p>
          <p className="mt-1 text-xs text-muted-foreground">
            Every evaluation and manual transition on this alert will appear here.
          </p>
        </div>
      ) : (
        <>
          <ol
            data-testid="alert-events-timeline"
            className="relative touch-pan-y space-y-3 border-l pl-5"
          >
            {groupRepeats(events).map((item) =>
              item.length === 1 ? (
                <AlertEventRow
                  key={item[0].id}
                  event={item[0]}
                  hasEvidence={hasEvidence}
                  renderEvidence={renderEvidence}
                />
              ) : (
                <RepeatGroup
                  key={item[0].id}
                  events={item}
                  hasEvidence={hasEvidence}
                  renderEvidence={renderEvidence}
                />
              )
            )}
          </ol>

          {hasMore && (
            <div className="mt-4 flex justify-center">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={loadingMore}
                onClick={onLoadMore}
              >
                {loadingMore ? (
                  <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />
                ) : (
                  <ChevronDown className="mr-1.5 h-3.5 w-3.5" />
                )}
                Load older events
              </Button>
            </div>
          )}
        </>
      )}
    </section>
  )
}

type Tone = "success" | "danger" | "warning" | "neutral"

/** An occurrence: a failure on an alert that is already open, not a reopen. */
function isRepeat(event: AlertEvent): boolean {
  return event.type === "fail" && !!event.prevStatus && !event.isReopen
}

/**
 * groupRepeats folds each run of consecutive occurrences into one item, so a
 * rule that keeps failing on every tick reads as one line, not one per tick.
 * Every other event stays an item of its own.
 */
function groupRepeats(events: AlertEvent[]): AlertEvent[][] {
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

function RepeatGroup({
  events,
  hasEvidence,
  renderEvidence,
}: {
  events: AlertEvent[]
  hasEvidence?: (evaluationID?: string) => boolean
  renderEvidence?: (evaluationID?: string) => React.ReactNode
}) {
  const [open, setOpen] = useState(false)
  const newest = events[0]
  const oldest = events[events.length - 1]
  return (
    <li className="relative min-w-0">
      <TimelineDot tone="danger" icon={<XCircle />} />
      <Card className="min-w-0 overflow-hidden">
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          className="w-full p-3 text-left transition-colors hover:bg-muted/25"
        >
          <div className="flex flex-wrap items-start gap-2">
            <ChevronDown
              className={cn(
                "mt-0.5 h-3.5 w-3.5 shrink-0 text-muted-foreground transition-transform",
                !open && "-rotate-90"
              )}
            />
            <div className="min-w-0">
              <div className="text-sm font-medium">
                Discrepancy observed again · {events.length} times
              </div>
              <div className="mt-0.5 text-xs text-muted-foreground">
                {newest.prevStatus} → {newest.newStatus}
              </div>
            </div>
            <time
              className="ml-auto shrink-0 text-xs text-muted-foreground"
              dateTime={newest.at}
              title={`${formatDateTime(oldest.at)} → ${formatDateTime(newest.at)}`}
            >
              {formatRelative(oldest.at)} → {formatRelative(newest.at)}
            </time>
          </div>
          <p className="mt-1.5 text-xs text-muted-foreground">
            One per failing evaluation, from {formatDateTime(oldest.at)} to{" "}
            {formatDateTime(newest.at)}. Open to see each one.
          </p>
        </button>
        {open && (
          <ol className="relative space-y-3 border-t border-l bg-muted/15 py-3 pr-3 pl-5 ml-3">
            {events.map((event) => (
              <AlertEventRow
                key={event.id}
                event={event}
                hasEvidence={hasEvidence}
                renderEvidence={renderEvidence}
              />
            ))}
          </ol>
        )}
      </Card>
    </li>
  )
}

function AlertEventRow({
  event,
  hasEvidence,
  renderEvidence,
}: {
  event: AlertEvent
  hasEvidence?: (evaluationID?: string) => boolean
  renderEvidence?: (evaluationID?: string) => React.ReactNode
}) {
  const [open, setOpen] = useState(false)
  const { label, tone, icon } = describeEvent(event)
  const narrative = eventNarrative(event)
  const evaluationID = event.evaluationID ?? undefined
  const showEvidence = !!evaluationID && (hasEvidence?.(evaluationID) ?? false)
  // Expandable when there is evidence to show and/or a ledger write to resolve to
  // its signed audit entry — every recorded event has the latter.
  const expandable = showEvidence || !!event.transactionId

  const header = (
    <>
      <div className="flex flex-wrap items-start gap-2">
        {expandable && (
          <ChevronDown
            className={cn(
              "mt-0.5 h-3.5 w-3.5 shrink-0 text-muted-foreground transition-transform",
              !open && "-rotate-90"
            )}
          />
        )}
        <div className="min-w-0">
          <div className="text-sm font-medium">{label}</div>
          {event.prevStatus && (
            <div className="mt-0.5 text-xs text-muted-foreground">
              {event.prevStatus} → {event.newStatus}
            </div>
          )}
        </div>
        <time
          className="ml-auto shrink-0 text-xs text-muted-foreground"
          dateTime={event.at}
          title={formatDateTime(event.at)}
        >
          {formatRelative(event.at)}
        </time>
      </div>

      {narrative && (
        <p className="mt-1.5 text-xs break-words text-muted-foreground">
          {narrative}
        </p>
      )}

      <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[10px] text-muted-foreground">
        {event.transactionId && (
          <span title="Control-ledger transaction id of this write (in the signed audit chain)">
            audit record #{event.transactionId}
          </span>
        )}
        {event.evaluationID && (
          <span title={event.evaluationID}>
            evaluation {event.evaluationID.slice(-8)}
          </span>
        )}
        {!event.notify && (
          <span className="rounded-full border px-1.5 py-px" title="Recorded for audit but not published to the message bus">
            not notified
          </span>
        )}
      </div>
    </>
  )

  return (
    <li className="relative min-w-0">
      <TimelineDot tone={tone} icon={icon} />
      <Card className="min-w-0 overflow-hidden">
        {expandable ? (
          <button
            type="button"
            onClick={() => setOpen((v) => !v)}
            aria-expanded={open}
            className="w-full p-3 text-left transition-colors hover:bg-muted/25"
          >
            {header}
          </button>
        ) : (
          <div className="p-3">{header}</div>
        )}
        {expandable && open && (
          <div className="space-y-3 border-t bg-muted/15 p-3">
            {showEvidence && <div>{renderEvidence?.(evaluationID)}</div>}
            {event.transactionId && (
              <EventAuditProof transactionId={event.transactionId} />
            )}
          </div>
        )}
      </Card>
    </li>
  )
}

function describeEvent(event: AlertEvent): {
  label: string
  tone: Tone
  icon: React.ReactNode
} {
  switch (event.type) {
    case "fail":
      if (event.isReopen)
        return { label: "Alert reopened", tone: "danger", icon: <CircleAlert /> }
      if (!event.prevStatus)
        return { label: "Alert opened", tone: "danger", icon: <CircleAlert /> }
      return {
        label: "Discrepancy observed again",
        tone: "danger",
        icon: <XCircle />,
      }
    case "pass":
      switch (eventResolution(event)) {
        case "rule_deleted":
          return { label: "Closed: rule deleted", tone: "neutral", icon: <ShieldCheck /> }
        case "not_reported":
          return { label: "Resolved: no longer reported", tone: "success", icon: <ShieldCheck /> }
      }
      return {
        label: "Resolved automatically",
        tone: "success",
        icon: <ShieldCheck />,
      }
    case "ack":
      return { label: "Acknowledged", tone: "neutral", icon: <CheckCircle2 /> }
    case "resolve":
      return {
        label: "Resolved after booking",
        tone: "success",
        icon: <ShieldCheck />,
      }
    case "accept":
      return {
        label: "Accepted by business",
        tone: "success",
        icon: <CheckCircle2 />,
      }
    case "snooze":
      return { label: "Snoozed", tone: "warning", icon: <BellOff /> }
    case "unsnooze":
      return { label: "Unsnoozed", tone: "neutral", icon: <Bell /> }
    default:
      return { label: event.type, tone: "neutral", icon: <CircleAlert /> }
  }
}

// eventNarrative pulls the human-readable detail out of the transition payload:
// the actor and note of a manual action, booking refs on a resolution, why the
// system closed or reopened the alert, and the occurrence count. The control
// ledger records these as flat fields (note, transactionRefs, resolution,
// reason); the nested ack / resolution / snooze objects of older payloads are
// still read.
function eventNarrative(event: AlertEvent): string | undefined {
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
function eventResolution(event: AlertEvent): string | undefined {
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
    case "failed_again":
      return "the rule failed again"
  }
  return undefined
}

/** A list of strings, or a JSON-encoded one, as the control ledger stores lists in a field. */
function stringList(value: unknown): string[] {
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

function TimelineDot({ icon, tone }: { icon: React.ReactNode; tone: Tone }) {
  return (
    <span
      aria-hidden="true"
      className={cn(
        "absolute -left-[27px] flex h-4 w-4 items-center justify-center rounded-full bg-background ring-4 ring-background [&_svg]:h-4 [&_svg]:w-4",
        tone === "success" && "text-green-foreground",
        tone === "danger" && "text-destructive-foreground",
        tone === "warning" && "text-amber-foreground",
        tone === "neutral" && "text-muted-foreground"
      )}
    >
      {icon}
    </span>
  )
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}
