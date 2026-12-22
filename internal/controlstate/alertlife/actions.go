package alertlife

import (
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
// the meta-alerts. A continuous rule uses ResolveCheckedRun.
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

// ResolveCheckedRun resolves an alert of a continuous rule by hand, after an
// evaluation run right now (RFC 0022, decision of 2026-10-12). If the
// evaluation still finds the alert failing, nothing is written and the
// result is ErrStillFailing, which the API answers with 409. Otherwise the
// evaluation's capture and the manual resolution land in one batch, so the
// resolution carries the evidence that the gap is gone. A rule that is turned
// off or deleted cannot be evaluated: its alerts, like the meta-alerts, are
// resolved without the check, and so they are when the rule stops while the
// check runs (its commit conflicts, and the retry finds it not evaluable).
//
// base is the caller's run, a template for
// the checking evaluation: its evaluation ID, capture and meta-alert fields.
// The rule, period, time, trigger and resolution are the action's.
func ResolveCheckedRun(ctx context.Context, s Store, a Action, eval Evaluator, maxAttempts int, base Run) (Summary, error) {
	if a.At.IsZero() || a.Actor == "" {
		return Summary{}, fmt.Errorf("%w: time and actor are required", controlstate.ErrInvalid)
	}
	e, err := a.read(ctx, s)
	if err != nil {
		return Summary{}, err
	}
	ruleID, period := e.Fields[FieldRule], e.Fields[FieldPeriod]
	_, seqKey := rulelife.Keys(ruleID)
	seq, err := s.Load(ctx, seqKey)
	if err != nil {
		return Summary{}, err
	}
	if period == MetaPeriod || notEvaluable(rulelife.Evaluable(seq.Get(seqKey))) {
		_, err := Resolve(ctx, s, a)
		return Summary{Resolved: 1}, err
	}
	a.Alert = controlstate.Entry{} // the check takes time: read the alert again after it
	run := base
	run.RuleID, run.Period, run.At, run.Trigger, run.Resolve, run.Tick = ruleID, period, a.At, "resolve", &a, ""
	sum, err := Evaluate(ctx, s, run, eval, maxAttempts)
	if notEvaluable(err) {
		_, err := Resolve(ctx, s, a)
		return Summary{Resolved: 1}, err
	}
	return sum, err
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
	FitAlert(f)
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
	receipt, err := cs.Commit(ctx, controlstate.UnitOfWork{
		// The event ID makes the key this action's own: a concurrent action on
		// the same version is another intent, which loses on the version
		// reference (ErrConflict, 409), not on the key. A transport retry of
		// this same unit of work keeps the key and replays.
		IdempotencyKey: fmt.Sprintf("%s:%s:v%d:%s", transition, a.Key.ID, e.Version, event),
		Expect:         []controlstate.Precondition{controlstate.Expect(e)},
		Put:            []controlstate.Write{{Key: a.Key, Fields: f, Move: move}},
		Records:        []controlstate.Record{{Kind: "activity", Subject: a.Key, Fields: activity}},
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
	if !until.After(a.At) {
		return controlstate.Entry{}, badRequest("a snooze must end in the future")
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
// every tick of every rule, evaluated or not. It can run again at any time.
//
// keep names the fields of the episode that the reopened alert carries on,
// as the planner's reopen does with the outcome's fields (severity, labels,
// evidence…): each takes its current value, the latest occurrence's when it
// belongs to this episode.
//
// A deletion of the rule may cross the sweep: the deletion's own sweep then
// misses the alerts reopened behind it. So the rule is read again after the
// last write, and the alerts of a deleted rule are closed as its deletion
// does. A deletion that lands after that read finds them open and closes them
// itself. If this read or the closing fails, startup recovery finishes it.
func ExpireAcceptances(ctx context.Context, s Store, ruleID string, at time.Time, maxAttempts int, keep ...string) (int, error) {
	reopened, wrote, err := expireAcceptances(ctx, s, ruleID, at, maxAttempts, keep)
	if !wrote {
		return reopened, err
	}
	deleted, lerr := ruleGone(ctx, s, ruleID)
	if lerr == nil && deleted {
		_, lerr = rulelife.CloseAlerts(ctx, s, ruleID, at.UTC().Format(time.RFC3339Nano), maxAttempts)
	}
	return reopened, errors.Join(err, lerr)
}

// ruleGone reports whether a rule is deleted, or was never created.
func ruleGone(ctx context.Context, cs controlstate.ControlState, ruleID string) (bool, error) {
	key, _ := rulelife.Keys(ruleID)
	snap, err := cs.Load(ctx, key)
	if err != nil {
		return false, err
	}
	rule := snap.Get(key)
	return !rule.Exists() || rulelife.Deleted(rule), nil
}

// expireAcceptances is the sweep of ExpireAcceptances. wrote reports whether
// it sent a write, landed or not: an answer lost on the way may hide one that
// did.
func expireAcceptances(ctx context.Context, s Store, ruleID string, at time.Time, maxAttempts int, keep []string) (reopened int, wrote bool, err error) {
	stamp := at.UTC().Format(time.RFC3339Nano)
	for range maxAttempts {
		// A deleted rule's alerts are closed by its deletion sweep: an expiry
		// must not reopen one behind it.
		gone, err := ruleGone(ctx, s, ruleID)
		if err != nil || gone {
			return reopened, wrote, err
		}
		conflict := false
		err = rulelife.Sweep(ctx, s, rulelife.KindAlert, map[string]string{FieldRule: ruleID, FieldStatus: StatusAccepted}, func(page []controlstate.Entry) error {
			expired := slices.DeleteFunc(page, func(e controlstate.Entry) bool { return !AcceptanceExpired(e, at) })
			if len(expired) == 0 {
				return nil
			}
			slices.SortFunc(expired, func(a, b controlstate.Entry) int { return strings.Compare(a.Key.ID, b.Key.ID) })
			uow := controlstate.UnitOfWork{}
			for _, e := range expired {
				carried := map[string]string{}
				for _, k := range keep {
					if v, ok := e.Fields[k]; ok {
						carried[k] = v
					}
				}
				f := Reopened(e, stamp, ReasonAcceptanceExpiry, e.Fields[FieldAmount], carried)
				FitAlert(f)
				uow.Expect = append(uow.Expect, controlstate.Expect(e))
				uow.Put = append(uow.Put, controlstate.Write{Key: e.Key, Fields: f, Move: map[string]int64{AssetAccepted: -1, AssetOpen: 1}})
				uow.Records = append(uow.Records, controlstate.Record{Kind: "activity", Subject: e.Key, Fields: map[string]string{
					"action": "alert.reopened", "reason": ReasonAcceptanceExpiry, "at": stamp,
					"event": uuid.Must(uuid.NewV7()).String(), "fromVersion": fmt.Sprint(e.Version),
					"fromStatus": StatusAccepted, "toStatus": StatusOpen, rulelife.FieldNotable: "true",
				}})
			}
			uow.IdempotencyKey = "expire:" + ruleID + ":" + versionsHash(uow) + ":" + stamp
			wrote = true
			_, err := s.Commit(ctx, uow)
			switch {
			case err == nil:
				reopened += len(expired)
			case errors.Is(err, controlstate.ErrConflict), errors.Is(err, controlstate.ErrKeyReused):
				// Another scheduler swept them first: walk the list again.
				conflict = true
			default:
				return err
			}
			return nil
		})
		if err != nil {
			return reopened, wrote, err
		}
		if !conflict {
			return reopened, wrote, nil
		}
	}
	return reopened, wrote, ErrExhausted
}
