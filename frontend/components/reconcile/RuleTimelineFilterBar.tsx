"use client"

/** The filters of a rule's timeline: view, category, verdict, period and days. */
import { useState } from "react"
import { X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { cn } from "@workspace/ui/lib/utils"
import {
  DEFAULT_RULE_TIMELINE_FILTERS,
  MAX_RANGE_DAYS,
  boundDayRange,
  invalidDateRange,
  localToday,
  narrowsTimeline,
  shiftDay,
  type RuleTimelineFilters,
  type Verdict,
} from "@/lib/recon"
import { ReconFilterMenu } from "./ReconFilterMenu"

const CATEGORY_OPTIONS = [
  ["rule", "Rule changes"],
  ["evaluation", "Evaluations"],
] as const

const VERDICT_OPTIONS = [
  ["pass", "Pass"],
  ["fail", "Fail"],
  ["error", "Error"],
] as const

export function RuleTimelineFilterBar({
  filters,
  onChange,
}: {
  filters: RuleTimelineFilters
  onChange: (filters: RuleTimelineFilters) => void
}) {
  const [period, setPeriod] = useState(filters.period ?? "")
  const commitPeriod = () => {
    const next = period.trim() || undefined
    if (next !== filters.period) onChange({ ...filters, period: next })
  }
  const ruleOnly = filters.category === "rule"
  const changed =
    filters.view !== DEFAULT_RULE_TIMELINE_FILTERS.view || narrowsTimeline(filters)

  return (
    <div className="mb-3 space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <div
          role="group"
          aria-label="Timeline view"
          className="inline-flex h-8 overflow-hidden rounded-md border"
        >
          {(
            [
              ["changes", "Changes"],
              ["all", "All evaluations"],
            ] as const
          ).map(([view, label]) => (
            <button
              key={view}
              type="button"
              aria-pressed={filters.view === view}
              onClick={() => onChange({ ...filters, view })}
              className={cn(
                "px-3 text-xs transition-colors",
                filters.view === view
                  ? "bg-muted font-medium"
                  : "text-muted-foreground hover:bg-muted/50"
              )}
            >
              {label}
            </button>
          ))}
        </div>
        <ReconFilterMenu
          value={filters.category ?? "all"}
          onChange={(value) =>
            onChange({
              ...filters,
              category: value === "all" ? undefined : (value as "rule" | "evaluation"),
            })
          }
          allLabel="All activity"
          width="w-36"
          options={CATEGORY_OPTIONS}
        />
        {!ruleOnly && (
          <ReconFilterMenu
            value={filters.verdict ?? "all"}
            onChange={(value) =>
              onChange({ ...filters, verdict: value === "all" ? undefined : (value as Verdict) })
            }
            allLabel="Any verdict"
            width="w-32"
            options={VERDICT_OPTIONS}
          />
        )}
        {!ruleOnly && (
          <Input
            value={period}
            onChange={(event) => setPeriod(event.target.value)}
            onBlur={commitPeriod}
            onKeyDown={(event) => {
              if (event.key === "Enter") commitPeriod()
            }}
            placeholder="Period"
            aria-label="Evaluation period"
            className="h-8 w-28 font-mono text-xs"
          />
        )}
        <label className="flex items-center gap-1 text-xs text-muted-foreground">
          From
          <Input
            type="date"
            value={filters.startDate ?? ""}
            max={filters.endDate ?? localToday()}
            onChange={(event) => {
              const startDate = event.target.value || undefined
              // The API reads a window from its first day: no first day, no range.
              if (!startDate) onChange({ ...filters, startDate, endDate: undefined })
              else onChange(boundDayRange({ ...filters, startDate }, localToday()))
            }}
            aria-label="First day"
            className="h-8 w-36 text-xs"
          />
        </label>
        <label className="flex items-center gap-1 text-xs text-muted-foreground">
          To
          <Input
            type="date"
            value={filters.endDate ?? ""}
            min={filters.startDate}
            max={filters.startDate ? shiftDay(filters.startDate, MAX_RANGE_DAYS - 1) : undefined}
            onChange={(event) =>
              onChange(
                boundDayRange({ ...filters, endDate: event.target.value || undefined }, localToday())
              )
            }
            aria-label="Last day"
            className="h-8 w-36 text-xs"
          />
        </label>
        {changed && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-8 text-xs"
            onClick={() => {
              setPeriod("")
              onChange(DEFAULT_RULE_TIMELINE_FILTERS)
            }}
          >
            <X className="mr-1 h-3.5 w-3.5" /> Reset
          </Button>
        )}
      </div>
      {filters.view === "changes" && (
        <p className="text-xs text-muted-foreground">
          Routine evaluations are hidden: an evaluation shows when its verdict
          changed or it opened, reopened or resolved an alert.
        </p>
      )}
      {filters.startDate && !invalidDateRange(filters) && (
        <p className="text-xs text-muted-foreground">
          A range covers {MAX_RANGE_DAYS} days at most.
        </p>
      )}
      {invalidDateRange(filters) && (
        <p role="alert" className="text-xs text-destructive-foreground">
          The last day is before the first day; the timeline ignores the last day.
        </p>
      )}
    </div>
  )
}
