package alertlife

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/google/uuid"
)

var (
	// ErrNotFound means the alert does not exist.
	ErrNotFound = errors.New("alertlife: alert not found")
	// ErrInvalidTransition means the alert's status forbids the action, for
	// example acknowledging a resolved alert. The API answers 409.
	ErrInvalidTransition = errors.New("alertlife: invalid transition")
)

// MaxAcceptance is the longest acceptance of an alert of a continuous rule.
const MaxAcceptance = 90 * 24 * time.Hour

// Action is what a person does on an alert.
type Action struct {
	Key controlstate.Key
	// IfMatch is the alert version the person read; Absent skips the check.
	// An occurrence does not change the version, so a repeat failure
	// written meanwhile does not make the action conflict.
	IfMatch controlstate.Version
	Actor   string // from the caller's token
	Note    string
	At      time.Time
}

// Ack acknowledges an open alert.
func Ack(ctx context.Context, cs controlstate.ControlState, a Action) (controlstate.Versions, error) {
	return act(ctx, cs, a, "alert.acknowledged", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		if status(e) != StatusOpen {
			return nil, fmt.Errorf("%w: an alert %s cannot be acknowledged", ErrInvalidTransition, status(e))
		}
		f[FieldStatus] = StatusAck
		f["ackBy"], f["ackAt"] = a.Actor, a.At.UTC().Format(time.RFC3339Nano)
		return map[string]int64{AssetOpen: -1, AssetAck: 1}, nil
	})
}

// Resolve resolves an open or acknowledged alert by hand, with a note. On a
// continuous rule the service evaluates the rule right after: a failure that
// is still there reopens the alert through the planner (failed_again).
func Resolve(ctx context.Context, cs controlstate.ControlState, a Action) (controlstate.Versions, error) {
	if a.Note == "" {
		return nil, fmt.Errorf("%w: a resolution needs a note", controlstate.ErrInvalid)
	}
	return act(ctx, cs, a, "alert.resolved", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		unit, err := liveUnit(e, "resolved")
		if err != nil {
			return nil, err
		}
		f[FieldStatus] = StatusResolved
		f[FieldResolution] = "manual"
		f[FieldResolvedAt] = a.At.UTC().Format(time.RFC3339Nano)
		f["resolvedBy"], f["note"] = a.Actor, a.Note
		return map[string]int64{unit: -1}, nil
	})
}

// Accept accepts an open or acknowledged alert as a business decision. The
// acceptance holds while later failures report the amount accepted, until
// expiresAt. A continuous rule needs expiresAt, at most MaxAcceptance ahead;
// a periodic rule refuses it, because its acceptance ends with the period.
func Accept(ctx context.Context, cs controlstate.ControlState, a Action, continuous bool, expiresAt *time.Time) (controlstate.Versions, error) {
	if a.Note == "" {
		return nil, fmt.Errorf("%w: an acceptance needs a note", controlstate.ErrInvalid)
	}
	switch {
	case continuous && expiresAt == nil:
		return nil, fmt.Errorf("%w: an acceptance on a continuous rule needs expiresAt", controlstate.ErrInvalid)
	case continuous && (!expiresAt.After(a.At) || expiresAt.Sub(a.At) > MaxAcceptance):
		return nil, fmt.Errorf("%w: expiresAt must be ahead, by %s at most", controlstate.ErrInvalid, MaxAcceptance)
	case !continuous && expiresAt != nil:
		return nil, fmt.Errorf("%w: an acceptance on a periodic rule ends with the period, expiresAt is refused", controlstate.ErrInvalid)
	}
	return act(ctx, cs, a, "alert.accepted", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		unit, err := liveUnit(e, "accepted")
		if err != nil {
			return nil, err
		}
		f[FieldStatus] = StatusAccepted
		f["acceptedBy"], f["acceptedAt"], f["note"] = a.Actor, a.At.UTC().Format(time.RFC3339Nano), a.Note
		// The amount accepted is the latest one the alert saw.
		f[FieldAcceptedAmount] = e.Fields[FieldAmount]
		if last := e.Live[LiveLastAmount]; last != "" {
			f[FieldAcceptedAmount] = last
		}
		if expiresAt != nil {
			f[FieldExpiresAt] = expiresAt.UTC().Format(time.RFC3339Nano)
		}
		return map[string]int64{unit: -1, AssetAccepted: 1}, nil
	})
}

func liveUnit(e controlstate.Entry, to string) (string, error) {
	switch status(e) {
	case StatusOpen:
		return AssetOpen, nil
	case StatusAck:
		return AssetAck, nil
	}
	return "", fmt.Errorf("%w: an alert %s cannot be %s", ErrInvalidTransition, status(e), to)
}

// act loads the alert, checks If-Match, and commits the transition: it
// expects the version read and moves the status unit, so a concurrent
// transition makes it fail with ErrConflict, which the API answers with 409.
func act(ctx context.Context, cs controlstate.ControlState, a Action, transition string, apply func(controlstate.Entry, map[string]string) (map[string]int64, error)) (controlstate.Versions, error) {
	if a.At.IsZero() || a.Actor == "" {
		return nil, fmt.Errorf("%w: time and actor are required", controlstate.ErrInvalid)
	}
	snap, err := cs.Load(ctx, a.Key)
	if err != nil {
		return nil, err
	}
	e := snap.Get(a.Key)
	if !e.Exists() {
		return nil, ErrNotFound
	}
	if a.IfMatch != controlstate.Absent && e.Version != a.IfMatch {
		return nil, fmt.Errorf("%w: alert %s is at v%d, the request read v%d", controlstate.ErrConflict, a.Key.ID, e.Version, a.IfMatch)
	}
	f := maps.Clone(e.Fields)
	move, err := apply(e, f)
	if err != nil {
		return nil, err
	}
	return cs.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: fmt.Sprintf("%s:%s:v%d", transition, a.Key.ID, e.Version),
		Expect:         []controlstate.Precondition{controlstate.Expect(e)},
		Put:            []controlstate.Write{{Key: a.Key, Fields: f, Move: move}},
		Records: []controlstate.Record{{Kind: "activity", Subject: a.Key, Fields: map[string]string{
			"action": transition, "at": a.At.UTC().Format(time.RFC3339Nano), "actor": a.Actor,
			"event": uuid.Must(uuid.NewV7()).String(), "fromVersion": fmt.Sprint(e.Version),
		}}},
	})
}
