package alertlife

import (
	"context"
	"errors"
	"fmt"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// FieldTick is the sequence field that holds the tick of its last scheduled
// capture. Ticks are UTC instants in RFC 3339 with a fixed width, so they
// compare as strings.
const FieldTick = "lastTick"

// TickOutcome tells what EvaluateTick did.
type TickOutcome int

const (
	// TickCommitted means this caller committed the capture of the tick.
	TickCommitted TickOutcome = iota + 1
	// TickAlreadyDone means a capture for this tick, or a later one, was
	// already committed, by another scheduler or an earlier attempt.
	TickAlreadyDone
	// TickRuleDeleted means the rule was deleted: no capture is due.
	TickRuleDeleted
	// TickRuleDisabled means the rule is turned off: no capture is due.
	TickRuleDisabled
	// TickSuperseded means another evaluation of the rule replaced this one
	// while it was writing (ErrSuperseded). The tick is not captured, unless
	// that evaluation runs the same one: the next wake tells.
	TickSuperseded
)

func (o TickOutcome) String() string {
	switch o {
	case TickCommitted:
		return "committed"
	case TickAlreadyDone:
		return "already done"
	case TickRuleDeleted:
		return "rule deleted"
	case TickRuleDisabled:
		return "rule disabled"
	case TickSuperseded:
		return "replaced by another evaluation"
	}
	return fmt.Sprintf("TickOutcome(%d)", int(o))
}

// errTickDone stops an evaluation whose tick is already captured.
var errTickDone = errors.New("alertlife: the tick is already captured")

// checkTick returns errTickDone when the sequence already carries tick or a
// later one. An evaluation on demand has no tick and always passes.
func checkTick(seq controlstate.Entry, tick string) error {
	if tick != "" && seq.Fields[FieldTick] >= tick {
		return errTickDone
	}
	return nil
}

// EvaluateTick is Evaluate for the scheduled instant run.Tick. It commits the
// capture of a tick at most once, whatever the number of schedulers.
//
// RFC 0022 (Unresolved Question 8) keeps the scheduler Lease as an
// optimization only. Correctness comes from the rule's sequence: a capture
// claims its next version, so when two replicas run the same tick, one commits
// and the other gets ErrConflict. The loser loads the sequence again and stops
// when it already carries the tick, before it reads the sources again. Except
// for TickCommitted, nothing is written.
func EvaluateTick(ctx context.Context, s rulelife.Store, run Run, eval Evaluator, maxAttempts int) (TickOutcome, error) {
	if run.Tick == "" {
		return 0, fmt.Errorf("%w: a scheduled evaluation needs its tick", controlstate.ErrInvalid)
	}
	_, err := Evaluate(ctx, s, run, eval, maxAttempts)
	switch {
	case err == nil:
		return TickCommitted, nil
	case errors.Is(err, errTickDone):
		return TickAlreadyDone, nil
	case errors.Is(err, rulelife.ErrNotFound):
		return TickRuleDeleted, nil
	case errors.Is(err, rulelife.ErrDisabled):
		return TickRuleDisabled, nil
	case errors.Is(err, ErrSuperseded):
		return TickSuperseded, nil
	}
	return 0, err
}
