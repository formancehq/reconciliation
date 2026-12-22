import type {
  AcceptAlertRequest,
  Ack,
  AckAlertRequest,
  Actor,
  AlertEvent,
  AlertStatus,
  CursorResponse,
  Data,
  EvaluationResult,
  PeriodType,
  Resolution,
  ResolveAlertRequest,
  RuleActivity,
  RunningEvaluation,
  Schedule,
  Severity,
  Snooze,
  SnoozeAlertRequest,
  Trigger,
  UnsnoozeAlertRequest,
  Verdict,
} from "./common"

export type TemplateKind =
  | "balance_equation"
  | "exchange_rate_bounds"
  | "source_consensus"
  | "coverage_ratio_bounds"
  | "balance_bounds"
  | "account_differences"

/** The templates the rule form edits. The others are created through the API. */
export type FormTemplateKind = Exclude<TemplateKind, "account_differences">

export interface LedgerNamedSource {
  id: string
  label?: string
  kind?: "ledger"
  ledger: string
  query: Record<string, unknown>
  asset: string
}

export interface AccountMetadataNamedSource {
  id: string
  label?: string
  kind: "account_metadata"
  ledger: string
  query: Record<string, unknown>
  metadataKey: string
  asset: string
}

export type NamedSource = LedgerNamedSource | AccountMetadataNamedSource

export interface BalanceEquationTerm {
  source: string
  coefficient: number
}

/**
 * Per-asset tolerances: asset code → non-negative integer string in minor
 * units of that asset ({"USD/2": "5"} tolerates 5 cents). An asset without an
 * entry is checked exactly; there is no default and no "*" key.
 */
export type Tolerances = Record<string, string>

export interface BalanceEquationSpec {
  sources: NamedSource[]
  terms: BalanceEquationTerm[]
  tolerances?: Tolerances
}

export interface ExplicitRateBounds {
  min: string
  max: string
}

export interface TargetRateBounds {
  target: string
  toleranceBps: number
}

export type RateBounds = ExplicitRateBounds | TargetRateBounds

export interface ExchangeRateBoundsSpec {
  sources: NamedSource[]
  baseSource: string
  quoteSource: string
  rate: RateBounds
}

export interface SourceConsensusSpec {
  sources: NamedSource[]
  tolerances?: Tolerances
}

export interface CoverageRatioBoundsSpec {
  sources: NamedSource[]
  numeratorTerms: BalanceEquationTerm[]
  denominatorTerms: BalanceEquationTerm[]
  ratio: RateBounds
}

/** One asset's inclusive limits in minor units. An empty side is unbounded, not zero. */
export interface BalanceBound {
  min?: string
  max?: string
}

export interface BalanceBoundsSpec {
  source: NamedSource
  /**
   * Inclusive limits keyed by asset — and the DECLARED asset universe. Unlike
   * every other V2 template these keys, not the assets the source holds, decide
   * what is checked: a floor must keep failing when a set drains to nothing.
   */
  bounds: Record<string, BalanceBound>
}

/** Each account's limit: bounds in minor units, or a share of an amount of its own. */
export interface AccountLimit {
  min?: string
  max?: string
  bps?: number
  /** A metadata key of the account that holds the amount. */
  of?: string
  /** The account's total credited (input) or debited (output). */
  ofVolume?: "input" | "output"
}

/** Checks each account of one set alone: two opposite gaps never cancel out. */
export interface AccountDifferencesSpec {
  accounts: LedgerNamedSource
  limit: AccountLimit
  contextKeys?: string[]
  maxAccountsScanned?: number
  /** One alert for the whole set (the default), or one per account outside its limit. */
  alertPer?: "rule" | "account"
  /** The most alerts one evaluation opens, 200 by default; with one per account only. */
  maxAlerts?: number
}

export type TemplateSpec =
  | BalanceEquationSpec
  | ExchangeRateBoundsSpec
  | SourceConsensusSpec
  | CoverageRatioBoundsSpec
  | BalanceBoundsSpec
  | AccountDifferencesSpec

interface RuleCommon {
  id: string
  revision: string
  /** The rule's version on the control ledger: its ETag, sent back as If-Match. */
  version: string
  name: string
  enabled: boolean
  severity: Severity
  periodType: PeriodType
  schedule?: Schedule
  labels?: Record<string, string>
  createdAt: string
  updatedAt: string
  /** Liveness stamped by each evaluation; absent means the rule never ran. */
  lastEvaluatedAt?: string
  lastVerdict?: "pass" | "fail" | "error"
  /**
   * The last evaluation. Its capture carries the same ID, and so do the alerts
   * it wrote: an alert whose gap did not change keeps the ID of an older run.
   */
  lastEvaluationID?: string
  /** The evaluation that is writing its alerts; its capture comes last. */
  runningEvaluation?: RunningEvaluation
  /** Live alert tally, served on the rules list only. Absent means "not asked for". */
  alerts?: AlertCounts
}

/** A rule's live alerts by status. RFC 0022 reads them from the rule's gauge account. */
export interface AlertCounts {
  open: number
  acknowledged: number
  /** Absent from a server older than the accepted count. */
  accepted?: number
}

export type Rule =
  | (RuleCommon & {
      templateKind: "balance_equation"
      templateSpec: BalanceEquationSpec
    })
  | (RuleCommon & {
      templateKind: "exchange_rate_bounds"
      templateSpec: ExchangeRateBoundsSpec
    })
  | (RuleCommon & {
      templateKind: "source_consensus"
      templateSpec: SourceConsensusSpec
    })
  | (RuleCommon & {
      templateKind: "coverage_ratio_bounds"
      templateSpec: CoverageRatioBoundsSpec
    })
  | (RuleCommon & {
      templateKind: "balance_bounds"
      templateSpec: BalanceBoundsSpec
    })
  | (RuleCommon & {
      templateKind: "account_differences"
      templateSpec: AccountDifferencesSpec
    })

/** A rule the rule form can edit or duplicate. */
export type FormRule = Extract<Rule, { templateKind: FormTemplateKind }>

interface RuleRequestCommon {
  name: string
  severity?: Severity
  periodType?: PeriodType
  schedule?: Schedule
  labels?: Record<string, string>
  enabled?: boolean
}

export type RuleRequest =
  | (RuleRequestCommon & {
      templateKind: "balance_equation"
      templateSpec: BalanceEquationSpec
    })
  | (RuleRequestCommon & {
      templateKind: "exchange_rate_bounds"
      templateSpec: ExchangeRateBoundsSpec
    })
  | (RuleRequestCommon & {
      templateKind: "source_consensus"
      templateSpec: SourceConsensusSpec
    })
  | (RuleRequestCommon & {
      templateKind: "coverage_ratio_bounds"
      templateSpec: CoverageRatioBoundsSpec
    })
  | (RuleRequestCommon & {
      templateKind: "balance_bounds"
      templateSpec: BalanceBoundsSpec
    })

export interface RulePatchRequest {
  name?: string
  templateKind?: TemplateKind
  templateSpec?: TemplateSpec
  enabled?: boolean
  severity?: Severity
  schedule?: Schedule
  labels?: Record<string, string>
}

export interface EvidenceSource {
  id: string
  label?: string
  kind: "ledger" | "account_metadata"
  asset: string
  balance: string
  present: boolean
}

export interface BalanceEquationEvidenceSource extends EvidenceSource {
  coefficient: number
  contribution: string
}

export interface BalanceEquationEvidence {
  schemaVersion: 2
  operation: "balance_equation"
  asset: string
  sources: BalanceEquationEvidenceSource[]
  residual: string
  absoluteResidual: string
  tolerance: string
  /** Legacy: CEL leaves v3 (ADR-006). Ignored by the UI. */
}

export interface Rational {
  numerator: string
  denominator: string
}

export interface EffectiveRateBounds {
  min: string
  max: string
}

export interface ExchangeRateBoundsEvidence {
  schemaVersion: 2
  operation: "exchange_rate_bounds"
  base: EvidenceSource
  quote: EvidenceSource
  observedRate?: Rational
  /** The gap in basis points of the bound crossed, signed; "0" inside the band. */
  excursionBps?: string
  effectiveBounds: EffectiveRateBounds
  undefinedReason?: "base_balance_zero" | "base_source_missing" | "quote_source_missing"
  /** Legacy: CEL leaves v3 (ADR-006). Ignored by the UI. */
}

export interface SourceConsensusEvidence {
  schemaVersion: 2
  operation: "source_consensus"
  asset: string
  sources: EvidenceSource[]
  minimumSource: string
  minimumBalance: string
  maximumSource: string
  maximumBalance: string
  spread: string
  tolerance: string
  missingSources: string[]
  /** Legacy: CEL leaves v3 (ADR-006). Ignored by the UI. */
}

export interface CoveragePortfolio {
  sources: BalanceEquationEvidenceSource[]
  total: string
}

export interface CoverageRatioBoundsEvidence {
  schemaVersion: 2
  operation: "coverage_ratio_bounds"
  asset: string
  numerator: CoveragePortfolio
  denominator: CoveragePortfolio
  observedRatio?: Rational
  /** The numerator's gap to the bound crossed, in minor units, signed; "0" inside. */
  excursion?: string
  effectiveBounds: EffectiveRateBounds
  undefinedReason?: "denominator_total_zero" | "denominator_total_negative" | "source_missing"
  /** The sources that report nothing, when undefinedReason is source_missing. */
  missingSources?: string[]
  /** Legacy: CEL leaves v3 (ADR-006). Ignored by the UI. */
}

export interface BalanceBoundsEvidence {
  schemaVersion: 2
  operation: "balance_bounds"
  asset: string
  source: EvidenceSource
  /** Only the sides the rule declared; an unbounded side is an absent key. */
  effectiveBounds: { min?: string; max?: string }
  /** Signed distance outside the limits: negative below the floor, positive above the ceiling. */
  excursion: string
  /** Present only on a failing outcome. */
  breachedBound?: "min" | "max"
  /** Legacy: CEL leaves v3 (ADR-006). Ignored by the UI. */
}

/** The figures of a check on each account of a set. It names no account. */
export interface AccountDifferencesEvidence {
  schemaVersion: 2
  operation: "account_differences"
  asset: string
  source: { id: string; label?: string; kind: "ledger"; ledger: string; asset: string }
  limit: AccountLimit
  accountsRead: number
  accountsOk: number
  accountsWithin: number
  accountsAbove: number
  accountsUnreadable: number
  /** Totals by sign, never netted. */
  withinPositive: string
  withinNegative: string
  abovePositive: string
  aboveNegative: string
  /** Set with one alert per account: this evidence then sums up the run. */
  alertPer?: "account"
}

/** One account's own alert, with alertPer "account". */
export interface AccountDifferenceEvidence {
  schemaVersion: 2
  operation: "account_difference"
  ledger: string
  account: string
  asset: string
  balance: string
  state: "above" | "within" | "zero"
  reason?: "over_limit" | "reported_amount_unreadable"
  limit?: AccountLimit
  reported?: string
  limitApplied?: string
  context?: Record<string, { value?: string; cut?: boolean; missing?: boolean }>
  /** false: the Ledger does not know the account. */
  found?: boolean
}

export type Evidence =
  | BalanceEquationEvidence
  | ExchangeRateBoundsEvidence
  | SourceConsensusEvidence
  | CoverageRatioBoundsEvidence
  | BalanceBoundsEvidence
  | AccountDifferencesEvidence
  | AccountDifferenceEvidence

export interface Outcome {
  fingerprint: string
  passed: boolean
  evidence: Evidence
}

/** POST /rules/preview: the template and spec to test, as a create sends them. */
export interface RulePreviewRequest {
  templateKind: TemplateKind
  templateSpec: unknown
}

/** A dry run of a configuration on the current balances. Nothing is stored. */
export interface RulePreview {
  result: EvaluationResult
  evidence?: Outcome[] | Record<string, unknown>
  error?: string
  pit: string
  startedAt: string
  endedAt: string
}

export interface RulePreviewResponse {
  data: RulePreview
}

export interface Capture {
  transactionID: number
  ruleID: string
  periodID: string
  evaluationID: string
  templateKind: TemplateKind
  verdict: Verdict
  trigger: Trigger
  capturedAt: string
  ruleRevision?: string
  pit?: string
  startedAt?: string
  error?: string
  /** How many alert transitions the evaluation made. */
  transitionCount?: number
  /** Who asked for the evaluation; absent on a scheduled one. */
  actor?: Actor
  /**
   * The evaluation changed the verdict, or opened, reopened or resolved an
   * alert: the timeline's changes view shows it.
   */
  notable?: boolean
  /**
   * Where a failed evaluation stopped: reading the sources, evaluating them,
   * or committing a result the control ledger refused for good.
   */
  failedStage?: "read" | "evaluate" | "commit"
  evidence?: Outcome[] | Record<string, unknown>
}

export interface Alert {
  id: string
  ruleID: string
  fingerprint: string
  periodID: string
  status: AlertStatus
  severity: Severity
  firstSeenAt: string
  lastSeenAt: string
  occurrenceCount: number
  lastEvaluationID: string
  evidence?: Evidence
  /** On evaluation.failed only: why the last evaluation failed. */
  error?: string
  ack?: Ack
  resolution?: Resolution<Evidence>
  snooze?: Snooze
  labels?: Record<string, string>
  createdAt: string
  updatedAt: string
  /** Lifecycle version, also the ETag: send it back as If-Match on an action. */
  version?: string
}

export type RuleResponse = Data<Rule>
export type RulesResponse = CursorResponse<Rule>
export type EvaluationResponse = Data<Capture>
export type CapturesResponse = CursorResponse<Capture>
export type RuleActivitiesResponse = CursorResponse<RuleActivity>
export type AlertResponse = Data<Alert>
export type AlertsResponse = CursorResponse<Alert>
export type AlertEventsResponse = CursorResponse<AlertEvent>

export type {
  AckAlertRequest,
  AcceptAlertRequest,
  ResolveAlertRequest,
  SnoozeAlertRequest,
  UnsnoozeAlertRequest,
}
