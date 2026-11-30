// Package alertlife is the alert lifecycle of RFC 0022 on the controlstate
// port: the evaluation planner, and the actions people take on alerts.
//
// The planner turns what an evaluation found into one unit of work: the
// capture, which claims the next version of the rule's sequence, and every
// alert transition. Plan is pure: it reads nothing and writes nothing, so
// each transition is tested without a ledger. Evaluate and TickPlan load the
// state, run the template, plan and commit, and re-plan on a conflict.
//
// For each fingerprint of the evaluated period:
//
//	result \ alert   none    open or ack        resolved   accepted
//	fail             open    occurrence (bump)  reopen     occurrence while the amount is the
//	                                                       one accepted and expiresAt is ahead,
//	                                                       otherwise reopen
//	pass             -       auto-resolve       -          resolve
//
// An open, acknowledged or accepted alert of the period that the evaluation
// no longer reports counts as a pass. Alerts of other periods never move.
//
// An occurrence is a bump: it adds OCC and sets lastSeenAt without changing
// the alert's version, so an acknowledgement written meanwhile still lands.
// Every other transition expects the alert's version and moves its status
// unit, so a concurrent action makes the commit conflict instead of being
// overwritten.
//
// A failed read or evaluation moves no data alert: the capture records the
// error and the meta-alert evaluation.failed opens, or takes an occurrence.
// The next successful run resolves it. A plan with more alert transitions
// than one batch holds moves no data alert either, and opens alert.cap.
package alertlife

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
	"github.com/google/uuid"
)

// Alert statuses, as the projected field status holds them.
const (
	StatusOpen     = "open"
	StatusAck      = "ack"
	StatusResolved = rulelife.StatusResolved
	StatusAccepted = "accepted"
)

// Status units and the occurrence counter.
const (
	AssetOpen     = rulelife.AssetOpen
	AssetAck      = rulelife.AssetAck
	AssetAccepted = "ACCEPTED"
	AssetOcc      = "OCC"
)

// Alert fields. status, rule, period and fingerprint are projected.
const (
	FieldStatus         = rulelife.FieldStatus
	FieldRule           = rulelife.FieldRule
	FieldPeriod         = "period"
	FieldFingerprint    = "fingerprint"
	FieldAmount         = "amount"
	FieldOpenedAt       = "openedAt"
	FieldReopenReason   = "reopenReason"
	FieldResolution     = "resolution"
	FieldResolvedAt     = "resolvedAt"
	FieldAcceptedAmount = "acceptedAmount"
	FieldExpiresAt      = "expiresAt"
	FieldAcceptMode     = "acceptMode"
	// FieldAcceptLimit is the ceiling of an up_to acceptance given as a
	// limit or a margin; without it the ceiling is the amount accepted.
	FieldAcceptLimit     = "acceptLimit"
	FieldAcceptMarginBps = "acceptMarginBps"
	LiveLastSeenAt       = "lastSeenAt"
	LiveLastAmount       = "lastAmount"
)

// Resolutions and reopen reasons the planner writes.
const (
	ResolutionAuto = "auto"
	// ResolutionNotReported closes an alert the evaluation no longer reports,
	// for example after a rule change renamed its sources: the gap did not
	// pass, it left the result.
	ResolutionNotReported  = "not_reported"
	ResolutionManual       = "manual"
	ReasonFailedAgain      = "failed_again"
	ReasonAmountChanged    = "amount_changed"
	ReasonAcceptanceExpiry = "acceptance_expired"
)

// MetaPeriod is the period of the meta-alerts, which are about the rule, not
// about a period. MetaEvaluationFailed and MetaCap are their fingerprints.
const (
	MetaPeriod           = "meta"
	MetaEvaluationFailed = "evaluation.failed"
	MetaCap              = "alert.cap"
)

// DefaultMaxTransitions bounds the alert transitions of one evaluation.
const DefaultMaxTransitions = 200

// Outcome is what an evaluation found for one fingerprint. Amount is the
// signed integer the acceptance window compares, in minor units; empty when
// the template has none.
type Outcome struct {
	Fingerprint string
	Passed      bool
	Amount      string
}

// Run describes one evaluation.
type Run struct {
	RuleID  string
	Period  string
	At      time.Time
	Trigger string // "scheduled" or "manual"
	// Tick is the scheduled instant, empty on demand. It is written to the
	// sequence as tick.Field.
	Tick string
	// MaxTransitions bounds the alert transitions; 0 means the default.
	MaxTransitions int
	// NewEventID returns the ID of an alert event; nil means UUIDv7.
	NewEventID func() string
	// Resolve, when set, is a person's resolution checked by this
	// evaluation: the alert is resolved by hand only if the evaluation does
	// not find it failing (see ResolveChecked).
	Resolve *Action
}

// State is what the planner needs, loaded before the sources are read.
type State struct {
	Seq    controlstate.Entry
	Alerts []controlstate.Entry // the rule's alerts in the evaluated period
	Meta   map[string]controlstate.Entry
}

// Summary counts what a plan does.
type Summary struct {
	Verdict string // pass, fail or error
	// Kept counts the failures on an accepted alert that stays accepted.
	Opened, Occurred, Reopened, Resolved, Kept int
	Capped                                     bool
}

// AlertKey is the key of the alert of a rule, period and fingerprint. The
// fingerprint is hashed into the address; the field keeps it readable.
func AlertKey(ruleID, period, fingerprint string) controlstate.Key {
	sum := sha256.Sum256([]byte(fingerprint))
	return controlstate.Key{Kind: rulelife.KindAlert, ID: ruleID + ":" + period + ":" + hex.EncodeToString(sum[:16])}
}

// MetaKeys returns the keys of the rule's two meta-alerts.
func MetaKeys(ruleID string) []controlstate.Key {
	return []controlstate.Key{AlertKey(ruleID, MetaPeriod, MetaEvaluationFailed), AlertKey(ruleID, MetaPeriod, MetaCap)}
}

// Plan builds the unit of work of one evaluation from the state loaded
// before it and what it found: outcomes, or evalErr when the sources could
// not be read or evaluated. The idempotency key is set; tick.Commit replaces
// it with its own.
func Plan(run Run, st State, outcomes []Outcome, evalErr error) (controlstate.UnitOfWork, Summary, error) {
	if run.RuleID == "" || run.Period == "" || run.At.IsZero() {
		return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: rule, period and time are required", controlstate.ErrInvalid)
	}
	if run.Period == MetaPeriod {
		return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: period %q is reserved", controlstate.ErrInvalid, MetaPeriod)
	}
	if err := rulelife.Evaluable(st.Seq); err != nil {
		return controlstate.UnitOfWork{}, Summary{}, err
	}
	if r := run.Resolve; r != nil {
		if err := checkResolvable(run, st, r); err != nil {
			return controlstate.UnitOfWork{}, Summary{}, err
		}
		if evalErr != nil {
			return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: the evaluation that checks it failed: %w", ErrNotChecked, evalErr)
		}
	}
	p := &planner{run: run, at: run.At.UTC().Format(time.RFC3339Nano)}
	if p.run.NewEventID == nil {
		p.run.NewEventID = func() string { return uuid.Must(uuid.NewV7()).String() }
	}
	if p.run.MaxTransitions <= 0 {
		p.run.MaxTransitions = DefaultMaxTransitions
	}
	meta := func(fp string) controlstate.Entry {
		k := AlertKey(run.RuleID, MetaPeriod, fp)
		if e, ok := st.Meta[fp]; ok && e.Key == k {
			return e
		}
		return controlstate.Entry{Key: k}
	}

	sum := Summary{Verdict: "pass"}
	failing := 0
	if evalErr != nil {
		sum.Verdict = "error"
		p.fail(meta(MetaEvaluationFailed), MetaPeriod, Outcome{Fingerprint: MetaEvaluationFailed}, &sum)
	} else {
		seen := map[string]bool{}
		data := &planner{run: p.run, at: p.at}
		for _, o := range outcomes {
			if seen[o.Fingerprint] {
				return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: fingerprint %q reported twice", controlstate.ErrInvalid, o.Fingerprint)
			}
			seen[o.Fingerprint] = true
			if o.Amount != "" {
				if _, ok := new(big.Int).SetString(o.Amount, 10); !ok {
					return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: amount %q of %q is not an integer", controlstate.ErrInvalid, o.Amount, o.Fingerprint)
				}
			}
		}
		byKey := map[controlstate.Key]controlstate.Entry{}
		for _, a := range st.Alerts {
			byKey[a.Key] = a
		}
		dataSum := Summary{}
		for _, o := range slices.SortedFunc(slices.Values(outcomes), func(a, b Outcome) int { return cmp.Compare(a.Fingerprint, b.Fingerprint) }) {
			k := AlertKey(run.RuleID, run.Period, o.Fingerprint)
			e, ok := byKey[k]
			if !ok {
				e = controlstate.Entry{Key: k}
			}
			delete(byKey, k)
			if o.Passed {
				data.pass(e, ResolutionAuto, &dataSum)
			} else {
				failing++
				data.fail(e, run.Period, o, &dataSum)
			}
		}
		// Alerts of the period the evaluation no longer reports count as a pass.
		for _, k := range slices.SortedFunc(maps.Keys(byKey), func(a, b controlstate.Key) int { return cmp.Compare(a.ID, b.ID) }) {
			data.pass(byKey[k], ResolutionNotReported, &dataSum)
		}
		if data.stillFailing {
			return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: the evaluation still finds %s failing", ErrStillFailing, run.Resolve.Key.ID)
		}
		if failing > 0 {
			sum.Verdict = "fail"
		}
		if transitions := len(data.uow.Put) + len(data.uow.Bumps); transitions > p.run.MaxTransitions {
			if run.Resolve != nil {
				return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: the evaluation that checks it plans %d transitions", ErrNotChecked, transitions)
			}
			sum.Capped = true
			p.fail(meta(MetaCap), MetaPeriod, Outcome{Fingerprint: MetaCap, Amount: fmt.Sprint(transitions)}, &sum)
		} else {
			p.merge(data)
			sum.Opened, sum.Occurred, sum.Reopened = dataSum.Opened, dataSum.Occurred, dataSum.Reopened
			sum.Resolved, sum.Kept = dataSum.Resolved, dataSum.Kept
			p.pass(meta(MetaCap), ResolutionAuto, &Summary{})
		}
		p.pass(meta(MetaEvaluationFailed), ResolutionAuto, &Summary{})
	}

	// The capture claims the next version of the sequence.
	seqFields := maps.Clone(st.Seq.Fields)
	if seqFields == nil {
		seqFields = map[string]string{}
	}
	seqFields["last"] = "capture"
	seqFields["lastVerdict"] = sum.Verdict
	seqFields["lastCaptureAt"] = p.at
	if run.Tick != "" {
		seqFields[tick.Field] = run.Tick
	}
	capture := map[string]string{
		"verdict": sum.Verdict, "period": run.Period, "at": p.at, "trigger": run.Trigger,
		"failing": fmt.Sprint(failing), "outcomes": fmt.Sprint(len(outcomes)),
	}
	if run.Tick != "" {
		capture["tick"] = run.Tick
	}
	if evalErr != nil {
		capture["error"] = evalErr.Error()
	}
	if sum.Capped {
		capture["capped"] = "true"
	}
	p.uow.Expect = append([]controlstate.Precondition{controlstate.Expect(st.Seq)}, p.uow.Expect...)
	p.uow.Put = append([]controlstate.Write{{Key: st.Seq.Key, Fields: seqFields}}, p.uow.Put...)
	p.uow.Records = append([]controlstate.Record{{Kind: "capture", Subject: st.Seq.Key, Fields: capture}}, p.uow.Records...)
	p.uow.IdempotencyKey = idempotencyKey(run, p.uow)
	return p.uow, sum, nil
}

// idempotencyKey derives the key from the rule and every version the plan
// expects, so a re-plan after a conflict, which loaded at least one newer
// version, never reuses the key of the rejected attempt.
func idempotencyKey(run Run, uow controlstate.UnitOfWork) string {
	return "eval:" + run.RuleID + ":" + run.Period + ":" + versionsHash(uow)
}

// versionsHash hashes every version a unit of work expects.
func versionsHash(uow controlstate.UnitOfWork) string {
	h := sha256.New()
	for _, e := range slices.SortedFunc(slices.Values(uow.Expect), func(a, b controlstate.Precondition) int { return cmp.Compare(a.Key.String(), b.Key.String()) }) {
		_, _ = fmt.Fprintf(h, "%s@%d;", e.Key, e.Version) // a hash never fails to write
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

type planner struct {
	run Run
	at  string
	uow controlstate.UnitOfWork
	// stillFailing is set when the alert of run.Resolve failed again.
	stillFailing bool
}

func (p *planner) merge(o *planner) {
	p.uow.Expect = append(p.uow.Expect, o.uow.Expect...)
	p.uow.Put = append(p.uow.Put, o.uow.Put...)
	p.uow.Bumps = append(p.uow.Bumps, o.uow.Bumps...)
	p.uow.Records = append(p.uow.Records, o.uow.Records...)
}

func status(e controlstate.Entry) string {
	if !e.Exists() {
		return ""
	}
	return e.Fields[FieldStatus]
}

// write expects the alert as loaded, replaces its fields, moves its units and
// records the transition with its event ID.
func (p *planner) write(e controlstate.Entry, fields map[string]string, move map[string]int64, transition string) {
	p.uow.Expect = append(p.uow.Expect, controlstate.Expect(e))
	p.uow.Put = append(p.uow.Put, controlstate.Write{Key: e.Key, Fields: fields, Move: move})
	p.uow.Records = append(p.uow.Records, controlstate.Record{Kind: "activity", Subject: e.Key, Fields: map[string]string{
		"action": transition, "at": p.at, "event": p.run.NewEventID(), "fromVersion": fmt.Sprint(e.Version),
	}})
}

func (p *planner) bump(e controlstate.Entry, amount string) {
	live := map[string]string{LiveLastSeenAt: p.at}
	if amount != "" {
		live[LiveLastAmount] = amount
	}
	p.uow.Bumps = append(p.uow.Bumps, controlstate.Bump{Key: e.Key, Add: map[string]int64{AssetOcc: 1}, Live: live})
}

// reopened returns the fields of an alert that opens again: what identifies
// it stays, the previous resolution and acceptance go.
func (p *planner) reopened(e controlstate.Entry, o Outcome, reason string) map[string]string {
	f := map[string]string{
		FieldStatus: StatusOpen, FieldRule: e.Fields[FieldRule], FieldPeriod: e.Fields[FieldPeriod],
		FieldFingerprint: e.Fields[FieldFingerprint], FieldOpenedAt: p.at, FieldReopenReason: reason,
	}
	if o.Amount != "" {
		f[FieldAmount] = o.Amount
	}
	return f
}

func (p *planner) fail(e controlstate.Entry, period string, o Outcome, sum *Summary) {
	if r := p.run.Resolve; r != nil && r.Key == e.Key {
		p.stillFailing = true
	}
	switch status(e) {
	case "":
		f := map[string]string{FieldStatus: StatusOpen, FieldRule: p.run.RuleID, FieldPeriod: period, FieldFingerprint: o.Fingerprint, FieldOpenedAt: p.at}
		if o.Amount != "" {
			f[FieldAmount] = o.Amount
		}
		p.write(e, f, map[string]int64{AssetOpen: 1, AssetOcc: 1}, "alert.opened")
		sum.Opened++
	case StatusOpen, StatusAck:
		p.bump(e, o.Amount)
		sum.Occurred++
	case StatusAccepted:
		if reason := p.acceptanceEnds(e, o); reason != "" {
			p.write(e, p.reopened(e, o, reason), map[string]int64{AssetAccepted: -1, AssetOpen: 1, AssetOcc: 1}, "alert.reopened")
			sum.Reopened++
			return
		}
		p.bump(e, o.Amount)
		sum.Kept++
	default: // resolved
		p.write(e, p.reopened(e, o, ReasonFailedAgain), map[string]int64{AssetOpen: 1, AssetOcc: 1}, "alert.reopened")
		sum.Reopened++
	}
}

// acceptanceEnds returns why an accepted alert reopens on this failure, or
// "" while the acceptance holds.
func (p *planner) acceptanceEnds(e controlstate.Entry, o Outcome) string {
	return AcceptanceEnds(Acceptance{
		Amount: e.Fields[FieldAcceptedAmount], Mode: e.Fields[FieldAcceptMode],
		Limit: e.Fields[FieldAcceptLimit], ExpiresAt: e.Fields[FieldExpiresAt],
	}, p.run.At, o.Amount)
}

// Acceptance is what an acceptance recorded, as the alert stores it.
type Acceptance struct {
	Amount    string // the amount accepted, a signed integer in minor units
	Mode      string // AcceptExact or AcceptUpTo
	Limit     string // the ceiling of an up_to acceptance; "" means Amount
	ExpiresAt string // RFC 3339; "" on a periodic rule
}

// AcceptanceEnds returns why an acceptance ends on a failure that reports
// amount at the given time, or "" while it holds: expiresAt ahead, and the
// amount equal to the one accepted, or, up to, on the same side and within
// the ceiling. Both the planner and the prototype service call it.
func AcceptanceEnds(a Acceptance, at time.Time, amount string) string {
	if a.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339Nano, a.ExpiresAt)
		if err != nil || !at.Before(t) {
			return ReasonAcceptanceExpiry
		}
	}
	accepted, ok1 := new(big.Int).SetString(a.Amount, 10)
	now, ok2 := new(big.Int).SetString(amount, 10)
	switch {
	case ok1 != ok2:
		return ReasonAmountChanged
	case !ok1, accepted.Cmp(now) == 0:
		return ""
	case a.Mode == AcceptUpTo:
		ceiling := accepted
		if lim, ok := new(big.Int).SetString(a.Limit, 10); ok {
			ceiling = lim
		}
		if ceiling.Sign() == now.Sign() && now.CmpAbs(ceiling) <= 0 {
			return "" // on the same side, within the ceiling
		}
	}
	return ReasonAmountChanged
}

func (p *planner) pass(e controlstate.Entry, resolution string, sum *Summary) {
	unit := ""
	switch status(e) {
	case StatusOpen:
		unit = AssetOpen
	case StatusAck:
		unit = AssetAck
	case StatusAccepted:
		unit = AssetAccepted
	default:
		return
	}
	f := maps.Clone(e.Fields)
	f[FieldStatus] = StatusResolved
	f[FieldResolution] = resolution
	f[FieldResolvedAt] = p.at
	if r := p.run.Resolve; r != nil && r.Key == e.Key {
		f[FieldResolution] = ResolutionManual
		f["resolvedBy"], f["note"] = r.Actor, r.Note
	}
	p.write(e, f, map[string]int64{unit: -1}, "alert.resolved")
	sum.Resolved++
}

// Evaluator reads the sources and evaluates the rule's template.
type Evaluator func(ctx context.Context) ([]Outcome, error)

// Load reads the state of one evaluation: the sequence and the meta-alerts
// in one Load, the period's alerts in one List.
func Load(ctx context.Context, s rulelife.Store, ruleID, period string) (State, error) {
	_, seqKey := rulelife.Keys(ruleID)
	keys := append([]controlstate.Key{seqKey}, MetaKeys(ruleID)...)
	snap, err := s.Load(ctx, keys...)
	if err != nil {
		return State{}, err
	}
	st := State{Seq: snap.Get(seqKey), Meta: map[string]controlstate.Entry{
		MetaEvaluationFailed: snap.Get(keys[1]), MetaCap: snap.Get(keys[2]),
	}}
	st.Alerts, err = s.List(ctx, rulelife.KindAlert, map[string]string{FieldRule: ruleID, FieldPeriod: period})
	return st, err
}

// ErrExhausted means the state kept moving for every attempt.
var ErrExhausted = errors.New("alertlife: state kept changing")

// Evaluate runs an evaluation on demand: load, check the rule may be
// evaluated, read the sources, plan and commit, up to maxAttempts times.
// A conflict means the rule, its sequence or an alert moved: the next
// attempt loads again and reads the sources again.
func Evaluate(ctx context.Context, s rulelife.Store, run Run, eval Evaluator, maxAttempts int) (Summary, error) {
	for range maxAttempts {
		st, err := Load(ctx, s, run.RuleID, run.Period)
		if err != nil {
			return Summary{}, err
		}
		if err := rulelife.Evaluable(st.Seq); err != nil {
			return Summary{}, err
		}
		outcomes, evalErr := eval(ctx)
		uow, sum, err := Plan(run, st, outcomes, evalErr)
		if err != nil {
			return Summary{}, err
		}
		_, err = s.Commit(ctx, uow)
		if errors.Is(err, controlstate.ErrConflict) {
			continue
		}
		return sum, err
	}
	return Summary{}, ErrExhausted
}

// TickPlan adapts the planner to tick.Commit for a scheduled run: tick.Commit
// loads the sequence and stops on a deleted or disabled rule, or a tick
// already captured; TickPlan loads the alerts, reads the sources and plans.
func TickPlan(s rulelife.Store, run Run, eval Evaluator) tick.Plan {
	return func(ctx context.Context, seq controlstate.Entry) (controlstate.UnitOfWork, error) {
		st, err := Load(ctx, s, run.RuleID, run.Period)
		if err != nil {
			return controlstate.UnitOfWork{}, err
		}
		st.Seq = seq
		outcomes, evalErr := eval(ctx)
		uow, _, err := Plan(run, st, outcomes, evalErr)
		return uow, err
	}
}

var (
	// ErrStillFailing refuses a resolution the evaluation contradicts: the
	// gap is still there. The API answers 409 INVALID_TRANSITION.
	ErrStillFailing = errors.New("alertlife: the alert is still failing")
	// ErrNotChecked means the evaluation that checks a resolution could not
	// conclude: its read failed or its plan was too large. Nothing was
	// written; the person tries again.
	ErrNotChecked = errors.New("alertlife: the resolution could not be checked")
)

// checkResolvable checks that the alert to resolve is in the evaluated
// period, at the version the person read, and open or acknowledged.
func checkResolvable(run Run, st State, r *Action) error {
	for _, a := range st.Alerts {
		if a.Key != r.Key {
			continue
		}
		if r.IfMatch != controlstate.Absent && a.Version != r.IfMatch {
			return fmt.Errorf("%w: alert %s is at v%d, the request read v%d", controlstate.ErrConflict, r.Key.ID, a.Version, r.IfMatch)
		}
		_, err := liveUnit(a, "resolved")
		return err
	}
	return fmt.Errorf("%w: %s is not an alert of rule %s in period %s", ErrNotFound, r.Key.ID, run.RuleID, run.Period)
}
