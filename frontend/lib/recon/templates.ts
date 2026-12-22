import type {
  BalanceEquationTerm,
  EvidenceSource,
  FormRule,
  FormTemplateKind,
  NamedSource,
  RateBounds,
  Rule,
  TemplateKind,
} from "./types"
import { formatAccountLimit, formatAmount, formatTolerances } from "./display.ts"

export const SOURCE_ID_PATTERN = /^[A-Za-z][A-Za-z0-9_-]{0,63}$/
export const UNSIGNED_INTEGER_PATTERN = /^(0|[1-9][0-9]{0,77})$/
export const SIGNED_SAFE_INTEGER_PATTERN = /^-?[1-9][0-9]*$/
export const DECIMAL_PATTERN = /^(0|[1-9][0-9]*)(\.[0-9]{1,18})?$/
export const TEMPLATE_META: Record<
  TemplateKind,
  { label: string; blurb: string }
> = {
  balance_equation: {
    label: "Balance equation",
    blurb:
      "A signed equation across 2–32 named sources must net to zero within tolerance.",
  },
  exchange_rate_bounds: {
    label: "Exchange-rate bounds",
    blurb:
      "The exact quote-major-units per base-major-unit rate must stay inside inclusive bounds.",
  },
  source_consensus: {
    label: "Source consensus",
    blurb:
      "Every named source must be present and the widest observed spread must stay within tolerance.",
  },
  balance_bounds: {
    label: "Balance bounds",
    blurb:
      "One account set's balance must stay inside inclusive per-asset limits, in minor units.",
  },
  coverage_ratio_bounds: {
    label: "Coverage-ratio bounds",
    blurb:
      "The exact ratio between named numerator and denominator portfolios must stay inside inclusive bounds.",
  },
  account_differences: {
    label: "Account differences",
    blurb:
      "Each account of one set must stay within its limit, checked alone: opposite gaps never cancel out.",
  },
}

export const TEMPLATE_KINDS = Object.keys(
  TEMPLATE_META
) as TemplateKind[]

const FORM_KINDS: ReadonlySet<string> = new Set<FormTemplateKind>([
  "balance_equation",
  "exchange_rate_bounds",
  "source_consensus",
  "coverage_ratio_bounds",
  "balance_bounds",
])

/** Whether the rule form can edit or duplicate this rule. */
export function hasRuleForm(rule: Rule): rule is FormRule {
  return FORM_KINDS.has(rule.templateKind)
}

/** A kind this build does not know — a retired one on an old record — reads as itself. */
export function templateLabel(kind: string): string {
  return kind in TEMPLATE_META
    ? TEMPLATE_META[kind as TemplateKind].label
    : kind
}

export function describeAnyRule(rule: Rule): string {
  return describeRule(rule)
}

export function sourceName(
  source: Pick<NamedSource | EvidenceSource, "id" | "label">
): string {
  return source.label?.trim() || source.id
}

export function effectiveSourceKind(
  source: NamedSource
): "ledger" | "account_metadata" {
  return source.kind ?? "ledger"
}

export function isExplicitRate(
  rate: RateBounds
): rate is { min: string; max: string } {
  return "min" in rate
}

function decimalParts(value: string): [string, string] {
  const [whole, fraction = ""] = value.split(".")
  return [whole!.replace(/^0+(?=\d)/, ""), fraction]
}

/** Compare valid plain-decimal strings without converting them to Number. */
export function compareDecimalStrings(a: string, b: string): number {
  const [aw, af] = decimalParts(a)
  const [bw, bf] = decimalParts(b)
  if (aw.length !== bw.length) return aw.length < bw.length ? -1 : 1
  if (aw !== bw) return aw < bw ? -1 : 1
  const width = Math.max(af.length, bf.length)
  const ap = af.padEnd(width, "0")
  const bp = bf.padEnd(width, "0")
  return ap === bp ? 0 : ap < bp ? -1 : 1
}

function signedTerm(name: string, coefficient: number, first: boolean): string {
  const negative = coefficient < 0
  const magnitude = Math.abs(coefficient)
  const value = `${magnitude === 1 ? "" : `${magnitude} × `}${name}`
  if (first) return negative ? `−${value}` : value
  return `${negative ? "−" : "+"} ${value}`
}

export function readableTerms(
  sources: NamedSource[],
  terms: BalanceEquationTerm[]
): string {
  const byId = new Map(sources.map((source) => [source.id, source]))
  return terms
    .map((term, index) =>
      signedTerm(
        sourceName(byId.get(term.source) ?? { id: term.source }),
        term.coefficient,
        index === 0
      )
    )
    .join(" ")
}

export function describeRule(rule: Rule): string {
  switch (rule.templateKind) {
    case "balance_equation": {
      const spec = rule.templateSpec
      return `${readableTerms(spec.sources, spec.terms)} = 0 · ${formatTolerances(spec.tolerances, spec.sources[0]?.asset === "*")}`
    }
    case "exchange_rate_bounds": {
      const spec = rule.templateSpec
      const byId = new Map(spec.sources.map((source) => [source.id, source]))
      const base = sourceName(
        byId.get(spec.baseSource) ?? { id: spec.baseSource }
      )
      const quote = sourceName(
        byId.get(spec.quoteSource) ?? { id: spec.quoteSource }
      )
      const bounds = isExplicitRate(spec.rate)
        ? `${spec.rate.min} ≤ rate ≤ ${spec.rate.max}`
        : `target ${spec.rate.target} ± ${spec.rate.toleranceBps} bps`
      return `${quote} per ${base} · ${bounds}`
    }
    case "source_consensus": {
      const spec = rule.templateSpec
      return `highest − lowest balance · ${formatTolerances(spec.tolerances, spec.sources[0]?.asset === "*")}`
    }
    case "coverage_ratio_bounds": {
      const spec = rule.templateSpec
      const numerator = readableTerms(spec.sources, spec.numeratorTerms)
      const denominator = readableTerms(spec.sources, spec.denominatorTerms)
      const bounds = isExplicitRate(spec.ratio)
        ? `${spec.ratio.min} ≤ ratio ≤ ${spec.ratio.max}`
        : `target ${spec.ratio.target} ± ${spec.ratio.toleranceBps} bps`
      return `(${numerator}) ÷ (${denominator}) · ${bounds}`
    }
    case "balance_bounds": {
      const spec = rule.templateSpec
      const assets = Object.keys(spec.bounds).sort()
      const shown = assets.slice(0, 3)
      const ranges = shown.map((asset) => {
        const { min, max } = spec.bounds[asset] ?? {}
        const body =
          min !== undefined && max !== undefined
            ? `${formatAmount(min, asset)} … ${formatAmount(max, asset)}`
            : min !== undefined
              ? `≥ ${formatAmount(min, asset)}`
              : `≤ ${formatAmount(max, asset)}`
        return `balance ${body}`
      })
      const more = assets.length - shown.length
      return `${sourceName(spec.source)} within ${ranges.join(" · ")}${more > 0 ? ` · +${more} more` : ""}`
    }
    case "account_differences": {
      const { accounts, limit, alertPer, maxAlerts } = rule.templateSpec
      return `each account of ${sourceName(accounts)} · ${formatAccountLimit(limit, accounts.asset)} · one alert per ${alertPer ?? "rule"}${maxAlerts ? ` · at most ${maxAlerts} opened per evaluation` : ""}`
    }
  }
}

export function backendSourcePath(
  validation: string | undefined,
  index: number
): string | undefined {
  return backendFieldPath(validation, `sources[${index}]`)
}

/** Return one backend validation message when it names the supplied machine path. */
export function backendFieldPath(
  validation: string | undefined,
  path: string
): string | undefined {
  if (!validation || !path) return undefined
  return validation.includes(path) ? validation : undefined
}

/**
 * The data ledger a 400 names when a source reads a ledger that does not
 * exist: `data ledger not found: "<name>"`, the name quoted by Go's %q.
 */
export function missingLedgerName(
  validation: string | undefined
): string | undefined {
  const match = validation?.match(/data ledger not found: ("(?:[^"\\]|\\.)*")/)
  if (!match) return undefined
  try {
    return JSON.parse(match[1]) as string
  } catch {
    return undefined
  }
}

/**
 * The error for a source's ledger field. The 400 names the ledger, not the
 * source, so every source that reads that ledger shows it.
 */
export function backendLedgerError(
  validation: string | undefined,
  ledger: string
): string | undefined {
  if (!ledger || missingLedgerName(validation) !== ledger) return undefined
  return `Ledger "${ledger}" does not exist.`
}

/** Validation details are preferred, but older wrappers may only preserve errorMessage. */
/**
 * The line the form's summary shows for a 400: the missing ledger in plain
 * words, else the server's text as sent.
 */
export function serverValidationSummary(validation: string | undefined): string | undefined {
  const ledger = missingLedgerName(validation)
  return ledger === undefined ? validation : `Ledger "${ledger}" does not exist.`
}

export function backendValidationText(
  error: { details?: string; message: string } | null | undefined
): string | undefined {
  return error?.details ?? error?.message
}
