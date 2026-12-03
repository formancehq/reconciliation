// Package tick commits the capture of a scheduled evaluation at most once per
// tick, whatever the number of schedulers.
//
// RFC 0022 (Unresolved Question 8) keeps the scheduler Lease as an
// optimization only. Correctness comes from the rule's sequence: a capture
// claims its next version, so when two replicas run the same tick, one commits
// and the other gets ErrConflict. The loser re-reads the sequence and stops
// when the last capture already carries its tick, instead of re-planning a
// second capture for it.
package tick

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// Field is the sequence field that holds the tick of its last scheduled
// capture. Ticks are UTC instants in RFC 3339 with a fixed width, so they
// compare as strings.
const Field = "lastTick"

// Outcome tells what Commit did.
type Outcome int

const (
	// Committed means this caller committed the capture of the tick.
	Committed Outcome = iota + 1
	// AlreadyDone means a capture for this tick, or a later one, was already
	// committed, by another scheduler or an earlier attempt. Nothing was written.
	AlreadyDone
	// RuleDeleted means the rule was deleted: no capture is due. Nothing was
	// written.
	RuleDeleted
	// RuleDisabled means the rule is turned off: no capture is due. Nothing
	// was written.
	RuleDisabled
)

func (o Outcome) String() string {
	switch o {
	case Committed:
		return "committed"
	case AlreadyDone:
		return "already done"
	case RuleDeleted:
		return "rule deleted"
	case RuleDisabled:
		return "rule disabled"
	}
	return fmt.Sprintf("Outcome(%d)", int(o))
}

// Plan builds the capture of a tick from the sequence as loaded: it must
// expect that entry and write it with Field set to the tick. It runs again on
// every attempt, so it reads the sources again after a conflict.
type Plan func(ctx context.Context, seq controlstate.Entry) (controlstate.UnitOfWork, error)

// Fallback plans the capture of a failure: called once when the store
// refuses the plan for good (controlstate.ErrInvalid or ErrRejected), so the
// tick still records something and is not run again on every interval.
type Fallback func(ctx context.Context, seq controlstate.Entry, failure error) (controlstate.UnitOfWork, error)

// ErrExhausted means the sequence kept moving for other reasons than this tick
// (rule changes, on-demand runs) for every attempt.
var ErrExhausted = errors.New("tick: sequence kept changing")

// Commit commits the capture of tick on the sequence seq at most once.
// instance names the scheduler replica: it goes into the idempotency key with
// the tick and the version read, so two replicas never share a key and a
// replica's retry of the same attempt replays its first outcome.
//
// fallback, at most one, plans the capture of a plan the store refused for
// good; without it the refusal is returned.
func Commit(ctx context.Context, cs controlstate.ControlState, seq controlstate.Key, tick, instance string, plan Plan, maxAttempts int, fallback ...Fallback) (Outcome, error) {
	if tick == "" || instance == "" {
		return 0, fmt.Errorf("%w: tick and instance are required", controlstate.ErrInvalid)
	}
	for attempt := 0; attempt < maxAttempts; attempt++ {
		snap, err := cs.Load(ctx, seq)
		if err != nil {
			return 0, err
		}
		cur := snap.Get(seq)
		switch err := rulelife.Evaluable(cur); {
		case errors.Is(err, rulelife.ErrNotFound) && cur.Exists():
			return RuleDeleted, nil
		case errors.Is(err, rulelife.ErrDisabled):
			return RuleDisabled, nil
		}
		if last := cur.Fields[Field]; last != "" && last >= tick {
			return AlreadyDone, nil
		}
		uow, err := plan(ctx, cur)
		if err != nil {
			return 0, err
		}
		if err := checkPlan(uow, cur, tick); err != nil {
			return 0, err
		}
		err = commitPlan(ctx, cs, uow, cur, seq, tick, instance)
		if refused(err) && len(fallback) > 0 && fallback[0] != nil {
			if uow, err = fallback[0](ctx, cur, err); err != nil {
				return 0, err
			}
			if err := checkPlan(uow, cur, tick); err != nil {
				return 0, err
			}
			err = commitPlan(ctx, cs, uow, cur, seq, tick, instance)
		}
		switch {
		case err == nil:
			return Committed, nil
		case errors.Is(err, controlstate.ErrConflict):
			continue // re-read: another tick's capture or a rule change took the version
		default:
			return 0, err
		}
	}
	return 0, ErrExhausted
}

// commitPlan commits a checked plan under the tick's key. The plan's
// own key goes in too: it hashes every version the plan read, so a re-plan
// after a conflict that left the sequence alone (a bump whose hold failed)
// never reuses the rejected key, and a fallback plan never shares the key of
// the plan it replaces.
func commitPlan(ctx context.Context, cs controlstate.ControlState, uow controlstate.UnitOfWork, cur controlstate.Entry, seq controlstate.Key, tick, instance string) error {
	sum := sha256.Sum256([]byte(uow.IdempotencyKey))
	uow.IdempotencyKey = fmt.Sprintf("tick:%s:%s:%s:v%d:%s", seq.ID, tick, instance, cur.Version, hex.EncodeToString(sum[:8]))
	_, err := cs.Commit(ctx, uow)
	return err
}

// refused reports a commit the store refused for good.
func refused(err error) bool {
	return errors.Is(err, controlstate.ErrInvalid) || errors.Is(err, controlstate.ErrRejected)
}

// checkPlan makes sure the capture claims the sequence as loaded and records
// the tick, which is what makes a second capture of the same tick impossible.
func checkPlan(uow controlstate.UnitOfWork, cur controlstate.Entry, tick string) error {
	expected := false
	for _, p := range uow.Expect {
		if p.Key == cur.Key {
			if p.Version != cur.Version {
				return fmt.Errorf("%w: the plan expects %s at v%d, loaded v%d", controlstate.ErrInvalid, cur.Key, p.Version, cur.Version)
			}
			expected = true
		}
	}
	for _, w := range uow.Put {
		if w.Key == cur.Key {
			if !expected {
				break
			}
			if w.Fields[Field] != tick {
				return fmt.Errorf("%w: the plan writes %s without %s=%s", controlstate.ErrInvalid, cur.Key, Field, tick)
			}
			return nil
		}
	}
	return fmt.Errorf("%w: the plan must expect and write %s", controlstate.ErrInvalid, cur.Key)
}
