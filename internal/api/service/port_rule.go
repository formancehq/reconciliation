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

// Rule fields on the port. template, enabled and state are projected.
const (
	ruleName          = "name"
	ruleTemplate      = "template"
	ruleSpec          = "spec"
	ruleSeverity      = "severity"
	rulePeriodType    = "periodType"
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
	if d.err != nil {
		return nil, fmt.Errorf("rule %s: %w", id, d.err)
	}
	return r, nil
}

// loadRule returns the rule, or store.ErrNotFound when it does not exist, is
// deleted, or belongs to another contract than the request's.
func (s *PortService) loadRule(ctx context.Context, id uuid.UUID) (*models.Rule, controlstate.Entry, error) {
	r, snap, err := s.readRule(ctx, id)
	ruleKey, _ := rulelife.Keys(id.String())
	return r, snap.Get(ruleKey), err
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
	now := s.now()
	r := &models.Rule{
		ID: uuid.Must(uuid.NewV7()), Name: req.Name, TemplateKind: req.TemplateKind,
		TemplateSpec: req.TemplateSpec, Enabled: req.Enabled == nil || *req.Enabled,
		Severity: cmp.Or(req.Severity, models.SeverityMedium), PeriodType: cmp.Or(req.PeriodType, models.PeriodTypeContinuous),
		Schedule: req.Schedule, Labels: req.Labels, CreatedAt: now, UpdatedAt: now,
	}
	r.Revision = ruleRevision(r)
	controlstate.AnnotateClaim(ctx, ClaimRuleField, r.ID.String())
	versions, err := rulelife.CreateWith(ctx, s.cs, r.ID.String(), ruleFields(r), "rule.create:"+r.ID.String(), map[string]string{
		"at": stamp(now), "revision": r.Revision, "snapshot": ruleSnapshot(r),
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
	r, _, err := s.loadRule(ctx, id)
	return r, err
}

// ListRules lists the active rules (deleted ones are left out) with one
// exact-match list, then loads their sequences for the last evaluation. The
// filters the ledger cannot match (id, name, last verdict) are applied to that
// set; the page is a window of it, newest first.
func (s *PortService) ListRules(ctx context.Context, q store.GetRulesQuery) (*bunpaginate.Cursor[models.Rule], error) {
	conds, none, err := matchConditions(q.Options.QueryBuilder)
	if err != nil {
		return nil, err
	}
	match := map[string]string{rulelife.FieldState: rulelife.StateActive}
	for k, v := range conds {
		switch k {
		case "enabled":
			match[rulelife.FieldEnabled] = v
		case "templateKind":
			match[ruleTemplate] = v
		case "id", "name", "lastVerdict":
		default:
			return nil, fmt.Errorf("%w: unknown rule filter key %q", store.ErrInvalidQuery, k)
		}
	}
	if none {
		return pageOf(bunpaginate.OffsetPaginatedQuery[store.PaginatedQueryOptions[store.RulesFilters]](q), []models.Rule{}), nil
	}
	entries, err := s.cs.List(ctx, rulelife.KindRule, match)
	if err != nil {
		return nil, portErr(err)
	}
	seqKeys := make([]controlstate.Key, 0, len(entries))
	for _, e := range entries {
		_, seq := rulelife.Keys(e.Key.ID)
		seqKeys = append(seqKeys, seq)
	}
	seqs, err := s.cs.Load(ctx, seqKeys...)
	if err != nil {
		return nil, err
	}
	rules := make([]models.Rule, 0, len(entries))
	for _, e := range entries {
		id, err := uuid.Parse(e.Key.ID)
		if err != nil {
			continue
		}
		_, seq := rulelife.Keys(e.Key.ID)
		r, err := ruleOf(id, e, seqs.Get(seq))
		if err != nil {
			return nil, err
		}
		if v, ok := conds["id"]; ok && v != r.ID.String() {
			continue
		}
		if v, ok := conds["name"]; ok && v != r.Name {
			continue
		}
		if v, ok := conds["lastVerdict"]; ok && v != string(r.LastVerdict) {
			continue
		}
		rules = append(rules, *r)
	}
	slices.SortFunc(rules, func(a, b models.Rule) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(a.ID.String(), b.ID.String()))
	})
	return pageOf(bunpaginate.OffsetPaginatedQuery[store.PaginatedQueryOptions[store.RulesFilters]](q), rules), nil
}

// PatchRule edits a rule in one rule change (option B), with the request's
// If-Match checked in the write. An edit that changes nothing writes nothing.
func (s *PortService) PatchRule(ctx context.Context, id uuid.UUID, patch store.RulePatch) (*models.Rule, error) {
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
	}
	if current.Enabled != next.Enabled && current.Revision == ruleRevision(&models.Rule{
		Name: next.Name, TemplateKind: next.TemplateKind, TemplateSpec: next.TemplateSpec, Enabled: current.Enabled,
		Severity: next.Severity, PeriodType: next.PeriodType, Schedule: next.Schedule, Labels: next.Labels,
	}) {
		activity["toggle"] = strconv.FormatBool(next.Enabled)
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
	// the next read, the version (the ETag) is exact.
	return ruleOf(id, controlstate.Entry{Key: ruleKey, Version: versions[ruleKey], Fields: fields}, snap.Get(seqKey))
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
	if _, err := rulelife.Delete(ctx, s.cs, snap, id.String(), ifMatch(ctx), stamp(s.now()), s.attempts); err != nil {
		return false, portErr(err)
	}
	return true, nil
}

// sweepDeleted resolves the deleted rule's active alerts, when its gauge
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

// sweepPending reports whether the deleted rule may still hold open or
// acknowledged alerts. The rule's gauge counts them in one read, so a DELETE
// repeated after a finished sweep reads no alert. A store without gauges
// always sweeps.
func (s *PortService) sweepPending(ctx context.Context, id uuid.UUID) (bool, error) {
	g, ok := gaugesOf(s.cs)
	if !ok {
		return true, nil
	}
	k, _ := rulelife.Keys(id.String())
	gauges, err := g.Gauges(ctx, k)
	if err != nil {
		return false, err
	}
	counts, written := gauges[k]
	if !written {
		// The gauge is a NORMAL account, written by the rule's first alert
		// and never purged: a rule without one never opened an alert.
		return false, nil
	}
	return counts[alertlife.AssetOpen] != 0 || counts[alertlife.AssetAck] != 0, nil
}

// gaugeReader is the optional capability of reading the rules' gauges
// (ledgerstate.Store.Gauges).
type gaugeReader interface {
	Gauges(ctx context.Context, keys ...controlstate.Key) (map[controlstate.Key]map[string]int64, error)
}

// gaugesOf finds the gauge capability of a store, under its wrappers.
func gaugesOf(cs controlstate.Store) (gaugeReader, bool) {
	for {
		if g, ok := cs.(gaugeReader); ok {
			return g, true
		}
		u, ok := cs.(interface{ Unwrap() controlstate.Store })
		if !ok {
			return nil, false
		}
		cs = u.Unwrap()
	}
}

// AlertCountsByRule reads each rule's live alert counts from its gauge, one
// read for the page. An adapter without gauges counts by listing.
func (s *PortService) AlertCountsByRule(ctx context.Context, ruleIDs []uuid.UUID) (map[uuid.UUID]models.AlertCounts, error) {
	out := make(map[uuid.UUID]models.AlertCounts, len(ruleIDs))
	if g, ok := gaugesOf(s.cs); ok {
		keys := make([]controlstate.Key, 0, len(ruleIDs))
		for _, id := range ruleIDs {
			k, _ := rulelife.Keys(id.String())
			keys = append(keys, k)
		}
		counts, err := g.Gauges(ctx, keys...)
		if err != nil {
			return nil, err
		}
		for _, id := range ruleIDs {
			k, _ := rulelife.Keys(id.String())
			c := counts[k]
			out[id] = models.AlertCounts{Open: c[alertlife.AssetOpen], Acknowledged: c[alertlife.AssetAck], Accepted: c[alertlife.AssetAccepted]}
		}
		return out, nil
	}
	for _, id := range ruleIDs {
		alerts, err := s.cs.List(ctx, rulelife.KindAlert, map[string]string{alertlife.FieldRule: id.String()})
		if err != nil {
			return nil, err
		}
		var c models.AlertCounts
		for _, a := range alerts {
			c.Open += a.Balances[alertlife.AssetOpen]
			c.Acknowledged += a.Balances[alertlife.AssetAck]
			c.Accepted += a.Balances[alertlife.AssetAccepted]
		}
		out[id] = c
	}
	return out, nil
}

// PreviewRule evaluates a rule that is not saved, and writes nothing.
func (s *PortService) PreviewRule(ctx context.Context, req *PreviewRuleRequest) (*RulePreview, error) {
	return s.base.PreviewRule(ctx, req)
}

// pageOf slices a sorted set the way bunpaginate's offset pages do, so the
// cursors round-trip through the HTTP layer unchanged.
func pageOf[O, T any](q bunpaginate.OffsetPaginatedQuery[O], items []T) *bunpaginate.Cursor[T] {
	total := uint64(len(items))
	var data []T
	hasMore := false
	if q.Offset < total {
		end := total
		if q.PageSize > 0 && q.Offset+q.PageSize < total {
			end, hasMore = q.Offset+q.PageSize, true
		}
		data = items[q.Offset:end]
	}
	var previous, next *bunpaginate.OffsetPaginatedQuery[O]
	if q.Offset > 0 {
		cp := q
		cp.Offset -= min(cp.Offset, cp.PageSize)
		previous = &cp
	}
	if hasMore {
		cp := q
		cp.Offset += cp.PageSize
		next = &cp
	}
	if data == nil {
		data = []T{}
	}
	return &bunpaginate.Cursor[T]{PageSize: int(q.PageSize), HasMore: hasMore, Previous: previous.EncodeAsCursor(), Next: next.EncodeAsCursor(), Data: data}
}

// matchConditions reads a list query made of exact matches joined by $and,
// the only shape the port's lists answer, into field = value pairs. none is
// true when a key is matched against two different values: equality on both
// cannot hold, so the list is empty once the keys are checked.
func matchConditions(qb any) (out map[string]string, none bool, err error) {
	out = map[string]string{}
	if qb == nil {
		return out, false, nil
	}
	raw, err := json.Marshal(qb)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", store.ErrInvalidQuery, err)
	}
	if string(raw) == "null" || string(raw) == "{}" {
		return out, false, nil
	}
	var walk func(json.RawMessage) error
	walk = func(node json.RawMessage) error {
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
					if err := walk(it); err != nil {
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
	if err := walk(raw); err != nil {
		return nil, false, err
	}
	return maps.Clone(out), none, nil
}
