import { AlertTriangle, CheckCircle2, XCircle } from "lucide-react"
import { Card } from "@/components/ui/card"
import type {
  BalanceEquationEvidenceSource,
  CoveragePortfolio,
  EvidenceSource,
  Evidence,
  Rational,
} from "@/lib/recon"
import { sourceName } from "@/lib/recon/templates"
import { formatAccountLimit, formatAmount } from "@/lib/recon/display"
import { isTruncatedEvidence } from "@/lib/recon/format"

export function isEvidence(value: unknown): value is Evidence {
  if (
    !isRecord(value) ||
    value.schemaVersion !== 2 ||
    typeof value.operation !== "string"
  )
    return false
  if (value.operation === "balance_equation") {
    return (
      Array.isArray(value.sources) &&
      value.sources.every(isEquationSource) &&
      strings(value, [
        "asset",
        "residual",
        "absoluteResidual",
        "tolerance"
      ])
    )
  }
  if (value.operation === "exchange_rate_bounds") {
    return (
      isEvidenceSource(value.base) &&
      isEvidenceSource(value.quote) &&
      isBounds(value.effectiveBounds) &&
      optionalRational(value.observedRate) &&
      true
    )
  }
  if (value.operation === "source_consensus") {
    return (
      Array.isArray(value.sources) &&
      value.sources.every(isEvidenceSource) &&
      Array.isArray(value.missingSources) &&
      value.missingSources.every((source) => typeof source === "string") &&
      strings(value, [
        "asset",
        "minimumSource",
        "minimumBalance",
        "maximumSource",
        "maximumBalance",
        "spread",
        "tolerance"
      ])
    )
  }
  if (value.operation === "coverage_ratio_bounds") {
    return (
      isPortfolio(value.numerator) &&
      isPortfolio(value.denominator) &&
      isBounds(value.effectiveBounds) &&
      optionalRational(value.observedRatio) &&
      strings(value, ["asset"])
    )
  }
  if (value.operation === "balance_bounds") {
    return (
      isEvidenceSource(value.source) &&
      isRecord(value.effectiveBounds) &&
      strings(value, ["asset", "excursion"])
    )
  }
  if (value.operation === "account_differences") {
    return (
      isRecord(value.source) &&
      strings(value.source, ["id", "ledger"]) &&
      isRecord(value.limit) &&
      strings(value, ["asset", "withinPositive", "withinNegative", "abovePositive", "aboveNegative"]) &&
      ["accountsRead", "accountsOk", "accountsWithin", "accountsAbove", "accountsUnreadable"].every(
        (key) => typeof value[key] === "number"
      )
    )
  }
  if (value.operation === "account_difference") {
    return (
      strings(value, ["ledger", "account", "asset", "balance", "state"]) &&
      (value.limit === undefined || isRecord(value.limit)) &&
      (value.context === undefined ||
        (isRecord(value.context) && Object.values(value.context).every(isRecord)))
    )
  }
  return false
}

export function EvidenceView({
  evidence,
  compact = false,
  passed,
}: {
  evidence: unknown
  compact?: boolean
  passed?: boolean
}) {
  if (!isEvidence(evidence))
    return <StructuredEvidenceFallback evidence={evidence} />
  const outcomePassed = passed ?? inferEvidencePassed(evidence)
  switch (evidence.operation) {
    case "balance_equation":
      return (
        <BalanceEquationEvidence
          evidence={evidence}
          passed={outcomePassed}
          compact={compact}
        />
      )
    case "exchange_rate_bounds":
      return (
        <ExchangeRateEvidence
          evidence={evidence}
          passed={outcomePassed}
          compact={compact}
        />
      )
    case "source_consensus":
      return (
        <SourceConsensusEvidence
          evidence={evidence}
          passed={outcomePassed}
          compact={compact}
        />
      )
    case "coverage_ratio_bounds":
      return (
        <CoverageRatioEvidence
          evidence={evidence}
          passed={outcomePassed}
          compact={compact}
        />
      )
    case "balance_bounds":
      return (
        <BalanceBoundsEvidence
          evidence={evidence}
          passed={outcomePassed}
          compact={compact}
        />
      )
    case "account_differences":
      return (
        <AccountDifferencesEvidence
          evidence={evidence}
          passed={outcomePassed}
          compact={compact}
        />
      )
    case "account_difference":
      return (
        <AccountDifferenceEvidence
          evidence={evidence}
          passed={outcomePassed}
          compact={compact}
        />
      )
  }
}

type EvidenceOf<Operation extends Evidence["operation"]> = Extract<
  Evidence,
  { operation: Operation }
>

interface OperationEvidenceProps<Operation extends Evidence["operation"]> {
  evidence: EvidenceOf<Operation>
  passed: boolean
  compact: boolean
}

export function BalanceEquationEvidence({
  evidence,
  passed,
  compact,
}: OperationEvidenceProps<"balance_equation">) {
  return (
    <EvidenceShell
      title="Balance equation"
      summary={`Off by ${formatAmount(evidence.absoluteResidual, evidence.asset)} · tolerance ${formatAmount(evidence.tolerance, evidence.asset)}`}
      passed={passed}
      verdict={`The signed equation ${passed ? "balances" : "does not balance"} within tolerance.`}
      compact={compact}
    >
      <SourceTable sources={evidence.sources} equation compact={compact} />
      <MetricGrid
        metrics={[
          ["Residual (signed)", formatAmount(evidence.residual, evidence.asset)],
          ["Off by", formatAmount(evidence.absoluteResidual, evidence.asset)],
          ["Tolerance", formatAmount(evidence.tolerance, evidence.asset)],
        ]}
      />
    </EvidenceShell>
  )
}

export function ExchangeRateEvidence({
  evidence,
  passed,
  compact,
}: OperationEvidenceProps<"exchange_rate_bounds">) {
  return (
    <EvidenceShell
      title="Exchange-rate bounds"
      summary="quote major units per base major unit"
      passed={passed}
      verdict={
        evidence.undefinedReason
          ? "Failed control: the quote-per-base rate is undefined."
          : `${passed ? "Pass" : "Fail"}: the exact quote-per-base rate ${passed ? "is" : "is not"} inside the inclusive bounds.`
      }
      compact={compact}
    >
      <div className="grid gap-2 sm:grid-cols-2">
        <SnapshotCard role="Base source" source={evidence.base} />
        <SnapshotCard role="Quote source" source={evidence.quote} />
      </div>
      {evidence.undefinedReason ? (
        <ControlFailure>
          {evidence.undefinedReason === "base_source_missing"
            ? "The base source reports nothing for its asset. A missing source fails the control instead of reading as zero."
            : evidence.undefinedReason === "quote_source_missing"
              ? "The quote source reports nothing for its asset. A missing source fails the control instead of reading as zero."
              : "Observed rate is undefined because the base source balance is zero."}
        </ControlFailure>
      ) : (
        <MetricGrid
          metrics={[
            ["Observed rate", rationalDecimal(evidence.observedRate)],
            ["Inclusive minimum", evidence.effectiveBounds.min],
            ["Inclusive maximum", evidence.effectiveBounds.max],
            ...(evidence.excursionBps && evidence.excursionBps !== "0"
              ? [[
                  evidence.excursionBps.startsWith("-") ? "Below the band by" : "Above the band by",
                  `${evidence.excursionBps.replace(/^-/, "")} bps`,
                ] as [string, string]]
              : []),
          ]}
        />
      )}
    </EvidenceShell>
  )
}

export function SourceConsensusEvidence({
  evidence,
  passed,
  compact,
}: OperationEvidenceProps<"source_consensus">) {
  const missing = new Set(evidence.missingSources)
  return (
    <EvidenceShell
      title="Source consensus"
      summary={`Sources apart by ${formatAmount(evidence.spread, evidence.asset)} · tolerance ${formatAmount(evidence.tolerance, evidence.asset)}`}
      passed={passed}
      verdict={`${passed ? "Pass" : "Fail"}: ${passed ? "every source is present and the widest spread is within tolerance" : "the all-sources consensus control is not satisfied"}.`}
      compact={compact}
    >
      {evidence.missingSources.length > 0 && (
        <ControlFailure>
          Missing sources:{" "}
          {evidence.missingSources
            .map((id) => displaySourceId(evidence.sources, id))
            .join(", ")}
          . Missing records fail the control and are not treated as healthy
          zeroes.
        </ControlFailure>
      )}
      <SourceTable
        sources={evidence.sources}
        missing={missing}
        minimumSource={evidence.minimumSource}
        maximumSource={evidence.maximumSource}
        compact={compact}
      />
      <MetricGrid
        metrics={[
          [
            "Minimum source",
            displaySourceId(evidence.sources, evidence.minimumSource),
          ],
          ["Minimum balance", formatAmount(evidence.minimumBalance, evidence.asset)],
          [
            "Maximum source",
            displaySourceId(evidence.sources, evidence.maximumSource),
          ],
          ["Maximum balance", formatAmount(evidence.maximumBalance, evidence.asset)],
          ["Apart by", formatAmount(evidence.spread, evidence.asset)],
          ["Tolerance", formatAmount(evidence.tolerance, evidence.asset)],
        ]}
      />
    </EvidenceShell>
  )
}

export function CoverageRatioEvidence({
  evidence,
  passed,
  compact,
}: OperationEvidenceProps<"coverage_ratio_bounds">) {
  return (
    <EvidenceShell
      title="Coverage-ratio bounds"
      summary={evidence.asset}
      passed={passed}
      verdict={
        evidence.undefinedReason
          ? "Failed control: the coverage ratio is undefined."
          : `${passed ? "Pass" : "Fail"}: the exact portfolio ratio ${passed ? "is" : "is not"} inside the inclusive bounds.`
      }
      compact={compact}
    >
      <div className="grid gap-3 lg:grid-cols-2">
        <Portfolio
          title="Numerator portfolio"
          portfolio={evidence.numerator}
          asset={evidence.asset}
          compact={compact}
        />
        <Portfolio
          title="Denominator portfolio"
          portfolio={evidence.denominator}
          asset={evidence.asset}
          compact={compact}
        />
      </div>
      {evidence.undefinedReason ? (
        <ControlFailure>
          {evidence.undefinedReason === "source_missing"
            ? `These sources report nothing for ${evidence.asset}: ${(evidence.missingSources ?? []).join(", ")}. A missing source fails the control instead of reading as zero, because a missing liability would raise the ratio.`
            : evidence.undefinedReason === "denominator_total_negative"
              ? "The denominator portfolio is negative, so the ratio has no coverage meaning."
              : "Observed ratio is undefined because the denominator portfolio totals zero."}
        </ControlFailure>
      ) : (
        <MetricGrid
          metrics={[
            ["Observed ratio", rationalDecimal(evidence.observedRatio)],
            ["Inclusive minimum", evidence.effectiveBounds.min],
            ["Inclusive maximum", evidence.effectiveBounds.max],
            ...(evidence.excursion && evidence.excursion !== "0"
              ? [[
                  evidence.excursion.startsWith("-") ? "Short of coverage by" : "Over coverage by",
                  formatAmount(evidence.excursion.replace(/^-/, ""), evidence.asset),
                ] as [string, string]]
              : []),
          ]}
        />
      )}
    </EvidenceShell>
  )
}

function EvidenceShell({
  title,
  summary,
  passed,
  verdict,
  compact,
  children,
}: {
  title: string
  summary: string
  passed: boolean
  verdict: string
  compact: boolean
  children: React.ReactNode
}) {
  return (
    <div className="min-w-0 space-y-3">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div className="text-sm font-medium">{title}</div>
        <div className="font-mono text-xs break-words text-muted-foreground">
          {summary}
        </div>
      </div>
      {/* The verdict as a sentence, not a banner. Whether the control passed is
          already stated by the row this evidence sits in — an alert's status and
          severity badges, the timeline's "Evaluation passed/failed" — so a boxed
          "Control failed" restated it and cost three lines of height. The
          description is the part that was carrying information.
          `destructive-foreground`, not `destructive`: the latter is the red
          *background* token (L 0.94 in light, 0.26 in dark), so as text it is
          near-invisible against the page in either theme. */}
      <p
        className={`text-sm ${passed ? "text-foreground" : "text-destructive-foreground"}`}
      >
        {verdict}
      </p>
      {children}
      {!compact && (
        <>
          <p className="text-[10px] text-muted-foreground">
            Amounts are shown in major units. Hover a balance to see the exact
            integer the ledger returned.
          </p>
        </>
      )}
    </div>
  )
}

function SourceTable({
  sources,
  equation = false,
  missing = new Set<string>(),
  minimumSource,
  maximumSource,
  compact = false,
}: {
  sources: Array<EvidenceSource | BalanceEquationEvidenceSource>
  equation?: boolean
  missing?: Set<string>
  minimumSource?: string
  maximumSource?: string
  compact?: boolean
}) {
  if (!Array.isArray(sources))
    return <ControlFailure>Malformed source evidence.</ControlFailure>
  const sourceRole = (id: string) =>
    id === minimumSource && id === maximumSource
      ? "Minimum and maximum"
      : id === minimumSource
        ? "Minimum"
        : id === maximumSource
          ? "Maximum"
          : undefined
  return (
    <div data-testid="v2-responsive-source-table" className="min-w-0">
      <div className="grid min-w-0 gap-2 md:hidden">
        {sources.map((source) => (
          <SnapshotCard
            key={source.id}
            source={source}
            role={sourceRole(source.id)}
            missing={missing.has(source.id)}
            equation={equation}
          />
        ))}
      </div>
      <div className="hidden min-w-0 overflow-x-auto rounded-md border md:block">
        <table className="w-full min-w-[42rem] text-left text-xs">
          <thead className="bg-muted/35 text-[10px] tracking-wide text-muted-foreground uppercase">
            <tr>
              <th className="px-3 py-2 font-medium">Source</th>
              <th className="px-3 py-2 font-medium">Balance</th>
              {equation && (
                <th className="px-3 py-2 font-medium">Coefficient</th>
              )}
              {equation && (
                <th className="px-3 py-2 font-medium">Contribution</th>
              )}
              <th className="px-3 py-2 font-medium">Presence</th>
            </tr>
          </thead>
          <tbody className="divide-y">
            {sources.map((source) => {
              const absent = missing.has(source.id) || !source.present
              const coefficient =
                equation && "coefficient" in source
                  ? source.coefficient
                  : undefined
              const contribution =
                equation && "contribution" in source
                  ? source.contribution
                  : undefined
              return (
                <tr
                  key={source.id}
                  className={absent ? "bg-destructive/5" : undefined}
                >
                  <td className="min-w-44 px-3 py-2">
                    <div className="font-medium">{sourceName(source)}</div>
                    {source.label && (
                      <div className="font-mono text-[10px] text-muted-foreground">
                        id: {source.id}
                      </div>
                    )}
                    {sourceRole(source.id) && (
                      <div className="mt-0.5 text-[10px] font-medium text-primary">
                        {sourceRole(source.id)} source
                      </div>
                    )}
                  </td>
                  <td
                    className="px-3 py-2 font-mono break-all"
                    title={`${source.balance} ${source.asset} (exact, minor units)`}
                  >
                    {formatAmount(source.balance, source.asset)}
                  </td>
                  {equation && (
                    <td className="px-3 py-2 font-mono">{coefficient}</td>
                  )}
                  {equation && (
                    <td className="px-3 py-2 font-mono break-all" title={contribution}>
                      {contribution !== undefined ? formatAmount(contribution, source.asset) : null}
                    </td>
                  )}
                  <td className="px-3 py-2">
                    <Presence present={!absent} />
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
      {compact && (
        <span className="sr-only">Responsive source evidence table</span>
      )}
    </div>
  )
}

function SnapshotCard({
  source,
  role,
  missing = false,
  equation = false,
}: {
  source: EvidenceSource | BalanceEquationEvidenceSource
  role?: string
  missing?: boolean
  equation?: boolean
}) {
  const contribution =
    equation && "contribution" in source ? source.contribution : undefined
  const coefficient =
    equation && "coefficient" in source ? source.coefficient : undefined
  return (
    <Card
      className={`min-w-0 p-3 ${missing || !source.present ? "border-destructive/50" : ""}`}
    >
      {role && (
        <div className="mb-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase">
          {role}
        </div>
      )}
      <div className="flex min-w-0 items-center gap-2">
        {source.present && !missing ? (
          <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-green-foreground" />
        ) : (
          <XCircle className="h-3.5 w-3.5 shrink-0 text-destructive-foreground" />
        )}
        <span
          className="truncate text-sm font-medium"
          title={sourceName(source)}
        >
          {sourceName(source)}
        </span>
        <span className="ml-auto shrink-0 font-mono text-[10px] text-muted-foreground">
          {source.asset}
        </span>
      </div>
      {source.label && (
        <div className="truncate pl-5 font-mono text-[10px] text-muted-foreground">
          id: {source.id}
        </div>
      )}
      <dl className="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-xs">
        <dt className="text-muted-foreground">Kind</dt>
        <dd>
          {source.kind === "account_metadata"
            ? "Account metadata"
            : "Ledger balance"}
        </dd>
        <dt className="text-muted-foreground">Balance</dt>
        <dd className="font-mono break-all" title={`${source.balance} ${source.asset} (exact, minor units)`}>
          {formatAmount(source.balance, source.asset)}
        </dd>
        <dt className="text-muted-foreground">Presence</dt>
        <dd>
          <Presence present={source.present && !missing} />
        </dd>
        {coefficient !== undefined && (
          <>
            <dt className="text-muted-foreground">Coefficient</dt>
            <dd className="font-mono">{coefficient}</dd>
          </>
        )}
        {contribution !== undefined && (
          <>
            <dt className="text-muted-foreground">Contribution</dt>
            <dd className="font-mono break-all" title={`${contribution} ${source.asset} (exact, minor units)`}>
              {formatAmount(contribution, source.asset)}
            </dd>
          </>
        )}
      </dl>
    </Card>
  )
}

function Portfolio({
  title,
  portfolio,
  asset,
  compact,
}: {
  title: string
  portfolio: CoveragePortfolio
  asset: string
  compact: boolean
}) {
  return (
    <div className="min-w-0 rounded-md border p-3">
      <div className="mb-2 flex flex-wrap items-baseline justify-between gap-2">
        <span className="text-xs font-medium tracking-wide text-muted-foreground uppercase">
          {title}
        </span>
        <span className="font-mono text-sm font-medium">
          Total {formatAmount(portfolio.total, asset)}
        </span>
      </div>
      <SourceTable sources={portfolio.sources} equation compact={compact} />
    </div>
  )
}

function Presence({ present }: { present: boolean }) {
  return present ? (
    <span className="inline-flex items-center gap-1 text-green-foreground">
      <CheckCircle2 className="h-3.5 w-3.5" /> Observed
    </span>
  ) : (
    <span className="inline-flex items-center gap-1 font-medium text-destructive-foreground">
      <XCircle className="h-3.5 w-3.5" /> Missing (not zero)
    </span>
  )
}

export function BalanceBoundsEvidence({
  evidence,
  passed,
  compact,
}: OperationEvidenceProps<"balance_bounds">) {
  const { min, max } = evidence.effectiveBounds
  const fmt = (v: string) => formatAmount(v, evidence.asset)
  const range =
    min !== undefined && max !== undefined
      ? `${fmt(min)} ≤ balance ≤ ${fmt(max)}`
      : min !== undefined
        ? `balance ≥ ${fmt(min)}`
        : `balance ≤ ${fmt(max!)}`
  const breached = evidence.breachedBound

  return (
    <EvidenceShell
      title="Balance bounds"
      summary={`${fmt(evidence.source.balance)} · ${range}`}
      passed={passed}
      verdict={
        passed
          ? `Pass: the balance sits inside its ${min !== undefined && max !== undefined ? "range" : "limit"}.`
          : `Fail: ${breached === "min" ? "below the minimum" : "above the maximum"} by ${fmt(absolute(evidence.excursion))}.`
      }
      compact={compact}
    >
      {!evidence.source.present && (
        <ControlFailure>
          The account set holds no {evidence.asset} at all, so the balance reads
          zero. A minimum is still checked against it — that is the point of
          naming the asset on the rule rather than discovering it.
        </ControlFailure>
      )}
      <MetricGrid
        metrics={[
          ["Balance", fmt(evidence.source.balance)],
          ["Minimum", min !== undefined ? fmt(min) : "unbounded"],
          ["Maximum", max !== undefined ? fmt(max) : "unbounded"],
          ["Outside by", passed ? "—" : fmt(absolute(evidence.excursion))],
          ["Source", displaySourceId([evidence.source], evidence.source.id)],
          ["Holds this asset", evidence.source.present ? "yes" : "no"],
        ]}
      />
    </EvidenceShell>
  )
}

/** The totals of each account checked alone. They name no account, and opposite gaps are never netted. */
export function AccountDifferencesEvidence({
  evidence,
  passed,
  compact,
}: OperationEvidenceProps<"account_differences">) {
  const fmt = (v: string) => formatAmount(v, evidence.asset)
  return (
    <EvidenceShell
      title="Account differences"
      summary={`${sourceName(evidence.source)} · limit ${formatAccountLimit(evidence.limit, evidence.asset)}`}
      passed={passed}
      verdict={
        evidence.accountsRead === 0
          ? "No account matched the query, so nothing was checked."
          : passed
            ? "Pass: every account is within its limit."
            : `Fail: ${evidence.accountsAbove} of ${evidence.accountsRead} account${evidence.accountsRead === 1 ? "" : "s"} outside the limit, each one checked alone.`
      }
      compact={compact}
    >
      <MetricGrid
        metrics={[
          ["Accounts checked", String(evidence.accountsRead)],
          ["Outside the limit", String(evidence.accountsAbove)],
          ["Within the limit", String(evidence.accountsOk)],
          ["Outside, above zero", fmt(evidence.abovePositive)],
          ["Outside, below zero", fmt(evidence.aboveNegative)],
          ...(evidence.accountsUnreadable > 0
            ? [["Reported amount unreadable", String(evidence.accountsUnreadable)] as [string, string]]
            : []),
          ...(evidence.accountsWithin > 0
            ? ([
                ["Within, above zero", fmt(evidence.withinPositive)],
                ["Within, below zero", fmt(evidence.withinNegative)],
              ] as Array<[string, string]>)
            : []),
        ]}
      />
    </EvidenceShell>
  )
}

/** One account's own alert. */
export function AccountDifferenceEvidence({
  evidence,
  passed,
  compact,
}: OperationEvidenceProps<"account_difference">) {
  const fmt = (v: string) => formatAmount(v, evidence.asset)
  return (
    <EvidenceShell
      title={`Account ${evidence.account}`}
      summary={`${fmt(evidence.balance)}${evidence.limit ? ` · limit ${formatAccountLimit(evidence.limit, evidence.asset)}` : ""}`}
      passed={passed}
      verdict={
        evidence.found === false
          ? "The Ledger does not know this account any more."
          : evidence.reason === "reported_amount_unreadable"
            ? "Fail: the amount its limit is a share of is missing or is not a whole number."
            : passed
              ? "Pass: the account is within its limit."
              : "Fail: the account is outside its limit."
      }
      compact={compact}
    >
      <MetricGrid
        metrics={[
          ["Balance", fmt(evidence.balance)],
          ...(evidence.reported !== undefined
            ? [["Amount the limit applies to", fmt(evidence.reported)] as [string, string]]
            : []),
          ...(evidence.limitApplied !== undefined
            ? [["Limit of this account", fmt(evidence.limitApplied)] as [string, string]]
            : []),
          ["Ledger", evidence.ledger],
          ...Object.entries(evidence.context ?? {}).map(
            ([key, { value, cut, missing }]) =>
              [key, missing ? "not set on the account" : `${value ?? "—"}${cut ? "…" : ""}`] as [string, string]
          ),
        ]}
      />
    </EvidenceShell>
  )
}

/** Drop a leading minus: the direction is already named in the verdict. */
function absolute(value: string): string {
  return value.startsWith("-") ? value.slice(1) : value
}

function MetricGrid({ metrics }: { metrics: Array<[string, string]> }) {
  return (
    <dl className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
      {metrics.map(([label, value]) => (
        <div
          key={label}
          className="min-w-0 rounded-md border bg-muted/20 px-3 py-2"
        >
          <dt className="text-[10px] tracking-wide text-muted-foreground uppercase">
            {label}
          </dt>
          <dd className="font-mono text-sm font-medium break-all">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

function ControlFailure({ children }: { children: React.ReactNode }) {
  return (
    <div className="flex items-start gap-2 rounded-md border border-destructive-foreground/30 border-l-2 border-l-destructive-foreground bg-destructive/10 px-3 py-2 text-sm font-medium text-destructive-foreground">
      <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
      {children}
    </div>
  )
}

function exactRational(value: Rational | undefined): string {
  return value ? `${value.numerator} / ${value.denominator}` : "—"
}

/**
 * A rational as a decimal: exact when it terminates within 8 places,
 * otherwise rounded to 8 places with "≈". Computed on integers.
 */
function rationalDecimal(value: Rational | undefined): string {
  if (!value) return "—"
  try {
    let n = BigInt(value.numerator)
    const d = BigInt(value.denominator)
    if (d === BigInt(0)) return exactRational(value)
    const negative = n < BigInt(0) !== d < BigInt(0)
    n = n < BigInt(0) ? -n : n
    const ad = d < BigInt(0) ? -d : d
    const scale = BigInt(10) ** BigInt(8)
    const scaled = (n * scale) / ad
    const exact = (n * scale) % ad === BigInt(0)
    const whole = scaled / scale
    const fraction = (scaled % scale).toString().padStart(8, "0").replace(/0+$/, "")
    const text = `${negative ? "−" : ""}${whole}${fraction ? `.${fraction}` : ""}`
    return exact ? text : `≈ ${text}`
  } catch {
    return exactRational(value)
  }
}

/** Infer a display verdict only when an enclosing Outcome did not provide it. */
export function inferEvidencePassed(evidence: Evidence): boolean {
  try {
    if (evidence.operation === "balance_equation") {
      return (
        evidence.sources.every((source) => source.present) &&
        BigInt(evidence.absoluteResidual) <= BigInt(evidence.tolerance)
      )
    }
    if (evidence.operation === "source_consensus") {
      return (
        evidence.missingSources.length === 0 &&
        evidence.sources.every((source) => source.present) &&
        BigInt(evidence.spread) <= BigInt(evidence.tolerance)
      )
    }
    if (evidence.operation === "exchange_rate_bounds") {
      return (
        evidence.base.present &&
        evidence.quote.present &&
        evidence.undefinedReason === undefined &&
        rationalWithinBounds(evidence.observedRate, evidence.effectiveBounds)
      )
    }
    if (evidence.operation === "balance_bounds") {
      return evidence.breachedBound === undefined
    }
    if (evidence.operation === "account_differences") return evidence.accountsAbove === 0
    if (evidence.operation === "account_difference") return evidence.state !== "above"
    return (
      evidence.numerator.sources.every((source) => source.present) &&
      evidence.denominator.sources.every((source) => source.present) &&
      evidence.undefinedReason === undefined &&
      rationalWithinBounds(evidence.observedRatio, evidence.effectiveBounds)
    )
  } catch {
    return false
  }
}

function rationalWithinBounds(
  value: Rational | undefined,
  bounds: { min: string; max: string }
): boolean {
  if (!value) return false
  const numerator = BigInt(value.numerator)
  let denominator = BigInt(value.denominator)
  if (denominator === 0n) return false
  let normalizedNumerator = numerator
  if (denominator < 0n) {
    normalizedNumerator = -normalizedNumerator
    denominator = -denominator
  }
  const min = decimalFraction(bounds.min)
  const max = decimalFraction(bounds.max)
  return (
    normalizedNumerator * min.denominator >= min.numerator * denominator &&
    normalizedNumerator * max.denominator <= max.numerator * denominator
  )
}

function decimalFraction(value: string): RationalAsBigInt {
  if (!/^\d+(?:\.\d+)?$/.test(value)) throw new Error("invalid decimal")
  const [whole, fraction = ""] = value.split(".")
  const denominator = 10n ** BigInt(fraction.length)
  return {
    numerator: BigInt(`${whole}${fraction}`),
    denominator,
  }
}

interface RationalAsBigInt {
  numerator: bigint
  denominator: bigint
}

function displaySourceId(sources: EvidenceSource[], id: string): string {
  const source = sources.find((candidate) => candidate.id === id)
  return source ? sourceName(source) : id
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value)
}

function strings(value: Record<string, unknown>, keys: string[]): boolean {
  return keys.every((key) => typeof value[key] === "string")
}

function isEvidenceSource(value: unknown): value is EvidenceSource {
  return (
    isRecord(value) &&
    strings(value, ["id", "kind", "asset", "balance"]) &&
    (value.label === undefined || typeof value.label === "string") &&
    (value.kind === "ledger" || value.kind === "account_metadata") &&
    typeof value.present === "boolean"
  )
}

function isEquationSource(
  value: unknown
): value is BalanceEquationEvidenceSource {
  return (
    isEvidenceSource(value) &&
    "coefficient" in value &&
    typeof value.coefficient === "number" &&
    Number.isSafeInteger(value.coefficient) &&
    "contribution" in value &&
    typeof value.contribution === "string"
  )
}

function isRational(value: unknown): value is Rational {
  return isRecord(value) && strings(value, ["numerator", "denominator"])
}

function optionalRational(value: unknown): boolean {
  return value === undefined || isRational(value)
}

function isBounds(value: unknown): boolean {
  return isRecord(value) && strings(value, ["min", "max"])
}

function isPortfolio(value: unknown): boolean {
  return (
    isRecord(value) &&
    Array.isArray(value.sources) &&
    value.sources.every(isEquationSource) &&
    typeof value.total === "string"
  )
}

export function StructuredEvidenceFallback({
  evidence,
}: {
  evidence: unknown
}) {
  const rows = flattenStructured(evidence)
  if (rows.length === 0)
    return (
      <p className="text-sm text-muted-foreground">
        No usable structured evidence was recorded.
      </p>
    )
  return (
    <div className="rounded-md border border-dashed p-3">
      <div className="mb-2 text-xs font-medium text-muted-foreground">
        {isTruncatedEvidence(evidence)
          ? "Evidence summarised: it was too large to keep in full, so the server kept its top-level values with the digest and size of the full evidence"
          : "Structured V2 evidence from an unknown or malformed operation"}
      </div>
      <dl className="grid gap-x-4 gap-y-1 sm:grid-cols-[minmax(8rem,auto)_minmax(0,1fr)]">
        {rows.map(([key, value]) => (
          <div key={key} className="contents">
            <dt className="font-mono text-xs break-all text-muted-foreground">
              {key}
            </dt>
            <dd className="font-mono text-xs break-all">{value}</dd>
          </div>
        ))}
      </dl>
    </div>
  )
}

function flattenStructured(
  value: unknown,
  prefix = "",
  depth = 0
): Array<[string, string]> {
  if (depth > 5) return [[prefix || "value", "[nested value]"]]
  if (value === null || value === undefined)
    return prefix ? [[prefix, String(value)]] : []
  if (typeof value !== "object") return [[prefix || "value", String(value)]]
  if (Array.isArray(value))
    return value.flatMap((entry, index) =>
      flattenStructured(entry, `${prefix}[${index}]`, depth + 1)
    )
  return Object.entries(value as Record<string, unknown>).flatMap(
    ([key, entry]) =>
      flattenStructured(entry, prefix ? `${prefix}.${key}` : key, depth + 1)
  )
}
