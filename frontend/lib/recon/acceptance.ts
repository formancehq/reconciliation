/**
 * Acceptance terms of an alert, computed the way the server does it: amounts
 * are signed integers in minor units, never floats (RFC 0022).
 */

/** Evidence keys that hold a template's signed gap, as the server reads them. */
const GAP_KEYS = ["residual", "excursion", "spread", "excursionBps"] as const

/**
 * The unit of an alert's gap: minor units of its asset, or basis points for
 * an exchange rate, whose gap is a distance to its band.
 */
export type GapUnit = "minor" | "bps"

export function gapUnit(evidence: unknown): GapUnit {
  const e = evidence && typeof evidence === "object" ? (evidence as Record<string, unknown>) : {}
  return typeof e.excursionBps === "string" ? "bps" : "minor"
}

/** The signed gap an alert's evidence reports, in minor units, or undefined. */
export function alertGap(evidence: unknown): string | undefined {
  if (!evidence || typeof evidence !== "object") return undefined
  const e = evidence as Record<string, unknown>
  // One account's alert: its gap is its whole balance, as the server reads it.
  if (e.operation === "account_difference")
    return typeof e.balance === "string" && /^-?\d+$/.test(e.balance) ? e.balance : undefined
  for (const k of GAP_KEYS) {
    const v = e[k]
    if (typeof v === "string" && /^-?\d+$/.test(v)) return v
  }
  return undefined
}

/**
 * Whether the server takes an acceptance of this alert. It refuses the one
 * alert of a whole set of accounts: it names none of them, so nobody could
 * tell what the acceptance covers.
 */
export function canAccept(alert: { evidence?: unknown }): boolean {
  const e = alert.evidence
  return !(e && typeof e === "object" && (e as Record<string, unknown>).operation === "account_differences")
}

/** The asset of an "asset:USD/2|…" fingerprint, or undefined. */
export function assetOfFingerprint(fingerprint: string | undefined): string | undefined {
  const m = /(?:^|\|)asset:([^|]+)/.exec(fingerprint ?? "")
  return m?.[1]
}

function precisionOf(asset: string | undefined): number {
  const p = (asset ?? "").split("/")[1]
  return p && /^\d+$/.test(p) ? Number(p) : 0
}

/**
 * Converts a magnitude typed in major units ("100" or "100.50") to minor
 * units of the asset, as a positive integer string. Returns undefined for a
 * malformed value or one with more decimals than the asset has.
 */
export function majorToMinor(text: string, asset: string | undefined): string | undefined {
  const t = text.trim().replace(/,/g, "")
  const precision = precisionOf(asset)
  const m = /^(\d+)(?:\.(\d+))?$/.exec(t)
  if (!m) return undefined
  const fraction = m[2] ?? ""
  if (fraction.length > precision) return undefined
  const digits = (m[1] + fraction.padEnd(precision, "0")).replace(/^0+(?=\d)/, "")
  return digits
}

/** Gives a positive magnitude the sign of the gap. */
export function withSignOf(magnitude: string, gap: string): string {
  return gap.startsWith("-") && magnitude !== "0" ? `-${magnitude}` : magnitude
}

/**
 * The ceiling of an up_to acceptance of gap plus marginBps, rounded towards
 * the gap, as the server computes it.
 */
export function ceilingFromMargin(gap: string, marginBps: number): string {
  const negative = gap.startsWith("-")
  const abs = BigInt(negative ? gap.slice(1) : gap)
  const ceiling = (abs * BigInt(10_000 + marginBps)) / BigInt(10_000)
  return negative && ceiling !== BigInt(0) ? `-${ceiling}` : ceiling.toString()
}

/** Whether |a| >= |b|, for signed integer strings. */
export function absAtLeast(a: string, b: string): boolean {
  const abs = (s: string) => BigInt(s.startsWith("-") ? s.slice(1) : s)
  return abs(a) >= abs(b)
}

/** Whether an acceptance is past its expiresAt. */
export function acceptanceExpired(expiresAt: string | undefined, now = Date.now()): boolean {
  return !!expiresAt && new Date(expiresAt).getTime() <= now
}

/** Formats a signed gap in its unit: "−45.00 USD" or "−68 bps". */
export function formatGap(value: string, unit: GapUnit, asset: string | undefined, format: (v: string, a?: string) => string): string {
  if (unit === "bps") return `${value.startsWith("-") ? "−" : ""}${value.replace(/^-/, "")} bps`
  return format(value, asset)
}

/** Parses a limit typed by a person, in the gap's unit, to a positive integer string. */
export function parseLimit(text: string, unit: GapUnit, asset: string | undefined): string | undefined {
  if (unit === "bps") {
    const t = text.trim()
    return /^\d+$/.test(t) ? t.replace(/^0+(?=\d)/, "") : undefined
  }
  return majorToMinor(text, asset)
}
