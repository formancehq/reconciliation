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
// The next successful run resolves it. A plan with more opens and reopens
// than one batch holds moves no data alert either, and opens alert.cap.
// Resolutions take what the opens and reopens leave of the batch, and the
// next runs resolve the rest (resolutionsDeferred).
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
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
)

// Alert statuses, as the projected field status holds them.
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

// Alert fields. id, status, rule, period and fingerprint are projected.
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

// actionOccurred is the action of an occurrence: a repeat failure whose
// evidence or amount changed.
const actionOccurred = "alert.occurred"

// DefaultMaxTransitions bounds the alert writes of one evaluation: opens,
// reopens and resolutions. Occurrences have their own bound.
const DefaultMaxTransitions = 200

// DefaultMaxOccurrences bounds the occurrences one evaluation records. Past
// it, the alerts seen longest ago get theirs, so every alert is counted in
// turn, and the capture says how many waited (occurrencesSkipped).
const DefaultMaxOccurrences = 200

// reserveBytes is the part of Run.MaxBytes kept for what a plan adds besides
// its data alerts: the capture (CaptureBytes), the sequence, and the two
// meta-alerts with their activity records.
const reserveBytes = CaptureBytes + 2*AlertFieldsBytes + 16<<10

// The fields of an alert.cap meta-alert: what the evaluation planned, and the
// bound each figure is held to. CapMaxBytes is what the alert writes may take,
// Run.MaxBytes less reserveBytes.
const (
	CapPlannedTransitions = "plannedTransitions"
	CapMaxTransitions     = "maxTransitions"
	CapPlannedBytes       = "plannedBytes"
	CapMaxBytes           = "maxBytes"
)

// Outcome is what an evaluation found for one fingerprint. Amount is the
// signed integer the acceptance window compares, in the gap's unit: minor
// units of the asset, or basis points for exchange_rate_bounds (see
// templates.GapAmount); empty when the template has none.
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
	// Tick is the scheduled instant, empty on demand. It is written to the
	// sequence as tick.Field.
	Tick string
	// MaxTransitions bounds the alert writes (open, reopen, resolve); 0
	// means the default. A plan past it moves no data alert: alert.cap.
	MaxTransitions int
	// MaxOccurrences bounds the occurrences recorded; 0 means the default.
	// Occurrences past it are skipped, not capped: they wait for a later run.
	MaxOccurrences int
	// MaxBytes bounds the metadata of the plan, as UnitOfWork.Bytes measures
	// it; 0 means controlstate.MaxUnitBytes.
	MaxBytes int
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

// FieldFailedStage is the stage an evaluation failed at: read or evaluate.
const FieldFailedStage = "failedStage"

// FieldEvidence is the Outcome.Extra field the capture collects: the
// evidence of each outcome, as JSON.
const FieldEvidence = "evidence"

// MaxCapturedTransitions bounds the transitions a capture lists, so the
// capture stays within one metadata value; transitionCount gives the total.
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
	Alerts []controlstate.Entry // the rule's alerts in the evaluated period
	Meta   map[string]controlstate.Entry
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
	Capped                                     bool
	// Skipped counts the occurrences past MaxOccurrences, not recorded by
	// this evaluation; Occurred and Kept count them all.
	Skipped int
	// Unchanged counts the failures that reported what the alert's last
	// occurrence did: no occurrence is recorded for them.
	Unchanged int
	// Deferred counts the resolutions past what the batch held, left to the
	// next runs; Resolved does not count them.
	Deferred int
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
	// Replayed is true when the store replayed an earlier commit of the same
	// plan instead of applying it.
	Replayed bool
	// Failure is why the evaluation failed when Verdict is "error": the read
	// or evaluation error, an outcome the planner refused, or the store's
	// refusal of the plan (StageCommit).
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
			return controlstate.UnitOfWork{}, Summary{}, err
		}
		if evalErr != nil {
			return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: the evaluation that checks it failed: %w", ErrNotChecked, evalErr)
		}
	}
	outcomes = boundOutcomes(outcomes)
	p := &planner{run: run, at: run.At.UTC().Format(time.RFC3339Nano)}
	if p.run.NewEventID == nil {
		p.run.NewEventID = func() string { return uuid.Must(uuid.NewV7()).String() }
	}
	if p.run.MaxTransitions <= 0 {
		p.run.MaxTransitions = DefaultMaxTransitions
	}
	if p.run.MaxOccurrences <= 0 {
		p.run.MaxOccurrences = DefaultMaxOccurrences
	}
	if p.run.MaxBytes <= 0 {
		p.run.MaxBytes = controlstate.MaxUnitBytes
	}
	meta := func(fp string) controlstate.Entry {
		k := AlertKey(run.RuleID, MetaPeriod, fp)
		if e, ok := st.Meta[fp]; ok && e.Key == k {
			return e
		}
		return controlstate.Entry{Key: k}
	}

	sum := Summary{Verdict: VerdictPass}
	failing := 0
	if evalErr != nil {
		sum.Verdict, sum.Failure = VerdictError, evalErr
		msg, stage := errorFacts(evalErr)
		// The summary counts data alerts only: a meta-alert is not a finding.
		p.fail(meta(MetaEvaluationFailed), MetaPeriod, Outcome{Fingerprint: MetaEvaluationFailed, Extra: metaExtra(run, map[string]string{"error": msg, FieldFailedStage: stage})}, &Summary{})
	} else {
		data := &planner{run: p.run, at: p.at, deferOccurrences: true, deferResolves: true}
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
		sum.Unchanged = dataSum.Unchanged
		// Alerts of the period the evaluation no longer reports count as a pass.
		for _, k := range slices.SortedFunc(maps.Keys(byKey), func(a, b controlstate.Key) int { return cmp.Compare(a.ID, b.ID) }) {
			data.pass(byKey[k], ResolutionNotReported, &dataSum)
		}
		if data.stillFailing {
			return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: the evaluation still finds %s failing", ErrStillFailing, run.Resolve.Key.ID)
		}
		if failing > 0 {
			sum.Verdict = VerdictFail
		}
		// The plan commits as one batch, which the store refuses above its
		// metadata limit: the alert writes count against MaxBytes, all or
		// nothing like MaxTransitions, and the occurrences take what is left.
		// Occurrences do not cap the plan: a period with more open alerts than
		// fit would otherwise stay capped for good, so nothing would open or
		// resolve in it again.
		budget := p.run.MaxBytes - reserveBytes
		transitions, planned := len(data.uow.Put), data.uow.Bytes()
		if transitions > p.run.MaxTransitions || planned > budget {
			transitions += len(data.resolves)
			if run.Resolve != nil {
				return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("%w: the evaluation that checks it plans %d transitions of %d bytes", ErrNotChecked, transitions, planned)
			}
			sum.Capped = true
			p.fail(meta(MetaCap), MetaPeriod, Outcome{Fingerprint: MetaCap, Amount: fmt.Sprint(transitions), Extra: metaExtra(run, map[string]string{
				CapPlannedTransitions: fmt.Sprint(transitions), CapMaxTransitions: fmt.Sprint(p.run.MaxTransitions),
				CapPlannedBytes: fmt.Sprint(planned), CapMaxBytes: fmt.Sprint(budget),
			})}, &Summary{})
		} else {
			dataSum.Deferred = data.flushResolves(p.run.MaxTransitions-transitions, budget-planned, &dataSum)
			dataSum.Skipped = data.flushOccurrences(p.run.MaxOccurrences, budget-data.uow.Bytes())
			p.merge(data)
			sum.Opened, sum.Occurred, sum.Reopened = dataSum.Opened, dataSum.Occurred, dataSum.Reopened
			sum.Resolved, sum.Kept, sum.Skipped = dataSum.Resolved, dataSum.Kept, dataSum.Skipped
			sum.Deferred = dataSum.Deferred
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
	if run.EvaluationID != "" {
		seqFields["lastEvaluationID"] = run.EvaluationID
	}
	if run.Tick != "" {
		seqFields[tick.Field] = run.Tick
	}
	capture := maps.Clone(run.Capture)
	if capture == nil {
		capture = map[string]string{}
	}
	maps.Copy(capture, map[string]string{
		"verdict": sum.Verdict, "period": run.Period, "at": p.at, "trigger": run.Trigger,
		"failing": fmt.Sprint(failing), "outcomes": fmt.Sprint(len(outcomes)),
	})
	if run.Tick != "" {
		capture["tick"] = run.Tick
	}
	if evalErr != nil {
		capture["error"], capture[FieldFailedStage] = errorFacts(evalErr)
	}
	if sum.Capped {
		capture["capped"] = "true"
	}
	if sum.Skipped > 0 {
		capture["occurrencesSkipped"] = fmt.Sprint(sum.Skipped)
	}
	if sum.Unchanged > 0 {
		capture["occurrencesUnchanged"] = fmt.Sprint(sum.Unchanged)
	}
	if sum.Deferred > 0 {
		capture["resolutionsDeferred"] = fmt.Sprint(sum.Deferred)
	}
	if run.EvaluationID != "" {
		capture["evaluation"] = run.EvaluationID
	}
	if _, own := run.Capture[FieldEvidence]; !own {
		if ev, ok := capturedEvidence(outcomes); ok {
			capture[FieldEvidence] = ev
		}
	}
	if p.notable(st.Seq.Fields["lastVerdict"], sum.Verdict) {
		capture[rulelife.FieldNotable] = "true"
		sum.Notable = true
	}
	if len(p.transitions) > 0 {
		listed := p.transitions[:min(len(p.transitions), MaxCapturedTransitions)]
		b, err := json.Marshal(listed)
		if err != nil {
			return controlstate.UnitOfWork{}, Summary{}, fmt.Errorf("capture transitions: %w", err)
		}
		capture["transitions"] = string(b)
		capture["transitionCount"] = fmt.Sprint(len(p.transitions))
	}
	sum.Transitions = len(p.transitions)
	boundCapture(capture)
	p.uow.Expect = append([]controlstate.Precondition{controlstate.Expect(st.Seq)}, p.uow.Expect...)
	p.uow.Put = append([]controlstate.Write{{Key: st.Seq.Key, Fields: seqFields}}, p.uow.Put...)
	p.uow.Records = append([]controlstate.Record{{Kind: "capture", Subject: st.Seq.Key, Fields: capture}}, p.uow.Records...)
	p.uow.IdempotencyKey = idempotencyKey(run, p.uow)
	return p.uow, sum, nil
}

// notable tells whether a capture changes something worth reading in the
// rule's timeline: its verdict differs from the previous capture's (the
// first capture always does), or it moved an alert other than by a new
// occurrence of an open one.
func (p *planner) notable(previous, verdict string) bool {
	if verdict != previous {
		return true
	}
	return slices.ContainsFunc(p.transitions, func(t CapturedTransition) bool { return t.Action != actionOccurred })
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

// idempotencyKey derives the key from the rule and every version the plan
// expects. A re-plan after a conflict loaded at least one newer version, so it
// never reuses the key of the rejected attempt.
func idempotencyKey(run Run, uow controlstate.UnitOfWork) string {
	h := sha256.New()
	_, _ = fmt.Fprint(h, versionsHash(uow)) // a hash never fails to write
	// The run's own identity goes in too: two evaluations that read the same
	// versions (two Run now, a Run now and a resolve) are two intents, so the
	// second gets a version conflict and re-plans, never a reused key.
	_, _ = fmt.Fprint(h, "|", run.EvaluationID, "|", run.At.UTC().Format(time.RFC3339Nano), "|", run.Trigger)
	return "eval:" + run.RuleID + ":" + run.Period + ":" + hex.EncodeToString(h.Sum(nil))[:32]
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
	// transitions lists the alert transitions, for the capture.
	transitions []CapturedTransition
	// stillFailing is set when the alert of run.Resolve failed again.
	stillFailing bool
	// deferOccurrences holds occurrences in deferred until flushOccurrences
	// picks the ones this evaluation records.
	deferOccurrences bool
	deferred         []deferredOccurrence
	// deferResolves holds resolutions in resolves until flushResolves picks
	// the ones this evaluation writes. A person's resolution never waits.
	deferResolves bool
	resolves      []deferredResolve
}

type deferredResolve struct {
	e          controlstate.Entry
	resolution string
}

// flushResolves writes at most limit deferred resolutions, within maxBytes as
// UnitOfWork.Bytes measures them, in the order they were planned, and returns
// how many it left. An alert left keeps its status: the next run resolves it,
// as long as it still passes.
func (p *planner) flushResolves(limit, maxBytes int, sum *Summary) int {
	pending := p.resolves
	p.resolves, p.deferResolves = nil, false
	used := 0
	for i, d := range pending {
		if i >= limit {
			return len(pending) - i
		}
		p.pass(d.e, d.resolution, sum)
		used += p.lastWriteBytes()
		if used > maxBytes {
			// Past the budget: this resolution waits with the rest.
			p.takeBack()
			sum.Resolved--
			return len(pending) - i
		}
	}
	return 0
}

// lastWriteBytes is what the last planned write and its record add to
// UnitOfWork.Bytes.
func (p *planner) lastWriteBytes() int {
	return controlstate.WriteBytes(p.uow.Put[len(p.uow.Put)-1]) + controlstate.RecordBytes(p.uow.Records[len(p.uow.Records)-1])
}

// takeBack removes the last planned write, with all that write added.
func (p *planner) takeBack() {
	p.uow.Expect = p.uow.Expect[:len(p.uow.Expect)-1]
	p.uow.Put = p.uow.Put[:len(p.uow.Put)-1]
	p.uow.Records = p.uow.Records[:len(p.uow.Records)-1]
	p.transitions = p.transitions[:len(p.transitions)-1]
}

type deferredOccurrence struct {
	e controlstate.Entry
	o Outcome
}

// flushOccurrences records at most limit deferred occurrences, within maxBytes as
// UnitOfWork.Bytes measures them, the alerts seen longest ago first, and
// returns how many it skipped. A skipped alert keeps its status and is
// counted by a later run; this one does not expect its version, so a
// resolution written meanwhile lands, and the next failing run reopens the
// alert.
func (p *planner) flushOccurrences(limit, maxBytes int) int {
	pending := p.deferred
	p.deferred, p.deferOccurrences = nil, false
	slices.SortStableFunc(pending, func(a, b deferredOccurrence) int {
		if c := lastSeen(a.e).Compare(lastSeen(b.e)); c != 0 {
			return c
		}
		return cmp.Compare(a.e.Key.ID, b.e.Key.ID)
	})
	used := 0
	for i, d := range pending[:min(len(pending), limit)] {
		p.occur(d.e, d.o)
		used += p.lastWriteBytes()
		if used > maxBytes {
			// Past the budget: this occurrence waits with the rest.
			p.takeBack()
			return len(pending) - i
		}
	}
	return max(0, len(pending)-limit)
}

// lastSeen is when the alert was last seen failing: its last occurrence, or
// its opening; the zero time when neither parses.
func lastSeen(e controlstate.Entry) time.Time {
	for _, v := range []string{e.Fields[FieldLastSeenAt], e.Fields[FieldOpenedAt]} {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (p *planner) merge(o *planner) {
	p.uow.Expect = append(p.uow.Expect, o.uow.Expect...)
	p.uow.Put = append(p.uow.Put, o.uow.Put...)
	p.uow.Records = append(p.uow.Records, o.uow.Records...)
	p.transitions = append(p.transitions, o.transitions...)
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

// write expects the alert as loaded, replaces its fields, moves its units and
// records the transition with its event ID, on the write's own transaction:
// the event feed finds every one there, whatever the capture lists.
func (p *planner) write(e controlstate.Entry, fields map[string]string, move map[string]int64, transition string) {
	event := p.run.NewEventID()
	FitAlert(fields)
	p.uow.Expect = append(p.uow.Expect, controlstate.Expect(e))
	p.uow.Put = append(p.uow.Put, controlstate.Write{Key: e.Key, Fields: fields, Move: move})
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
			activity["actor"], activity["note"] = fields["resolvedBy"], fields["note"]
		}
	}
	if r := fields[FieldReopenReason]; r != "" && transition == "alert.reopened" {
		activity["reason"] = r
	}
	p.uow.Records = append(p.uow.Records, controlstate.Record{Kind: "activity", Subject: e.Key, Fields: activity})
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
	if p.deferOccurrences {
		p.deferred = append(p.deferred, deferredOccurrence{e: e, o: o})
		return
	}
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

func (p *planner) fail(e controlstate.Entry, period string, o Outcome, sum *Summary) {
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
		p.write(e, f, map[string]int64{AssetOpen: 1}, "alert.opened")
		sum.Opened++
	case StatusOpen, StatusAck:
		if Unchanged(e, o) {
			sum.Unchanged++
			return
		}
		p.occur(e, o)
		sum.Occurred++
	case StatusAccepted:
		if reason := p.acceptanceEnds(e, o); reason != "" {
			p.write(e, p.reopened(e, o, reason), map[string]int64{AssetAccepted: -1, AssetOpen: 1}, "alert.reopened")
			sum.Reopened++
			return
		}
		sum.Kept++
		if Unchanged(e, o) {
			sum.Unchanged++
			return
		}
		p.occur(e, o)
	default: // resolved
		p.write(e, p.reopened(e, o, ReasonFailedAgain), map[string]int64{AssetOpen: 1}, "alert.reopened")
		sum.Reopened++
	}
}

// Unchanged reports whether a failure reports the evidence and the amount of
// the alert's last occurrence in its current episode, or of its opening: then
// nothing moved, and the planner records no occurrence. A failure with no
// evidence always counts as a change.
func Unchanged(e controlstate.Entry, o Outcome) bool {
	evidence, ok := o.Extra[FieldEvidence]
	if !ok {
		return false
	}
	// FitAlert may have summarized the evidence the alert keeps; the summary
	// carries the digest of the whole.
	before := e.Fields[FieldEvidence]
	same := evidence == before || TruncateEvidence(evidence, shrunkEvidenceBytes) == before
	return same && o.Amount == e.Fields[FieldAmount]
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
	if p.deferResolves && (p.run.Resolve == nil || p.run.Resolve.Key != e.Key) {
		p.resolves = append(p.resolves, deferredResolve{e: e, resolution: resolution})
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
	p.write(e, f, map[string]int64{unit: -1}, "alert.resolved")
	sum.Resolved++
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

// loadChunk bounds the keys of one Load.
const loadChunk = 200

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
	for chunk := range slices.Chunk(keys, loadChunk) {
		snap, err := s.Load(ctx, chunk...)
		if err != nil {
			return State{}, err
		}
		for _, k := range chunk {
			if e := snap.Get(k); e.Exists() {
				st.Alerts = append(st.Alerts, e)
			}
		}
	}
	return st, nil
}

// Load reads the state of one evaluation: the rule, its sequence and the meta-alerts
// in one Load, the period's active alerts in one List per status. A resolved
// alert is read only when the evaluation finds it failing (LoadFailing).
func Load(ctx context.Context, s rulelife.Store, ruleID, period string) (State, error) {
	ruleKey, seqKey := rulelife.Keys(ruleID)
	metaKeys := MetaKeys(ruleID)
	snap, err := s.Load(ctx, append([]controlstate.Key{ruleKey, seqKey}, metaKeys...)...)
	if err != nil {
		return State{}, err
	}
	st := State{Rule: snap.Get(ruleKey), Seq: snap.Get(seqKey), Meta: map[string]controlstate.Entry{
		MetaEvaluationFailed: snap.Get(metaKeys[0]), MetaCap: snap.Get(metaKeys[1]),
	}}
	for _, status := range activeStatuses {
		found, err := s.List(ctx, rulelife.KindAlert, map[string]string{FieldRule: ruleID, FieldPeriod: period, FieldStatus: status})
		if err != nil {
			return State{}, err
		}
		st.Alerts = append(st.Alerts, found...)
	}
	return st, nil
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
		outcomes, evalErr := eval(ctx, st.Rule, st.Active())
		if evalErr == nil {
			if st, err = LoadFailing(ctx, s, run, st, outcomes); err != nil {
				return Summary{}, err
			}
		}
		uow, sum, err := Plan(run, st, outcomes, evalErr)
		if err != nil {
			return Summary{}, err
		}
		receipt, err := s.Commit(ctx, uow)
		if refused(err) && sum.Failure == nil && run.Resolve == nil {
			// The store refused the plan for good: record the refusal
			// instead, so the evaluation leaves a capture and an alert.
			uow, sum, err = Plan(run, st, nil, &StageError{Stage: StageCommit, Err: err})
			if err != nil {
				return Summary{}, err
			}
			receipt, err = s.Commit(ctx, uow)
		}
		if errors.Is(err, controlstate.ErrConflict) {
			continue
		}
		if len(receipt.Records) > 0 {
			sum.CaptureSeq = receipt.Records[0] // the plan puts the capture first
		}
		sum.Replayed = receipt.Replayed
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
		outcomes, evalErr := eval(ctx, st.Rule, st.Active())
		if evalErr == nil {
			if st, err = LoadFailing(ctx, s, run, st, outcomes); err != nil {
				return controlstate.UnitOfWork{}, err
			}
		}
		uow, _, err := Plan(run, st, outcomes, evalErr)
		return uow, err
	}
}

// TickFallback is the tick.Fallback of a scheduled run: when the store
// refuses the tick's plan for good, it plans the capture of that refusal,
// with evaluation.failed, without reading the sources again.
func TickFallback(s rulelife.Store, run Run) tick.Fallback {
	return func(ctx context.Context, seq controlstate.Entry, failure error) (controlstate.UnitOfWork, error) {
		st, err := Load(ctx, s, run.RuleID, run.Period)
		if err != nil {
			return controlstate.UnitOfWork{}, err
		}
		st.Seq = seq
		uow, _, err := Plan(run, st, nil, &StageError{Stage: StageCommit, Err: failure})
		return uow, err
	}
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
