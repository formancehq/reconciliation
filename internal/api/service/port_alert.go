package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// Alert fields the service keeps besides alertlife's, through Outcome.Extra
// (data alerts), Run.Meta (meta-alerts) and Action.Extra (actions).
const (
	alertSeverity     = "severity"
	alertLabels       = "labels"
	alertEvaluation   = "evaluationId"
	alertAckNote      = "ackNote"
	alertActor        = "actor"
	alertSnapshot     = alertlife.FieldEvidenceSnapshot
	alertTxRefs       = "transactionRefs"
	alertSnoozeActor  = "snoozeActor"
	alertResolveActor = "resolveActor"
)

// episodeFields are the fields an evaluation writes on a failing alert
// (Outcome.Extra): a reopen carries them on.
var episodeFields = []string{
	alertlife.FieldEvidence, alertSeverity, alertLabels, alertEvaluation,
	alertlife.CapPlannedTransitions, alertlife.CapMaxTransitions, alertlife.CapPlannedBytes, alertlife.CapMaxBytes,
}

// current returns a field of the alert's current episode: its live value
// when an occurrence wrote it since the alert last opened, else its field.
func current(e controlstate.Entry, k string) string {
	if v, ok := e.Live[k]; ok && alertlife.LiveCurrent(e) {
		return v
	}
	return e.Fields[k]
}

func actorOf(raw string) (*models.Actor, error) {
	if raw == "" {
		return nil, nil
	}
	var a models.Actor
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// errNoAPIID marks an alert written before alerts carried an API id.
var errNoAPIID = errors.New("alert has no API id")

// alertOf decodes an alert entry into the API's model.
func alertOf(e controlstate.Entry) (*models.Alert, error) {
	f := e.Fields
	id, err := uuid.Parse(f[alertlife.FieldID])
	if err != nil {
		return nil, fmt.Errorf("alert %s: %w", e.Key.ID, errNoAPIID)
	}
	d := &decoder{f: f}
	a := &models.Alert{
		ID: id, RuleID: d.uuid(alertlife.FieldRule, f[alertlife.FieldRule]), Fingerprint: f[alertlife.FieldFingerprint], PeriodID: f[alertlife.FieldPeriod],
		Severity: models.Severity(f[alertSeverity]), OccurrenceCount: e.Balances[alertlife.AssetOcc],
		FirstSeenAt:  d.stampOf(alertlife.FieldFirstSeenAt, alertlife.FieldOpenedAt),
		StateVersion: uint64(e.Version),
	}
	a.LastSeenAt = d.stamp(alertlife.FieldOpenedAt, f[alertlife.FieldOpenedAt])
	if seen := d.stamp(alertlife.LiveLastSeenAt, e.Live[alertlife.LiveLastSeenAt]); seen.After(a.LastSeenAt) {
		a.LastSeenAt = seen
	}
	a.LastEvaluationID = d.uuid(alertEvaluation, current(e, alertEvaluation))
	a.Evidence = d.raw(alertlife.FieldEvidence, current(e, alertlife.FieldEvidence))
	if a.Fingerprint == alertlife.MetaCap && a.PeriodID == alertlife.MetaPeriod {
		a.Cap = &models.AlertCap{
			PlannedTransitions: d.number(alertlife.CapPlannedTransitions, current(e, alertlife.CapPlannedTransitions)),
			MaxTransitions:     d.number(alertlife.CapMaxTransitions, current(e, alertlife.CapMaxTransitions)),
			PlannedBytes:       d.number(alertlife.CapPlannedBytes, current(e, alertlife.CapPlannedBytes)),
			MaxBytes:           d.number(alertlife.CapMaxBytes, current(e, alertlife.CapMaxBytes)),
		}
	}
	d.json(alertLabels, f[alertLabels], &a.Labels)
	switch f[alertlife.FieldStatus] {
	case alertlife.StatusOpen:
		a.Status = models.AlertOpen
	case alertlife.StatusAck:
		a.Status = models.AlertAcknowledged
	default:
		a.Status = models.AlertResolved
	}
	if by := f["ackBy"]; by != "" && a.Status == models.AlertAcknowledged {
		a.Ack = &models.Ack{By: by, At: d.stamp("ackAt", f["ackAt"]), Note: f[alertAckNote], Actor: d.actor(alertActor)}
	}
	switch f[alertlife.FieldStatus] {
	case alertlife.StatusAccepted:
		r := &models.Resolution{
			Kind: models.ResolutionAcceptedByBusiness, By: f["acceptedBy"], At: d.stamp("acceptedAt", f["acceptedAt"]), Note: f["note"],
			AcceptedAmount: f[alertlife.FieldAcceptedAmount], AcceptMode: f[alertlife.FieldAcceptMode],
			AcceptLimit: f[alertlife.FieldAcceptLimit], Actor: d.actor(alertResolveActor),
			EvidenceSnapshot: d.raw(alertSnapshot, f[alertSnapshot]),
		}
		if exp := f[alertlife.FieldExpiresAt]; exp != "" {
			t := d.stamp(alertlife.FieldExpiresAt, exp)
			r.ExpiresAt = &t
		}
		r.AcceptMarginBps = d.int(alertlife.FieldAcceptMarginBps)
		a.Resolution = r
	case alertlife.StatusResolved:
		r := &models.Resolution{At: d.stamp(alertlife.FieldResolvedAt, f[alertlife.FieldResolvedAt]), By: "system", Note: f["note"]}
		switch f[alertlife.FieldResolution] {
		case alertlife.ResolutionManual:
			r.Kind, r.By, r.Actor = models.ResolutionFixedByBooking, f["resolvedBy"], d.actor(alertResolveActor)
		case alertlife.ResolutionNotReported:
			r.Kind = models.ResolutionNotReported
		case alertlife.ResolutionAuto:
			r.Kind = models.ResolutionAuto
		case rulelife.ResolutionRuleDeleted:
			r.Kind = models.ResolutionRuleDeleted
		default:
			r.Kind = models.ResolutionKind(f[alertlife.FieldResolution])
		}
		d.json(alertTxRefs, f[alertTxRefs], &r.TransactionRefs)
		a.Resolution = r
	}
	if until := f[alertlife.FieldSnoozedUntil]; until != "" {
		a.Snooze = &models.Snooze{
			Until: d.stamp(alertlife.FieldSnoozedUntil, until), By: f["snoozedBy"], At: d.stamp("snoozedAt", f["snoozedAt"]), Note: f["snoozeNote"],
			Actor: d.actor(alertSnoozeActor),
		}
	}
	a.CreatedAt = a.FirstSeenAt
	a.UpdatedAt = a.LastSeenAt
	for _, t := range []time.Time{d.stamp(alertlife.FieldResolvedAt, f[alertlife.FieldResolvedAt]), d.stamp("ackAt", f["ackAt"]), d.stamp("acceptedAt", f["acceptedAt"]), d.stamp("snoozedAt", f["snoozedAt"])} {
		if t.After(a.UpdatedAt) {
			a.UpdatedAt = t
		}
	}
	if d.err != nil {
		return nil, fmt.Errorf("alert %s: %w", id, d.err)
	}
	return a, nil
}

// loadAlert finds an alert by its API id: one list on the projected id.
func (s *PortService) loadAlert(ctx context.Context, id uuid.UUID) (controlstate.Entry, *models.Alert, error) {
	found, err := s.cs.List(ctx, rulelife.KindAlert, map[string]string{alertlife.FieldID: id.String()})
	if err != nil {
		return controlstate.Entry{}, nil, portErr(err)
	}
	if len(found) != 1 {
		return controlstate.Entry{}, nil, fmt.Errorf("alert %s: %w", id, store.ErrNotFound)
	}
	a, err := alertOf(found[0])
	if err != nil {
		return controlstate.Entry{}, nil, err
	}
	return found[0], a, nil
}

// GetAlert returns one alert, or store.ErrNotFound.
func (s *PortService) GetAlert(ctx context.Context, id uuid.UUID) (*models.Alert, error) {
	_, a, err := s.loadAlert(ctx, id)
	return a, err
}

// ListAlerts returns one page of alerts, with exact matches on the projected
// fields: id, ruleID, periodID, fingerprint, severity and status. Without a
// status it reads the active view, open then acknowledged; RESOLVED reads the
// resolved then the accepted alerts. Within a status, the order is the
// Ledger's address order: rule, period, fingerprint.
func (s *PortService) ListAlerts(ctx context.Context, q store.GetAlertsQuery) (*bunpaginate.Cursor[models.Alert], error) {
	conds, none, err := matchConditions(q.Options.QueryBuilder)
	if err != nil {
		return nil, err
	}
	match := map[string]string{}
	// The active view by default, as the contract says: open, then
	// acknowledged. Each status is one read in address order (rule,
	// period, fingerprint), so a page never needs the whole list.
	statuses := []string{alertlife.StatusOpen, alertlife.StatusAck}
	accepted := ""
	for k, v := range conds {
		switch k {
		case "id":
			match[alertlife.FieldID] = v
		case "ruleID":
			match[alertlife.FieldRule] = v
		case "periodID":
			match[alertlife.FieldPeriod] = v
		case "fingerprint":
			match[alertlife.FieldFingerprint] = v
		case "status":
			switch models.AlertStatus(v) {
			case models.AlertOpen:
				statuses = []string{alertlife.StatusOpen}
			case models.AlertAcknowledged:
				statuses = []string{alertlife.StatusAck}
			case models.AlertResolved:
				statuses = []string{alertlife.StatusResolved, alertlife.StatusAccepted}
			default:
				return nil, fmt.Errorf("%w: unknown alert status %q", store.ErrInvalidQuery, v)
			}
		case "accepted":
			if v != "true" && v != "false" {
				return nil, fmt.Errorf("%w: accepted must be true or false, not %q", store.ErrInvalidQuery, v)
			}
			accepted = v
		case "severity":
			if !validSeverity(models.Severity(v)) {
				return nil, fmt.Errorf("%w: unknown severity %q", store.ErrInvalidQuery, v)
			}
			match[alertSeverity] = v
		default:
			return nil, fmt.Errorf("%w: unknown alert filter key %q", store.ErrInvalidQuery, k)
		}
	}
	// An accepted alert is RESOLVED in the contract, and the control ledger
	// keeps it under a status of its own. accepted=true lists that status
	// alone, empty when the status key asks for another one; false leaves
	// it out of what the status key, or the active view, lists.
	switch accepted {
	case "true":
		_, byStatus := conds["status"]
		none = none || byStatus && !slices.Contains(statuses, alertlife.StatusAccepted)
		statuses = []string{alertlife.StatusAccepted}
	case "false":
		statuses = slices.DeleteFunc(statuses, func(s string) bool { return s == alertlife.StatusAccepted })
	}
	if none {
		return ledgerPage(bunpaginate.OffsetPaginatedQuery[store.PaginatedQueryOptions[store.AlertsFilters]](q), []models.Alert(nil), "", 0, true), nil
	}
	limit := pageLimit(q.PageSize)
	phase, cursor := q.Options.Phase, q.Options.Continue
	if phase < 0 || phase >= len(statuses) {
		return nil, fmt.Errorf("%w: cursor phase %d", store.ErrInvalidQuery, phase)
	}
	alerts := []models.Alert{}
	for phase < len(statuses) && len(alerts) < limit {
		m := maps.Clone(match)
		m[alertlife.FieldStatus] = statuses[phase]
		entries, next, err := s.cs.ListPage(ctx, rulelife.KindAlert, m, cursor, limit-len(alerts))
		if err != nil {
			return nil, portErr(err)
		}
		for _, e := range entries {
			a, err := alertOf(e)
			if errors.Is(err, errNoAPIID) {
				continue // written before alerts carried an API id
			}
			if err != nil {
				return nil, err
			}
			alerts = append(alerts, *a)
		}
		if next != "" {
			cursor = next
			break
		}
		phase, cursor = phase+1, ""
	}
	return ledgerPage(bunpaginate.OffsetPaginatedQuery[store.PaginatedQueryOptions[store.AlertsFilters]](q), alerts, cursor, phase, phase >= len(statuses)), nil
}

// ListAlertEvents returns one page of the alert's activity records, newest
// first. An occurrence records an alert.occurred activity on its bump, so it
// reads as a fail event. The changes view keeps the transitions, which carry
// notable=true, and hides the occurrences on the ledger.
func (s *PortService) ListAlertEvents(ctx context.Context, alertID uuid.UUID, q store.GetAlertEventsQuery) (*bunpaginate.Cursor[models.AlertEvent], error) {
	e, _, err := s.loadAlert(ctx, alertID)
	if err != nil {
		return nil, err
	}
	rq := controlstate.RecordQuery{Kind: "activity"}
	if q.Options.Options.Changes {
		rq.Match = map[string]string{rulelife.FieldNotable: "true"}
	}
	recs, next, err := s.cs.Records(ctx, e.Key, rq, q.Options.Continue, pageLimit(q.PageSize))
	if err != nil {
		return nil, portErr(err)
	}
	events := make([]models.AlertEvent, 0, len(recs))
	for _, r := range recs {
		ev, err := alertEventOf(alertID, r)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	return ledgerPage(bunpaginate.OffsetPaginatedQuery[store.PaginatedQueryOptions[store.AlertEventsFilters]](q), events, next, 0, next == ""), nil
}

func apiStatus(s string) models.AlertStatus {
	switch s {
	case alertlife.StatusOpen:
		return models.AlertOpen
	case alertlife.StatusAck:
		return models.AlertAcknowledged
	case "":
		return ""
	}
	return models.AlertResolved
}

func alertEventOf(alertID uuid.UUID, r controlstate.Recorded) (models.AlertEvent, error) {
	f := r.Fields
	d := &decoder{f: f}
	typ := map[string]models.AlertEventType{
		"alert.opened": models.AlertEventFail, "alert.reopened": models.AlertEventFail, "alert.occurred": models.AlertEventFail,
		"alert.acknowledged": models.AlertEventAck, "alert.accepted": models.AlertEventAccept,
		"alert.snoozed": models.AlertEventSnooze, "alert.unsnoozed": models.AlertEventUnsnooze,
	}[f["action"]]
	if f["action"] == "alert.resolved" {
		typ = models.AlertEventPass
		if f["actor"] != "" || f["resolution"] == alertlife.ResolutionManual {
			typ = models.AlertEventResolve
		}
	}
	ev := models.AlertEvent{
		AlertID: alertID, Type: typ, NewStatus: apiStatus(f["toStatus"]), At: d.stamp("at", f["at"]),
		Notify: true, TransactionID: new(r.Seq),
	}
	ev.CreatedAt = ev.At
	ev.ID = d.uuid("event", f["event"])
	if from := apiStatus(f["fromStatus"]); from != "" {
		ev.PrevStatus = &from
	}
	if id := d.uuid("evaluation", f["evaluation"]); id != uuid.Nil {
		ev.EvaluationID = &id
	}
	payload := map[string]any{}
	for k, v := range f {
		payload[k] = v
	}
	if f["actor"] != "" {
		payload["by"] = f["actor"]
	}
	ev.Payload = json.RawMessage(encodeJSON(payload))
	if d.err != nil {
		return models.AlertEvent{}, fmt.Errorf("event %d of alert %s: %w", r.Seq, alertID, d.err)
	}
	return ev, nil
}

// action builds the alertlife action of a request on the alert entry.
func (s *PortService) action(ctx context.Context, e controlstate.Entry, by, note string) alertlife.Action {
	return alertlife.Action{Key: e.Key, IfMatch: ifMatch(ctx), Actor: by, Note: note, At: s.now(), Extra: map[string]string{}}
}

// actOn returns the alert as it stands after an action. It reads it back by
// its exact address, from the main store, not through the id index: the
// write it follows is already visible there.
func (s *PortService) actOn(ctx context.Context, key controlstate.Key, err error) (*models.Alert, error) {
	if err != nil {
		return nil, portErr(err)
	}
	s.committed()
	// The action is committed: a failed read-back must not read as a failed
	// action, which a retry would then repeat. Read again before giving up.
	// It pauses between tries only, 100 then 200 ms, and not once the
	// request is gone.
	var snap controlstate.Snapshot
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(attempt) * 100 * time.Millisecond):
			}
		}
		if snap, err = s.cs.Load(ctx, key); err == nil || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w: %w", ErrUnavailable, ErrRecordedReadFailed, err)
	}
	return alertOf(snap.Get(key))
}

// AckAlert acknowledges an open alert, with If-Match in the write.
func (s *PortService) AckAlert(ctx context.Context, id uuid.UUID, req *AckAlertRequest) (*models.Alert, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: ack: request is required", ErrValidation)
	}
	if err := checkNote("ack", req.Note); err != nil {
		return nil, err
	}
	by, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("ack: %w", err)
	}
	e, _, err := s.loadAlert(ctx, id)
	if err != nil {
		return nil, err
	}
	a := s.action(ctx, e, by, req.Note)
	a.Extra[alertAckNote] = req.Note
	if actor != nil {
		a.Extra[alertActor] = encodeJSON(actor)
	}
	_, err = alertlife.Ack(ctx, s.cs, a)
	return s.actOn(ctx, e.Key, err)
}

// ResolveAlert resolves an alert by hand. On a continuous rule that is on, an
// evaluation checks it first and the resolution lands with its capture
// (decision of 2026-10-12); a periodic rule, a rule turned off and the
// meta-alerts are resolved without the check. Transaction references are
// checked against the ledgers before anything is written.
func (s *PortService) ResolveAlert(ctx context.Context, id uuid.UUID, req *ResolveAlertRequest) (*models.Alert, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: resolve: request is required", ErrValidation)
	}
	if err := checkNote("resolve", req.Note); err != nil {
		return nil, err
	}
	if len(req.TransactionRefs) > MaxTransactionRefs {
		return nil, fmt.Errorf("%w: resolve: %d transaction references, at most %d", ErrValidation, len(req.TransactionRefs), MaxTransactionRefs)
	}
	by, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolve: %w", err)
	}
	refs, err := ParseTransactionRefs(req.TransactionRefs)
	if err != nil {
		return nil, err
	}
	e, current, err := s.loadAlert(ctx, id)
	if err != nil {
		return nil, err
	}
	rule, _, err := s.loadRule(ctx, current.RuleID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	// Every reference is checked before anything is written.
	// An opening date that does not read back would skip the check that a
	// reference is not older than the alert.
	opened := &decoder{f: e.Fields}
	openedAt := opened.stampOf(alertlife.FieldOpenedAt, alertlife.FieldFirstSeenAt)
	if opened.err != nil {
		return nil, fmt.Errorf("alert %s: %w", id, opened.err)
	}
	if err := s.checkTransactionRefs(ctx, refs, openedAt, rule); err != nil {
		return nil, err
	}
	a := s.action(ctx, e, by, req.Note)
	if len(refs) > 0 {
		a.Extra[alertTxRefs] = encodeJSON(refs.Strings())
	}
	if actor != nil {
		a.Extra[alertResolveActor] = encodeJSON(actor)
	}
	if rule == nil {
		_, err = alertlife.Resolve(ctx, s.cs, a) // the rule is gone: nothing to evaluate
		return s.actOn(ctx, e.Key, err)
	}
	if rule.PeriodType != models.PeriodTypeContinuous && rule.PeriodType != "" {
		_, err = alertlife.Resolve(ctx, s.cs, a)
		return s.actOn(ctx, e.Key, err)
	}
	run := s.run(rule, a.At, "resolve", "")
	_, err = alertlife.ResolveCheckedRun(ctx, s.cs, a, withEvaluationID(s.evaluator(ctx, rule, nil, run.Capture), run.EvaluationID), s.attempts, run)
	return s.actOn(ctx, e.Key, err)
}

// AcceptAlert accepts an alert as a business decision, with the terms of
// alertlife.AcceptOptions, and keeps the evidence it was accepted on.
func (s *PortService) AcceptAlert(ctx context.Context, id uuid.UUID, req *AcceptAlertRequest) (*models.Alert, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: accept: request is required", ErrValidation)
	}
	if req.Note == "" {
		return nil, fmt.Errorf("%w: accept: 'note' is required for business acceptance", ErrValidation)
	}
	if err := checkNote("accept", req.Note); err != nil {
		return nil, err
	}
	if req.Mode != "" && req.Mode != alertlife.AcceptExact && req.Mode != alertlife.AcceptUpTo {
		return nil, fmt.Errorf("%w: accept: mode must be %q or %q", ErrValidation, alertlife.AcceptExact, alertlife.AcceptUpTo)
	}
	by, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("accept: %w", err)
	}
	e, current, err := s.loadAlert(ctx, id)
	if err != nil {
		return nil, err
	}
	rule, _, err := s.loadRule(ctx, current.RuleID)
	if errors.Is(err, store.ErrNotFound) {
		// The alert exists: its rule is deleted, and the deletion sweep
		// resolves it. An acceptance would never expire, since no scheduler
		// visits a deleted rule.
		return nil, acceptOnDeletedRule(current.RuleID)
	}
	if err != nil {
		return nil, err
	}
	if rule.TemplateKind == models.TemplateAccountDifferences && current.PeriodID != alertlife.MetaPeriod && !templates.AccountAlert(current.Fingerprint) {
		return nil, fmt.Errorf("%w: accept: an acceptance covers the accounts listed when it is given, and this evaluation has no stored list of accounts; acknowledge or snooze the alert instead", ErrInvalidTransition)
	}
	a := s.action(ctx, e, by, req.Note)
	if len(current.Evidence) > 0 {
		a.Extra[alertSnapshot] = string(current.Evidence)
	}
	if actor != nil {
		a.Extra[alertResolveActor] = encodeJSON(actor)
	}
	_, err = alertlife.Accept(ctx, s.cs, a, alertlife.AcceptOptions{
		Continuous: rule.PeriodType == models.PeriodTypeContinuous || rule.PeriodType == "",
		ExpiresAt:  req.ExpiresAt, UpTo: req.Mode == alertlife.AcceptUpTo, Limit: req.Limit, MarginBps: req.MarginBps,
	})
	// The acceptance expects the rule as it read it: a deletion that landed
	// meanwhile makes it conflict, or refuses it. Either way the answer is
	// the one a request that came a moment later gets.
	if errors.Is(err, alertlife.ErrRuleDeleted) {
		return nil, acceptOnDeletedRule(current.RuleID)
	}
	if errors.Is(err, controlstate.ErrConflict) {
		if _, _, rerr := s.loadRule(ctx, current.RuleID); errors.Is(rerr, store.ErrNotFound) {
			return nil, acceptOnDeletedRule(current.RuleID)
		}
	}
	return s.actOn(ctx, e.Key, err)
}

// acceptOnDeletedRule refuses an acceptance on an alert of a deleted rule.
func acceptOnDeletedRule(ruleID uuid.UUID) error {
	return fmt.Errorf("%w: accept: rule %s is deleted, its deletion resolves the alert", ErrInvalidTransition, ruleID)
}

// SnoozeAlert mutes an alert's notifications until req.Until.
func (s *PortService) SnoozeAlert(ctx context.Context, id uuid.UUID, req *SnoozeAlertRequest) (*models.Alert, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: snooze: request is required", ErrValidation)
	}
	if req.Until.IsZero() || !req.Until.After(s.now()) {
		return nil, fmt.Errorf("%w: snooze: 'until' must be in the future", ErrValidation)
	}
	if err := checkNote("snooze", req.Note); err != nil {
		return nil, err
	}
	by, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("snooze: %w", err)
	}
	e, _, err := s.loadAlert(ctx, id)
	if err != nil {
		return nil, err
	}
	a := s.action(ctx, e, by, req.Note)
	if actor != nil {
		a.Extra[alertSnoozeActor] = encodeJSON(actor)
	}
	_, err = alertlife.Snooze(ctx, s.cs, a, req.Until)
	return s.actOn(ctx, e.Key, err)
}

// UnsnoozeAlert lifts a snooze; an alert that is not snoozed is returned as
// it is.
func (s *PortService) UnsnoozeAlert(ctx context.Context, id uuid.UUID, req *UnsnoozeAlertRequest) (*models.Alert, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: unsnooze: request is required", ErrValidation)
	}
	by, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("unsnooze: %w", err)
	}
	e, _, err := s.loadAlert(ctx, id)
	if err != nil {
		return nil, err
	}
	a := s.action(ctx, e, by, "")
	if actor != nil {
		a.Extra[alertSnoozeActor] = encodeJSON(actor)
	}
	_, err = alertlife.Unsnooze(ctx, s.cs, a)
	return s.actOn(ctx, e.Key, err)
}
