"use client"

/**
 * Overview landing — the "observe" glance: how many breaks are open (by
 * severity), how the rule fleet looks, and which rules hold active alerts.
 * Every tile/row is a shortcut into Rules or Alerts.
 *
 * The counts come from the rules list, where each rule carries its live
 * alert counts. The highest severity comes from the open alerts themselves,
 * one alert per severity at most: an alert keeps its rule's severity at
 * opening, so the rules' current severities cannot answer. The alerts list is in address
 * order, not by time, so a page of it would only show the oldest rules'
 * alerts.
 */
import { Bell, ListChecks, ShieldCheck, ArrowRight, Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { cn } from "@workspace/ui/lib/utils"
import {
  useReconResource,
  listAllRules,
  overviewFigures,
  highestOpenAlertSeverity,
  reconClient,
  rulesWithActiveAlerts,
  formatRelative,
  isOnDemand,
  type Rule,
  type Severity,
} from "@/lib/recon"
import { useReconNav } from "../ReconContext"
import { Loading, ErrorState, SeverityBadge } from "../ui"

/** The rules with active alerts the Overview lists. */
const LISTED = 6

export function OverviewPanel() {
  const { goAlerts, goRules, dataVersion } = useReconNav()

  const res = useReconResource<{ rules: Rule[]; highestSeverity?: Severity }>(
    async (signal) => {
      const rules = await listAllRules(signal)
      const figures = overviewFigures(rules)
      // Only when an alert is open: at most one small read per severity.
      const highestSeverity = figures.open
        ? await highestOpenAlertSeverity(async (severity) => {
            const page = await reconClient.listAlertsPage({ status: "OPEN", severity, pageSize: 1, signal })
            return (page.data ?? []).length > 0
          })
        : undefined
      return { rules, highestSeverity }
    },
    [dataVersion]
  )

  if (res.loading) return <Loading label="Loading overview…" />
  if (res.error) return <ErrorState error={res.error} onRetry={res.refetch} />

  const rules = res.data?.rules ?? []
  const highestSeverity = res.data?.highestSeverity
  const figures = overviewFigures(rules)
  const withAlerts = rulesWithActiveAlerts(rules, LISTED)

  const enabledRules = rules.filter((r) => r.enabled)
  const failingRules = rules.filter((r) => r.lastVerdict === "fail" || r.lastVerdict === "error")
  const neverRun = rules.filter((r) => !r.lastVerdict)
  const onDemandOnly = enabledRules.filter((r) => isOnDemand(r.schedule))


  return (
    <div className="mx-auto max-w-6xl space-y-6 p-3 sm:p-4">
      {/* Stat tiles */}
      <div className="grid gap-3 sm:grid-cols-3">
        <Tile
          onClick={() => goAlerts("OPEN")}
          icon={<Bell className="h-4 w-4" />}
          label="To handle"
          value={figures.open}
          accent={
            figures.open === undefined
              ? undefined
              : figures.open > 0
                ? "text-destructive-foreground"
                : "text-green-foreground"
          }
        >
          {highestSeverity ? (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs text-muted-foreground">
                Highest severity
              </span>
              <SeverityBadge severity={highestSeverity} />
            </div>
          ) : figures.open === 0 ? (
            <span className="text-xs text-muted-foreground">All clear</span>
          ) : null}
        </Tile>

        <Tile
          onClick={() => goAlerts("ACKNOWLEDGED")}
          icon={<ShieldCheck className="h-4 w-4" />}
          label="In progress"
          value={figures.acknowledged}
          accent={figures.acknowledged ? "text-warning-foreground" : undefined}
        >
          <span className="text-xs text-muted-foreground">
            Acknowledged and still failing
            {figures.accepted !== undefined && <> · {figures.accepted} accepted</>}
          </span>
        </Tile>

        <Tile
          onClick={goRules}
          icon={<ListChecks className="h-4 w-4" />}
          label="Rules"
          value={rules.length}
        >
          <span className="text-xs text-muted-foreground">
            {failingRules.length > 0 && (
              <span className="font-medium text-destructive-foreground">{failingRules.length} failing · </span>
            )}
            {neverRun.length > 0 && <>{neverRun.length} never evaluated · </>}
            {onDemandOnly.length > 0 && (
              <span className="font-medium text-warning-foreground">{onDemandOnly.length} on demand only · </span>
            )}
            {enabledRules.length} enabled · {rules.length - enabledRules.length} off
          </span>
        </Tile>
      </div>

      {rules.length === 0 && (
        <div className="flex flex-col items-center gap-3 rounded-lg border border-dashed py-10 text-center">
          <p className="text-sm text-muted-foreground">
            No rules yet. Create one to start observing your ledgers.
          </p>
          <Button size="sm" onClick={goRules}>
            <Plus className="mr-1.5 h-4 w-4" /> Go to Rules
          </Button>
        </div>
      )}

      <section>
        <SectionHead
          title="Rules with active alerts"
          action={{ label: "All alerts", onClick: () => goAlerts("ALL") }}
        />
        {withAlerts === undefined ? (
          <p className="rounded-md border border-dashed px-3 py-8 text-center text-sm text-muted-foreground">
            The alert counts could not be read.
          </p>
        ) : withAlerts.rules.length === 0 ? (
          <p className="rounded-md border border-dashed px-3 py-8 text-center text-sm text-muted-foreground">
            No active alerts. All clear right now.
          </p>
        ) : (
          <ul className="divide-y rounded-md border">
            {withAlerts.rules.map((rule) => (
              <li key={rule.id}>
                <button
                  type="button"
                  onClick={() => goAlerts("ACTIVE", rule.id)}
                  className="flex w-full flex-wrap items-center gap-3 px-3 py-2.5 text-left transition-colors hover:bg-accent"
                >
                  <SeverityBadge severity={rule.severity} />
                  <div className="min-w-40 flex-1 basis-40 truncate text-sm font-medium">
                    {rule.name}
                  </div>
                  <span className="shrink-0 text-xs tabular-nums">
                    {rule.alerts!.open > 0 && (
                      <span className="font-medium text-destructive-foreground">
                        {rule.alerts!.open} open
                      </span>
                    )}
                    {rule.alerts!.open > 0 && rule.alerts!.acknowledged > 0 && " · "}
                    {rule.alerts!.acknowledged > 0 && (
                      <span className="text-warning-foreground">
                        {rule.alerts!.acknowledged} acknowledged
                      </span>
                    )}
                  </span>
                  <span
                    className="shrink-0 text-xs text-muted-foreground"
                    title={rule.lastEvaluatedAt}
                  >
                    {rule.lastEvaluatedAt ? `ran ${formatRelative(rule.lastEvaluatedAt)}` : "never ran"}
                  </span>
                </button>
              </li>
            ))}
            {withAlerts.more > 0 && (
              <li>
                <button
                  type="button"
                  onClick={() => goAlerts("ACTIVE")}
                  className="w-full px-3 py-2 text-left text-xs text-muted-foreground transition-colors hover:bg-accent"
                >
                  {withAlerts.more} more rule{withAlerts.more === 1 ? "" : "s"} with active alerts
                </button>
              </li>
            )}
          </ul>
        )}
      </section>
    </div>
  )
}

function Tile({
  icon,
  label,
  value,
  accent,
  onClick,
  children,
}: {
  icon: React.ReactNode
  label: string
  /** Undefined when the figure could not be read: shown as a dash, never 0. */
  value: number | undefined
  accent?: string
  onClick?: () => void
  children?: React.ReactNode
}) {
  // Card is a <div>; make it keyboard-activatable when it navigates (same
  // role="button" pattern used by the alert rows).
  const interactive = onClick
    ? {
        role: "button" as const,
        tabIndex: 0,
        onClick,
        onKeyDown: (e: React.KeyboardEvent) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault()
            onClick()
          }
        },
      }
    : {}
  return (
    <Card
      {...interactive}
      className={cn(
        "flex flex-col gap-2 p-4 text-left",
        onClick &&
          "cursor-pointer transition-colors hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
      )}
    >
      <div className="flex items-center gap-2 text-xs font-medium tracking-wide text-muted-foreground uppercase">
        {icon}
        {label}
        {onClick && <ArrowRight className="ml-auto h-3.5 w-3.5 opacity-40" />}
      </div>
      <div className={cn("text-3xl font-semibold tabular-nums", accent)}>
        {value ?? "—"}
      </div>
      {children}
    </Card>
  )
}

function SectionHead({
  title,
  action,
}: {
  title: string
  action?: { label: string; onClick: () => void }
}) {
  return (
    <div className="mb-3 flex items-center justify-between">
      <h3 className="text-sm font-semibold">{title}</h3>
      {action && (
        <Button size="sm" variant="ghost" onClick={action.onClick}>
          {action.label} <ArrowRight className="ml-1 h-3.5 w-3.5" />
        </Button>
      )}
    </div>
  )
}

