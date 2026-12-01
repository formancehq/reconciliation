// Package engine holds what every template evaluation shares: the resolvers
// that read the monitored ledgers, the evaluation limits, and the evaluation
// input. ADR-006 removed the CEL kernel: templates are typed Go, and nothing
// parses, stores or evaluates an expression.
package engine

import (
	"errors"
	"time"
)

// Engine carries the resolvers and the limits of template evaluations. It is
// concurrency-safe; a single Engine instance is the long-lived dependency
// injected into the service layer.
type Engine struct {
	resolvers Resolvers
	limits    Limits
}

// New constructs an Engine. The LedgerResolver must be non-nil. Partial
// Limits are filled in from DefaultLimits: a zero-valued field inherits its
// default rather than disabling the check.
func New(resolvers Resolvers, limits Limits) (*Engine, error) {
	if resolvers.Ledger == nil {
		return nil, errors.New("engine: LedgerResolver is required")
	}
	return &Engine{resolvers: resolvers, limits: mergeLimits(limits, DefaultLimits)}, nil
}

// MaxAccountsScanned is the per-evaluation cap on accounts a template may fetch
// via ListAccounts. Templates that read a set account by account (stale_holds,
// which needs each hold's deadline metadata) pass this as the resolver's limit
// so an unbounded ledger can't blow up a single evaluation.
func (e *Engine) MaxAccountsScanned() int { return e.limits.MaxAccountsScanned }

// EvalInput carries the per-evaluation inputs:
//   - PIT: the nominal evaluation instant. The service derives the
//     reconciliation period from it. Ledger sources read live — a single
//     aggregate is an internally consistent snapshot (ADR-003).
type EvalInput struct {
	PIT time.Time
}
