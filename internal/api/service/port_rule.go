package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// Rule fields on the port. template, enabled and state are indexed.
const (
	ruleName          = "name"
	ruleTemplate      = "template"
	ruleSpec          = "spec"
	ruleSeverity      = "severity"
	rulePeriodType    = rulelife.FieldPeriodType
	ruleSchedule      = "schedule"
	ruleLabels        = "labels"
	ruleCreatedAt     = "createdAt"
	ruleUpdatedAt     = "updatedAt"
	ruleRevisionField = "revision"
)

// ruleFields encodes a rule as the port's fields.
func ruleFields(r *models.Rule) map[string]string {
	f := map[string]string{
		ruleName: r.Name, ruleTemplate: string(r.TemplateKind), ruleSpec: string(r.TemplateSpec),
		ruleSeverity: string(r.Severity), rulePeriodType: string(r.PeriodType),
		rulelife.FieldEnabled: strconv.FormatBool(r.Enabled),
		ruleCreatedAt:         stamp(r.CreatedAt), ruleUpdatedAt: stamp(r.UpdatedAt),
		ruleRevisionField: r.Revision,
	}
	if r.Schedule != nil {
		f[ruleSchedule] = encodeJSON(r.Schedule)
	}
	if len(r.Labels) > 0 {
		f[ruleLabels] = encodeJSON(r.Labels)
	}
	return f
}

// ruleOf decodes a rule entry, and its sequence for the last evaluation.
func ruleOf(id uuid.UUID, e, seq controlstate.Entry) (*models.Rule, error) {
	f := e.Fields
	d := &decoder{f: f}
	r := &models.Rule{
		ID: id, Name: f[ruleName], TemplateKind: models.TemplateKind(f[ruleTemplate]),
		TemplateSpec: json.RawMessage(f[ruleSpec]), Enabled: f[rulelife.FieldEnabled] == "true",
		Severity: models.Severity(f[ruleSeverity]), PeriodType: models.PeriodType(f[rulePeriodType]),
		CreatedAt: d.stamp(ruleCreatedAt, f[ruleCreatedAt]), UpdatedAt: d.stamp(ruleUpdatedAt, f[ruleUpdatedAt]),
		Revision: f[ruleRevisionField], StateVersion: uint64(e.Version),
	}
	for field, dst := range map[string]any{ruleSchedule: &r.Schedule, ruleLabels: &r.Labels} {
		if raw := f[field]; raw != "" {
			if err := json.Unmarshal([]byte(raw), dst); err != nil {
				return nil, fmt.Errorf("rule %s: %s: %w", id, field, err)
			}
		}
	}
	if at := seq.Fields["lastCaptureAt"]; at != "" {
		t := d.stamp("lastCaptureAt", at)
		r.LastEvaluatedAt = &t
		r.LastVerdict = models.Verdict(seq.Fields["lastVerdict"])
		if raw := seq.Fields["lastEvaluationID"]; raw != "" {
			evaluation, err := uuid.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("rule %s: lastEvaluationID: %w", id, err)
			}
			r.LastEvaluationID = evaluation
		}
	}
	if rulelife.Running(seq) {
		d := &decoder{f: seq.Fields}
		r.Running = &models.RunningEvaluation{
			EvaluationID: d.uuid(rulelife.FieldRunningEvaluation, seq.Fields[rulelife.FieldRunningEvaluation]),
			Since:        d.stamp(rulelife.FieldRunningSince, seq.Fields[rulelife.FieldRunningSince]),
			AlertCount:   int(d.int(rulelife.FieldRunningAlerts)),
		}
		if d.err != nil {
			return nil, fmt.Errorf("rule %s: %w", id, d.err)
		}
	}
	if d.err != nil {
		return nil, fmt.Errorf("rule %s: %w", id, d.err)
	}
	return r, nil
}

// loadRule returns the rule, or store.ErrNotFound when it does not exist, is
// deleted, or belongs to another contract than the request's.
func (s *PortService) loadRule(ctx context.Context, id uuid.UUID) (*models.Rule, error) {
	r, _, err := s.readRule(ctx, id)
	return r, err
}

// readRule is loadRule with the read itself: the rule and its sequence, which
// a rule change starts from (rulelife.Update, rulelife.Delete).
func (s *PortService) readRule(ctx context.Context, id uuid.UUID) (*models.Rule, controlstate.Snapshot, error) {
	ruleKey, seqKey := rulelife.Keys(id.String())
	snap, err := s.cs.Load(ctx, ruleKey, seqKey)
	if err != nil {
		return nil, nil, err
	}
	e := snap.Get(ruleKey)
	if !e.Exists() || rulelife.Deleted(e) {
		return nil, snap, fmt.Errorf("rule %s: %w", id, store.ErrNotFound)
	}
	r, err := ruleOf(id, e, snap.Get(seqKey))
	if err != nil {
		return nil, snap, err
	}
	return r, snap, nil
}

func ruleSnapshot(r *models.Rule) string {
	return encodeJSON(map[string]any{
		"id": r.ID, "name": r.Name, "templateKind": r.TemplateKind, "templateSpec": r.TemplateSpec,
		"enabled": r.Enabled, "severity": r.Severity, "periodType": r.PeriodType, "schedule": r.Schedule,
		"labels": r.Labels, "createdAt": r.CreatedAt, "updatedAt": r.UpdatedAt,
	})
}

// CreateRule validates the rule as Service does and creates it with its
// sequence in one unit of work.
func (s *PortService) CreateRule(ctx context.Context, req *CreateRuleRequest) (*models.Rule, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: request is nil", templates.ErrInvalidSpec)
	}
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", templates.ErrInvalidSpec, err)
	}
	ev, err := s.templates.Get(req.TemplateKind)
	if err != nil {
		return nil, err
	}
	if err := ev.Validate(req.TemplateSpec); err != nil {
		return nil, err
	}
	if err := s.base.validateQueries(ctx, ev, req.TemplateSpec); err != nil {
		return nil, err
	}
	_, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("create: %w", err)
	}
	now := s.now()
	r := &models.Rule{
		ID: uuid.Must(uuid.NewV7()), Name: req.Name, TemplateKind: req.TemplateKind,
		TemplateSpec: req.TemplateSpec, Enabled: req.Enabled == nil || *req.Enabled,
		Severity: cmp.Or(req.Severity, models.SeverityMedium), PeriodType: cmp.Or(req.PeriodType, models.PeriodTypeContinuous),
		Schedule: req.Schedule, Labels: req.Labels, CreatedAt: now, UpdatedAt: now,
	}
	r.Revision = ruleRevision(r)
	controlstate.AnnotateClaim(ctx, ClaimRuleField, r.ID.String())
	versions, err := rulelife.Create(ctx, s.cs, r.ID.String(), ruleFields(r), map[string]string{
		"at": stamp(now), "revision": r.Revision, "snapshot": ruleSnapshot(r), recordActor: encodeJSON(actor),
	})
	if err != nil {
		return nil, portErr(err)
	}
	ruleKey, _ := rulelife.Keys(r.ID.String())
	r.StateVersion = uint64(versions[ruleKey])
	return r, nil
}

// GetRule returns one rule, or store.ErrNotFound for a deleted one.
func (s *PortService) GetRule(ctx context.Context, id uuid.UUID) (*models.Rule, error) {
	r, err := s.loadRule(ctx, id)
	return r, err
}

// ListRules returns one page of the active rules (deleted ones are left out),
// newest first: a rule's ID grows with its creation time, so the Ledger lists
// them in that order. A page is two reads, whatever the number of rules: the
// rules, then their sequences and alert counts in one Load.
func (s *PortService) ListRules(ctx context.Context, q store.Page[store.Expression]) (*bunpaginate.Cursor[models.Rule], error) {
	conds, none, err := matchConditions(q.Filters)
	if err != nil {
		return nil, err
	}
	match := controlstate.Match{rulelife.FieldState: {rulelife.StateActive}}
	for k, v := range conds {
		switch k {
		case "enabled":
			if v != "true" && v != "false" {
				return nil, fmt.Errorf("%w: enabled must be true or false, not %q", store.ErrInvalidQuery, v)
			}
			match[rulelife.FieldEnabled] = []string{v}
		case "templateKind":
			if _, err := s.templates.Get(models.TemplateKind(v)); err != nil {
				return nil, fmt.Errorf("%w: unknown template %q", store.ErrInvalidQuery, v)
			}
			match[ruleTemplate] = []string{v}
		case "id":
		default:
			return nil, fmt.Errorf("%w: unknown rule filter key %q", store.ErrInvalidQuery, k)
		}
	}
	var entries []controlstate.Entry
	next := ""
	id, byID := conds["id"]
	switch {
	case none: // two values for one key: nothing matches both
	case byID:
		entries, err = s.matchingRule(ctx, id, match)
	default:
		entries, next, err = s.cs.ListPage(ctx, rulelife.KindRule, match,
			controlstate.Page{Cursor: q.Continue, Limit: pageLimit(q.PageSize), Descending: true})
	}
	if err != nil {
		return nil, portErr(err)
	}
	rules, err := s.listedRules(ctx, entries)
	if err != nil {
		return nil, portErr(err)
	}
	return ledgerPage(q, rules, next, 0, next == ""), nil
}

// matchingRule is the rule of that ID when it matches, else no rule.
func (s *PortService) matchingRule(ctx context.Context, raw string, match controlstate.Match) ([]controlstate.Entry, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id.String() != raw {
		return nil, nil
	}
	key, _ := rulelife.Keys(raw)
	snap, err := s.cs.Load(ctx, key)
	if err != nil {
		return nil, err
	}
	e := snap.Get(key)
	for field, values := range match {
		if !slices.Contains(values, e.Fields[field]) {
			return nil, nil
		}
	}
	return []controlstate.Entry{e}, nil
}

// listedRules completes the rules of a page with their last evaluation and
// their live alert counts.
func (s *PortService) listedRules(ctx context.Context, entries []controlstate.Entry) ([]models.Rule, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	keys := make([]controlstate.Key, 0, 2*len(entries))
	for _, e := range entries {
		_, seq := rulelife.Keys(e.Key.ID)
		keys = append(keys, seq, controlstate.CountsOf(e.Key))
	}
	snap, err := s.cs.Load(ctx, keys...)
	if err != nil {
		return nil, err
	}
	rules := make([]models.Rule, 0, len(entries))
	for i, e := range entries {
		id, err := uuid.Parse(e.Key.ID)
		if err != nil {
			return nil, fmt.Errorf("rule %s: %w", e.Key.ID, err)
		}
		r, err := ruleOf(id, e, snap.Get(keys[2*i]))
		if err != nil {
			return nil, err
		}
		c := snap.Get(keys[2*i+1]).Balances
		r.Alerts = &models.AlertCounts{Open: c[alertlife.AssetOpen], Acknowledged: c[alertlife.AssetAck], Accepted: c[alertlife.AssetAccepted]}
		rules = append(rules, *r)
	}
	return rules, nil
}

// PatchRule edits a rule in one rule change (option B), with the request's
// If-Match checked in the write. An edit that changes nothing writes nothing.
func (s *PortService) PatchRule(ctx context.Context, id uuid.UUID, patch store.RulePatch) (*models.Rule, error) {
	_, actor, err := resolveActor(ctx)
	if err != nil {
		return nil, fmt.Errorf("change: %w", err)
	}
	current, snap, err := s.readRule(ctx, id)
	if err != nil {
		return nil, err
	}
	ruleKey, seqKey := rulelife.Keys(id.String())
	read := snap.Get(ruleKey)
	// The patch is applied to the rule as read here, so the write expects that
	// version even without If-Match: a concurrent change answers 409 instead
	// of being overwritten (RFC 0022, Optimistic concurrency).
	expected := ifMatch(ctx)
	if expected == controlstate.Absent {
		expected = read.Version
	}
	next := *current
	if patch.Name != nil {
		next.Name = *patch.Name
	}
	if patch.TemplateKind != nil {
		next.TemplateKind = *patch.TemplateKind
	}
	if patch.TemplateSpec != nil {
		next.TemplateSpec = patch.TemplateSpec
	}
	if patch.Enabled != nil {
		next.Enabled = *patch.Enabled
	}
	if patch.Severity != nil {
		next.Severity = *patch.Severity
	}
	if patch.Schedule != nil {
		next.Schedule = patch.Schedule
	}
	if patch.Labels != nil {
		next.Labels = *patch.Labels
	}
	if err := validatePatch(&next); err != nil {
		return nil, fmt.Errorf("%w: %v", templates.ErrInvalidSpec, err)
	}
	if patch.TemplateKind != nil || patch.TemplateSpec != nil {
		ev, err := s.templates.Get(next.TemplateKind)
		if err != nil {
			return nil, err
		}
		if err := ev.Validate(next.TemplateSpec); err != nil {
			return nil, err
		}
		if err := s.base.validateQueries(ctx, ev, next.TemplateSpec); err != nil {
			return nil, err
		}
	}
	next.Revision = ruleRevision(&next)
	if next.Revision == current.Revision {
		// Nothing to write, but a stale If-Match still answers 409: the
		// client's view of the rule is out of date either way.
		if expected != read.Version {
			return nil, fmt.Errorf("%w: rule %s is at v%d, the request read v%d", ErrConflict, id, read.Version, expected)
		}
		return current, nil
	}
	now := s.now()
	next.UpdatedAt = now
	activity := map[string]string{
		"revision": next.Revision, "previousRevision": current.Revision, "snapshot": ruleSnapshot(&next),
		recordActor: encodeJSON(actor),
	}
	fields := ruleFields(&next)
	versions, err := rulelife.Update(ctx, s.cs, snap, id.String(), fields, expected, stamp(now), s.attempts, activity)
	if err != nil {
		return nil, portErr(err)
	}
	if versions == nil { // the rule already holds this definition
		return current, nil
	}
	// The rule as written, at its new version. Its last evaluation is the one
	// read before the write: an evaluation that committed in between shows on
	// the next read, the version (the ETag) is exact. The write removed the mark
	// of an evaluation in progress.
	seq := snap.Get(seqKey)
	rulelife.ClearRunning(seq.Fields)
	return ruleOf(id, controlstate.Entry{Key: ruleKey, Version: versions[ruleKey], Fields: fields}, seq)
}

// DeleteRule deletes the rule (a rule change), then resolves its open and
// acknowledged alerts with the sweep. Deleting a rule that is already deleted
// only runs the sweep again and succeeds, so a client that retries after a
// sweep cut short finishes it; the startup recovery finishes it too.
func (s *PortService) DeleteRule(ctx context.Context, id uuid.UUID) error {
	deletedNow, err := s.deleteRule(ctx, id)
	if err != nil {
		return err
	}
	if err := s.sweepDeleted(ctx, id, deletedNow); err != nil {
		return fmt.Errorf("%w: %w: rule %s: %w", ErrUnavailable, ErrSweepPending, id, err)
	}
	s.committed()
	return nil
}

// deleteRule commits the deletion from the rule as read. It reports false,
// with no error, when the rule was deleted already. It reads the rule once: a
// second read that failed would have turned a deleted rule into one never
// created, and a replayed DELETE, which finishes the sweep, into a 404.
func (s *PortService) deleteRule(ctx context.Context, id uuid.UUID) (bool, error) {
	_, actor, err := resolveActor(ctx)
	if err != nil {
		return false, fmt.Errorf("delete: %w", err)
	}
	_, snap, err := s.readRule(ctx, id)
	if errors.Is(err, store.ErrNotFound) && snap != nil {
		ruleKey, _ := rulelife.Keys(id.String())
		if e := snap.Get(ruleKey); e.Exists() && rulelife.Deleted(e) {
			return false, nil // deleted already: its sweep may remain
		}
	}
	if err != nil {
		return false, err
	}
	if _, err := rulelife.Delete(ctx, s.cs, snap, id.String(), ifMatch(ctx), stamp(s.now()), s.attempts, map[string]string{recordActor: encodeJSON(actor)}); err != nil {
		return false, portErr(err)
	}
	return true, nil
}

// sweepDeleted resolves the deleted rule's active alerts, when it
// counts any. deletedNow says this request deleted it, so the sweep need not
// read the rule again.
func (s *PortService) sweepDeleted(ctx context.Context, id uuid.UUID, deletedNow bool) error {
	pending, err := s.sweepPending(ctx, id)
	if err != nil || !pending {
		return err
	}
	closeAlerts := rulelife.CloseAlerts
	if deletedNow {
		closeAlerts = rulelife.CloseDeletedAlerts
	}
	_, err = closeAlerts(ctx, s.cs, id.String(), stamp(s.now()), s.attempts)
	return err
}

// sweepPending reports whether the deleted rule still holds open or
// acknowledged alerts. The rule's counts tell in one read, so a DELETE
// repeated after a finished sweep reads no alert.
func (s *PortService) sweepPending(ctx context.Context, id uuid.UUID) (bool, error) {
	ruleKey, _ := rulelife.Keys(id.String())
	k := controlstate.CountsOf(ruleKey)
	snap, err := s.cs.Load(ctx, k)
	return sweepable(snap.Get(k)), err
}

// sweepable reports whether a rule's counts leave alerts for the sweep of a
// deletion to resolve.
func sweepable(counts controlstate.Entry) bool {
	return counts.Balances[alertlife.AssetOpen]+counts.Balances[alertlife.AssetAck] != 0
}

// PreviewRule evaluates a rule that is not saved, and writes nothing.
func (s *PortService) PreviewRule(ctx context.Context, req *PreviewRuleRequest) (*RulePreview, error) {
	return s.base.PreviewRule(ctx, req)
}

// maxFilterDepth bounds the $and inside one another in a list filter. A list
// has under ten filter keys, and $and takes any number of conditions side by side.
const maxFilterDepth = 10

// matchConditions reads a list query made of exact matches joined by $and,
// the only shape the port's lists answer, into field = value pairs. It bounds
// the nesting, because each level decodes what is under it again. none is
// true when a key is matched against two different values: equality on both
// cannot hold, so the list is empty once the keys are checked.
func matchConditions(raw store.Expression) (out map[string]string, none bool, err error) {
	out = map[string]string{}
	if len(raw) == 0 || string(raw) == "null" {
		return out, false, nil
	}
	var walk func(json.RawMessage, int) error
	walk = func(node json.RawMessage, depth int) error {
		if depth > maxFilterDepth {
			return fmt.Errorf("%w: more than %d nested $and", store.ErrInvalidQuery, maxFilterDepth)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(node, &obj); err != nil || len(obj) != 1 {
			return fmt.Errorf("%w: only $match and $and are supported", store.ErrInvalidQuery)
		}
		for op, body := range obj {
			switch op {
			case "$and":
				var items []json.RawMessage
				if err := json.Unmarshal(body, &items); err != nil {
					return fmt.Errorf("%w: $and expects a list", store.ErrInvalidQuery)
				}
				for _, it := range items {
					if err := walk(it, depth+1); err != nil {
						return err
					}
				}
			case "$match":
				var m map[string]any
				if err := json.Unmarshal(body, &m); err != nil {
					return fmt.Errorf("%w: $match expects an object", store.ErrInvalidQuery)
				}
				for k, v := range m {
					value := fmt.Sprint(v)
					if prev, ok := out[k]; ok && prev != value {
						none = true
					}
					out[k] = value
				}
			default:
				return fmt.Errorf("%w: operator %s is not supported on this store", store.ErrInvalidQuery, op)
			}
		}
		return nil
	}
	if err := walk(raw, 0); err != nil {
		return nil, false, err
	}
	return maps.Clone(out), none, nil
}
