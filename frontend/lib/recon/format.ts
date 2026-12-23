/**
 * Presentation helpers for the recon UI: enum → badge/label metadata, safe
 * timestamp formatting (recon emits `0001-01-01T00:00:00Z` zero-times for some
 * derived records), a human summary of a rule's `templateSpec`, and evidence
 * flattening. Kept framework-free (no JSX) so any view can import it.
 */
import type {
  AlertStatus,
  PeriodType,
  EvaluationResult,
  Severity,
  Verdict,
} from "./common"
import { captureEvidenceOutcomes, outcomeGap } from "./captureEvidence.ts"
import { formatAmount } from "./display.ts"

/** Any valid `@workspace/ui` Badge variant we use. */
export type BadgeVariant =
  | "primary"
  | "secondary"
  | "outline"
  | "valid"
  | "destructive"
  | "info"
  | "warning"
  | "amber"
  | "orange"
  | "red"
  | "sky"
  | "blue"
  | "green"
  | "zinc"

export interface EnumMeta {
  label: string
  variant: BadgeVariant
}

// ── Severity ────────────────────────────────────────────────────────────────
export const SEVERITY_ORDER: Severity[] = [
  "critical",
  "high",
  "medium",
  "low",
  "info",
]

export const SEVERITY_META: Record<Severity, EnumMeta> = {
  critical: { label: "Critical", variant: "destructive" },
  high: { label: "High", variant: "orange" },
  medium: { label: "Medium", variant: "amber" },
  low: { label: "Low", variant: "sky" },
  info: { label: "Info", variant: "info" },
}

// ── Alert status ────────────────────────────────────────────────────────────
export const STATUS_META: Record<AlertStatus, EnumMeta> = {
  OPEN: { label: "Open", variant: "warning" },
  ACKNOWLEDGED: { label: "Acknowledged", variant: "info" },
  ACCEPTED: { label: "Accepted", variant: "sky" },
  RESOLVED: { label: "Resolved", variant: "valid" },
}

// ── Verdict / evaluation result ─────────────────────────────────────────────
export const VERDICT_META: Record<Verdict, EnumMeta> = {
  pass: { label: "Pass", variant: "valid" },
  fail: { label: "Fail", variant: "destructive" },
  error: { label: "Error", variant: "amber" },
}

export const RESULT_META: Record<EvaluationResult, EnumMeta> = {
  PASS: { label: "Pass", variant: "valid" },
  FAIL: { label: "Fail", variant: "destructive" },
  ERROR: { label: "Error", variant: "amber" },
}


// ── Period type ───────────────────────────────────────────────────────────────
export const PERIOD_TYPE_META: Record<PeriodType, { label: string }> = {
  continuous: { label: "Continuous" },
  daily: { label: "Daily" },
  weekly: { label: "Weekly" },
  monthly: { label: "Monthly" },
}

// ── Timestamps ──────────────────────────────────────────────────────────────
/** Recon emits the Go zero time for some derived records; treat as "no value". */
export function isZeroTime(ts: string | undefined | null): boolean {
  return !ts || ts.startsWith("0001-01-01") || ts.startsWith("0000")
}

export function formatDateTime(ts: string | undefined | null): string {
  if (isZeroTime(ts)) return "—"
  const d = new Date(ts as string)
  if (Number.isNaN(d.getTime())) return "—"
  return d.toLocaleString(undefined, {
    year: "numeric",
    month: "short",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  })
}

/** Compact relative time ("just now", "5m ago", "3h ago", "2d ago"). */
export function formatRelative(ts: string | undefined | null): string {
  if (isZeroTime(ts)) return "—"
  const d = new Date(ts as string)
  if (Number.isNaN(d.getTime())) return "—"
  const diffMs = Date.now() - d.getTime()
  const s = Math.round(diffMs / 1000)
  if (s < 0) return "in the future"
  if (s < 45) return "just now"
  const m = Math.round(s / 60)
  if (m < 60) return `${m}m ago`
  const h = Math.round(m / 60)
  if (h < 24) return `${h}h ago`
  const days = Math.round(h / 24)
  if (days < 30) return `${days}d ago`
  return formatDateTime(ts)
}

// ── templateSpec → human summary ─────────────────────────────────────────────
type Query = Record<string, unknown> | undefined

/** Best-effort one-liner for a go-libs `$match` query selector. */
export function summarizeQuery(query: Query): string {
  if (!query || typeof query !== "object") return "*"
  const m = (query as Record<string, unknown>).$match as
    Record<string, unknown> | undefined
  if (m) {
    const addr = m.address
    if (typeof addr === "string") return addr
    const key = Object.keys(m)[0]
    return key ? `${key}=${String(m[key])}` : "*"
  }
  if (Array.isArray((query as Record<string, unknown>).$and))
    return "(compound $and)"
  if (Array.isArray((query as Record<string, unknown>).$or))
    return "(compound $or)"
  return "*"
}

// ── Evidence ─────────────────────────────────────────────────────────────────
/** Evidence keys that are noise in a key/value list (shown elsewhere / verbose). */
const EVIDENCE_SKIP = new Set([
  "fingerprint",
  "passed",
  "evaluationId",
])

const EVIDENCE_LABELS: Record<string, string> = {
  // A summary the server keeps instead of evidence larger than the ledger
  // stores in one value (4 KiB per outcome): the scalars of the evidence, with
  // the digest and size of the full one. A capture's (12 KiB) has the result of
  // each outcome instead.
  evidenceTruncated: "Evidence summarised",
  evidenceDigest: "Full evidence digest",
  evidenceBytes: "Full evidence size",
  outcomesOmitted: "Other outcomes, not listed",
}

/** Convert wire-level evidence keys into the reconciliation vocabulary shown to users. */
export function evidenceLabel(key: string): string {
  const known = EVIDENCE_LABELS[key]
  if (known) return known
  if (key.includes(":")) return key // a fingerprint
  const words = key
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .replace(/[_-]+/g, " ")
  return words.charAt(0).toUpperCase() + words.slice(1)
}

/** Flatten an evidence object into label/value rows for display (skips noise). */
export function evidenceEntries(
  evidence: unknown
): Array<{ key: string; value: string }> {
  if (!evidence || typeof evidence !== "object" || Array.isArray(evidence))
    return []
  const record = evidence as Record<string, unknown>
  const amounts = summarisedAmountKeys(record)
  return Object.entries(record)
    .filter(([key]) => !EVIDENCE_SKIP.has(key))
    .flatMap(([key, value]): Array<[string, unknown]> =>
      key === "outcomes" && record.evidenceTruncated === true
        ? captureEvidenceOutcomes(record).map((o) => [
            o.fingerprint,
            [o.passed ? "Passed" : "Failed", outcomeGap(o.evidence)].filter(Boolean).join(" · "),
          ])
        : [[key, value]]
    )
    .map(([key, value]) => ({
      key,
      value:
        key === "evidenceTruncated"
          ? `Yes: too large to keep in full, ${Array.isArray(record.outcomes) ? "each result and its gap" : "gap" in record ? "the gap" : "top-level values"} shown`
          : key === "evidenceBytes"
            ? `${String(value)} bytes`
            : amounts.has(key) && typeof value === "string"
              ? `${formatAmount(value, record.asset as string)} (${value} in minor units)`
              : typeof value === "object"
                ? JSON.stringify(value)
                : String(value),
    }))
    .sort((a, b) => truncationRank(a.key) - truncationRank(b.key))
}

/**
 * The amount fields of a summarised evidence, by operation: integers in the
 * asset's minor units, shown in the asset's unit like the typed views do. A
 * ratio template's tolerance is in basis points, so only the operations whose
 * fields are all amounts are listed. A full evidence renders through its typed
 * view and is left as it is here.
 */
const SUMMARY_AMOUNT_KEYS: Record<string, string[]> = {
  balance_equation: ["residual", "absoluteResidual", "tolerance"],
  source_consensus: ["spread", "minimumBalance", "maximumBalance", "tolerance"],
  balance_bounds: ["excursion"],
}

function summarisedAmountKeys(record: Record<string, unknown>): Set<string> {
  if (record.evidenceTruncated !== true || typeof record.asset !== "string") return new Set()
  return new Set(["gap", ...(SUMMARY_AMOUNT_KEYS[String(record.operation)] ?? [])])
}

/** Puts the truncation notice first, so a cut list never drops it. */
function truncationRank(key: string): number {
  return key === "evidenceTruncated" ? 0 : key === "evidenceBytes" || key === "evidenceDigest" ? 1 : 2
}

/** True for the summary the server keeps in place of evidence too large to store. */
export function isTruncatedEvidence(evidence: unknown): boolean {
  return (
    !!evidence &&
    typeof evidence === "object" &&
    (evidence as Record<string, unknown>).evidenceTruncated === true
  )
}

export interface EvidenceGroup {
  fingerprint?: string
  passed?: boolean
  evidence?: unknown
  rows: Array<{ key: string; value: string }>
}

/**
 * Normalize capture/evaluation evidence into displayable groups. Captures carry
 * an array of per-fingerprint results (`[{ fingerprint, passed, evidence }]`);
 * alerts carry a single flat evidence object. Handle both.
 */
export function evidenceGroups(evidence: unknown): EvidenceGroup[] {
  if (!evidence) return []
  if (Array.isArray(evidence)) {
    return (evidence as Array<Record<string, unknown>>).map((e) => {
      const raw = e.evidence ?? e
      const v2 =
        !!raw &&
        typeof raw === "object" &&
        !Array.isArray(raw) &&
        (raw as Record<string, unknown>).schemaVersion === 2
      return {
        fingerprint:
          typeof e.fingerprint === "string" ? e.fingerprint : undefined,
        passed: typeof e.passed === "boolean" ? e.passed : undefined,
        ...(v2 ? { evidence: raw } : {}),
        rows: evidenceEntries(raw),
      }
    })
  }
  if (typeof evidence === "object") {
    const v2 =
      !Array.isArray(evidence) &&
      (evidence as Record<string, unknown>).schemaVersion === 2
    return [{ ...(v2 ? { evidence } : {}), rows: evidenceEntries(evidence) }]
  }
  return []
}

/** The label of what ran an evaluation: a schedule, a person, or the check of a resolution. */
export function triggerLabel(trigger: string | undefined): string {
  if (trigger === "manual") return "Manual"
  if (trigger === "resolve") return "Resolution check"
  return "Scheduled"
}
