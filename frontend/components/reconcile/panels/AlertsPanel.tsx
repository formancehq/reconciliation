"use client"

/**
 * Alerts inbox + detail + resolution actions.
 *
 * The break-management surface of the human-first workflow: triage open alerts,
 * inspect evidence, then acknowledge / resolve (fixed by booking) / accept
 * (business acceptance) / snooze. The detail's timeline is the alert's own
 * append-only event log, paged from GET /alerts/{id}/events (a projection of the
 * control-ledger activity stream) — see AlertEventsTimeline.
 */
import { Fragment, useCallback, useEffect, useRef, useState } from "react"
import {
  Bell,
  ArrowLeft,
  Loader2,
  Check,
  CircleCheck,
  Handshake,
  BellOff,
  BellRing,
  Layers,
  RefreshCw,
  X,
  ChevronDown,
  ChevronRight,
  Search,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Textarea } from "@/components/ui/textarea"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from "@/components/ui/dialog"
import { toast } from "@/components/ui/toast"
import {
  useReconResource,
  formatDateTime,
  formatRelative,
  evidenceEntries,
  evidenceLabel,
  findCaptureEvidenceOutcome,
  selectAlertCaptureEvidence,
  ReconError,
  ACTIVE_ALERT_PAGES,
  ALERT_PAGE_SIZE,
  SEVERITY_META,
  SEVERITY_ORDER,
  listActiveAlerts,
  listAlertsPage,
  listAlertPages,
  listAllRules,
  showsResolved,
  statusCountLabels,
  type ResolvedAlerts,
  getAlert,
  getRule,
  listAlertCaptures,
  listAlertEvents,
  resourceKey,
  ruleResourceKey,
  alertEvidenceGap,
  acknowledgeAlert,
  IdempotencyKeys,
  resolveAlert,
  acceptAlert,
  snoozeAlert,
  unsnoozeAlert,
  type AlertStatus,
  type AlertCaptureEvidenceSelection,
  type Alert,
  type AlertCap,
  type Capture,
  type AlertEvent,
  type AlertEventsView,
  type Cursor,
} from "@/lib/recon"
import { useReconNav } from "../ReconContext"
import {
  Loading,
  ErrorState,
  EmptyState,
  SeverityBadge,
  StatusBadge,
  VerdictBadge,
} from "../ui"
import createLogger from "@/lib/logger"
import {
  DescriptionDetails,
  DescriptionList,
  DescriptionTerm,
} from "@workspace/ui/components/description-list"
import {
  Item,
  ItemContent,
  ItemGroup,
  ItemHeader,
} from "@workspace/ui/components/item"
import { cn } from "@workspace/ui/lib/utils"
import { RadioGroup, RadioGroupItem } from "@workspace/ui/components/radio-group"
import { formatAmount } from "@/lib/recon/display"
import {
  absAtLeast,
  acceptanceExpired,
  alertGap as evidenceGap,
  canAccept,
  assetOfFingerprint,
  ceilingFromMargin,
  formatGap,
  gapUnit,
  parseLimit,
  withSignOf,
  type GapUnit,
} from "@/lib/recon/acceptance"
import { ReconFilterMenu } from "../ReconFilterMenu"
import { EvidenceView, isEvidence } from "../EvidenceView"
import { AlertEventsTimeline } from "../AlertEventsTimeline"
import { parseTransactionRefs } from "@/lib/recon/transactionRefs"
import { triggerLabel } from "@/lib/recon/format"

const log = createLogger("Recon")

export function AlertsPanel() {
  const { nav } = useReconNav()
  if (nav.alertId)
    return (
      <AlertDetail alertId={nav.alertId} />
    )
  return <AlertsInbox />
}

// ── Inbox ────────────────────────────────────────────────────────────────────
// "ACTIVE" is open + acknowledged: an acknowledged alert still fails, so the
// default view keeps it in sight until it is resolved or accepted.
type StatusFilter = "ALL" | "ACTIVE" | AlertStatus
export const DEFAULT_ALERT_FILTER: StatusFilter = "ACTIVE"
export type AlertSortKey = "latest" | "oldest" | "severity" | "occurrences"

interface InboxData {
  /** Every active alert, up to the client's page budget. */
  alerts: Alert[]
  /** False when there were more active alerts than the inbox reads. */
  activeComplete: boolean
  ruleNames: Record<string, string>
}

const AUTO_REFRESH_MS = 10_000
const ALERTS_PAGE_SIZE = 20

/**
 * goneRuleName names an alert's rule when the rules list no longer has it: the
 * list holds active rules only, so the rule was deleted (its alerts stay, closed
 * as rule_deleted when they were still open). Takes a rule ID or a
 * "contract:id" key.
 */
export function goneRuleName(ruleKey: string): string {
  const id = ruleKey.slice(ruleKey.lastIndexOf(":") + 1)
  return `Deleted rule · ${id.slice(0, 8)}`
}

export function filterAndSortAlerts(
  alerts: Alert[],
  ruleNames: Record<string, string>,
  options: {
    query: string
    status: StatusFilter
    ruleID: string
    severity: string
    sort: AlertSortKey
  }
) {
  const query = options.query.trim().toLowerCase()
  const filtered = alerts.filter(
    (alert) =>
      (options.status === "ALL" ||
        alert.status === options.status ||
        (options.status === "ACTIVE" && alert.status !== "RESOLVED")) &&
      (options.ruleID === "all" ||
        alert.ruleID === options.ruleID ||
        ruleResourceKey(alert) === options.ruleID) &&
      (options.severity === "all" || alert.severity === options.severity) &&
      (!query ||
        alert.fingerprint.toLowerCase().includes(query) ||
        (
          ruleNames[ruleResourceKey(alert)] ??
          ruleNames[alert.ruleID] ??
          goneRuleName(alert.ruleID)
        )
          .toLowerCase()
          .includes(query))
  )

  return [...filtered].sort((a, b) => {
    const latestFirst =
      new Date(b.lastSeenAt).getTime() - new Date(a.lastSeenAt).getTime()
    if (options.sort === "oldest") return -latestFirst
    if (options.sort === "severity") {
      return (
        SEVERITY_ORDER.indexOf(a.severity) -
          SEVERITY_ORDER.indexOf(b.severity) || latestFirst
      )
    }
    if (options.sort === "occurrences")
      return b.occurrenceCount - a.occurrenceCount || latestFirst
    return latestFirst
  })
}

function AlertsInbox() {
  const { nav, goAlerts, openAlert, openRule, dataVersion, invalidate } =
    useReconNav()
  const filter: StatusFilter = nav.alertFilter ?? DEFAULT_ALERT_FILTER
  const [dialog, setDialog] = useState<{
    kind: ActionKind
    targets: AlertActionTarget[]
  } | null>(null)
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [grouped, setGrouped] = useState(false)
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set())
  const [auto, setAuto] = useState(false)
  const [query, setQuery] = useState("")
  const [ruleFilter, setRuleFilter] = useState(nav.alertRule ?? "all")
  const [severityFilter, setSeverityFilter] = useState("all")
  const [sort, setSort] = useState<AlertSortKey>("latest")
  const [page, setPage] = useState(1)

  const res = useReconResource<InboxData>(async (signal) => {
    const [{ alerts, complete }, rules] = await Promise.all([
      listActiveAlerts(signal),
      listAllRules(signal),
    ])
    const ruleNames: Record<string, string> = {}
    rules.forEach((rule) => {
      ruleNames[rule.id] = rule.name
    })
    return { alerts, activeComplete: complete, ruleNames }
  }, [dataVersion])

  // Resolved alerts only accumulate, so they are read on demand: when the
  // status filter shows them, one page at a time, the rule and severity
  // filters applied on the server. A refresh re-reads the pages already
  // loaded, so "Load more" survives an action and the auto-refresh; new
  // filters start again from one page.
  const wantsResolved = showsResolved(filter)
  const resolvedRule = ruleFilter === "all" ? undefined : ruleFilter
  const resolvedSeverity = severityFilter === "all" ? undefined : severityFilter
  const resolvedPages = useRef({ query: "", pages: 1 })
  const resolved = useReconResource<ResolvedAlerts | null>(async (signal) => {
    if (!wantsResolved) return null
    const query = `${resolvedRule ?? ""}|${resolvedSeverity ?? ""}`
    if (resolvedPages.current.query !== query)
      resolvedPages.current = { query, pages: 1 }
    return listAlertPages({
      status: "RESOLVED",
      ruleID: resolvedRule,
      severity: resolvedSeverity,
      pages: resolvedPages.current.pages,
      signal,
    })
  }, [dataVersion, wantsResolved, resolvedRule, resolvedSeverity])
  const [loadingMore, setLoadingMore] = useState(false)
  const loadMoreResolved = async () => {
    const next = resolved.data?.next
    if (!next) return
    setLoadingMore(true)
    try {
      const page = await listAlertsPage({ cursor: next })
      resolvedPages.current.pages++
      resolved.setData((prev) =>
        prev
          ? {
              alerts: [...prev.alerts, ...(page.data ?? [])],
              next: page.hasMore ? page.next : undefined,
            }
          : null
      )
    } catch (err) {
      toast.error(
        err instanceof ReconError ? err.message : "Could not load more resolved alerts"
      )
    } finally {
      setLoadingMore(false)
    }
  }

  // Auto-refresh: poll the inbox on an interval (invalidate → refetch).
  useEffect(() => {
    if (!auto) return
    const t = setInterval(() => invalidate(), AUTO_REFRESH_MS)
    return () => clearInterval(t)
  }, [auto, invalidate])

  const afterMutation = useCallback(() => {
    setSelected(new Set())
    invalidate()
  }, [invalidate])

  if (res.loading) return <Loading label="Loading alerts…" />
  if (res.error) return <ErrorState error={res.error} onRetry={res.refetch} />

  const active = res.data?.alerts ?? []
  const resolvedPage = wantsResolved ? resolved.data : null
  const all = [...active, ...(resolvedPage?.alerts ?? [])]
  const ruleNames = res.data?.ruleNames ?? {}
  const counts = statusCountLabels(
    active,
    res.data?.activeComplete ?? true,
    resolvedPage
  )
  const resolvedPending =
    wantsResolved && (resolved.loading || (!resolved.data && !resolved.error))

  const visible = filterAndSortAlerts(all, ruleNames, {
    query,
    status: filter,
    ruleID: ruleFilter,
    severity: severityFilter,
    sort,
  })
  // Every rule with a name, and the deleted rules the loaded alerts name: the
  // resolved alerts of a rule load only once it is picked.
  const ruleOptions: [string, string][] = [
    ...new Set([...Object.keys(ruleNames), ...all.map(ruleResourceKey)]),
  ]
    .map((ruleKey): [string, string] => [
      ruleKey,
      ruleNames[ruleKey] ?? goneRuleName(ruleKey),
    ])
    .sort((a, b) => a[1].localeCompare(b[1]))
  const pageCount = Math.max(1, Math.ceil(visible.length / ALERTS_PAGE_SIZE))
  const safePage = Math.min(page, pageCount)
  const pageStart = (safePage - 1) * ALERTS_PAGE_SIZE
  const pageAlerts = visible.slice(pageStart, pageStart + ALERTS_PAGE_SIZE)
  const pageSelectableIds = pageAlerts
    .filter((alert) => alert.status !== "RESOLVED")
    .map(resourceKey)
  const allSelected =
    pageSelectableIds.length > 0 &&
    pageSelectableIds.every((id) => selected.has(id))
  const resetList = () => {
    setPage(1)
    setSelected(new Set())
  }

  const toggleSel = (id: string) =>
    setSelected((s) => {
      const n = new Set(s)
      if (n.has(id)) n.delete(id)
      else n.add(id)
      return n
    })
  const toggleAll = () =>
    setSelected((current) => {
      const next = new Set(current)
      pageSelectableIds.forEach((id) => {
        if (allSelected) next.delete(id)
        else next.add(id)
      })
      return next
    })
  const toggleGroup = (ids: string[]) =>
    setSelected((current) => {
      const next = new Set(current)
      const groupSelected = ids.every((id) => next.has(id))
      ids.forEach((id) => {
        if (groupSelected) next.delete(id)
        else next.add(id)
      })
      return next
    })
  const toggleCollapse = (rid: string) =>
    setCollapsed((s) => {
      const n = new Set(s)
      if (n.has(rid)) n.delete(rid)
      else n.add(rid)
      return n
    })

  const row = (a: Alert) => (
    <AlertListItem
      key={resourceKey(a)}
      alert={a}
      ruleName={ruleNames[ruleResourceKey(a)] ?? goneRuleName(a.ruleID)}
      selected={selected.has(resourceKey(a))}
      onSelect={() => toggleSel(resourceKey(a))}
      onOpen={() => openAlert(a.id)}
      onOpenRule={() => openRule(a.ruleID)}
      selectable={a.status !== "RESOLVED"}
    />
  )

  // Group this page by rule, preserving the newest-first order within each.
  const groups = new Map<string, Alert[]>()
  if (grouped)
    for (const a of pageAlerts) {
      const key = ruleResourceKey(a)
      const arr = groups.get(key)
      if (arr) arr.push(a)
      else groups.set(key, [a])
    }

  const selectedAlerts = all.filter((alert) => selected.has(resourceKey(alert)))
  const selectedAreActionable =
    selectedAlerts.length > 0 &&
    selectedAlerts.every((alert) => alert.status !== "RESOLVED")
  const selectedAreOpen =
    selectedAreActionable &&
    selectedAlerts.every((alert) => alert.status === "OPEN")
  const bulkActions = (
    selectedAreOpen
      ? (["ack", "resolve", "accept", "snooze"] as ActionKind[])
      : selectedAreActionable
        ? (["resolve", "accept", "snooze"] as ActionKind[])
        : []
  ).filter((kind) => kind !== "accept" || selectedAlerts.every(canAccept))

  return (
    <>
      <div className="flex min-h-full flex-col gap-3 p-3 sm:p-4">
        <div className="flex shrink-0 flex-wrap items-start gap-3">
          <div>
            <h2 className="text-sm font-semibold">Alerts</h2>
            <p className="text-xs text-muted-foreground">
              {all.length} alert{all.length === 1 ? "" : "s"} · triage and
              resolve breaks
            </p>
          </div>
          {res.refreshing && (
            <Loader2 className="ml-auto h-4 w-4 animate-spin text-muted-foreground" />
          )}
        </div>

        {/* Catalogue filters, then list operations. */}
        <div className="shrink-0 overflow-hidden rounded-md border">
          <div className="flex flex-wrap items-center gap-2 p-2">
            <div className="relative min-w-48 flex-1 basis-52">
              <Search className="pointer-events-none absolute top-1/2 left-2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                value={query}
                onChange={(event) => {
                  setQuery(event.target.value)
                  resetList()
                }}
                placeholder="Search alerts or rules…"
                className="h-8 w-full pl-7"
                aria-label="Search alerts or rules"
              />
            </div>
            <ReconFilterMenu
              value={ruleFilter}
              onChange={(value) => {
                setRuleFilter(value)
                resetList()
              }}
              allLabel="All rules"
              width="w-full sm:w-48"
              options={ruleOptions}
            />
            <ReconFilterMenu
              value={severityFilter}
              onChange={(value) => {
                setSeverityFilter(value)
                resetList()
              }}
              allLabel="All severities"
              width="w-full sm:w-40"
              options={SEVERITY_ORDER.map((severity) => [
                severity,
                SEVERITY_META[severity].label,
              ])}
            />
            <ReconFilterMenu
              value={filter}
              onChange={(value) => {
                resetList()
                goAlerts(value as StatusFilter)
              }}
              allLabel={counts.ALL}
              allValue="ALL"
              width="w-full sm:w-44"
              options={[
                ["ACTIVE", counts.ACTIVE],
                ["OPEN", counts.OPEN],
                ["ACKNOWLEDGED", counts.ACKNOWLEDGED],
                ["RESOLVED", counts.RESOLVED],
              ]}
            />
            <ReconFilterMenu
              value={sort}
              onChange={(value) => {
                setSort(value as AlertSortKey)
                resetList()
              }}
              allLabel="Sort: Latest"
              allValue="latest"
              width="w-full sm:w-40"
              options={[
                ["oldest", "Sort: Oldest"],
                ["severity", "Sort: Severity"],
                ["occurrences", "Sort: Occurrences"],
              ]}
            />
          </div>
          <div className="flex flex-wrap items-center gap-2 border-t px-2 py-1.5">
            <label className="flex items-center gap-2 text-xs text-muted-foreground">
              <Checkbox
                checked={allSelected}
                onCheckedChange={toggleAll}
                disabled={pageSelectableIds.length === 0}
                aria-label="Select this page"
              />
              Select page
            </label>
            <Button
              size="sm"
              variant={grouped ? "secondary" : "ghost"}
              onClick={() => setGrouped((group) => !group)}
            >
              <Layers className="mr-1.5 h-3.5 w-3.5" /> Group by rule
            </Button>
            <Button
              size="sm"
              variant={auto ? "secondary" : "ghost"}
              onClick={() => setAuto((enabled) => !enabled)}
              title={`Refresh every ${AUTO_REFRESH_MS / 1000}s`}
            >
              <RefreshCw
                className={`mr-1.5 h-3.5 w-3.5 ${auto ? "animate-spin" : ""}`}
              />{" "}
              Auto-refresh
            </Button>
            {selected.size > 0 && (
              <div className="ml-auto flex flex-wrap items-center gap-1.5">
                <span className="text-xs font-medium">
                  {selected.size} selected
                </span>
                {bulkActions.map((kind) => (
                  <Button
                    key={kind}
                    size="sm"
                    variant="outline"
                    onClick={() =>
                      setDialog({
                        kind,
                        targets: selectedAlerts.map((alert) => ({
                          ...alertActionTarget(alert),
                        })),
                      })
                    }
                  >
                    {ACTION_META[kind].cta}
                  </Button>
                ))}
                <Button
                  size="icon-sm"
                  variant="ghost"
                  onClick={() => setSelected(new Set())}
                  aria-label="Clear selection"
                >
                  <X className="h-4 w-4" />
                </Button>
              </div>
            )}
          </div>
        </div>

        {res.data && !res.data.activeComplete && (
          <p className="shrink-0 text-xs text-muted-foreground">
            More active alerts exist than the inbox reads: it shows the first{" "}
            {(ACTIVE_ALERT_PAGES * ALERT_PAGE_SIZE).toLocaleString()}.
          </p>
        )}
        <div className="min-h-0 flex-1">
          {wantsResolved && resolved.error ? (
            <ErrorState error={resolved.error} onRetry={resolved.refetch} />
          ) : filter === "RESOLVED" && resolvedPending ? (
            <Loading label="Loading resolved alerts…" />
          ) : visible.length === 0 ? (
            <EmptyState
              icon={
                query ? (
                  <Search className="h-8 w-8" />
                ) : (
                  <Bell className="h-8 w-8" />
                )
              }
              title={
                query
                  ? "No alerts match"
                  : filter === "OPEN" || filter === "ACTIVE"
                    ? "No active alerts"
                    : "Nothing here"
              }
            >
              {query
                ? "Adjust the search or status filter."
                : filter === "OPEN" || filter === "ACTIVE"
                  ? "All clear — no open breaks right now."
                  : "No alerts match this filter."}
            </EmptyState>
          ) : grouped ? (
            [...groups.entries()].map(([rid, arr]) => {
              const selectableIds = arr
                .filter((alert) => alert.status !== "RESOLVED")
                .map(resourceKey)
              return (
                <section key={rid} className="mb-3">
                  <div className="flex items-center gap-2 rounded-lg border bg-muted/35 px-3 py-2">
                    <button
                      type="button"
                      onClick={() => toggleCollapse(rid)}
                      className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-left text-xs font-semibold"
                    >
                      <ChevronDown
                        className={`h-3.5 w-3.5 shrink-0 transition-transform ${collapsed.has(rid) ? "-rotate-90" : ""}`}
                      />
                      <span className="truncate">{ruleNames[rid] ?? goneRuleName(rid)}</span>
                      <span className="text-muted-foreground">
                        {arr.length}
                      </span>
                    </button>
                    <label className="flex cursor-pointer items-center gap-2 text-[11px] text-muted-foreground">
                      <Checkbox
                        checked={
                          selectableIds.length > 0 &&
                          selectableIds.every((id) => selected.has(id))
                            ? true
                            : selectableIds.some((id) => selected.has(id))
                              ? "indeterminate"
                              : false
                        }
                        onCheckedChange={() => toggleGroup(selectableIds)}
                        disabled={selectableIds.length === 0}
                        aria-label={`Select all alerts for ${ruleNames[rid] ?? goneRuleName(rid)}`}
                      />
                      <span className="hidden sm:inline">
                        Select rule alerts
                      </span>
                    </label>
                  </div>
                  {!collapsed.has(rid) && (
                    <ItemGroup className="mt-2 gap-2">{arr.map(row)}</ItemGroup>
                  )}
                </section>
              )
            })
          ) : (
            <ItemGroup className="gap-2">{pageAlerts.map(row)}</ItemGroup>
          )}
        </div>

        {visible.length > 0 && (
          <div className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-t pt-3">
            <span className="text-xs text-muted-foreground">
              {pageStart + 1}–
              {Math.min(pageStart + ALERTS_PAGE_SIZE, visible.length)} of{" "}
              {visible.length} matching alert{visible.length === 1 ? "" : "s"}
            </span>
            <AlertsPagination
              page={safePage}
              pageCount={pageCount}
              onPageChange={setPage}
            />
          </div>
        )}
        {resolvedPage?.next && (
          <div className="flex shrink-0 flex-wrap items-center justify-between gap-3 text-xs text-muted-foreground">
            <span>
              Resolved alerts load {ALERT_PAGE_SIZE} at a time; search and sort apply to
              those loaded.
            </span>
            <Button
              variant="outline"
              size="sm"
              disabled={loadingMore}
              onClick={loadMoreResolved}
            >
              {loadingMore ? "Loading…" : "Load more resolved alerts"}
            </Button>
          </div>
        )}
      </div>
      {dialog && (
        <AlertActionDialog
          kind={dialog.kind}
          targets={dialog.targets}
          onClose={() => setDialog(null)}
          onDone={async () => {
            setDialog(null)
            await afterMutation()
          }}
        />
      )}
    </>
  )
}

// A compact alert record: operational context in the header, latest evidence in
// the body. Header whitespace opens detail while controls keep explicit intent.
export function AlertListItem({
  alert: a,
  ruleName,
  selected,
  selectable,
  onSelect,
  onOpen,
  onOpenRule,
}: {
  alert: Alert
  ruleName: string
  selected: boolean
  onSelect: () => void
  selectable: boolean
  onOpen: () => void
  onOpenRule: () => void
}) {
  return (
    <Item
      role="listitem"
      variant="outline"
      data-selected={selected ? "true" : undefined}
      className={cn(
        "group block overflow-hidden rounded-lg p-0 shadow-xs transition-[border-color,box-shadow] hover:border-foreground/20 hover:shadow-sm",
        selected && "border-primary/40 ring-1 ring-primary/10"
      )}
    >
      <ItemHeader
        data-testid="alert-header"
        onClick={(event) => {
          const target = event.target
          if (
            target instanceof Element &&
            target.closest('button, a, input, label, [role="toolbar"]')
          )
            return
          onOpen()
        }}
        className="flex-wrap items-center border-b bg-muted/20 px-3 py-2.5 transition-colors hover:cursor-pointer hover:bg-muted/40"
      >
        <div className="flex min-w-0 flex-1 items-center gap-3">
          <Checkbox
            checked={selected}
            onCheckedChange={onSelect}
            disabled={!selectable}
            aria-label={
              selectable ? "Select alert" : "Resolved alert cannot be selected"
            }
          />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={onOpen}
                aria-label={`Open alert ${ruleName} ${a.fingerprint}`}
                className="group/alert flex min-w-0 cursor-pointer items-center gap-1.5 text-left"
              >
                <span className="truncate text-sm font-medium transition-colors group-hover/alert:text-primary">
                  {ruleName}
                  {alertEvidenceGap(a) && (
                    <span className="font-normal text-destructive-foreground"> — {alertEvidenceGap(a)}</span>
                  )}
                </span>
                <ChevronRight className="h-3.5 w-3.5 shrink-0 text-muted-foreground transition-transform group-hover/alert:translate-x-0.5 group-hover/alert:text-primary" />
              </button>
              {a.snooze && isFuture(a.snooze.until) && (
                <BellOff
                  className="h-3.5 w-3.5 shrink-0 text-muted-foreground"
                  aria-label="Snoozed"
                />
              )}
            </div>
            <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              <SeverityBadge severity={a.severity} />
              <StatusBadge status={a.status} />
              <button
                type="button"
                onClick={onOpenRule}
                className="cursor-pointer truncate hover:text-primary hover:underline"
              >
                Open the rule
              </button>
              <span aria-hidden="true">·</span>
              <span className="font-mono" title="What failed: the alert's fingerprint">{a.fingerprint}</span>
              {a.periodID && a.periodID !== "continuous" && (
                <>
                  <span aria-hidden="true">·</span>
                  <span title="The alert period this alert belongs to">Period {a.periodID}</span>
                </>
              )}
            </div>
          </div>
        </div>
        <div className="flex w-full shrink-0 flex-wrap items-center justify-end gap-2 sm:w-auto">
          <div className="min-w-28 text-right text-xs text-muted-foreground">
            <div>
              {a.occurrenceCount} occurrence
              {a.occurrenceCount === 1 ? "" : "s"}
            </div>
            <div title={formatDateTime(a.lastSeenAt)}>
              Last change {formatRelative(a.lastSeenAt)}
            </div>
          </div>
        </div>
      </ItemHeader>
      <ItemContent className="min-w-0 gap-0 px-3 py-2.5">
        {a.cap ? <AlertCapFacts cap={a.cap} /> : <AlertEvidenceSummary evidence={a.evidence} />}
      </ItemContent>
    </Item>
  )
}

const ALERT_EVIDENCE_META: Record<string, { label: string; priority: number }> =
  {
    asset: { label: "Asset", priority: 0 },
    balance: { label: "Observed balance", priority: 1 },
    leftBalance: { label: "Source A", priority: 1 },
    min: { label: "Minimum", priority: 2 },
    rightBalance: { label: "Source B", priority: 2 },
    max: { label: "Maximum", priority: 3 },
    signedDiff: { label: "Signed difference", priority: 3 },
    difference: { label: "Difference", priority: 4 },
    tolerance: { label: "Tolerance", priority: 5 },
  }

export function alertEvidenceFacts(evidence: unknown) {
  const entries = evidenceEntries(evidence)
  const hasSignedDifference = entries.some(
    (entry) => entry.key === "signedDiff"
  )
  const ranked = entries
    .filter((entry) => !(hasSignedDifference && entry.key === "difference"))
    .map((entry, index) => ({
      ...entry,
      index,
      meta: ALERT_EVIDENCE_META[entry.key],
    }))
    .filter((entry) => entry.meta)
    .sort((a, b) => a.meta.priority - b.meta.priority || a.index - b.index)
    .map(({ key, value, meta }) => ({ key, value, label: meta.label }))
  const rankedKeys = new Set(ranked.map((entry) => entry.key))
  const fallback = entries
    .filter(
      (entry) =>
        !rankedKeys.has(entry.key) &&
        !(hasSignedDifference && entry.key === "difference")
    )
    .map(({ key, value }) => ({ key, value, label: evidenceLabel(key) }))
  // A summarised evidence says so first, whatever else is cut.
  const notice = fallback.filter((entry) => entry.key === "evidenceTruncated")
  return [
    ...notice,
    ...ranked,
    ...fallback.filter((entry) => entry.key !== "evidenceTruncated"),
  ].slice(0, 5)
}

/** An alert.cap alert: what its last capped run planned, against the two bounds. */
export function AlertCapFacts({ cap }: { cap: AlertCap }) {
  const facts: Array<[string, string]> = [
    ["Alert changes planned", cap.plannedTransitions.toLocaleString("en-US")],
    ["Opens and reopens allowed", cap.maxTransitions.toLocaleString("en-US")],
    ["Size planned", `${cap.plannedBytes.toLocaleString("en-US")} bytes`],
    ["Size allowed", `${cap.maxBytes.toLocaleString("en-US")} bytes`],
  ]
  return (
    <div className="space-y-2">
      <p className="text-sm">
        The run would have opened or reopened more alerts than one run may, so it changed none of them.
      </p>
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-2 lg:grid-cols-4">
        {facts.map(([label, value]) => (
          <div key={label} className="min-w-0">
            <dt className="text-[10px] tracking-wide text-muted-foreground uppercase">{label}</dt>
            <dd className="font-mono text-xs">{value}</dd>
          </div>
        ))}
      </dl>
    </div>
  )
}

export function AlertEvidenceSummary({ evidence }: { evidence: unknown }) {
  if (isEvidence(evidence))
    return <EvidenceView evidence={evidence} compact passed={false} />
  const facts = alertEvidenceFacts(evidence)
  if (facts.length === 0)
    return (
      <p className="text-xs text-muted-foreground">
        No evidence recorded for the latest observation.
      </p>
    )

  const values = new Map(
    evidenceEntries(evidence).map(({ key, value }) => [key, value])
  )
  const asset = values.get("asset")
  const leftBalance = values.get("leftBalance")
  const rightBalance = values.get("rightBalance")

  if (leftBalance !== undefined && rightBalance !== undefined) {
    const difference =
      values.get("signedDiff") ?? values.get("difference") ?? "—"
    const tolerance = values.get("tolerance") ?? "0"
    return (
      <div>
        <ObservationHeading asset={asset} />
        <div className="grid items-stretch gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(10rem,auto)_minmax(0,1fr)]">
          <ObservationValue label="Source A balance" value={leftBalance} />
          <div className="flex min-h-16 flex-col items-center justify-center rounded-md border border-dashed bg-muted/15 px-3 py-2 text-center">
            <span className="text-[10px] tracking-wide text-muted-foreground uppercase">
              Difference
            </span>
            <span className="font-mono text-sm font-medium">{difference}</span>
            <span className="mt-0.5 text-[10px] text-muted-foreground">
              Allowed tolerance ±{tolerance} minor units
            </span>
          </div>
          <ObservationValue label="Source B balance" value={rightBalance} />
        </div>
      </div>
    )
  }

  const balance = values.get("balance")
  if (balance !== undefined && (values.has("min") || values.has("max"))) {
    return (
      <div>
        <ObservationHeading asset={asset} />
        <div className="grid gap-2 sm:grid-cols-2">
          <ObservationValue label="Observed balance" value={balance} />
          <div className="rounded-md border bg-muted/20 px-3 py-2">
            <div className="text-[10px] tracking-wide text-muted-foreground uppercase">
              Allowed range
            </div>
            <div className="mt-0.5 font-mono text-sm font-medium">
              {values.get("min") ?? "No minimum"} →{" "}
              {values.get("max") ?? "No maximum"}
            </div>
            <div className="text-[10px] text-muted-foreground">minor units</div>
          </div>
        </div>
      </div>
    )
  }

  return (
    <div>
      <ObservationHeading asset={asset} />
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-2 lg:grid-cols-5">
        {facts.map((fact) => (
          <div key={fact.key} className="min-w-0">
            <dt className="text-[10px] tracking-wide text-muted-foreground uppercase">
              {fact.label}
            </dt>
            <dd className="truncate font-mono text-xs" title={fact.value}>
              {fact.value}
            </dd>
          </div>
        ))}
      </dl>
    </div>
  )
}

function ObservationHeading({ asset }: { asset?: string }) {
  return (
    <div className="mb-2 flex flex-wrap items-center gap-2">
      <span className="text-[11px] font-medium tracking-wide text-muted-foreground uppercase">
        Latest observation
      </span>
      {asset && (
        <span className="rounded-full border bg-background px-2 py-0.5 font-mono text-[10px]">
          {asset}
        </span>
      )}
    </div>
  )
}

function ObservationValue({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-md border bg-muted/20 px-3 py-2">
      <div className="text-[10px] tracking-wide text-muted-foreground uppercase">
        {label}
      </div>
      <div
        className="mt-0.5 truncate font-mono text-sm font-medium"
        title={value}
      >
        {value}
      </div>
      <div className="text-[10px] text-muted-foreground">minor units</div>
    </div>
  )
}

export function AlertsPagination({
  page,
  pageCount,
  onPageChange,
}: {
  page: number
  pageCount: number
  onPageChange: (page: number) => void
}) {
  if (pageCount <= 1) return null

  return (
    <nav aria-label="Alerts pagination" className="flex items-center gap-2">
      <Button
        size="sm"
        variant="outline"
        className="h-8"
        disabled={page === 1}
        onClick={() => onPageChange(Math.max(1, page - 1))}
      >
        Previous
      </Button>
      <span className="min-w-20 text-center text-xs text-muted-foreground">
        Page {page} of {pageCount}
      </span>
      <Button
        size="sm"
        variant="outline"
        className="h-8"
        disabled={page === pageCount}
        onClick={() => onPageChange(Math.min(pageCount, page + 1))}
      >
        Next
      </Button>
    </nav>
  )
}

// ── Detail ────────────────────────────────────────────────────────────────────
type ActionKind = "ack" | "resolve" | "accept" | "snooze" | "unsnooze"
type CaptureLoadState =
  | { status: "ready"; captures: Capture[] }
  | { status: "error"; error: unknown }

// The alert timeline is now the alert's own event log (GET /alerts/{id}/events,
// a ledger projection) — see AlertEventsTimeline — instead of a client-side
// reconstruction from the rule-scoped stream.

function AlertDetail({ alertId }: { alertId: string }) {
  const { goAlerts, openRule, dataVersion, invalidate } = useReconNav()
  const [action, setAction] = useState<ActionKind | null>(null)

  const res = useReconResource<{
    alert: Alert
    ruleName?: string
    captureLoad: CaptureLoadState
  }>(async (signal) => {
    const alert = await getAlert(alertId, signal)
    // The alert's transitions bound its captures, so a long-lived continuous
    // rule is not read back from its first run.
    const [ruleR, capsR] = await Promise.allSettled([
      getRule(alert.ruleID, signal),
      listAlertCaptures(alert, signal),
    ])
    if (ruleR.status === "rejected")
      log.debug("getRule for alert failed (rule may be gone)", {
        ruleId: alert.ruleID,
      })
    return {
      alert,
      ruleName: ruleR.status === "fulfilled" ? ruleR.value.name : undefined,
      captureLoad:
        capsR.status === "fulfilled"
          ? { status: "ready", captures: capsR.value }
          : { status: "error", error: capsR.reason },
    }
  }, [alertId, dataVersion])

  // The alert timeline is its own paginated event log (a ledger projection):
  // first page via useReconResource, then accumulate older pages via the cursor.
  // It opens on the changes: the occurrences of a long-open alert would bury
  // its transitions. The alert's header still counts them.
  const [eventsView, setEventsView] = useState<AlertEventsView>("changes")
  const eventsRes = useReconResource<Cursor<AlertEvent>>(
    (signal) => listAlertEvents(alertId, undefined, signal, eventsView),
    [alertId, dataVersion, eventsView]
  )
  const eventsKey = `${alertId}:${dataVersion}:${eventsView}`
  const [eventPages, setEventPages] = useState<{
    key: string
    older: AlertEvent[]
    next?: string
    hasMore?: boolean
  }>({ key: eventsKey, older: [] })
  if (eventPages.key !== eventsKey) setEventPages({ key: eventsKey, older: [] })
  const [loadingMoreEvents, setLoadingMoreEvents] = useState(false)
  const events = [...(eventsRes.data?.data ?? []), ...eventPages.older]
  const eventsNext = eventPages.next ?? eventsRes.data?.next
  const eventsHasMore = eventPages.hasMore ?? eventsRes.data?.hasMore ?? false
  const onLoadMoreEvents = async () => {
    if (!eventsNext || loadingMoreEvents) return
    setLoadingMoreEvents(true)
    try {
      const page = await listAlertEvents(alertId, eventsNext)
      setEventPages((cur) => ({
        ...cur,
        older: [...cur.older, ...(page.data ?? [])],
        next: page.next,
        hasMore: page.hasMore,
      }))
    } catch (err) {
      toast.error(
        err instanceof ReconError
          ? err.message
          : "Older events could not be loaded"
      )
    } finally {
      setLoadingMoreEvents(false)
    }
  }

  if (res.loading) return <Loading label="Loading alert…" />
  if (res.error) return <ErrorState error={res.error} onRetry={res.refetch} />
  if (!res.data) return null

  const { alert, ruleName, captureLoad } = res.data
  const captures = captureLoad.status === "ready" ? captureLoad.captures : []
  const evidence = alert.evidence
  const snoozed = !!alert.snooze && isFuture(alert.snooze.until)
  const isResolved = alert.status === "RESOLVED"
  // Correlate durable captures with the alert's exact rule, period, evaluation,
  // and fingerprint. A capture without a matching outcome is intentionally kept
  // as an empty latest evaluation rather than replaced with stale alert evidence.
  const latest = selectAlertCaptureEvidence(captures, alert)
  const history = captures.filter(
    (capture) =>
      capture.ruleID === alert.ruleID &&
      capture.periodID === alert.periodID &&
      findCaptureEvidenceOutcome(capture, alert.fingerprint)
  )

  // Inline evidence for the timeline: an alert event carries its evaluation id
  // but not the break evidence; recover it from the captures already loaded above
  // (this alert's fingerprint), so a fail/pass row expands to show what it saw.
  const capturesByEvaluation = new Map<string, Capture>()
  for (const capture of captures) {
    if (capture.evaluationID) capturesByEvaluation.set(capture.evaluationID, capture)
  }
  const eventEvidenceOutcome = (evaluationID?: string) => {
    if (!evaluationID) return undefined
    const capture = capturesByEvaluation.get(evaluationID)
    return capture ? findCaptureEvidenceOutcome(capture, alert.fingerprint) : undefined
  }
  const hasEventEvidence = (evaluationID?: string) => {
    const outcome = eventEvidenceOutcome(evaluationID)
    return (
      !!outcome &&
      (isEvidence(outcome.evidence) ||
        orderedEvidenceEntries(outcome.evidence).length > 0)
    )
  }
  const renderEventEvidence = (evaluationID?: string) => {
    const outcome = eventEvidenceOutcome(evaluationID)
    if (!outcome) return null
    if (isEvidence(outcome.evidence))
      return <EvidenceView evidence={outcome.evidence} compact passed={outcome.passed} />
    const entries = orderedEvidenceEntries(outcome.evidence)
    return entries.length > 0 ? <EvidenceDescription entries={entries} /> : null
  }

  return (
    <div className="flex h-full flex-col">
      {/* Header */}
      <div className="shrink-0 border-b px-4 py-3">
        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="icon-sm"
            variant="ghost"
            onClick={() => goAlerts()}
            aria-label="Back to alerts"
          >
            <ArrowLeft className="h-4 w-4" />
          </Button>
          <span className="min-w-0 text-sm font-medium break-words">
            {ruleName ?? goneRuleName(alert.ruleID)}
            {headerGap(alert) && (
              <span className="font-normal text-destructive-foreground"> — {headerGap(alert)}</span>
            )}
          </span>
          <SeverityBadge severity={alert.severity} />
          <StatusBadge status={alert.status} />
          {alert.status === "RESOLVED" && closedBecause(alert) && (
            <span className="rounded-full border px-2 py-0.5 text-xs text-muted-foreground">
              {closedBecause(alert)}
            </span>
          )}
          {snoozed && (
            <span className="flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs text-muted-foreground">
              <BellOff className="h-3 w-3" /> snoozed until{" "}
              {formatDateTime(alert.snooze!.until)}
            </span>
          )}
          {res.refreshing && (
            <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />
          )}
        </div>
        <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
          {ruleName !== undefined && (
            <button
              type="button"
              onClick={() => openRule(alert.ruleID)}
              className="cursor-pointer hover:text-primary hover:underline"
            >
              Open the rule
            </button>
          )}
          {ruleName !== undefined && <span>·</span>}
          <span className="font-mono" title="What failed: the alert's fingerprint">{alert.fingerprint}</span>
          <span>·</span>
          <span>
            {alert.periodID && alert.periodID !== "continuous"
              ? `Period ${alert.periodID}`
              : alert.status === "RESOLVED"
                ? "Continuous rule"
                : "Ongoing alert (continuous)"}
          </span>
          <span>·</span>
          <span>
            {alert.occurrenceCount}× occurrence
            {alert.occurrenceCount === 1 ? "" : "s"}
          </span>
          <span>·</span>
          <span title={formatDateTime(alert.firstSeenAt)}>
            first {formatRelative(alert.firstSeenAt)}
          </span>
          <span>·</span>
          <span title={formatDateTime(alert.lastSeenAt)}>
            last change {formatRelative(alert.lastSeenAt)}
          </span>
        </div>
      </div>

      {/* Body */}
      <div className="min-h-0 flex-1 overflow-auto p-4">
        <div className="mx-auto max-w-3xl space-y-5">
          {/* Actions */}
          {!isResolved && (
            <div className="flex flex-wrap items-center gap-2">
              {alert.status === "OPEN" && (
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => setAction("ack")}
                >
                  <Check className="mr-1.5 h-3.5 w-3.5" /> Acknowledge
                </Button>
              )}
              <Button
                size="sm"
                variant="outline"
                onClick={() => setAction("resolve")}
              >
                <CircleCheck className="mr-1.5 h-3.5 w-3.5" /> Resolve
              </Button>
              {canAccept(alert) && (
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => setAction("accept")}
                >
                  <Handshake className="mr-1.5 h-3.5 w-3.5" /> Accept
                </Button>
              )}
              {snoozed ? (
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => setAction("unsnooze")}
                >
                  <BellRing className="mr-1.5 h-3.5 w-3.5" /> Unsnooze
                </Button>
              ) : (
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => setAction("snooze")}
                >
                  <BellOff className="mr-1.5 h-3.5 w-3.5" /> Snooze
                </Button>
              )}
              {!canAccept(alert) && (
                <p className="w-full text-xs text-muted-foreground">
                  This alert covers a whole set of accounts, so it cannot be accepted: acknowledge or snooze it.
                </p>
              )}
            </div>
          )}

          {alert.cap ? (
            <Section title="Held back">
              <Card className="p-3">
                <AlertCapFacts cap={alert.cap} />
                <p className="mt-2 font-mono text-xs text-muted-foreground" title={alert.lastEvaluationID}>
                  eval {alert.lastEvaluationID.slice(-8)}
                </p>
              </Card>
            </Section>
          ) : captureLoad.status === "ready" ? (
            <EvaluationHistory
              alert={alert}
              latest={latest}
              history={history}
              currentEvidence={evidence}
            />
          ) : (
            <EvaluationHistoryUnavailable
              error={captureLoad.error}
              onRetry={res.refetch}
            />
          )}

          {/* Chronological journal: this alert's own append-only event log,
              paged from GET /alerts/{id}/events (a ledger projection). */}
          <AlertEventsTimeline
            events={events}
            hasMore={eventsHasMore}
            loading={eventsRes.loading}
            loadingMore={loadingMoreEvents}
            error={events.length === 0 ? eventsRes.error : undefined}
            onRetry={eventsRes.refetch}
            onLoadMore={onLoadMoreEvents}
            view={eventsView}
            onViewChange={setEventsView}
            hasEvidence={hasEventEvidence}
            renderEvidence={renderEventEvidence}
          />

          {/* The ack / resolve / snooze narrative now lives in the Timeline
              above. The one fact it doesn't surface is the evidence frozen at
              business acceptance, so keep just that. */}
          {alert.resolution?.kind === "accepted_by_business" && (
            <AcceptanceTerms alert={alert} />
          )}

          {alert.resolution?.evidenceSnapshot && (
            <Section title="Evidence at resolution">
              <ResolutionEvidenceSnapshot
                evidence={alert.resolution.evidenceSnapshot}
              />
            </Section>
          )}
        </div>
      </div>

      {action && (
        <AlertActionDialog
          kind={action}
          targets={[
            alert
              ? alertActionTarget(alert)
              : { id: alertId },
          ]}
          onClose={() => setAction(null)}
          onDone={async () => {
            setAction(null)
            invalidate()
          }}
        />
      )}
    </div>
  )
}

function Section({
  title,
  children,
}: {
  title: string
  children: React.ReactNode
}) {
  return (
    <section>
      <h3 className="mb-2 text-sm font-semibold">{title}</h3>
      {children}
    </section>
  )
}

export function EvaluationHistoryUnavailable({
  error,
  onRetry,
}: {
  error: unknown
  onRetry: () => void
}) {
  const message = error instanceof Error ? error.message : String(error)
  return (
    <Section title="Evaluation history">
      <Card
        role="alert"
        aria-label="Unable to load evaluation evidence"
        className="space-y-3 border-amber-foreground/30 p-4"
      >
        <div>
          <p className="text-sm font-medium">
            Unable to load evaluation evidence
          </p>
          <p className="mt-1 text-xs text-muted-foreground">{message}</p>
        </div>
        <Button size="sm" variant="outline" onClick={onRetry}>
          <RefreshCw className="mr-1.5 h-3.5 w-3.5" />
          Retry evidence
        </Button>
      </Card>
    </Section>
  )
}

export function EvaluationHistory({
  alert,
  latest,
  history,
  currentEvidence,
}: {
  alert: Alert
  latest: AlertCaptureEvidenceSelection
  history: Capture[]
  currentEvidence: unknown
}) {
  const evaluationID = latest.capture?.evaluationID ?? alert.lastEvaluationID
  const older = history.filter(
    (capture) => capture.evaluationID !== latest.capture?.evaluationID
  )
  const currentTypedEvidence = isEvidence(currentEvidence)
    ? currentEvidence
    : undefined
  // With one alert per account, a run's capture keeps the totals of the rule
  // and no account: the account's figures live on its alert alone, from the
  // last run that changed them.
  const accountAlert = currentTypedEvidence?.operation === "account_difference"
  const currentEvidenceEntries = currentTypedEvidence
    ? []
    : evidenceEntries(currentEvidence)
  const latestTypedEvidence =
    latest.outcome && isEvidence(latest.outcome.evidence)
      ? latest.outcome.evidence
      : !latest.capture || accountAlert
        ? currentTypedEvidence
        : undefined
  const latestEvidence = latest.outcome
    ? latestTypedEvidence
      ? []
      : orderedEvidenceEntries(latest.outcome.evidence)
    : latest.capture
      ? []
      : currentEvidenceEntries
  const count =
    older.length +
    (latest.capture || currentTypedEvidence || currentEvidenceEntries.length > 0
      ? 1
      : 0)

  return (
    <Section title={`Evaluation history · ${count}`}>
      <div className="space-y-3">
        <Card className="overflow-hidden border-primary/25">
          <div className="flex flex-wrap items-center gap-2 border-b bg-muted/35 px-3 py-2.5 text-xs text-muted-foreground">
            <span className="rounded-full bg-primary px-2 py-0.5 font-medium text-primary-foreground">
              {accountAlert && !latest.outcome ? "Last change" : "Latest"}
            </span>
            {latest.capture ? (
              <>
                {(latest.outcome || accountAlert) && (
                  <VerdictBadge
                    verdict={latest.outcome?.passed ? "pass" : "fail"}
                  />
                )}
                <span>
                  {triggerLabel(latest.capture.trigger)}
                </span>
                <span title={formatDateTime(latest.capture.capturedAt)}>
                  {formatRelative(latest.capture.capturedAt)}
                </span>
              </>
            ) : (
              // selectAlertCaptureEvidence found no capture for
              // alert.lastEvaluationID — retention pruned it, or it falls
              // outside the loaded page. The card then shows the evidence held
              // on the alert itself, and `older` cannot exclude a capture it
              // never matched, so the newest row below may be this same
              // evaluation. Say which it is rather than leaving the reader to
              // guess: the eval id on the right is the one to match against.
              <span>
                No capture retained for this evaluation — showing the evidence
                held on the alert
              </span>
            )}
            {evaluationID && (
              <span className="ml-auto font-mono" title={evaluationID}>
                eval {evaluationID.slice(-8)}
              </span>
            )}
          </div>
          <div className="p-3">
            {accountAlert && !latest.outcome && (
              <p className="mb-3 text-xs text-muted-foreground">
                The figures of this account when its gap last changed. Later runs that found the same gap are in the
                rule&apos;s timeline.
              </p>
            )}
            {!latestTypedEvidence && latestEvidence.length === 0 ? (
              <p className="text-sm text-muted-foreground">
                {latest.capture
                  ? "No evidence was captured for this fingerprint in this evaluation."
                  : "No capture or retained alert evidence was found for this evaluation."}
              </p>
            ) : (
              <>
                {latest.outcome?.passed && (
                  <div className="mb-3 flex items-center gap-1.5 text-sm font-medium text-green-700 dark:text-green-400">
                    <CircleCheck className="h-4 w-4" /> Successful resolution
                    evidence
                  </div>
                )}
                {latestTypedEvidence ? (
                  <EvidenceView
                    evidence={latestTypedEvidence}
                    passed={latest.outcome?.passed ?? false}
                  />
                ) : (
                  <EvidenceDescription entries={latestEvidence} />
                )}
              </>
            )}
          </div>
        </Card>

        {/* No "Earlier evaluations" heading: the section is already titled
            "Evaluation history", the first card is badged "Latest", and the list
            is chronological — so everything below it is earlier by
            construction. The heading restated that and broke one list into two
            apparent sections. */}
        {older.length > 0 && (
          <div className="space-y-2">
            {older.map((capture) => {
              const outcome = findCaptureEvidenceOutcome(
                capture,
                alert.fingerprint
              )
              return (
                <details
                  key={`${capture.transactionID}-${capture.evaluationID}`}
                  className="group rounded-md border bg-card"
                >
                  <summary className="flex cursor-pointer list-none items-center gap-2 px-3 py-2.5 text-xs text-muted-foreground [&::-webkit-details-marker]:hidden">
                    <ChevronDown className="h-3.5 w-3.5 shrink-0 -rotate-90 transition-transform group-open:rotate-0" />
                    {outcome && (
                      <VerdictBadge
                        verdict={outcome.passed ? "pass" : "fail"}
                      />
                    )}
                    <span>
                      {triggerLabel(capture.trigger)}
                    </span>
                    <span
                      className="ml-auto"
                      title={formatDateTime(capture.capturedAt)}
                    >
                      {formatRelative(capture.capturedAt)}
                    </span>
                  </summary>
                  <div className="border-t px-3 py-3">
                    {outcome ? (
                      isEvidence(outcome.evidence) ? (
                        <EvidenceView
                          evidence={outcome.evidence}
                          passed={outcome.passed}
                        />
                      ) : (
                        <EvidenceDescription
                          entries={orderedEvidenceEntries(outcome.evidence)}
                        />
                      )
                    ) : (
                      <p className="text-sm text-muted-foreground">
                        No evidence recorded.
                      </p>
                    )}
                  </div>
                </details>
              )
            })}
          </div>
        )}
      </div>
    </Section>
  )
}

const EVIDENCE_DETAIL_ORDER: Record<string, number> = {
  asset: 0,
  leftSource: 10,
  leftBalance: 11,
  difference: 20,
  signedDiff: 21,
  tolerance: 22,
  rightSource: 30,
  rightBalance: 31,
}

function orderedEvidenceEntries(evidence: unknown) {
  return evidenceEntries(evidence)
    .map((entry, index) => ({ ...entry, index }))
    .sort(
      (a, b) =>
        (EVIDENCE_DETAIL_ORDER[a.key] ?? (a.key.startsWith("evidence") ? 0 : 100)) -
          (EVIDENCE_DETAIL_ORDER[b.key] ?? (b.key.startsWith("evidence") ? 0 : 100)) || a.index - b.index
    )
    .map(({ key, value }) => ({ key, value }))
}

function EvidenceDescription({
  entries,
}: {
  entries: { key: string; value: string }[]
}) {
  return (
    <DescriptionList>
      {entries.map(({ key, value }) => (
        <Fragment key={key}>
          <DescriptionTerm className="text-muted-foreground">
            {evidenceLabel(key)}
          </DescriptionTerm>
          <DescriptionDetails className="text-sm break-all">
            {value}
          </DescriptionDetails>
        </Fragment>
      ))}
    </DescriptionList>
  )
}

export function ResolutionEvidenceSnapshot({
  evidence,
}: {
  evidence: unknown
}) {
  return (
    <div className="rounded-md border bg-muted/15 p-3">
      <div className="mb-2 text-xs font-medium text-muted-foreground">
        Immutable resolution evidence snapshot
      </div>
      {isEvidence(evidence) ? (
        <EvidenceView evidence={evidence} />
      ) : (
        <EvidenceDescription entries={orderedEvidenceEntries(evidence)} />
      )}
    </div>
  )
}

// ── Action dialog ─────────────────────────────────────────────────────────────
const ACTION_META: Record<
  ActionKind,
  { title: string; desc: string; cta: string }
> = {
  ack: {
    title: "Acknowledge alert",
    desc: "Say you are on it. The alert stays active while the rule keeps failing, and notifications keep flowing.",
    cta: "Acknowledge",
  },
  resolve: {
    title: "Resolve alert",
    desc: "The break is fixed. On a continuous rule the rule runs again first: if the gap is still there, the alert stays open. Add the transactions that fixed it to record a fix by booking.",
    cta: "Resolve",
  },
  accept: {
    title: "Accept alert",
    desc: "The break is known and acceptable for now. Choose what stays accepted; a gap outside it reopens the alert. A continuous alert's acceptance ends at the date below, a periodic one's with its period. A note is required.",
    cta: "Accept",
  },
  snooze: {
    title: "Snooze alert",
    desc: "Mute notifications until a future time. The alert itself stays active.",
    cta: "Snooze",
  },
  unsnooze: {
    title: "Unsnooze alert",
    desc: "Resume notifications and record who lifted the snooze.",
    cta: "Unsnooze",
  },
}

/**
 * An alert an action applies to. periodID tells a continuous alert (which an
 * acceptance must end with expiresAt) from a periodic one; fingerprint and
 * gap let the dialog show and check an acceptance ceiling.
 */
export type AlertActionTarget = {
  id: string
  version?: string
  periodID?: string
  fingerprint?: string
  gap?: string
  gapUnit?: GapUnit
}

export function alertActionTarget(alert: Alert): AlertActionTarget {
  return {
    id: alert.id,
    version: alert.version,
    periodID: alert.periodID,
    fingerprint: alert.fingerprint,
    gap: evidenceGap(alert.evidence),
    gapUnit: gapUnit(alert.evidence),
  }
}

type AcceptChoice = "exact" | "up_to" | "limit" | "margin"

const ACCEPT_CHOICES: Array<{ value: AcceptChoice; label: string; hint: string }> = [
  { value: "exact", label: "Exactly this gap", hint: "Any change in the gap reopens the alert." },
  { value: "up_to", label: "Up to this gap", hint: "A smaller gap on the same side stays accepted, for a gap being cleared." },
  { value: "limit", label: "Up to a limit", hint: "A gap up to the amount you set, on the same side, stays accepted." },
  { value: "margin", label: "Up to the gap plus a margin", hint: "A gap that grows by up to this percentage stays accepted." },
]

export function AlertActionDialog({
  kind,
  targets,
  onClose,
  onDone,
}: {
  kind: ActionKind
  targets: AlertActionTarget[]
  onClose: () => void
  onDone: () => Promise<void> | void
}) {
  const meta = ACTION_META[kind]
  const n = targets.length
  const [note, setNote] = useState("")
  const [refs, setRefs] = useState("")
  const [until, setUntil] = useState(defaultSnoozeUntil())
  // Acceptance window: 30 days by default, 90 at most (RFC 0022).
  const [acceptUntil, setAcceptUntil] = useState(() => defaultLocalDateTime(30))
  const [acceptChoice, setAcceptChoice] = useState<AcceptChoice>("exact")
  const [limitText, setLimitText] = useState("")
  const [marginText, setMarginText] = useState("10")
  const [busy, setBusy] = useState(false)

  // An acceptance needs a note: it is the business reason the gap stays.
  const noteRequired = kind === "accept"
  // A continuous alert's acceptance ends at a date; a periodic one ends with
  // its period, and the server refuses a date for it.
  const continuousTargets = targets.filter((t) => (t.periodID ?? "continuous") === "continuous")
  const askUntil = kind === "accept" && continuousTargets.length > 0
  const acceptWithinWindow =
    !askUntil ||
    (isFuture(acceptUntil) &&
      new Date(acceptUntil).getTime() <= Date.now() + 90 * 24 * 3600 * 1000)
  // A limit is typed in major units of the one alert's asset, on its gap's side.
  const single = n === 1 ? targets[0] : undefined
  const singleAsset = assetOfFingerprint(single?.fingerprint)
  const singleGap = single?.gap
  const singleUnit: GapUnit = single?.gapUnit ?? "minor"
  const showGap = (v: string) => formatGap(v, singleUnit, singleAsset, formatAmount)
  const choices = ACCEPT_CHOICES.filter((c) => c.value !== "limit" || (singleGap !== undefined && singleGap !== "0"))
  const limitMinor = acceptChoice === "limit" ? parseLimit(limitText, singleUnit, singleAsset) : undefined
  const limitValid =
    acceptChoice !== "limit" ||
    (limitMinor !== undefined && singleGap !== undefined && absAtLeast(limitMinor, singleGap))
  const marginPct = Number(marginText)
  const marginBps = Math.round(marginPct * 100)
  const marginValid =
    acceptChoice !== "margin" || (Number.isFinite(marginPct) && marginBps >= 1 && marginBps <= 10_000)
  const ceilingPreview =
    singleGap === undefined
      ? undefined
      : acceptChoice === "margin" && marginValid
        ? ceilingFromMargin(singleGap, marginBps)
        : acceptChoice === "limit" && limitValid && limitMinor
          ? withSignOf(limitMinor, singleGap)
          : acceptChoice === "up_to"
            ? singleGap
            : undefined
  const acceptTermsValid = kind !== "accept" || (limitValid && marginValid)
  const untilFuture = (kind !== "snooze" || isFuture(until)) && acceptWithinWindow
  const valid = (!noteRequired || !!note.trim()) && untilFuture && acceptTermsValid
  const verb =
    kind === "ack"
      ? "acknowledged"
      : kind === "resolve"
        ? "resolved"
        : kind === "accept"
          ? "accepted"
          : kind === "snooze"
            ? "snoozed"
            : "unsnoozed"

  // One idempotency key per distinct request while the dialog is open: sending
  // the same action again after a failure replays it instead of running it twice.
  const [keys] = useState(() => new IdempotencyKeys())

  const applyOne = ({ id, version, periodID, gap }: AlertActionTarget) => {
    const key = (body: unknown) => keys.keyFor([kind, id, body, version])
    if (kind === "ack") {
      const body = { note: note.trim() || undefined }
      return acknowledgeAlert(id, body, version, key(body))
    }
    if (kind === "resolve") {
      const transactionRefs = parseTransactionRefs(refs)
      const body = {
        note: note.trim() || undefined,
        transactionRefs: transactionRefs.length ? transactionRefs : undefined,
      }
      return resolveAlert(id, body, version, key(body))
    }
    if (kind === "accept") {
      const body = {
        note: note.trim(),
        expiresAt:
          (periodID ?? "continuous") === "continuous"
            ? new Date(acceptUntil).toISOString()
            : undefined,
        mode: acceptChoice === "exact" ? undefined : ("up_to" as const),
        limit:
          acceptChoice === "limit" && limitMinor && gap
            ? withSignOf(limitMinor, gap)
            : undefined,
        marginBps: acceptChoice === "margin" ? marginBps : undefined,
      }
      return acceptAlert(id, body, version, key(body))
    }
    if (kind === "unsnooze") return unsnoozeAlert(id, {}, version, key({}))
    const body = {
      until: new Date(until).toISOString(),
      note: note.trim() || undefined,
    }
    return snoozeAlert(id, body, version, key(body))
  }

  const submit = async () => {
    setBusy(true)
    const results = await Promise.allSettled(targets.map(applyOne))
    const ok = results.filter((r) => r.status === "fulfilled").length
    const fail = results.length - ok
    // A stale version means someone else acted on the alert, or a run changed
    // its status or found another gap, since it was loaded. Reload and let the
    // person decide on what they now see, never apply the action on top.
    const conflicts = results.filter(
      (r) => r.status === "rejected" && r.reason instanceof ReconError && r.reason.isConflict
    ).length
    results.forEach((r) => {
      if (r.status === "rejected") {
        const e = r.reason
        // A conflict is expected under concurrency, and a refused transition
        // (a gap still there) is an answer, not a fault.
        const report =
          e instanceof ReconError && (e.isConflict || e.isInvalidTransition) ? log.warn : log.error
        report("alert action failed", {
          kind,
          error:
            e instanceof ReconError
              ? `${e.errorCode}: ${e.message}`
              : e instanceof Error
                ? e.message
                : String(e),
        })
      }
    })
    if (conflicts > 0) {
      const what = conflicts === 1 ? "1 alert" : `${conflicts} alerts`
      toast.warning(`${what} changed since you opened ${conflicts === 1 ? "it" : "them"}`, {
        description:
          "A run found a different gap or changed its status, or someone else acted on it. The latest state is loaded: check the gap, then apply your action again.",
      })
      if (ok > 0) toast.success(`${ok} alert${ok === 1 ? "" : "s"} ${verb}`)
      await onDone()
      return
    }
    const stillFailing = results.filter(
      (r) => r.status === "rejected" && r.reason instanceof ReconError && r.reason.isInvalidTransition
    ).length
    if (kind === "resolve" && stillFailing > 0) {
      toast.warning(
        stillFailing === 1 ? "The gap is still there" : `${stillFailing} alerts still have their gap`,
        {
          description:
            "The rule ran again and still finds the break, so the alert stays open. Book the correction first, or accept the alert if the gap is known.",
        }
      )
      if (ok > 0) {
        toast.success(`${ok} alert${ok === 1 ? "" : "s"} ${verb}`)
        await onDone()
        return
      }
      setBusy(false)
      return
    }
    if (ok === 0) {
      const first = results.find((r) => r.status === "rejected") as
        PromiseRejectedResult | undefined
      toast.error(
        first?.reason instanceof ReconError
          ? first.reason.status === 503
            ? "The ledgers could not be read to check the resolution. Nothing changed; try again."
            : first.reason.message
          : `Failed to ${kind} ${n} alert${n === 1 ? "" : "s"}`
      )
      setBusy(false)
      return
    }
    if (fail > 0) toast.warning(`${ok} ${verb}, ${fail} failed`)
    else toast.success(`${ok} alert${ok === 1 ? "" : "s"} ${verb}`)
    await onDone()
  }

  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (!o && !busy) onClose()
      }}
    >
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {meta.title}
            {n > 1 ? ` · ${n} alerts` : ""}
          </DialogTitle>
          <DialogDescription>{meta.desc}</DialogDescription>
        </DialogHeader>
        <div className="space-y-4 py-1">
          {kind === "resolve" && (
            <div className="space-y-1.5">
              <Label htmlFor="recon-alert-transaction-refs" className="text-sm">
                Booking transaction refs{" "}
                <span className="font-normal text-muted-foreground">
                  — comma-separated, ledger#id or ledger@reference; each is checked before the alert closes
                </span>
              </Label>
              <Input
                id="recon-alert-transaction-refs"
                value={refs}
                onChange={(e) => setRefs(e.target.value)}
                placeholder="payments#1042, payments@fix-2026-12-01"
              />
            </div>
          )}
          {kind === "accept" && (
            <div className="space-y-2">
              <Label className="text-sm">What stays accepted</Label>
              <RadioGroup
                value={acceptChoice}
                onValueChange={(v) => setAcceptChoice(v as AcceptChoice)}
                className="grid gap-1.5"
                aria-label="What stays accepted"
              >
                {choices.map((c) => (
                  <label
                    key={c.value}
                    className={cn(
                      "flex cursor-pointer items-start gap-2.5 rounded-md border bg-background p-2.5 transition-colors",
                      "hover:bg-muted/30 focus-within:border-ring focus-within:ring-2 focus-within:ring-ring/30",
                      acceptChoice === c.value && "border-primary bg-primary/5 ring-1 ring-primary/20"
                    )}
                  >
                    <RadioGroupItem value={c.value} className="mt-0.5" aria-label={c.label} />
                    <span>
                      <span className="block text-sm font-medium">{c.label}</span>
                      <span className="mt-0.5 block text-xs leading-snug text-muted-foreground">{c.hint}</span>
                    </span>
                  </label>
                ))}
              </RadioGroup>
              {acceptChoice === "limit" && singleGap !== undefined && (
                <div className="space-y-1">
                  <Label htmlFor="recon-alert-accept-limit" className="text-sm">
                    Limit{" "}
                    <span className="font-normal text-muted-foreground">
                      — {singleUnit === "bps" ? "basis points" : singleAsset ? singleAsset.split("/")[0] : "units"}, same side as the gap ({showGap(singleGap)})
                    </span>
                  </Label>
                  <Input
                    id="recon-alert-accept-limit"
                    inputMode="decimal"
                    value={limitText}
                    onChange={(e) => setLimitText(e.target.value)}
                    placeholder={showGap(singleGap).replace(/^−/, "").split(" ")[0]}
                  />
                  {limitText && !limitValid && (
                    <p className="text-xs text-destructive-foreground">
                      {singleUnit === "bps"
                        ? "Enter a whole number of basis points, at least the gap."
                        : `Enter an amount at least as large as the gap, with at most ${(singleAsset ?? "").split("/")[1] ?? 0} decimals.`}
                    </p>
                  )}
                </div>
              )}
              {acceptChoice === "margin" && (
                <div className="space-y-1">
                  <Label htmlFor="recon-alert-accept-margin" className="text-sm">
                    Margin <span className="font-normal text-muted-foreground">— % of the gap, 100 at most</span>
                  </Label>
                  <Input
                    id="recon-alert-accept-margin"
                    inputMode="decimal"
                    value={marginText}
                    onChange={(e) => setMarginText(e.target.value)}
                  />
                  {!marginValid && (
                    <p className="text-xs text-destructive-foreground">Enter a percentage between 0.01 and 100.</p>
                  )}
                </div>
              )}
              {ceilingPreview !== undefined && (
                <p className="text-xs text-muted-foreground">
                  Stays accepted while the gap is between 0 and {showGap(ceilingPreview)}.
                </p>
              )}
              {n > 1 && acceptChoice !== "exact" && (
                <p className="text-xs text-muted-foreground">Each alert uses its own gap.</p>
              )}
            </div>
          )}
          {askUntil && (
            <div className="space-y-1.5">
              <Label htmlFor="recon-alert-accept-until" className="text-sm">
                Accepted until{" "}
                <span className="font-normal text-muted-foreground">
                  — 90 days at most
                  {continuousTargets.length < n ? "; periodic alerts end with their period" : ""}
                </span>
              </Label>
              <Input
                id="recon-alert-accept-until"
                type="datetime-local"
                value={acceptUntil}
                onChange={(e) => setAcceptUntil(e.target.value)}
              />
              {!acceptWithinWindow && (
                <p className="text-xs text-destructive-foreground">
                  Pick a date in the future, within 90 days.
                </p>
              )}
            </div>
          )}
          {kind === "snooze" && (
            <div className="space-y-1.5">
              <Label htmlFor="recon-alert-snooze-until" className="text-sm">Snooze until</Label>
              <Input
                id="recon-alert-snooze-until"
                type="datetime-local"
                value={until}
                onChange={(e) => setUntil(e.target.value)}
              />
              {!untilFuture && (
                <p className="text-xs text-destructive-foreground">
                  Must be in the future.
                </p>
              )}
            </div>
          )}
          <div className="space-y-1.5">
            <Label htmlFor="recon-alert-note" className="text-sm">
              Note{" "}
              {noteRequired ? (
                <span className="text-destructive-foreground">*</span>
              ) : (
                <span className="font-normal text-muted-foreground">
                  (optional)
                </span>
              )}
            </Label>
            <Textarea
              id="recon-alert-note"
              value={note}
              onChange={(e) => setNote(e.target.value)}
              rows={3}
              placeholder={
                kind === "accept"
                  ? "Why is this break acceptable?"
                  : kind === "resolve"
                    ? "What fixed the break?"
                    : "Context for the audit trail…"
              }
            />
          </div>
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button onClick={submit} disabled={!valid || busy}>
            {busy && <Loader2 className="mr-1.5 h-4 w-4 animate-spin" />}
            {meta.cta}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// ── helpers ────────────────────────────────────────────────────────────────
function isFuture(ts: string): boolean {
  const t = new Date(ts).getTime()
  return !Number.isNaN(t) && t > Date.now()
}

/** datetime-local value for now + 1 day (local time, no seconds). */
function defaultLocalDateTime(daysAhead: number): string {
  const d = new Date(Date.now() + daysAhead * 24 * 3600 * 1000)
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function defaultSnoozeUntil(): string {
  const d = new Date(Date.now() + 24 * 3600 * 1000)
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** How far the alert's latest failing evidence is from what the rule allows. */

/**
 * The gap the header names: the alert's last failing evidence while it is
 * active, or the gap an acceptance tolerates. A fixed or passing alert has no
 * gap left, though it keeps its last failing evidence.
 */
function headerGap(alert: Alert): string | undefined {
  if (alert.status === "RESOLVED" && alert.resolution?.kind !== "accepted_by_business") return undefined
  return alertEvidenceGap(alert)
}

/** Why a resolved alert is closed, from its resolution kind. */
function closedBecause(alert: Alert): string | undefined {
  switch (alert.resolution?.kind) {
    case "auto":
      return "the rule passed"
    case "fixed_by_booking":
      return "fixed by a booking"
    case "accepted_by_business":
      return "accepted"
    case "not_reported":
      return "no longer reported"
    case "rule_deleted":
      return "rule deleted"
  }
  return undefined
}

/**
 * What an acceptance covers, as the server applies it: the gap accepted, the
 * ceiling of an up-to acceptance, and when it ends. An acceptance past its
 * date is shown as expired before the sweep reopens the alert.
 */
function AcceptanceTerms({ alert }: { alert: Alert }) {
  const r = alert.resolution
  if (!r) return null
  const asset = assetOfFingerprint(alert.fingerprint)
  const unit = gapUnit(r.evidenceSnapshot ?? alert.evidence)
  const show = (v: string) => formatGap(v, unit, asset, formatAmount)
  const accepted = r.acceptedAmount ?? evidenceGap(r.evidenceSnapshot)
  const ceiling = r.acceptLimit ?? accepted
  const expired = acceptanceExpired(r.expiresAt)
  const covers =
    accepted === undefined
      ? "The gap at the time of acceptance"
      : r.acceptMode === "up_to"
        ? `Any gap between 0 and ${show(ceiling ?? accepted)}${
            r.acceptMarginBps ? ` (the gap accepted, ${show(accepted)}, plus ${r.acceptMarginBps / 100} %)` : r.acceptLimit ? " (a limit)" : ""
          }`
        : `Exactly ${show(accepted)}`
  return (
    <Section title="Acceptance">
      <div className="space-y-1.5 text-sm">
        <p>
          <span className="text-muted-foreground">Stays accepted for: </span>
          {covers}
        </p>
        <p>
          <span className="text-muted-foreground">Ends: </span>
          {r.expiresAt ? (
            <>
              {new Date(r.expiresAt).toLocaleString()}
              {expired && (
                <span className="ml-2 rounded-sm bg-amber-500/15 px-1.5 py-0.5 text-xs font-medium text-amber-foreground">
                  Expired: the next scheduler tick reopens it
                </span>
              )}
            </>
          ) : (
            "with the period"
          )}
        </p>
        <p className="text-xs text-muted-foreground">
          A failing run with a gap outside these terms, or after the end date, reopens the alert.
        </p>
      </div>
    </Section>
  )
}
