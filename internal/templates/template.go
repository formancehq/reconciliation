// Package templates is the versioned public-API surface for rules. Each Evaluator
// owns a typed spec, a validator and an end-to-end evaluation flow in Go that
// produces one Outcome per fingerprint axis (typically per-asset). The console
// renders the formula from the spec.
//
// Every template uses the named-source model (ADR-004): stable source IDs, one
// declared asset each, or the "*" wildcard to fan out per asset.
package templates

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// Outcome is one fingerprint-scoped pass/fail result from a template evaluation.
// A single rule evaluation produces N outcomes (one per asset / account / etc.
// depending on template), and one alert per failing outcome's fingerprint.
type Outcome struct {
	// Fingerprint is the stable dedup key of an alert. Format is
	// template-dependent but always "axis:value" segments joined by '|'.
	// Examples:
	//   "asset:USD/2"
	//   "asset:USD/2|account:merchant:m1:held"
	Fingerprint string

	// Passed is true when the rule's invariant holds for this fingerprint.
	Passed bool

	// Gap is the signed gap: in minor units, the residual of a balance
	// equation, the excursion outside a balance bound or a coverage ratio bound
	// (on the numerator), the spread between consensus sources, or the balance
	// of an account; in basis points, the excursion of an exchange rate outside
	// its band. A residual, a spread and a balance are whole, the tolerated part
	// included; an excursion counts only what lies beyond the bound. Empty when the
	// outcome has none, such as a ratio with a zero denominator. The acceptance
	// of an alert compares gaps of one rule, so of one unit.
	Gap string

	// Finding says what a failure without a gap found, in a few words. Two
	// failures of one alert with the same gap, or the same finding, are the same
	// problem, whatever the balances in their evidence.
	Finding string

	// Evidence is what the outcome shows: the balances, the limits and the
	// difference it was decided on.
	Evidence map[string]any

	// Summary marks the outcome that sums up a run whose other outcomes are
	// one per account: it opens no alert, and its evidence is the capture's.
	// Only account_differences sets it, with one alert per account.
	Summary bool
}

// undefined marks a ratio or a rate that has no value, so no gap: why, and the
// sources that report nothing, when that is the reason.
func (o *Outcome) undefined(reason string, missing ...string) {
	o.Evidence["undefinedReason"] = reason
	o.Finding = strings.Join(append([]string{reason}, missing...), " ")
}

// Evaluator is the per-template contract.
type Evaluator interface {
	// Kind returns the persisted template_kind discriminator.
	Kind() models.TemplateKind

	// Validate sanity-checks the spec at rule-create time. Returns ErrInvalidSpec
	// (wrapped) on failure; the API layer surfaces these as 400 VALIDATION.
	Validate(spec json.RawMessage) error

	// Queries returns the (ledger, query) sources the spec reads from, so the
	// service can validate each against its target ledger at rule-create time —
	// that the query is translatable and every metadata[k] it references has a
	// ready, type-compatible accounts index — rather than letting a bad query
	// ERROR at evaluation. Returns ErrInvalidSpec (wrapped) if the spec does not
	// unmarshal. Called after Validate, so the spec is otherwise well-formed.
	Queries(spec json.RawMessage) ([]Source, error)

	// Evaluate reads the sources live and returns one Outcome per fingerprint.
	// A read that fails is returned as a single non-nil error — the caller
	// raises an evaluation.failed meta-alert in that case. active holds the
	// fingerprints of the rule's active alerts in the evaluated period, sorted:
	// a template that reports only failures uses them to report the alerts it
	// can resolve.
	Evaluate(
		ctx context.Context,
		spec json.RawMessage,
		ledger engine.LedgerResolver,
		active []string,
	) ([]Outcome, error)
}

// Registry indexes evaluators by template kind. Built once at startup and
// injected into the service layer.
type Registry struct {
	evaluators map[models.TemplateKind]Evaluator
}

// NewRegistry builds a Registry from the given evaluators. Duplicate kinds
// panic — kinds are a hardcoded enum and duplicates indicate a wiring bug.
func NewRegistry(evaluators ...Evaluator) *Registry {
	r := &Registry{evaluators: make(map[models.TemplateKind]Evaluator, len(evaluators))}
	for _, e := range evaluators {
		if _, exists := r.evaluators[e.Kind()]; exists {
			panic("templates: duplicate evaluator for kind " + string(e.Kind()))
		}
		r.evaluators[e.Kind()] = e
	}
	return r
}

// DefaultRegistry returns a Registry with every shipped template.
func DefaultRegistry() *Registry {
	return NewRegistry(
		NewBalanceEquation(),
		NewExchangeRateBounds(),
		NewSourceConsensus(),
		NewCoverageRatioBounds(),
		NewBalanceBounds(),
		NewAccountDifferences(),
	)
}

// Get returns the evaluator for a kind, or ErrUnknownTemplate if not found.
func (r *Registry) Get(kind models.TemplateKind) (Evaluator, error) {
	e, ok := r.evaluators[kind]
	if !ok {
		return nil, ErrUnknownTemplate
	}
	return e, nil
}

var (
	// ErrInvalidSpec wraps any spec-validation failure. Callers can errors.Is
	// to detect it and surface as 400 VALIDATION. The API returns the message as
	// it is, so it carries no package name.
	ErrInvalidSpec = errors.New("invalid spec")

	// ErrUnknownTemplate signals that the requested template kind isn't
	// registered. Indicates either a typo on rule create or a missing
	// template impl in the binary.
	ErrUnknownTemplate = errors.New("unknown template kind")
)
