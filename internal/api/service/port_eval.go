package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// EvaluationTimeout bounds one attempt of an evaluation to read its sources
// and compute. Past it, the evaluation fails as a failed read: a capture and
// evaluation.failed, not a rule that hangs in silence.
const EvaluationTimeout = 5 * time.Minute

// evaluateTemplate runs a template within EvaluationTimeout. The error it
// returns is recorded and shown, so it names nothing of the transport; the
// logs keep the cause.
func evaluateTemplate(ctx context.Context, ev templates.Evaluator, spec json.RawMessage, ledgers engine.LedgerResolver, active []string) ([]templates.Outcome, error) {
	readCtx, cancel := context.WithTimeout(ctx, EvaluationTimeout)
	defer cancel()
	outcomes, err := ev.Evaluate(readCtx, spec, ledgers, active)
	if err == nil {
		return outcomes, nil
	}
	v5log.FromContext(ctx).Errorf("evaluate %s: %v", ev.Kind(), err)
	err = ledger.PublicError(err)
	if ctx.Err() == nil && errors.Is(readCtx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("the evaluation did not finish within %s: %w", EvaluationTimeout, err)
	}
	return nil, err
}

// evalResult is what the last attempt of an evaluation found, for the
// response.
type evalResult struct {
	outcomes []templates.Outcome
	err      error
	started  time.Time
	ended    time.Time
}

// evaluator reads the sources and runs the template of the rule as each
// attempt loaded it, so a rule changed meanwhile is judged on its new
// definition. last keeps what the latest attempt found. run's capture and
// meta-alert fields take the rule evaluated and the read's start and end,
// which the planner writes after the read.
func (s *PortService) evaluator(run alertlife.Run, last *evalResult) alertlife.Evaluator {
	capture := run.Capture
	return func(ctx context.Context, entry controlstate.Entry, active []string) ([]alertlife.Outcome, error) {
		started := s.now()
		id, err := uuid.Parse(run.RuleID)
		if err != nil {
			return nil, err
		}
		rule, err := ruleOf(id, entry, controlstate.Entry{})
		if err != nil {
			if last != nil {
				*last = evalResult{started: started, ended: started}
			}
			return nil, &alertlife.StageError{Stage: alertlife.StageEvaluate, Err: err}
		}
		describeRule(run, rule)
		delete(capture, alertlife.FieldEvidence) // a previous attempt's
		var outcomes []templates.Outcome
		ev, err := s.templates.Get(rule.TemplateKind)
		if err != nil {
			err = &alertlife.StageError{Stage: alertlife.StageEvaluate, Err: fmt.Errorf("template kind %q is not available in this build: %w", rule.TemplateKind, err)}
		} else {
			reads := &readTracker{next: s.ledgers}
			outcomes, err = evaluateTemplate(ctx, ev, rule.TemplateSpec, reads, active)
			if err != nil {
				stage := alertlife.StageEvaluate
				if reads.failed {
					stage = alertlife.StageRead
				}
				err = &alertlife.StageError{Stage: stage, Err: err}
			}
		}
		ended := s.now()
		capture[captureReadStartedAt], capture[captureReadEndedAt] = stamp(started), stamp(ended)
		if last != nil {
			*last = evalResult{outcomes: outcomes, err: err, started: started, ended: ended}
		}
		if err != nil {
			return nil, err
		}
		check := templates.CheckID(rule.TemplateKind, rule.TemplateSpec)
		out := make([]alertlife.Outcome, 0, len(outcomes))
		// A summary outcome opens no alert: its evidence is the capture's.
		var summaries []map[string]any
		for _, o := range outcomes {
			if o.Summary {
				summaries = append(summaries, map[string]any{"fingerprint": o.Fingerprint, "passed": o.Passed, "evidence": o.Evidence})
				continue
			}
			extra := map[string]string{alertlife.FieldEvidence: encodeJSON(o.Evidence), alertEvaluation: run.EvaluationID}
			if !o.Passed {
				extra[alertlife.FieldCheck], extra[alertSeverity] = check, string(rule.Severity)
				if len(rule.Labels) > 0 {
					extra[alertLabels] = encodeJSON(rule.Labels)
				}
			}
			out = append(out, alertlife.Outcome{Fingerprint: o.Fingerprint, Passed: o.Passed, Amount: o.Gap, Extra: extra})
		}
		if summaries != nil {
			capture[alertlife.FieldEvidence] = encodeJSON(summaries)
		}
		return out, nil
	}
}

// run builds the alertlife run of an evaluation of a rule at the given time.
// What depends on the rule comes with each attempt's read of it: the period
// (alertlife.Load) and the description (evaluator).
func (s *PortService) run(ruleID uuid.UUID, at time.Time, trigger, tickStamp string) alertlife.Run {
	evaluation := uuid.Must(uuid.NewV7()).String()
	return alertlife.Run{
		RuleID: ruleID.String(), At: at, Now: s.now, Trigger: trigger, Tick: tickStamp,
		EvaluationID: evaluation, BatchEntries: s.batchEntries,
		MaxAlerts: func(rule controlstate.Entry) int {
			return templates.MaxAlerts(models.TemplateKind(rule.Fields[ruleTemplate]), json.RawMessage(rule.Fields[ruleSpec]))
		},
		Capture: map[string]string{},
		Meta: map[string]string{
			alertSeverity: string(models.SeverityHigh), alertEvaluation: evaluation,
		},
	}
}

// describeRule writes what a run keeps of the rule it evaluates: the template
// and the revision on its capture, the labels on its meta-alerts.
func describeRule(run alertlife.Run, rule *models.Rule) {
	run.Capture[captureTemplateKind], run.Capture[captureRuleRevision] = string(rule.TemplateKind), rule.Revision
	delete(run.Meta, alertLabels)
	if len(rule.Labels) > 0 {
		run.Meta[alertLabels] = encodeJSON(rule.Labels)
	}
}

// EvaluateRule runs the rule now and returns its capture, which lands with
// the last alerts the evaluation writes (alertlife.Evaluate). It reads the
// balances of the moment (ADR-003), so it belongs to the period of its run.
func (s *PortService) EvaluateRule(ctx context.Context, id uuid.UUID) (*models.Capture, error) {
	_, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("evaluate: %w", err)
	}
	run := s.run(id, s.now(), TriggerManual, "")
	run.Capture[recordActor] = encodeJSON(actor)
	controlstate.AnnotateClaim(ctx, ClaimEvaluationField, run.EvaluationID)
	var last evalResult
	sum, err := alertlife.Evaluate(ctx, s.cs, run, s.evaluator(run, &last), s.attempts)
	if errors.Is(err, rulelife.ErrDisabled) {
		return nil, fmt.Errorf("%w: turn rule %s on to evaluate it", ErrRuleDisabled, id)
	}
	if err != nil {
		return nil, portErr(err)
	}
	s.committed()
	return captureOfRun(id, run, sum, last)
}

// Capture fields of the read: when the evaluation started and finished
// reading its sources. A capture written before they existed has only "at".
const (
	captureReadStartedAt = "readStartedAt"
	captureReadEndedAt   = alertlife.FieldReadEndedAt
)

// recordActor holds who made a rule change or asked for an evaluation, on the
// record of either: a models.Actor. A scheduled evaluation has none.
const recordActor = "actor"

// Capture fields that describe the rule evaluated.
const (
	captureTemplateKind = "templateKind"
	captureRuleRevision = "ruleRevision"
)

// readTracker passes the reads through and remembers whether one failed, so
// an evaluation failure can name its stage: read or evaluate.
type readTracker struct {
	next   engine.LedgerResolver
	failed bool
}

func (r *readTracker) AggregateBalance(ctx context.Context, ledger string, query json.RawMessage) (map[string]*big.Int, error) {
	out, err := r.next.AggregateBalance(ctx, ledger, query)
	r.failed = r.failed || err != nil
	return out, err
}

func (r *readTracker) ListAccounts(ctx context.Context, ledger string, query json.RawMessage, limit int) ([]engine.Account, error) {
	out, err := r.next.ListAccounts(ctx, ledger, query, limit)
	r.failed = r.failed || err != nil
	return out, err
}

func (r *readTracker) ListHoldings(ctx context.Context, ledger string, query json.RawMessage, asset string, limit int) ([]engine.Holding, error) {
	out, err := r.next.ListHoldings(ctx, ledger, query, asset, limit)
	r.failed = r.failed || err != nil
	return out, err
}

// captureOfRun is the capture an evaluation committed, as POST
// /rules/{id}/evaluate returns it (RFC 0022: "Evaluate returns a capture").
func captureOfRun(ruleID uuid.UUID, run alertlife.Run, sum alertlife.Summary, last evalResult) (*models.Capture, error) {
	actor, err := actorOf(run.Capture[recordActor])
	if err != nil {
		return nil, err
	}
	c := &models.Capture{
		TransactionID: sum.CaptureSeq, RuleID: ruleID,
		PeriodID: sum.Period, TemplateKind: run.Capture[captureTemplateKind], Verdict: models.Verdict(sum.Verdict), Trigger: run.Trigger,
		CapturedAt: last.ended, RuleRevision: run.Capture[captureRuleRevision], PIT: sum.At, StartedAt: last.started,
		TransitionCount: sum.Transitions, Notable: sum.Notable,
		OccurrencesUnchanged: sum.Unchanged, Actor: actor,
	}
	c.EvaluationID, _ = uuid.Parse(run.EvaluationID)
	// The planner's failure wins over the read's: it is what the capture
	// records, also when the read succeeded and the plan was refused.
	failure := cmp.Or(sum.Failure, last.err)
	if failure != nil {
		c.Error = failure.Error()
		var se *alertlife.StageError
		if errors.As(failure, &se) {
			c.FailedStage = se.Stage
		}
		// Too many alerts to open: the sources were read, and the capture
		// keeps what the evaluation found.
		if !errors.Is(failure, alertlife.ErrTooManyAlerts) {
			b, err := marshalErrorEvidence(failure)
			if err != nil {
				return nil, err
			}
			c.Evidence = b
			return c, nil
		}
	}
	b, err := marshalOutcomes(last.outcomes)
	if err != nil {
		return nil, err
	}
	c.Evidence = b
	return c, nil
}

// TickStamp formats a scheduled instant as the sequence's lastTick: UTC, to
// the second, fixed width, so ticks compare as strings.
func TickStamp(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
}

// EvaluateScheduled commits the capture of the rule's scheduled tick at most
// once, whatever the number of schedulers (alertlife.EvaluateTick, RFC 0022 Unresolved
// Question 8). A deleted rule, a rule turned off and a tick already captured
// write nothing.
func (s *PortService) EvaluateScheduled(ctx context.Context, id uuid.UUID, at time.Time) (alertlife.TickOutcome, error) {
	// The tick is named after the cron instant, so every scheduler names the
	// same one; the run is dated by the service's clock, which is when the
	// sources are read: a capture records its read time ("read at T") and
	// belongs to that time's period, even when a late tick runs after a
	// cut-off.
	run := s.run(id, s.now(), TriggerScheduled, TickStamp(at))
	out, err := alertlife.EvaluateTick(ctx, s.cs, run, s.evaluator(run, nil), s.attempts)
	if err == nil {
		s.committed()
	}
	return out, portErr(err)
}

// ExpireAcceptances reopens the rule's accepted alerts past their expiresAt.
// The scheduler runs it on every wake for each rule that MayExpire.
func (s *PortService) ExpireAcceptances(ctx context.Context, id uuid.UUID) (int, error) {
	n, err := alertlife.ExpireAcceptances(ctx, s.cs, id.String(), s.now(), s.attempts, episodeFields...)
	if n > 0 {
		s.committed()
	}
	return n, portErr(err)
}

// isContinuous tells a rule with no period, whose acceptances end at their
// expiresAt, from a periodic one, whose acceptances end with the period.
func isContinuous(p models.PeriodType) bool {
	return p == models.PeriodTypeContinuous || p == ""
}

// ScheduledRule is a rule the scheduler considers.
type ScheduledRule struct {
	ID      uuid.UUID
	Enabled bool
	Cron    cron.Schedule // nil for a rule on demand, and when Err is set
	// Since is the instant after which a firing is still to run: the last
	// tick captured, else the rule's creation. A scheduler that was down
	// runs the latest missed firing once (RFC 0022, Failover).
	Since time.Time
	// Err tells why the rule cannot be scheduled: its stored schedule, or the
	// start of its window, does not read back. The scheduler reports it on
	// every tick.
	Err error
	// MayExpire is false when no acceptance of the rule can expire, so the
	// sweep has nothing to do: the rule is periodic, so its acceptances carry
	// no expiresAt, or it counts no accepted alert.
	MayExpire bool
}

// ActiveRules lists the rules that are not deleted, for the scheduler: the
// ones that are on, to evaluate, and all of them, to sweep expired
// acceptances. Their sequences give the last tick captured, and their counts
// tell which ones hold an accepted alert, in one read.
func (s *PortService) ActiveRules(ctx context.Context) ([]ScheduledRule, error) {
	entries, err := s.cs.List(ctx, rulelife.KindRule, controlstate.Match{rulelife.FieldState: {rulelife.StateActive}})
	if err != nil {
		return nil, portErr(err)
	}
	keys := make([]controlstate.Key, 0, 2*len(entries))
	for _, e := range entries {
		_, seq := rulelife.Keys(e.Key.ID)
		keys = append(keys, seq, controlstate.CountsOf(e.Key))
	}
	snap, err := s.cs.Load(ctx, keys...)
	if err != nil {
		return nil, portErr(err)
	}
	out := make([]ScheduledRule, 0, len(entries))
	for _, e := range entries {
		// The chart constrains the rule segment to a UUID, so this holds for
		// every account the list can return.
		id, err := uuid.Parse(e.Key.ID)
		if err != nil {
			continue
		}
		_, seqKey := rulelife.Keys(e.Key.ID)
		r := ScheduledRule{ID: id, Enabled: e.Fields[rulelife.FieldEnabled] == "true",
			MayExpire: isContinuous(models.PeriodType(e.Fields[rulePeriodType])) && snap.Get(controlstate.CountsOf(e.Key)).Balances[alertlife.AssetAccepted] > 0}
		r.Cron, r.Since, r.Err = scheduleOf(e.Fields, snap.Get(seqKey).Fields[alertlife.FieldTick])
		out = append(out, r)
	}
	return out, nil
}

// scheduleOf reads the cron of a rule, nil when it runs on demand, and the
// start of its window: the last tick captured, else the rule's creation. A
// start that does not read back is an error, never year 1.
func scheduleOf(rule map[string]string, lastTick string) (cron.Schedule, time.Time, error) {
	d := &decoder{f: rule}
	var stored models.Schedule
	d.json(ruleSchedule, rule[ruleSchedule], &stored)
	since := d.stamp(ruleCreatedAt, rule[ruleCreatedAt])
	if tick := d.stamp(alertlife.FieldTick, lastTick); !tick.IsZero() {
		since = tick
	}
	if d.err != nil || stored.Kind != models.ScheduleCron {
		return nil, since, d.err
	}
	schedule, err := ParseCron(stored.Expr, stored.TZ)
	if err != nil {
		return nil, since, fmt.Errorf("cron %q (tz %q): %w", stored.Expr, stored.TZ, err)
	}
	return schedule, since, nil
}

// captureOf reads a capture record into the API's model.
func captureOf(ruleID uuid.UUID, r controlstate.Recorded) (models.Capture, error) {
	f := r.Fields
	d := &decoder{f: f}
	c := models.Capture{
		TransactionID: r.Seq, RuleID: ruleID, PeriodID: f["period"], TemplateKind: f[captureTemplateKind],
		Verdict: models.Verdict(f["verdict"]), Trigger: f["trigger"], CapturedAt: d.stampOf(captureReadEndedAt, "at"), RuleRevision: f[captureRuleRevision],
		PIT: d.stamp("at", f["at"]), StartedAt: d.stampOf(captureReadStartedAt, "at"), Error: f[alertlife.FieldError], FailedStage: f[alertlife.FieldFailedStage],
	}
	c.TransitionCount = int(d.int("transitionCount"))
	c.OccurrencesUnchanged = int(d.int("occurrencesUnchanged"))
	c.Notable = f[rulelife.FieldNotable] == "true"
	c.Actor = d.actor(recordActor)
	c.EvaluationID = d.uuid("evaluation", f["evaluation"])
	switch {
	case f[alertlife.FieldEvidence] != "":
		c.Evidence = json.RawMessage(f[alertlife.FieldEvidence])
	case c.Error != "":
		c.Evidence = json.RawMessage(encodeJSON(map[string]string{"error": c.Error}))
	default:
		c.Evidence = json.RawMessage("[]")
	}
	if d.err != nil {
		return models.Capture{}, fmt.Errorf("capture %d of rule %s: %w", r.Seq, ruleID, d.err)
	}
	return c, nil
}

// ruleHistoryVisible checks that a rule's history can be read: the rule
// exists, deleted or not, and its record reads back. A deleted rule keeps its
// history, captures and timeline, so its alerts can still show their
// evidence.
func (s *PortService) ruleHistoryVisible(ctx context.Context, ruleID uuid.UUID) error {
	ruleKey, _ := rulelife.Keys(ruleID.String())
	snap, err := s.cs.Load(ctx, ruleKey)
	if err != nil {
		return err
	}
	if !snap.Get(ruleKey).Exists() {
		return fmt.Errorf("rule %s: %w", ruleID, store.ErrNotFound)
	}
	_, err = ruleOf(ruleID, snap.Get(ruleKey), controlstate.Entry{})
	return err
}

// visibleRecords reads one page of the records on the rule's sequence while it
// checks that the rule's history is visible. Neither read needs the other:
// the sequence's address derives from the rule ID. So they run at once, one
// Ledger round trip per page instead of two. A rule that is not visible
// answers its error, whatever the records read found.
func (s *PortService) visibleRecords(ctx context.Context, ruleID uuid.UUID, q controlstate.RecordQuery, cursor string, limit int) ([]controlstate.Recorded, string, error) {
	visible := make(chan error, 1)
	go func() { visible <- s.ruleHistoryVisible(ctx, ruleID) }()
	_, seqKey := rulelife.Keys(ruleID.String())
	recs, next, err := s.cs.Records(ctx, seqKey, q, cursor, limit)
	if verr := <-visible; verr != nil {
		return nil, "", verr
	}
	if err != nil {
		return nil, "", portErr(err)
	}
	return recs, next, nil
}

// ListCaptures returns one page of the rule's captures, newest first or
// oldest first: the capture records on its sequence, filtered by period and
// verdict (the layout projects both) and by a range of control-ledger
// transactions (no index needed), all on the Ledger.
func (s *PortService) ListCaptures(ctx context.Context, ruleID uuid.UUID, q store.Page[store.CapturesFilters]) (*bunpaginate.Cursor[models.Capture], error) {
	match := map[string]string{}
	if p := q.Filters.Period; p != "" {
		match["period"] = p
	}
	if v := q.Filters.Verdict; v != "" {
		match["verdict"] = v
	}
	f := q.Filters
	rq := controlstate.RecordQuery{Kind: "capture", Match: match, After: f.AfterTransactionID, Before: f.BeforeTransactionID, OldestFirst: f.OldestFirst}
	recs, next, err := s.visibleRecords(ctx, ruleID, rq, q.Continue, pageLimit(q.PageSize))
	if err != nil {
		return nil, err
	}
	captures := make([]models.Capture, 0, len(recs))
	for _, r := range recs {
		c, err := captureOf(ruleID, r)
		if err != nil {
			return nil, err
		}
		captures = append(captures, c)
	}
	return ledgerPage(q, captures, next, 0, next == ""), nil
}

// ListRuleActivities returns one page of the rule's timeline, newest first:
// a page of the records on its sequence. A capture reads as
// evaluation.completed, followed by the alert transitions it lists, under
// the evaluation's correlation ID, so the page size counts records and a
// page may hold more activities. Every filter runs on the Ledger.
func (s *PortService) ListRuleActivities(ctx context.Context, ruleID uuid.UUID, q store.Page[store.RuleActivitiesFilters]) (*bunpaginate.Cursor[models.RuleActivity], error) {
	recs, next, err := s.visibleRecords(ctx, ruleID, timelineQuery(q.Filters), q.Continue, pageLimit(q.PageSize))
	if err != nil {
		return nil, err
	}
	var items []models.RuleActivity
	for _, r := range recs {
		acts, err := activitiesOf(ruleID, r)
		if err != nil {
			return nil, err
		}
		items = append(items, acts...)
	}
	return ledgerPage(q, items, next, 0, next == ""), nil
}

// timelineQuery reads the timeline filters as a records query: a rule change
// is an activity record on the sequence, an evaluation a capture record.
func timelineQuery(f store.RuleActivitiesFilters) controlstate.RecordQuery {
	q := controlstate.RecordQuery{From: f.StartTime, To: f.EndTime, Match: map[string]string{}}
	switch {
	case f.Category == "rule":
		q.Kind = "activity"
	case f.Category == "evaluation", f.Period != "", f.Verdict != "":
		q.Kind = "capture"
	}
	if f.Changes {
		q.Match[rulelife.FieldNotable] = "true"
	}
	if f.Period != "" {
		q.Match["period"] = f.Period
	}
	if f.Verdict != "" {
		q.Match["verdict"] = f.Verdict
	}
	return q
}

func activitiesOf(ruleID uuid.UUID, r controlstate.Recorded) ([]models.RuleActivity, error) {
	f := r.Fields
	d := &decoder{f: f}
	seq := strconv.FormatUint(r.Seq, 10)
	at := d.stamp("at", f["at"])
	if d.err != nil {
		return nil, fmt.Errorf("record %d of rule %s: %w", r.Seq, ruleID, d.err)
	}
	base := models.RuleActivity{
		TransactionID: r.Seq, RuleID: ruleID, OccurredAt: at, RecordedAt: at,
	}
	if r.Kind != "capture" {
		a := base
		a.ID, a.Kind, a.Category = seq+":0", f["action"], "rule"
		a.RuleRevision = f["revision"]
		payload := map[string]any{}
		if snap := d.raw("snapshot", f["snapshot"]); snap != nil {
			payload["snapshot"] = snap
		}
		if p := f["previousRevision"]; p != "" {
			payload["previousRevision"] = p
		}
		if actor := d.actor(recordActor); actor != nil {
			payload["actor"] = actor
		}
		a.Payload = json.RawMessage(encodeJSON(payload))
		if d.err != nil {
			return nil, fmt.Errorf("record %d of rule %s: %w", r.Seq, ruleID, d.err)
		}
		return []models.RuleActivity{a}, nil
	}
	c, err := captureOf(ruleID, r)
	if err != nil {
		return nil, err
	}
	ev := base
	ev.ID, ev.Kind, ev.Category = seq+":0", "evaluation.completed", "evaluation"
	ev.RuleRevision, ev.CorrelationID = c.RuleRevision, c.EvaluationID.String()
	ev.Payload = json.RawMessage(encodeJSON(c))
	out := []models.RuleActivity{ev}
	var transitions []alertlife.CapturedTransition
	d.json("transitions", f["transitions"], &transitions)
	if d.err != nil {
		return nil, fmt.Errorf("capture %d of rule %s: %w", r.Seq, ruleID, d.err)
	}
	for i, t := range transitions {
		a := base
		a.ID, a.Category, a.CorrelationID, a.RuleRevision = fmt.Sprintf("%s:%d", seq, i+1), "alert", ev.CorrelationID, ev.RuleRevision
		a.Kind = t.Action
		// The evaluation closed it by itself unless a person's checked
		// resolution landed with this capture.
		if t.Action == "alert.resolved" && t.Resolution != alertlife.ResolutionManual {
			a.Kind = "alert.auto_resolved"
		}
		a.Payload = json.RawMessage(encodeJSON(map[string]any{
			"alertID": t.AlertID, "prevStatus": apiStatus(t.From), "newStatus": apiStatus(t.To),
			"payload": map[string]any{"fingerprint": t.Fingerprint, "periodID": t.Period, "resolution": t.Resolution},
		}))
		out = append(out, a)
	}
	return out, nil
}
