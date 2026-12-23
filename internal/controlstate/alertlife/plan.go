// Package alertlife is the alert lifecycle of RFC 0022 on the controlstate
// port: the evaluation planner, and the actions people take on alerts.
//
// The planner turns what an evaluation found into units of work: every alert
// transition, then the capture. Most evaluations fit one. A larger one is cut
// into batches that the store accepts, each of which claims the next version of
// the rule's sequence. The capture comes with the last one, so an evaluation
// that has a capture is complete, and the batches before it mark the sequence
// as running (rulelife.FieldRunningSince).
//
// Plan is pure: it reads nothing and writes nothing, so each transition is
// tested without a ledger. Evaluate loads the state, runs the template, plans
// and commits; EvaluateTick is Evaluate for a scheduled instant.
//
// For each fingerprint of the evaluated period:
//
//	result \ alert   none    open or ack        resolved   accepted
//	fail             open    occurrence         reopen     occurrence while the amount is the
//	                                                       one accepted and expiresAt is ahead,
//	                                                       otherwise reopen
//	pass             -       auto-resolve       -          resolve
//
// An open, acknowledged or accepted alert of the period that the evaluation
// no longer reports counts as a pass. Alerts of other periods never move.
//
// An occurrence replaces the alert's evidence, amount and lastSeenAt, and adds
// one to its occurrences. A failure that reports the evidence and amount the alert already holds
// records none: nothing moved, so nothing is written and no event goes out.
// Every transition, an occurrence included, expects the alert's version and
// takes the next one. A concurrent action makes the commit conflict instead
// of being overwritten, and an action based on the gap read before an
// occurrence conflicts too.
//
// A failed read or evaluation moves no data alert: the capture records the
// error and the meta-alert evaluation.failed opens, or takes an occurrence.
// The next successful run resolves it. An evaluation with more alerts to open
// or reopen than the rule allows is a failed evaluation too.
package alertlife

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
)

// Alert statuses, as the indexed field status holds them.
const (
	StatusOpen     = rulelife.StatusOpen
	StatusAck      = rulelife.StatusAck
	StatusResolved = rulelife.StatusResolved
	StatusAccepted = "accepted"
)

// Status units.
const (
	AssetOpen     = rulelife.AssetOpen
	AssetAck      = rulelife.AssetAck
	AssetAccepted = "ACCEPTED"
)

// Alert fields. id, status, rule, period and fingerprint are indexed.
const (
	// FieldID is the alert's API identifier, AlertUUID of its key.
	FieldID             = "id"
	FieldStatus         = rulelife.FieldStatus
	FieldRule           = rulelife.FieldRule
	FieldPeriod         = "period"
	FieldFingerprint    = "fingerprint"
	FieldAmount         = "amount"
	FieldOpenedAt       = "openedAt"
	FieldFirstSeenAt    = "firstSeenAt"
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
	// FieldLastSeenAt is the time of the alert's last occurrence; absent
	// until the alert has one since it last opened.
	FieldLastSeenAt = "lastSeenAt"
	// FieldOccurrences counts the failures recorded on the alert since it was
	// created: its opening, its occurrences and its reopenings on a failure.
	FieldOccurrences = "occurrences"
	// FieldSeverity and FieldLabels are the rule's when the alert opened or
	// last reopened: an occurrence keeps them.
	FieldSeverity = "severity"
	FieldLabels   = "labels"
	// FieldCheck identifies what the rule checked when the evaluation wrote
	// the failure (templates.CheckID). An acceptance holds for that check
	// only.
	FieldCheck = "check"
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
	// ReasonRuleChanged reopens an accepted alert whose rule now checks
	// something else: nobody accepted the gap it finds.
	ReasonRuleChanged = "rule_changed"
)

// MetaPeriod is the period of the meta-alert evaluation.failed, which is about
// the rule, not about a period.
const (
	MetaPeriod           = "meta"
	MetaEvaluationFailed = "evaluation.failed"
)

// FieldError is the message of a failed evaluation, on its capture and on
// evaluation.failed.
const FieldError = "error"

// The actions of the transitions an evaluation makes. An occurrence is a
// repeat failure whose evidence or amount changed.
const (
	actionOpened   = "alert.opened"
	actionReopened = "alert.reopened"
	actionResolved = "alert.resolved"
	actionOccurred = "alert.occurred"
)

// DefaultMaxAlerts bounds the alerts one evaluation opens and reopens, unless
// the rule sets another limit: all or nothing (ErrTooManyAlerts).
const DefaultMaxAlerts = 200

// The part of a batch kept for what a plan adds to its data alerts: the
// sequence, the capture, the meta-alert with its activity record, and an
// idempotency marker.
const (
	reserveBytes   = 2*CaptureFieldBytes + 32<<10
	reserveEntries = 72
)

// Outcome is what an evaluation found for one fingerprint. Amount is the
// signed integer the acceptance window compares, in the gap's unit: minor
// units of the asset, or basis points for exchange_rate_bounds (see
// templates.Outcome.Gap); empty when the template has none.
//
// Extra holds what the caller keeps about a failure, such as its evidence:
// written to the alert's fields when it opens or reopens, and over them on an
// occurrence, except FieldSeverity and FieldLabels, which an occurrence keeps.
type Outcome struct {
	Fingerprint string
	Passed      bool
	Amount      string
	Extra       map[string]string
}

// Run describes one evaluation.
type Run struct {
	RuleID  string
	Period  string
	At      time.Time
	Trigger string // "scheduled" or "manual"
	// Now tells the time when the evaluation reads its sources again: the new
	// reading replaces At, so a run never dates its writes before those of the
	// evaluation or the rule change it reads again for. Nil keeps At.
	Now func() time.Time
	// Tick is the scheduled instant, empty on demand. It is written to the
	// sequence as FieldTick.
	Tick string
	// MaxAlerts returns how many alerts the rule lets one evaluation open and
	// reopen; nil, or 0, means DefaultMaxAlerts. The planner calls it on the
	// rule each attempt loaded.
	MaxAlerts func(rule controlstate.Entry) int
	// BatchBytes and BatchEntries bound the alerts of one batch, as
	// controlstate.WriteBytes and WriteEntries measure them; 0 means what the
	// store takes, less the reserve.
	BatchBytes, BatchEntries int
	// NewEventID returns the ID of an alert event; nil means UUIDv7.
	NewEventID func() string
	// Resolve, when set, is a person's resolution checked by this
	// evaluation: the alert is resolved by hand only if the evaluation does
	// not find it failing (see ResolveCheckedRun).
	Resolve *Action
	// Capture holds extra fields of the capture record. The planner's own
	// fields win. Its evidence, when set, replaces the evidence of every
	// outcome that the planner collects otherwise.
	Capture map[string]string
	// Meta holds extra fields of a meta-alert that opens or reopens, such as
	// its severity; Outcome.Extra plays this part for data alerts.
	Meta map[string]string
	// EvaluationID names the evaluation on its capture and on every
	// transition it records; empty means none.
	EvaluationID string
}

// FieldFailedStage is the stage an evaluation failed at: read, evaluate or commit.
const FieldFailedStage = "failedStage"

// FieldReadEndedAt is the Run.Capture field that says when the evaluation
// finished reading its sources; Run.At stands for it when it is absent.
const FieldReadEndedAt = "readEndedAt"

// FieldEvidence is the Outcome.Extra field the capture collects: the
// evidence of each outcome, as JSON.
const FieldEvidence = "evidence"

// MaxCapturedTransitions bounds the transitions a capture lists, so the
// capture stays short; transitionCount gives the total.
const MaxCapturedTransitions = 50

// CapturedTransition is one alert transition as the capture lists it.
type CapturedTransition struct {
	Action      string `json:"action"`
	AlertID     string `json:"alertID"`
	Fingerprint string `json:"fingerprint"`
	Period      string `json:"period"`
	From        string `json:"from,omitempty"`
	To          string `json:"to"`
	Event       string `json:"event,omitempty"`
	// Resolution is how a resolved alert closed: auto, not_reported or
	// manual (a checked resolution that lands with the capture).
	Resolution string `json:"resolution,omitempty"`
}

// State is what the planner needs, loaded before the sources are read.
type State struct {
	// Rule is read with the sequence or after it, never before: a rule change
	// takes the next version of both, so a plan made on an older definition
	// than the one its capture would follow conflicts.
	Rule   controlstate.Entry
	Seq    controlstate.Entry
	Period string               // the run's, else the rule's at the run's time
	Alerts []controlstate.Entry // the rule's alerts in the evaluated period
	Meta   controlstate.Entry   // evaluation.failed
	landed landed               // what this evaluation wrote already
}

// landed is what the batches of an evaluation wrote so far.
type landed struct {
	transitions []CapturedTransition
	// keys holds the alerts written from the current reading: a plan made
	// again from the same reading leaves them as they are.
	keys map[controlstate.Key]bool
}

// The verdicts an evaluation records, as models.Verdict reads them back.
const (
	VerdictPass  = "pass"
	VerdictFail  = "fail"
	VerdictError = "error"
)

// Summary counts what a plan does.
type Summary struct {
	Verdict string // VerdictPass, VerdictFail or VerdictError
	// Kept counts the failures on an accepted alert that stays accepted.
	Opened, Occurred, Reopened, Resolved, Kept int
	// Unchanged counts the failures that reported what the alert's last
	// occurrence did: no occurrence is recorded for them.
	Unchanged int
	// Transitions counts the alert transitions of the evaluation, as the
	// capture's transitionCount records them.
	Transitions int
	// Notable is true when the evaluation changed the verdict, or opened,
	// reopened or resolved an alert: its capture shows on a rule's changes
	// view.
	Notable bool
	// CaptureSeq is the position of the capture record (its transaction ID
	// on a ledger), from the commit's receipt; 0 when the store gives none.
	CaptureSeq uint64
	Period     string // the period evaluated
	// At is the run's time as written: Run.At, or the time of the last reading
	// when the sources were read again.
	At time.Time
	// Replayed is true when the store replayed an earlier commit of the same
	// plan instead of applying it.
	Replayed bool
	// Failure is why the evaluation failed when Verdict is "error": the read
	// or evaluation error, an outcome the planner refused, more alerts than
	// the rule allows (ErrTooManyAlerts), or the store's refusal of the plan.
	Failure error
}

// AlertKey is the key of the alert of a rule, period and fingerprint. The
// fingerprint is hashed into the address; the field keeps it readable.
func AlertKey(ruleID, period, fingerprint string) controlstate.Key {
	sum := sha256.Sum256([]byte(fingerprint))
	return controlstate.Key{Kind: rulelife.KindAlert, ID: ruleID + ":" + period + ":" + hex.EncodeToString(sum[:16])}
}

// alertNamespace scopes AlertUUID.
var alertNamespace = uuid.MustParse("6f3b1e52-5d0e-4a8f-9a57-2f1c4b8e7d10")

// AlertUUID is the API identifier of an alert: a name-based UUID of its key,
// so every re-plan of the same open gives the same ID.
func AlertUUID(k controlstate.Key) string {
	return uuid.NewSHA1(alertNamespace, []byte(k.ID)).String()
}

// MetaKey is the key of the rule's meta-alert evaluation.failed.
func MetaKey(ruleID string) controlstate.Key {
	return AlertKey(ruleID, MetaPeriod, MetaEvaluationFailed)
}

// Planned is an evaluation ready to commit.
type Planned struct {
	// Batches are the units of work to commit in order. Each one claims the
	// next version of the sequence, its first write; the last one carries the
	// capture.
	Batches []controlstate.UnitOfWork
	// Transitions are those of the batches, in order: one for each write other
	// than the sequence's.
	Transitions []CapturedTransition
}

// Plan builds the units of work of one evaluation from the state loaded
// before it and what it found: outcomes, or evalErr when the sources could
// not be read or evaluated.
func Plan(run Run, st State, outcomes []Outcome, evalErr error) (Planned, Summary, error) {
	if run.RuleID == "" || run.Period == "" || run.At.IsZero() {
		return Planned{}, Summary{}, fmt.Errorf("%w: rule, period and time are required", controlstate.ErrInvalid)
	}
	if run.Period == MetaPeriod {
		return Planned{}, Summary{}, fmt.Errorf("%w: period %q is reserved", controlstate.ErrInvalid, MetaPeriod)
	}
	if err := rulelife.Evaluable(st.Seq); err != nil {
		return Planned{}, Summary{}, err
	}
	// Outcomes the planner cannot use are an evaluation failure, recorded
	// like a failed read: a capture with the error and evaluation.failed.
	// Refusing to plan would record nothing, and the scheduler would run the
	// same tick again on every interval.
	if evalErr == nil {
		if err := checkOutcomes(outcomes); err != nil {
			outcomes, evalErr = nil, &StageError{Stage: StageEvaluate, Err: err}
		}
	}
	if r := run.Resolve; r != nil {
		if err := checkResolvable(run, st, r); err != nil {
			return Planned{}, Summary{}, err
		}
		if evalErr != nil {
			return Planned{}, Summary{}, fmt.Errorf("%w: the evaluation that checks it failed: %w", ErrNotChecked, evalErr)
		}
	}
	outcomes = boundOutcomes(outcomes)
	p := &planner{run: run, at: run.At.UTC().Format(time.RFC3339Nano), landed: st.landed.keys}
	if p.run.NewEventID == nil {
		p.run.NewEventID = func() string { return uuid.Must(uuid.NewV7()).String() }
	}
	meta := st.Meta
	meta.Key = MetaKey(run.RuleID)

	sum, failing := Summary{Verdict: VerdictPass}, 0
	if evalErr == nil {
		failing = p.planAlerts(st.Alerts, outcomes)
		if p.stillFailing {
			return Planned{}, Summary{}, fmt.Errorf("%w: the evaluation still finds %s failing", ErrStillFailing, run.Resolve.Key.ID)
		}
		if evalErr = p.checkOpened(st.Rule); evalErr != nil && run.Resolve != nil {
			return Planned{}, Summary{}, fmt.Errorf("%w: %w", ErrNotChecked, evalErr)
		}
	}
	if evalErr != nil {
		// No data alert moves, other than those a former batch wrote.
		p.writes, p.transitions, p.unchanged, p.kept = nil, nil, 0, 0
		sum = Summary{Verdict: VerdictError, Failure: evalErr}
	} else if failing > 0 {
		sum.Verdict = VerdictFail
	}
	// The summary counts data alerts only: a meta-alert is not a finding.
	sum.Unchanged, sum.Kept = p.unchanged, p.kept
	sum.count(st.landed.transitions)
	sum.count(p.transitions)
	data := p.writes
	p.writes = nil
	if evalErr != nil {
		msg, stage := errorFacts(evalErr)
		p.fail(meta, MetaPeriod, Outcome{Fingerprint: MetaEvaluationFailed, Extra: metaExtra(run, map[string]string{FieldError: msg, FieldFailedStage: stage})})
	} else {
		p.pass(meta, ResolutionAuto)
	}
	transitions := slices.Concat(st.landed.transitions, p.transitions)

	capture := maps.Clone(run.Capture)
	if capture == nil {
		capture = map[string]string{}
	}
	maps.Copy(capture, map[string]string{
		"verdict": sum.Verdict, "period": run.Period, "at": p.at, "trigger": run.Trigger,
	})
	if evalErr != nil {
		capture[FieldError], capture[FieldFailedStage] = errorFacts(evalErr)
	}
	if sum.Unchanged > 0 {
		capture["occurrencesUnchanged"] = fmt.Sprint(sum.Unchanged)
	}
	if run.EvaluationID != "" {
		capture["evaluation"] = run.EvaluationID
	}
	if _, own := run.Capture[FieldEvidence]; !own {
		if ev, ok := capturedEvidence(outcomes); ok {
			capture[FieldEvidence] = ev
		}
	}
	if notable(transitions, st.Seq.Fields["lastVerdict"], sum.Verdict) {
		capture[rulelife.FieldNotable] = "true"
		sum.Notable = true
	}
	if len(transitions) > 0 {
		b, err := json.Marshal(transitions[:min(len(transitions), MaxCapturedTransitions)])
		if err != nil {
			return Planned{}, Summary{}, fmt.Errorf("capture transitions: %w", err)
		}
		capture["transitions"] = string(b)
		capture["transitionCount"] = fmt.Sprint(len(transitions))
	}
	sum.Transitions = len(transitions)
	boundCapture(capture)

	// Every batch claims the next version of the sequence. The last one writes
	// the capture on it, the ones before it say that the evaluation is running.
	plan := Planned{Transitions: p.transitions}
	seq, batches := st.Seq, p.cut(data)
	last := len(batches) - 1
	fields := maps.Clone(seq.Fields)
	rulelife.SetRunning(fields, run.EvaluationID, cmp.Or(run.Capture[FieldReadEndedAt], p.at), len(st.landed.transitions)+len(data))
	for _, writes := range batches[:last] {
		plan.Batches = append(plan.Batches, controlstate.UnitOfWork{
			Put: append([]controlstate.Write{seq.Write(fields)}, writes...),
			// The marker of a request lands with what its replay reads: the
			// alert that a person resolves, else the capture.
			Partial: run.Resolve == nil,
		})
		seq = controlstate.Entry{Key: seq.Key, Version: seq.Version + 1, Fields: fields}
	}
	fields = maps.Clone(fields)
	rulelife.ClearRunning(fields)
	fields["lastVerdict"], fields["lastCaptureAt"] = sum.Verdict, p.at
	if run.EvaluationID != "" {
		fields["lastEvaluationID"] = run.EvaluationID
	}
	if run.Tick != "" {
		fields[FieldTick] = run.Tick
	}
	claim := seq.Write(fields)
	claim.Record = &controlstate.Record{Kind: "capture", Fields: capture}
	plan.Batches = append(plan.Batches, controlstate.UnitOfWork{Put: slices.Concat([]controlstate.Write{claim}, batches[last], p.writes)})
	return plan, sum, nil
}

// cut splits the writes, in order, into batches that the store takes with the
// reserve on top. It returns at least one batch, empty when there is no write.
func (p *planner) cut(writes []controlstate.Write) [][]controlstate.Write {
	maxBytes := cmp.Or(p.run.BatchBytes, controlstate.MaxUnitBytes-reserveBytes)
	maxEntries := cmp.Or(p.run.BatchEntries, controlstate.MaxUnitEntries-reserveEntries)
	var out [][]controlstate.Write
	from, size, entries := 0, 0, 0
	for i, w := range writes {
		b, n := controlstate.WriteBytes(w), controlstate.WriteEntries(w)
		if i > from && (size+b > maxBytes || entries+n > maxEntries) {
			out = append(out, writes[from:i])
			from, size, entries = i, 0, 0
		}
		size, entries = size+b, entries+n
	}
	return append(out, writes[from:])
}

// count adds what the transitions of the data alerts did.
func (s *Summary) count(transitions []CapturedTransition) {
	for _, t := range transitions {
		switch {
		case t.Period == MetaPeriod:
		case t.Action == actionOpened:
			s.Opened++
		case t.Action == actionReopened:
			s.Reopened++
		case t.Action == actionResolved:
			s.Resolved++
		case t.From == StatusAccepted:
			s.Kept++
		default:
			s.Occurred++
		}
	}
}

// notable tells whether a capture changes something worth reading in the
// rule's timeline: its verdict differs from the previous capture's (the
// first capture always does), or it moved an alert other than by a new
// occurrence of an open one.
func notable(transitions []CapturedTransition, previous, verdict string) bool {
	if verdict != previous {
		return true
	}
	return slices.ContainsFunc(transitions, func(t CapturedTransition) bool { return t.Action != actionOccurred })
}

// checkOutcomes refuses what the planner cannot plan: a fingerprint
// reported twice, or an amount that is not an integer.
func checkOutcomes(outcomes []Outcome) error {
	seen := map[string]bool{}
	for _, o := range outcomes {
		if seen[o.Fingerprint] {
			return fmt.Errorf("the template reported fingerprint %q twice", o.Fingerprint)
		}
		seen[o.Fingerprint] = true
		if o.Amount != "" {
			if _, ok := new(big.Int).SetString(o.Amount, 10); !ok {
				return fmt.Errorf("the template reported amount %q for %q, which is not an integer", o.Amount, o.Fingerprint)
			}
		}
	}
	return nil
}

type planner struct {
	run Run
	at  string
	// landed holds the alerts an earlier batch wrote from this reading.
	landed map[controlstate.Key]bool
	// writes holds the alerts to write, and transitions what each write does.
	writes      []controlstate.Write
	transitions []CapturedTransition
	// unchanged and kept count the failures that wrote nothing.
	unchanged, kept int
	// stillFailing is set when the alert of run.Resolve failed again.
	stillFailing bool
}

// planAlerts plans what each outcome does to its alert, and returns how many
// failed.
func (p *planner) planAlerts(alerts []controlstate.Entry, outcomes []Outcome) (failing int) {
	byKey := map[controlstate.Key]controlstate.Entry{}
	for _, a := range alerts {
		byKey[a.Key] = a
	}
	for _, o := range slices.SortedFunc(slices.Values(outcomes), func(a, b Outcome) int { return cmp.Compare(a.Fingerprint, b.Fingerprint) }) {
		if !o.Passed {
			failing++
		}
		k := AlertKey(p.run.RuleID, p.run.Period, o.Fingerprint)
		e := byKey[k]
		e.Key = k
		delete(byKey, k)
		switch {
		case p.landed[k]:
		case o.Passed:
			p.pass(e, ResolutionAuto)
		default:
			p.fail(e, p.run.Period, o)
		}
	}
	// Alerts of the period the evaluation no longer reports count as a pass.
	for _, k := range slices.SortedFunc(maps.Keys(byKey), controlstate.Key.Compare) {
		if !p.landed[k] {
			p.pass(byKey[k], ResolutionNotReported)
		}
	}
	p.resolveFirst()
	return failing
}

// resolveFirst moves a person's resolution to the first batch: from there on,
// it holds whatever happens to the rest of the evaluation.
func (p *planner) resolveFirst() {
	if p.run.Resolve == nil {
		return
	}
	i := slices.IndexFunc(p.writes, func(w controlstate.Write) bool { return w.Key == p.run.Resolve.Key })
	if i <= 0 {
		return
	}
	w, t := p.writes[i], p.transitions[i]
	p.writes = slices.Insert(slices.Delete(p.writes, i, i+1), 0, w)
	p.transitions = slices.Insert(slices.Delete(p.transitions, i, i+1), 0, t)
}

// ErrTooManyAlerts means an evaluation finds more alerts to open or reopen
// than the rule allows. None of them opens: a part of them would look like
// the whole.
var ErrTooManyAlerts = errors.New("too many alerts to open")

// checkOpened checks the alerts to open and reopen against the rule's limit.
func (p *planner) checkOpened(rule controlstate.Entry) error {
	limit := 0
	if p.run.MaxAlerts != nil {
		limit = p.run.MaxAlerts(rule)
	}
	if limit <= 0 {
		limit = DefaultMaxAlerts
	}
	opened := 0
	for _, t := range p.transitions {
		if t.Action == actionOpened || t.Action == actionReopened {
			opened++
		}
	}
	if opened > limit {
		return &StageError{Stage: StageCommit, Err: fmt.Errorf("%w: %d, the maximum is %d per evaluation", ErrTooManyAlerts, opened, limit)}
	}
	return nil
}

// capturedEvidence encodes the evidence of every outcome that carries one,
// in the order given, as the capture's evidence.
func capturedEvidence(outcomes []Outcome) (string, bool) {
	type item struct {
		Fingerprint string          `json:"fingerprint"`
		Passed      bool            `json:"passed"`
		Evidence    json.RawMessage `json:"evidence,omitempty"`
	}
	var items []item
	for _, o := range outcomes {
		ev, ok := o.Extra[FieldEvidence]
		if !ok {
			continue
		}
		it := item{Fingerprint: o.Fingerprint, Passed: o.Passed}
		if json.Valid([]byte(ev)) {
			it.Evidence = json.RawMessage(ev)
		}
		items = append(items, it)
	}
	if items == nil {
		return "", false
	}
	b, err := json.Marshal(items)
	return string(b), err == nil
}

func status(e controlstate.Entry) string {
	if !e.Exists() {
		return ""
	}
	return e.Fields[FieldStatus]
}

// write replaces the fields of the alert as loaded, moves its units and
// records the transition with its event ID, on the write's own transaction:
// the event feed finds every one there, whatever the capture lists.
func (p *planner) write(e controlstate.Entry, fields map[string]string, move map[string]int64, transition string) {
	event := p.run.NewEventID()
	activity := map[string]string{
		"action": transition, "at": p.at, "event": event, "fromVersion": fmt.Sprint(e.Version),
		"fromStatus": status(e), "toStatus": fields[FieldStatus],
	}
	if transition == actionOccurred {
		if v := fields[FieldAmount]; v != "" {
			activity["amount"] = v
		}
	} else {
		// The changes view of the alert's timeline hides the occurrences.
		activity[rulelife.FieldNotable] = "true"
	}
	if p.run.EvaluationID != "" {
		activity["evaluation"] = p.run.EvaluationID
	}
	if r := fields[FieldResolution]; r != "" && fields[FieldStatus] == StatusResolved {
		activity["resolution"] = r
		if r == ResolutionManual {
			// What the person gave, the transactions cited among it: a reopen
			// clears it from the alert, and the record keeps it.
			maps.Copy(activity, p.run.Resolve.Extra)
			activity["actor"], activity["note"] = fields["resolvedBy"], fields["note"]
		}
	}
	if r := fields[FieldReopenReason]; r != "" && transition == actionReopened {
		activity["reason"] = r
	}
	w := e.Write(fields)
	w.Move, w.Record = move, &controlstate.Record{Kind: "activity", Fields: activity}
	p.writes = append(p.writes, w)
	ct := CapturedTransition{
		Action: transition, AlertID: fields[FieldID], Fingerprint: fields[FieldFingerprint], Period: fields[FieldPeriod],
		From: status(e), To: fields[FieldStatus], Event: event,
	}
	if fields[FieldStatus] == StatusResolved {
		ct.Resolution = fields[FieldResolution]
	}
	p.transitions = append(p.transitions, ct)
}

// occur records a repeat failure whose evidence or amount changed. It is a
// write like the others: the alert takes a new version, so an action based on
// the gap read before conflicts, and an action that lands while the evaluation
// reads the sources makes it re-plan. The alert keeps its status and what
// people wrote on it.
func (p *planner) occur(e controlstate.Entry, o Outcome) {
	f := maps.Clone(e.Fields)
	for k, v := range o.Extra {
		if k != FieldSeverity && k != FieldLabels {
			f[k] = v
		}
	}
	f[FieldLastSeenAt] = p.at
	delete(f, FieldAmount) // the amount of this failure, or none
	if o.Amount != "" {
		f[FieldAmount] = o.Amount
	}
	countOccurrence(f)
	p.write(e, f, nil, actionOccurred)
}

// countOccurrence adds one to the count of f. A count that does not read back
// is left as it is: reading the alert reports it.
func countOccurrence(f map[string]string) {
	n, err := strconv.ParseInt(cmp.Or(f[FieldOccurrences], "0"), 10, 64)
	if err == nil {
		f[FieldOccurrences] = strconv.FormatInt(n+1, 10)
	}
}

// reopened returns the fields of an alert that opens again on a failure: what
// identifies it stays, the previous resolution and acceptance go, and the
// failure counts.
func (p *planner) reopened(e controlstate.Entry, o Outcome, reason string) map[string]string {
	f := Reopened(e, p.at, reason, o.Amount, o.Extra)
	countOccurrence(f)
	return f
}

// Reopened returns the fields of an alert that opens again at the given time:
// its identity (id, rule, period, fingerprint, firstSeenAt) and its count of
// occurrences stay, extra is
// written over it, and the previous acknowledgement, resolution and
// acceptance go.
func Reopened(e controlstate.Entry, at, reason, amount string, extra map[string]string) map[string]string {
	f := maps.Clone(extra)
	if f == nil {
		f = map[string]string{}
	}
	for _, k := range []string{FieldID, FieldRule, FieldPeriod, FieldFingerprint, FieldFirstSeenAt, FieldOccurrences} {
		if v, ok := e.Fields[k]; ok {
			f[k] = v
		}
	}
	if f[FieldID] == "" {
		f[FieldID] = AlertUUID(e.Key)
	}
	f[FieldStatus], f[FieldOpenedAt], f[FieldReopenReason] = StatusOpen, at, reason
	if amount != "" {
		f[FieldAmount] = amount
	}
	return f
}

// metaExtra merges the run's meta-alert fields with the facts of one meta-alert.
func metaExtra(run Run, facts map[string]string) map[string]string {
	out := maps.Clone(run.Meta)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, facts)
	return out
}

func (p *planner) fail(e controlstate.Entry, period string, o Outcome) {
	if r := p.run.Resolve; r != nil && r.Key == e.Key {
		p.stillFailing = true
	}
	switch status(e) {
	case "":
		f := maps.Clone(o.Extra)
		if f == nil {
			f = map[string]string{}
		}
		maps.Copy(f, map[string]string{
			FieldID: AlertUUID(e.Key), FieldStatus: StatusOpen, FieldRule: p.run.RuleID, FieldPeriod: period,
			FieldFingerprint: o.Fingerprint, FieldOpenedAt: p.at, FieldFirstSeenAt: p.at,
		})
		if o.Amount != "" {
			f[FieldAmount] = o.Amount
		}
		countOccurrence(f)
		p.write(e, f, map[string]int64{AssetOpen: 1}, actionOpened)
	case StatusOpen, StatusAck:
		if Unchanged(e, o) {
			p.unchanged++
			return
		}
		p.occur(e, o)
	case StatusAccepted:
		if reason := p.acceptanceEnds(e, o); reason != "" {
			p.write(e, p.reopened(e, o, reason), map[string]int64{AssetAccepted: -1, AssetOpen: 1}, actionReopened)
			return
		}
		if Unchanged(e, o) {
			p.kept++
			p.unchanged++
			return
		}
		p.occur(e, o)
	default: // resolved
		p.write(e, p.reopened(e, o, ReasonFailedAgain), map[string]int64{AssetOpen: 1}, actionReopened)
	}
}

// Unchanged reports whether a failure reports the check, the evidence and the
// amount of the alert's last occurrence in its current episode, or of its
// opening: then nothing moved, and the planner records no occurrence. A failure
// with no evidence always counts as a change.
func Unchanged(e controlstate.Entry, o Outcome) bool {
	evidence, ok := o.Extra[FieldEvidence]
	if !ok {
		return false
	}
	return evidence == e.Fields[FieldEvidence] && o.Amount == e.Fields[FieldAmount] && o.Extra[FieldCheck] == e.Fields[FieldCheck]
}

// acceptanceEnds returns why an accepted alert reopens on this failure, or
// "" while the acceptance holds.
func (p *planner) acceptanceEnds(e controlstate.Entry, o Outcome) string {
	if o.Extra[FieldCheck] != e.Fields[FieldCheck] {
		return ReasonRuleChanged
	}
	return AcceptanceEnds(Acceptance{
		Amount: e.Fields[FieldAcceptedAmount], Mode: e.Fields[FieldAcceptMode],
		Limit: e.Fields[FieldAcceptLimit], ExpiresAt: e.Fields[FieldExpiresAt],
	}, p.run.At, o.Amount)
}

// Acceptance is what an acceptance recorded, as the alert stores it.
type Acceptance struct {
	Amount    string // the gap accepted, a signed integer in the gap's unit
	Mode      string // AcceptExact or AcceptUpTo
	Limit     string // the ceiling of an up_to acceptance; "" means Amount
	ExpiresAt string // RFC 3339; "" on a periodic rule
}

// AcceptanceEnds returns why an acceptance ends on a failure that reports
// amount at the given time, or "" while it holds: expiresAt ahead, and the
// amount equal to the one accepted, or, up to, on the same side and within
// the ceiling. The planner calls it for every failure on an accepted alert.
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

func (p *planner) pass(e controlstate.Entry, resolution string) {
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
	rulelife.ClearSnooze(f)
	f[FieldStatus] = StatusResolved
	f[FieldResolution] = resolution
	f[FieldResolvedAt] = p.at
	if r := p.run.Resolve; r != nil && r.Key == e.Key {
		maps.Copy(f, r.Extra)
		f[FieldStatus] = StatusResolved
		f[FieldResolvedAt] = p.at
		f[FieldResolution] = ResolutionManual
		f["resolvedBy"], f["note"] = r.Actor, r.Note
	}
	p.write(e, f, map[string]int64{unit: -1}, actionResolved)
}

// Evaluator reads the sources and evaluates the template of rule, the rule as
// this attempt loaded it: a retry may get a newer definition. active holds
// the fingerprints of the alerts of the period that are open, acknowledged or
// accepted, sorted: a template that reports only failures uses them to report
// the alerts it can resolve.
type Evaluator func(ctx context.Context, rule controlstate.Entry, active []string) ([]Outcome, error)

// activeStatuses are the statuses of an alert that an evaluation can move.
var activeStatuses = []string{StatusOpen, StatusAck, StatusAccepted}

// Active returns the sorted fingerprints of the alerts of st.
func (st State) Active() []string {
	out := make([]string, 0, len(st.Alerts))
	for _, a := range st.Alerts {
		if slices.Contains(activeStatuses, status(a)) {
			out = append(out, a.Fields[FieldFingerprint])
		}
	}
	slices.Sort(out)
	return out
}

// LoadFailing adds to st the alerts of the failing outcomes that it does not
// hold: a resolved alert that fails again reopens instead of opening twice.
// Load reads only the active alerts, so the resolved history of a period is
// never read whole.
func LoadFailing(ctx context.Context, s rulelife.Store, run Run, st State, outcomes []Outcome) (State, error) {
	held := make(map[controlstate.Key]bool, len(st.Alerts))
	for _, a := range st.Alerts {
		held[a.Key] = true
	}
	var keys []controlstate.Key
	for _, o := range outcomes {
		if k := AlertKey(run.RuleID, run.Period, o.Fingerprint); !o.Passed && !held[k] {
			held[k] = true
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return st, nil
	}
	snap, err := s.Load(ctx, keys...)
	if err != nil {
		return State{}, err
	}
	for _, k := range keys {
		if e := snap.Get(k); e.Exists() {
			st.Alerts = append(st.Alerts, e)
		}
	}
	return st, nil
}

// Load reads the state of one evaluation: the rule, its sequence, its
// meta-alert and its alert counts in one Load, then the period's active
// alerts in one List, when the rule counts any. It stops after the first read
// when the rule may not be evaluated, or its tick is already captured. A
// resolved alert is read only when the evaluation finds it failing
// (LoadFailing), or when it is the one a person resolves (Run.Resolve): the
// answer is then that it is resolved, not that it does not exist.
//
// Only an evaluation, which claims the sequence, makes an alert active on a
// rule that counts none, so an alert opened after the first read makes the
// commit conflict. The counts are of every period.
func Load(ctx context.Context, s rulelife.Store, run Run) (State, error) {
	ruleKey, seqKey := rulelife.Keys(run.RuleID)
	countsKey, metaKey := controlstate.CountsOf(ruleKey), MetaKey(run.RuleID)
	keys := []controlstate.Key{ruleKey, seqKey, countsKey, metaKey}
	var resolveKey controlstate.Key
	if run.Resolve != nil {
		resolveKey = run.Resolve.Key
		keys = append(keys, resolveKey)
	}
	snap, err := s.Load(ctx, keys...)
	if err != nil {
		return State{}, err
	}
	st := State{Rule: snap.Get(ruleKey), Seq: snap.Get(seqKey), Period: run.Period, Meta: snap.Get(metaKey)}
	if err := rulelife.Evaluable(st.Seq); err != nil {
		return State{}, err
	}
	if err := checkTick(st.Seq, run.Tick); err != nil {
		return State{}, err
	}
	if st.Period == "" {
		st.Period = models.PeriodType(st.Rule.Fields[rulelife.FieldPeriodType]).PeriodID(run.At)
	}
	if c := snap.Get(countsKey).Balances; c[AssetOpen]+c[AssetAck]+c[AssetAccepted] != 0 {
		st.Alerts, err = s.List(ctx, rulelife.KindAlert, controlstate.Match{FieldRule: {run.RuleID}, FieldPeriod: {st.Period}, FieldStatus: activeStatuses})
	}
	if e := snap.Get(resolveKey); e.Exists() && !slices.ContainsFunc(st.Alerts, func(a controlstate.Entry) bool { return a.Key == e.Key }) {
		st.Alerts = append(st.Alerts, e)
	}
	return st, err
}

// ErrExhausted means the state kept moving for every attempt.
var ErrExhausted = errors.New("alertlife: state kept changing")

// ErrSuperseded means that another evaluation of the rule started to write
// while this one was writing, and replaces it. It judges every alert on a later
// reading, those this one wrote included, so nothing is lost.
var ErrSuperseded = fmt.Errorf("%w: another evaluation of this rule started and replaces this one", controlstate.ErrConflict)

// reading is what one evaluation of the sources found, with the state its
// batches build on.
type reading struct {
	outcomes []Outcome
	err      error
	rule     controlstate.Version
	seq      map[string]string // the sequence's fields, as loaded or as the last batch wrote them
}

// holds reports whether the reading still stands for st: neither the rule nor
// its last evaluation moved. Only a rule change and an evaluation write the
// fields of the sequence.
func (r *reading) holds(st State) bool {
	return st.Rule.Version == r.rule && maps.Equal(st.Seq.Fields, r.seq)
}

// Evaluate runs an evaluation: load, check the rule may be evaluated and the
// tick, if any, is not captured yet, read the sources, plan and commit, up to
// maxAttempts times.
//
// A conflict loads the state again. When only an alert moved, because someone
// acted on it, the evaluation plans again what remains from the same reading:
// its alerts and its capture always tell one instant. When the rule changed, or
// another evaluation came in between, it reads the sources again, unless that
// evaluation is still writing: ErrSuperseded.
func Evaluate(ctx context.Context, s rulelife.Store, run Run, eval Evaluator, maxAttempts int) (Summary, error) {
	asked := run
	var (
		r    *reading
		done landed
	)
	for range maxAttempts {
		st, err := Load(ctx, s, asked)
		if err != nil {
			sum := Summary{}
			sum.count(done.transitions)
			return sum, err
		}
		if r != nil && !r.holds(st) {
			if len(done.transitions) > 0 && rulelife.Running(st.Seq) {
				return Summary{}, ErrSuperseded
			}
			r, done.keys = nil, nil
			if run.Now != nil {
				// The new reading has its own time, and may fall in the next period.
				run.At = run.Now()
				asked.At = run.At
				if st, err = Load(ctx, s, asked); err != nil {
					sum := Summary{}
					sum.count(done.transitions)
					return sum, err
				}
			}
		}
		run.Period = st.Period
		if r == nil {
			outcomes, evalErr := eval(ctx, st.Rule, st.Active())
			r = &reading{outcomes: outcomes, err: evalErr, rule: st.Rule.Version}
		}
		r.seq, st.landed = st.Seq.Fields, done
		if r.err == nil {
			if st, err = LoadFailing(ctx, s, run, st, r.outcomes); err != nil {
				return Summary{}, err
			}
		}
		plan, sum, err := Plan(run, st, r.outcomes, r.err)
		if err != nil {
			return Summary{}, err
		}
		receipt, err := commit(ctx, s, plan, &st)
		if run.Resolve != nil && st.landed.keys[run.Resolve.Key] {
			// The person's resolution is written: what remains is an evaluation
			// like any other.
			run.Resolve, asked.Resolve = nil, nil
		}
		if refused(err) && sum.Failure == nil && run.Resolve == nil {
			// The store refused a batch for good: record the refusal instead, so
			// the evaluation leaves a capture and an alert, and the scheduler
			// does not run the same tick on every interval.
			plan, sum, err = Plan(run, st, nil, &StageError{Stage: StageCommit, Err: err})
			if err != nil {
				return Summary{}, err
			}
			receipt, err = commit(ctx, s, plan, &st)
		}
		if errors.Is(err, controlstate.ErrConflict) {
			r.seq, done = st.Seq.Fields, st.landed
			continue
		}
		sum.Period, sum.At, sum.CaptureSeq = run.Period, run.At, receipt.Records[st.Seq.Key]
		sum.Replayed = receipt.Replayed
		return sum, err
	}
	return Summary{}, ErrExhausted
}

// commit commits the batches in order and returns the last receipt. st follows
// each one that lands: the sequence it leaves, and what it wrote.
func commit(ctx context.Context, s controlstate.ControlState, plan Planned, st *State) (receipt controlstate.Receipt, err error) {
	next := 0
	for _, uow := range plan.Batches {
		if receipt, err = s.Commit(ctx, uow); err != nil {
			return receipt, err
		}
		seq, alerts := uow.Put[0], uow.Put[1:]
		st.Seq = controlstate.Entry{Key: seq.Key, Version: seq.Version + 1, Fields: seq.Fields}
		if st.landed.keys == nil {
			st.landed.keys = map[controlstate.Key]bool{}
		}
		for _, w := range alerts {
			st.landed.keys[w.Key] = true
		}
		st.landed.transitions = append(st.landed.transitions, plan.Transitions[next:next+len(alerts)]...)
		next += len(alerts)
	}
	return receipt, nil
}

// refused reports a commit the store refused for a reason another attempt
// will not change: the plan breaks a limit or the chart.
func refused(err error) bool {
	return errors.Is(err, controlstate.ErrInvalid) || errors.Is(err, controlstate.ErrRejected)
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
