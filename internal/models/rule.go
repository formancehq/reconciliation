package models

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// TemplateKind identifies a typed catalog entry, evaluated in Go (ADR-006).
type TemplateKind string

const (
	// TemplateBalanceEquation is the V2 N-source equality primitive. It asserts
	// that an integer-weighted sum of named balances is zero within tolerance.
	TemplateBalanceEquation TemplateKind = "balance_equation"
	// TemplateExchangeRateBounds is the V2 cross-asset rate primitive. It checks
	// the exact quote-major/base-major ratio against inclusive bounds.
	TemplateExchangeRateBounds TemplateKind = "exchange_rate_bounds"
	// TemplateSourceConsensus is the V2 symmetric N-source agreement primitive.
	TemplateSourceConsensus TemplateKind = "source_consensus"
	// TemplateCoverageRatioBounds compares exact signed multi-source portfolios.
	TemplateCoverageRatioBounds TemplateKind = "coverage_ratio_bounds"
	// TemplateBalanceBounds is the V2 bounds primitive: one named source's
	// balance must stay inside inclusive per-asset limits. It is the V2 form of
	// account_threshold's aggregate mode, and the only template whose asset
	// universe is declared (the bounds table) rather than discovered from what
	// its source holds — a floor must keep failing when a set drains to nothing.
	TemplateBalanceBounds TemplateKind = "balance_bounds"
	// TemplateAccountDifferences checks each account of one source alone
	// against a limit, and gives one outcome for the whole set, or one per
	// account with one alert per account. Two opposite differences never cancel out.
	TemplateAccountDifferences TemplateKind = "account_differences"
)

// Severity is shared between Rule (declared severity at creation) and Alert
// (inherited from the rule, possibly escalated).
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// PeriodType is how long a reconciliation period lasts for a rule — it decides
// how a failing fingerprint is scoped into a period. A fresh alert is opened per
// period, so a March break and an April break of the same fingerprint are
// distinct, independently-closable cases; resolving April never rewrites March's
// record.
//
// This is not how often the rule runs — that is Schedule, and the two are
// independent: an hourly schedule with a monthly period type is normal.
// See docs/technical/alert-period-model.md.
type PeriodType string

const (
	// PeriodTypeContinuous is live monitoring: a single unbounded period. A
	// failing fingerprint reopens in place until resolved, like a classic
	// monitoring alert. Default — periodic scoping is opt-in per rule.
	PeriodTypeContinuous PeriodType = "continuous"
	// PeriodTypeDaily buckets cases by UTC calendar day (period id "2006-01-02").
	PeriodTypeDaily PeriodType = "daily"
	// PeriodTypeWeekly buckets cases by ISO week (period id "2026-W12"). The ISO
	// year can differ from the calendar year near year boundaries — ISOWeek()
	// returns the correct ISO year, so the bucket is unambiguous.
	PeriodTypeWeekly PeriodType = "weekly"
	// PeriodTypeMonthly buckets cases by UTC calendar month (period id "2006-01").
	PeriodTypeMonthly PeriodType = "monthly"
)

// ContinuousPeriod is the sentinel period id for PeriodTypeContinuous and the
// safe fallback for an unset/unknown period type: one unbounded scope, which
// reproduces the original (rule_id, fingerprint) dedup exactly.
const ContinuousPeriod = "continuous"

// PeriodID maps an evaluation's point-in-time to the period a failing
// fingerprint belongs to under this period type. Deterministic: any instant in
// the same bucket yields the same id, so re-evaluating a period continues its
// existing case rather than spawning a new one. Bucketing is UTC — the
// accounting-period timezone is a known V1 simplification (see docs).
func (p PeriodType) PeriodID(pit time.Time) string {
	switch p {
	case PeriodTypeDaily:
		return pit.UTC().Format("2006-01-02")
	case PeriodTypeWeekly:
		isoYear, isoWeek := pit.UTC().ISOWeek()
		return fmt.Sprintf("%04d-W%02d", isoYear, isoWeek)
	case PeriodTypeMonthly:
		return pit.UTC().Format("2006-01")
	default:
		return ContinuousPeriod
	}
}

// Valid reports whether p is a recognised period type.
func (p PeriodType) Valid() bool {
	switch p {
	case PeriodTypeContinuous, PeriodTypeDaily, PeriodTypeWeekly, PeriodTypeMonthly:
		return true
	default:
		return false
	}
}

// ScheduleKind discriminates the Schedule shape. V1 beta ships on_demand only;
// cron lands at V1 GA. event_driven is V2.
type ScheduleKind string

const (
	ScheduleOnDemand ScheduleKind = "on_demand"
	ScheduleCron     ScheduleKind = "cron"
)

// Schedule controls when a rule is evaluated. Cron-specific fields are zero
// for on_demand schedules; consumers should branch on Kind. It marshals with
// the default encoder — plain string fields, no custom logic (the former
// SafetyMargin duration field was removed with the checkpoint flip, step 6b-2b).
type Schedule struct {
	Kind ScheduleKind `json:"kind"`
	Expr string       `json:"expr,omitempty"`
	TZ   string       `json:"tz,omitempty"`
}

// Rule is the customer-facing entity: a template + spec + schedule + delivery.
type Rule struct {
	ID       uuid.UUID `json:"id"`
	Revision string    `json:"revision,omitempty"`
	// StateVersion is the rule's version on the control ledger (its V
	// balance, RFC 0022) and its ETag: send it back quoted in If-Match.
	StateVersion uint64            `json:"version,string"`
	Name         string            `json:"name"`
	TemplateKind TemplateKind      `json:"templateKind"`
	TemplateSpec json.RawMessage   `json:"templateSpec"`
	Enabled      bool              `json:"enabled"`
	Severity     Severity          `json:"severity"`
	PeriodType   PeriodType        `json:"periodType"`
	Schedule     *Schedule         `json:"schedule,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`

	// LastEvaluatedAt and LastVerdict are derived, read-only liveness fields:
	// the rule's own writes never set them, each evaluation stamps them onto the
	// rule account as a side effect of recording its capture. They exist so a
	// caller can answer "did this rule actually run, and what did it say?" from
	// the rules list alone, instead of one ListCaptures call per rule. Nil /
	// empty means the rule has never been evaluated -- which is distinct from,
	// and must not be rendered as, a passing rule.
	LastEvaluatedAt *time.Time `json:"lastEvaluatedAt,omitempty"`
	LastVerdict     Verdict    `json:"lastVerdict,omitempty"`
	// LastEvaluationID names that evaluation, as its capture and the alerts
	// it recorded a failure on do (lastEvaluationID on an alert). uuid.Nil for a rule last
	// evaluated before it was recorded.
	LastEvaluationID uuid.UUID `json:"lastEvaluationID,omitzero"`
	// Running is the evaluation that is writing its alerts in several batches,
	// or that was cut short while it did. Nil otherwise.
	Running *RunningEvaluation `json:"runningEvaluation,omitempty"`
	// Alerts is the rule's live alert tally, read with a page of the rules
	// list. Absent elsewhere: not read, never zero.
	Alerts *AlertCounts `json:"alerts,omitempty"`
}

// RunningEvaluation describes an evaluation whose capture is not written yet.
type RunningEvaluation struct {
	EvaluationID uuid.UUID `json:"evaluationID"`
	Since        time.Time `json:"since"`      // when it finished reading its sources
	AlertCount   int       `json:"alertCount"` // how many alerts it writes
	// Interrupted is true past RunningTimeout: nothing writes any more.
	Interrupted bool `json:"interrupted"`
}

// RunningTimeout is how long after its read an evaluation counts as running.
// Writing the most alerts a rule may open takes seconds, so a later one was
// interrupted.
const RunningTimeout = 2 * time.Minute
