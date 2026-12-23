package alertlife

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

var (
	// ErrNotFound means the alert does not exist.
	ErrNotFound = errors.New("alertlife: alert not found")
	// ErrInvalidTransition means the alert's status forbids the action, for
	// example acknowledging a resolved alert. The API answers 409.
	ErrInvalidTransition = errors.New("alertlife: invalid transition")
	// ErrBadRequest means the person asked the action wrongly, whatever the
	// alert's state: an acceptance without its expiresAt, or with a ceiling
	// that does not fit the gap. The API answers 400 with the reason.
	ErrBadRequest = errors.New("alertlife: bad request")
)

// RequestError is an action the person asked wrongly. It matches
// ErrBadRequest, and carries the reason in the API's words so the API can
// answer it as it is. It is not controlstate.ErrInvalid, which the API
// answers as a bug: the control ledger refusing a unit of work.
type RequestError struct {
	Reason string
}

func (e *RequestError) Error() string { return ErrBadRequest.Error() + ": " + e.Reason }

func (e *RequestError) Unwrap() error { return ErrBadRequest }

func badRequest(format string, args ...any) error {
	return &RequestError{Reason: fmt.Sprintf(format, args...)}
}

// TransitionError is an action the alert's status forbids. It matches
// ErrInvalidTransition, and carries the status and the action so the API can
// word them in its own terms.
type TransitionError struct {
	// Status is the alert's stored status (StatusOpen, StatusAck, ...).
	Status string
	// Action is what the request asked, as a past participle: acknowledged,
	// resolved, accepted, snoozed.
	Action string
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("%s: an alert %s cannot be %s", ErrInvalidTransition, e.Status, e.Action)
}

func (e *TransitionError) Unwrap() error { return ErrInvalidTransition }

// MaxAcceptance is the longest acceptance of an alert of a continuous rule.
const MaxAcceptance = 90 * 24 * time.Hour

// MaxSnooze is the longest snooze. Without a bound, a date meant as "for
// ever" can leave the years RFC 3339 writes once in UTC, and the alert it is
// stored on would never read back.
const MaxSnooze = 90 * 24 * time.Hour

// Action is what a person does on an alert.
type Action struct {
	Key controlstate.Key
	// Alert is the alert as the caller just read it. The action is planned on
	// it, so a change since then makes the commit conflict. When it is empty,
	// the action loads the alert itself.
	Alert controlstate.Entry
	// IfMatch is the alert version the person read; Absent skips the check.
	// An occurrence takes a version, so an action based on the gap read
	// before it conflicts.
	IfMatch controlstate.Version
	Actor   string // from the caller's token
	Note    string
	At      time.Time
	// Extra holds fields the caller keeps on the alert with the action, such
	// as the transaction references of a resolution. They also go to the
	// activity record. The action's own fields win.
	Extra map[string]string
}

// read returns the alert the action is planned on.
func (a Action) read(ctx context.Context, cs controlstate.ControlState) (controlstate.Entry, error) {
	e := a.Alert
	if !e.Exists() {
		snap, err := cs.Load(ctx, a.Key)
		if err != nil {
			return controlstate.Entry{}, err
		}
		if e = snap.Get(a.Key); !e.Exists() {
			return controlstate.Entry{}, ErrNotFound
		}
	}
	return e, nil
}

// checkVersion checks the version the person read, when they sent one.
func (a Action) checkVersion(e controlstate.Entry) error {
	if a.IfMatch != controlstate.Absent && e.Version != a.IfMatch {
		return fmt.Errorf("%w: alert %s is at v%d, the request read v%d", controlstate.ErrConflict, a.Key.ID, e.Version, a.IfMatch)
	}
	return nil
}

// Ack acknowledges an open alert. Like every action, it returns the alert as
// it wrote it.
func Ack(ctx context.Context, cs controlstate.ControlState, a Action) (controlstate.Entry, error) {
	return act(ctx, cs, a, "alert.acknowledged", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		if status(e) != StatusOpen {
			return nil, &TransitionError{Status: status(e), Action: "acknowledged"}
		}
		f[FieldStatus] = StatusAck
		f["ackBy"], f["ackAt"] = a.Actor, a.At.UTC().Format(time.RFC3339Nano)
		return map[string]int64{AssetOpen: -1, AssetAck: 1}, nil
	})
}

// Resolve resolves an open or acknowledged alert by hand, with an optional
// note, without checking the sources. It serves periodic rules after their
// cut-off, which cannot be evaluated again, rules that are turned off, and
// the meta-alerts. A continuous rule uses ResolveChecked.
func Resolve(ctx context.Context, cs controlstate.ControlState, a Action) (controlstate.Entry, error) {
	return act(ctx, cs, a, "alert.resolved", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		unit, err := liveUnit(e, "resolved")
		if err != nil {
			return nil, err
		}
		rulelife.ClearSnooze(f)
		f[FieldStatus] = StatusResolved
		f[FieldResolution] = "manual"
		f[FieldResolvedAt] = a.At.UTC().Format(time.RFC3339Nano)
		f["resolvedBy"], f["note"] = a.Actor, a.Note
		return map[string]int64{unit: -1}, nil
	})
}

var (
	// ErrStillFailing refuses a resolution the evaluation contradicts: the
	// gap is still there. The API answers 409 INVALID_TRANSITION.
	ErrStillFailing = errors.New("alertlife: the alert is still failing")
	// ErrNotChecked means the evaluation that checks a resolution failed: the
	// person tries again.
	ErrNotChecked = errors.New("alertlife: the resolution could not be checked")
)

// ResolveChecked resolves an alert of a continuous rule by hand, after an
// evaluation run right now (RFC 0022): an evaluation like any other, except
// that if it closes this alert, the person did. It returns the alert as closed.
// Otherwise the capture says why: the gap is still there (ErrStillFailing), or
// the evaluation failed (ErrNotChecked). An alert that someone else closed or
// changed meanwhile is a conflict.
//
// A rule that is turned off or deleted cannot be evaluated: its alerts are
// resolved without the check.
//
// run is the caller's evaluation of the alert's rule.
func ResolveChecked(ctx context.Context, s Store, a Action, run Run, eval Evaluator, maxAttempts int) (controlstate.Entry, error) {
	e, err := a.read(ctx, s)
	if err != nil {
		return controlstate.Entry{}, err
	}
	_, forbidden := liveUnit(e, "resolved")
	if err := cmp.Or(a.checkVersion(e), forbidden); err != nil {
		return controlstate.Entry{}, err
	}
	a.Alert = controlstate.Entry{} // the check takes time: Resolve reads the alert again after it
	run.Resolve = &a
	closed, failing := &closing{Store: s}, false
	capture, err := Evaluate(ctx, closed, run, func(ctx context.Context, rule controlstate.Entry, active []string) ([]Outcome, error) {
		found, err := eval(ctx, rule, active)
		failing = slices.ContainsFunc(found, func(o Outcome) bool { return !o.Passed && o.Fingerprint == e.Fields[FieldFingerprint] })
		return found, err
	}, maxAttempts)
	switch {
	case closed.alert.Exists():
		return closed.alert, nil // whatever became of the rest
	case notEvaluable(err):
		return Resolve(ctx, s, a)
	case err != nil:
		return controlstate.Entry{}, err
	case capture.Fields[FieldVerdict] == VerdictError:
		return controlstate.Entry{}, fmt.Errorf("%w: %s", ErrNotChecked, capture.Fields[FieldError])
	case failing:
		return controlstate.Entry{}, ErrStillFailing
	}
	return controlstate.Entry{}, fmt.Errorf("%w: alert %s moved during the check", controlstate.ErrConflict, a.Key.ID)
}

// closing keeps the alert that the evaluation closed for a person, as written.
type closing struct {
	Store
	alert controlstate.Entry
}

func (c *closing) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	r, err := c.Store.Commit(ctx, uow)
	if i := slices.IndexFunc(uow.Put, byHand); err == nil && i >= 0 {
		w := uow.Put[i]
		c.alert = controlstate.Entry{Key: w.Key, Version: r.Versions[w.Key], Fields: w.Fields}
	}
	return r, err
}

// notEvaluable reports whether err says the rule cannot be evaluated: it is
// turned off or deleted.
func notEvaluable(err error) bool {
	return errors.Is(err, rulelife.ErrDisabled) || errors.Is(err, rulelife.ErrNotFound)
}

// AcceptOptions are the choices of the person who accepts an alert.
type AcceptOptions struct {
	// Continuous tells whether the rule is continuous; the API reads it from
	// the rule.
	Continuous bool
	// ExpiresAt ends the acceptance: required on a continuous rule, at most
	// MaxAcceptance ahead, and refused on a periodic rule, whose acceptance
	// ends with the period.
	ExpiresAt *time.Time
	// UpTo accepts the gap up to a ceiling: a later failure on the same side
	// whose amount is no larger in absolute value than the ceiling stays
	// accepted. Without Limit or MarginBps the ceiling is the amount
	// accepted. By default the acceptance holds for that exact amount only.
	UpTo bool
	// Limit sets the ceiling explicitly, as a signed integer in the gap's
	// unit (minor units of the asset, or basis points for
	// exchange_rate_bounds), on the side of the gap and not below it. It
	// implies UpTo.
	Limit string
	// MarginBps sets the ceiling as the amount accepted plus a margin, in
	// basis points (1,000 = 10 %), at most MaxMarginBps. It implies UpTo.
	MarginBps int64
}

// CheckExpiry checks expiresAt against the rule's period type at the
// acceptance time: required on a continuous rule, ahead by MaxAcceptance at
// most, and refused on a periodic rule.
func (o AcceptOptions) CheckExpiry(at time.Time) error {
	switch {
	case o.Continuous && o.ExpiresAt == nil:
		return badRequest("an acceptance on a continuous rule needs expiresAt")
	case o.Continuous && (!o.ExpiresAt.After(at) || o.ExpiresAt.Sub(at) > MaxAcceptance):
		return badRequest("expiresAt must be in the future, %d days ahead at most", MaxAcceptance/(24*time.Hour))
	case !o.Continuous && o.ExpiresAt != nil:
		return badRequest("an acceptance on a periodic rule ends with the period: expiresAt is refused")
	}
	return nil
}

// MaxMarginBps bounds the margin of an acceptance: 100 %.
const MaxMarginBps = 10_000

// Ceiling returns the ceiling of an up-to acceptance of the amount
// accepted, from Limit or MarginBps, as a signed integer string. It returns
// "" when the ceiling is the amount accepted itself. A margin is rounded
// towards the amount accepted, so the ceiling never exceeds what was asked.
func (o AcceptOptions) Ceiling(accepted string) (string, error) {
	if o.Limit == "" && o.MarginBps == 0 {
		return "", nil
	}
	if o.Limit != "" && o.MarginBps != 0 {
		return "", badRequest("give a limit or a margin, not both")
	}
	acc, ok := new(big.Int).SetString(accepted, 10)
	if !ok || acc.Sign() == 0 {
		return "", badRequest("the alert has no amount to accept up to")
	}
	if o.MarginBps != 0 {
		if o.MarginBps < 0 || o.MarginBps > MaxMarginBps {
			return "", badRequest("marginBps must be between 1 and %d", MaxMarginBps)
		}
		abs := new(big.Int).Abs(acc)
		abs.Mul(abs, big.NewInt(MaxMarginBps+o.MarginBps))
		abs.Quo(abs, big.NewInt(MaxMarginBps)) // truncates towards the amount accepted
		if acc.Sign() < 0 {
			abs.Neg(abs)
		}
		return abs.String(), nil
	}
	lim, ok := new(big.Int).SetString(o.Limit, 10)
	switch {
	case !ok:
		return "", badRequest("limit %q is not an integer in the gap's unit", o.Limit)
	case lim.Sign() != acc.Sign():
		return "", badRequest("limit %s is not on the side of the gap %s", lim, acc)
	case lim.CmpAbs(acc) < 0:
		return "", badRequest("limit %s is below the gap %s: the next run would reopen the alert", lim, acc)
	}
	return lim.String(), nil
}

// Accept modes, as the field acceptMode records them.
const (
	AcceptExact = "exact"
	AcceptUpTo  = "up_to"
)

// Accept accepts an open or acknowledged alert as a business decision. The
// acceptance holds while later failures stay within what was accepted (see
// AcceptOptions), until expiresAt. It does not look at the alert's rule: the
// caller refuses it on a deleted one. An acceptance that crosses the deletion
// ends as one given just before it, since the deletion leaves accepted alerts
// as they are.
func Accept(ctx context.Context, cs controlstate.ControlState, a Action, opts AcceptOptions) (controlstate.Entry, error) {
	expiresAt := opts.ExpiresAt
	if a.Note == "" {
		return controlstate.Entry{}, badRequest("an acceptance needs a note")
	}
	if err := opts.CheckExpiry(a.At); err != nil {
		return controlstate.Entry{}, err
	}
	return act(ctx, cs, a, "alert.accepted", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		unit, err := liveUnit(e, "accepted")
		if err != nil {
			return nil, err
		}
		rulelife.ClearSnooze(f)
		f[FieldStatus] = StatusAccepted
		f["acceptedBy"], f["acceptedAt"], f["note"] = a.Actor, a.At.UTC().Format(time.RFC3339Nano), a.Note
		// The amount accepted is the latest one the alert saw.
		f[FieldAcceptedAmount] = e.Fields[FieldAmount]
		limit, err := opts.Ceiling(f[FieldAcceptedAmount])
		if err != nil {
			return nil, err
		}
		if expiresAt != nil {
			f[FieldExpiresAt] = expiresAt.UTC().Format(time.RFC3339Nano)
		}
		f[FieldAcceptMode] = AcceptExact
		if opts.UpTo || limit != "" {
			f[FieldAcceptMode] = AcceptUpTo
		}
		if limit != "" {
			// The request and the ceiling it gives are both kept: an auditor
			// reads the limit without redoing the arithmetic.
			f[FieldAcceptLimit] = limit
		}
		if opts.MarginBps != 0 {
			f[FieldAcceptMarginBps] = fmt.Sprint(opts.MarginBps)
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
	return "", &TransitionError{Status: status(e), Action: to}
}

// act takes the alert as read, checks If-Match, and commits the transition: it
// expects the version read and moves the status unit, so a concurrent
// transition makes it fail with ErrConflict, which the API answers with 409.
// It returns the alert as committed: the unit of work holds every field, and
// the receipt gives the version, so nothing is read back.
func act(ctx context.Context, cs controlstate.ControlState, a Action, transition string, apply func(controlstate.Entry, map[string]string) (map[string]int64, error)) (controlstate.Entry, error) {
	if a.At.IsZero() || a.Actor == "" {
		return controlstate.Entry{}, fmt.Errorf("%w: time and actor are required", controlstate.ErrInvalid)
	}
	e, err := a.read(ctx, cs)
	if err != nil {
		return controlstate.Entry{}, err
	}
	if err := a.checkVersion(e); err != nil {
		return controlstate.Entry{}, err
	}
	f := maps.Clone(e.Fields)
	maps.Copy(f, a.Extra)
	move, err := apply(e, f)
	if err != nil {
		return controlstate.Entry{}, err
	}
	activity := maps.Clone(a.Extra)
	if activity == nil {
		activity = map[string]string{}
	}
	event := uuid.Must(uuid.NewV7()).String()
	maps.Copy(activity, map[string]string{
		"action": transition, "at": a.At.UTC().Format(time.RFC3339Nano), "actor": a.Actor,
		"event": event, "fromVersion": fmt.Sprint(e.Version),
		"fromStatus": status(e), "toStatus": f[FieldStatus], rulelife.FieldNotable: "true",
	})
	if a.Note != "" {
		activity["note"] = a.Note
	}
	w := e.Write(f)
	w.Move, w.Record = move, &controlstate.Record{Kind: "activity", Fields: activity}
	receipt, err := cs.Commit(ctx, controlstate.UnitOfWork{
		// The event ID makes the unit this action's own: a concurrent action on
		// the same version loses on it (ErrConflict, 409), even with the same
		// content, while a transport retry of this one replays.
		Put: []controlstate.Write{w},
	})
	if err != nil {
		return controlstate.Entry{}, err
	}
	return controlstate.Entry{Key: a.Key, Version: receipt.Versions[a.Key], Fields: f, Balances: moved(e.Balances, move)}, nil
}

// moved returns the balances after a move, without the assets at zero, as a
// store loads them.
func moved(balances, move map[string]int64) map[string]int64 {
	out := maps.Clone(balances)
	if out == nil {
		out = map[string]int64{}
	}
	for asset, n := range move {
		out[asset] += n
	}
	maps.DeleteFunc(out, func(_ string, n int64) bool { return n == 0 })
	if len(out) == 0 {
		return nil
	}
	return out
}

// Snooze mutes an alert's notifications until the given time, without
// changing its status: an open or acknowledged alert keeps failing and keeps
// counting. It takes a version, so an action that read the alert before the
// snooze conflicts. A snooze ends at its time, by Unsnooze, or when the alert
// closes (rulelife.SnoozeFields); a reopened alert starts unmuted.
func Snooze(ctx context.Context, cs controlstate.ControlState, a Action, until time.Time) (controlstate.Entry, error) {
	if !until.After(a.At) || until.Sub(a.At) > MaxSnooze {
		return controlstate.Entry{}, badRequest("until must be in the future, %d days ahead at most", MaxSnooze/(24*time.Hour))
	}
	return act(ctx, cs, a, "alert.snoozed", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		if _, err := liveUnit(e, "snoozed"); err != nil {
			return nil, err
		}
		f[FieldSnoozedUntil] = until.UTC().Format(time.RFC3339Nano)
		f["snoozedBy"], f["snoozedAt"], f["snoozeNote"] = a.Actor, a.At.UTC().Format(time.RFC3339Nano), a.Note
		return nil, nil
	})
}

// Unsnooze lifts a snooze. An alert that is not snoozed is returned as it is,
// with no write.
func Unsnooze(ctx context.Context, cs controlstate.ControlState, a Action) (controlstate.Entry, error) {
	e, err := a.read(ctx, cs)
	if err != nil {
		return controlstate.Entry{}, err
	}
	if e.Fields[FieldSnoozedUntil] == "" {
		return e, a.checkVersion(e)
	}
	a.Alert = e
	return act(ctx, cs, a, "alert.unsnoozed", func(e controlstate.Entry, f map[string]string) (map[string]int64, error) {
		rulelife.ClearSnooze(f)
		return nil, nil
	})
}

// FieldSnoozedUntil holds the end of a snooze, RFC 3339; absent when the alert
// is not snoozed.
const FieldSnoozedUntil = "snoozedUntil"

// Store is what the evaluation and the sweeps need: commits and lists.
type Store = rulelife.Store

// AcceptanceExpired reports whether an accepted alert is past its expiresAt
// at the given time. The API shows such an alert as expired even before the
// sweep reopens it.
func AcceptanceExpired(e controlstate.Entry, at time.Time) bool {
	if status(e) != StatusAccepted || e.Fields[FieldExpiresAt] == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, e.Fields[FieldExpiresAt])
	return err != nil || !at.Before(t)
}

// ExpireAcceptances reopens the rule's accepted alerts that are past their
// expiresAt, with the reason acceptance_expired, in batches. A rule that is
// not evaluated any more would otherwise keep them accepted for good: the
// planner only reopens them on the next failure. The scheduler runs it on
// every tick of each rule that may hold one, evaluated or not. It can run again at any time.
//
// keep names the fields of the episode that the reopened alert carries on,
// as the planner's reopen does with the outcome's fields (severity, labels,
// evidence…): each takes its current value, the latest occurrence's when it
// belongs to this episode.
//
// Each batch claims the next version of the rule's sequence, like an
// evaluation and a deletion do. A deletion that lands first makes the batch
// conflict, and the next attempt finds the rule deleted and stops: the alert
// stays accepted. One that lands after finds the alert open and closes it.
func ExpireAcceptances(ctx context.Context, s Store, ruleID string, at time.Time, maxAttempts int, keep ...string) (int, error) {
	reopened := 0
	_, seqKey := rulelife.Keys(ruleID)
	for range maxAttempts {
		snap, err := s.Load(ctx, seqKey)
		if err != nil {
			return reopened, err
		}
		// Read before the list: every write of this walk expects it.
		seq := snap.Get(seqKey)
		if !seq.Exists() || rulelife.Deleted(seq) {
			return reopened, nil
		}
		err = rulelife.Sweep(ctx, s, rulelife.KindAlert, controlstate.Match{FieldRule: {ruleID}, FieldStatus: {StatusAccepted}}, func(page []controlstate.Entry) error {
			expired := slices.DeleteFunc(page, func(e controlstate.Entry) bool { return !AcceptanceExpired(e, at) })
			if len(expired) == 0 {
				return nil
			}
			receipt, err := s.Commit(ctx, expiryBatch(seq, expired, at, keep))
			if err != nil {
				return err
			}
			reopened += len(expired)
			seq.Version = receipt.Versions[seqKey]
			return nil
		})
		// The sequence or an alert moved, or another scheduler swept them
		// first: start again from the sequence.
		if !errors.Is(err, controlstate.ErrConflict) {
			return reopened, err
		}
	}
	return reopened, ErrExhausted
}

// expiryBatch reopens the expired alerts of one page and claims the next
// version of the rule's sequence.
func expiryBatch(seq controlstate.Entry, expired []controlstate.Entry, at time.Time, keep []string) controlstate.UnitOfWork {
	stamp := at.UTC().Format(time.RFC3339Nano)
	slices.SortFunc(expired, func(a, b controlstate.Entry) int { return strings.Compare(a.Key.ID, b.Key.ID) })
	uow := controlstate.UnitOfWork{Put: []controlstate.Write{seq.Write(seq.Fields)}}
	for _, e := range expired {
		carried := map[string]string{}
		for _, k := range keep {
			if v, ok := e.Fields[k]; ok {
				carried[k] = v
			}
		}
		f := Reopened(e, stamp, ReasonAcceptanceExpiry, e.Fields[FieldAmount], carried)
		w := e.Write(f)
		w.Move = map[string]int64{AssetAccepted: -1, AssetOpen: 1}
		w.Record = &controlstate.Record{Kind: "activity", Fields: map[string]string{
			"action": "alert.reopened", "reason": ReasonAcceptanceExpiry, "at": stamp,
			"event": uuid.Must(uuid.NewV7()).String(), "fromVersion": fmt.Sprint(e.Version),
			"fromStatus": StatusAccepted, "toStatus": StatusOpen, rulelife.FieldNotable: "true",
		}}
		uow.Put = append(uow.Put, w)
	}
	return uow
}
