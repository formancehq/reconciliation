// Package rulelife creates, turns on and off, and deletes rules on the
// controlstate port.
//
// The ledger deletes nothing, so a deleted rule keeps its accounts, its
// captures and its timeline. Deleting is a rule change (RFC 0022, option B):
// one unit of work takes the next version of the rule and of its sequence and
// sets their state to deleted. The sequence step is what stops evaluations:
// one planned on the live rule expected the old sequence version and gets
// ErrConflict, and a re-plan finds the sequence deleted and stops.
//
// Turning a rule off works the same way, with the enabled flag in place of
// the state: the rule stays in the default list, leaves the scheduler's, and
// an evaluation planned while it was on cannot commit. Evaluable is the check
// every evaluation, scheduled or on demand, runs on the sequence it loaded.
//
// The state field is indexed, so a list leaves deleted rules out with one
// exact match (state=active) instead of loading them. Delete also sets
// enabled=false, so a scheduler that lists enabled rules never sees them.
//
// The rule's open, acknowledged and accepted alerts are resolved afterwards by
// CloseAlerts, in batches: their number has no bound, so they cannot ride on
// the deletion itself. Until it ends, the rule still counts them,
// which is how a sweep that stopped half-way is found again.
package rulelife

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"github.com/formancehq/reconciliation/internal/controlstate"
)

// Kinds of the reconciliation entities, as the ledger layout names them.
const (
	KindRule  = "rule"
	KindSeq   = "eval"
	KindAlert = "alert"
)

// Fields this package owns on rules, sequences and alerts.
const (
	FieldState     = "state"
	FieldEnabled   = "enabled"
	FieldDeletedAt = "deletedAt"
	// FieldPeriodType is the rule's models.PeriodType.
	FieldPeriodType = "periodType"
	FieldRule       = "rule" // the alert's rule, indexed
	FieldStatus     = "status"

	// The sequence carries these while an evaluation writes its alerts in
	// several batches: which one, when it finished reading the sources, and how
	// many alerts it writes. Its capture removes them, and so does a rule
	// change. They inform and lock nothing: after a crash they stay until the
	// next evaluation, and the version of the sequence is what protects a write.
	FieldRunningEvaluation = "runningEvaluation"
	FieldRunningSince      = "runningSince"
	FieldRunningAlerts     = "runningAlerts"

	StateActive  = "active"
	StateDeleted = "deleted"

	StatusResolved = "resolved"
	StatusOpen     = "open"
	StatusAck      = "ack"
	StatusAccepted = "accepted"
	// ResolutionRuleDeleted is the resolution of the alerts a deletion closes.
	ResolutionRuleDeleted = "rule_deleted"
)

// SnoozeFields are the fields a snooze writes on an alert. Every transition
// that closes an alert deletes them in the same write, so a closed alert
// shows no snooze and a reopened one is never muted by an old one.
var SnoozeFields = []string{"snoozedUntil", "snoozedBy", "snoozedAt", "snoozeNote", "snoozeActor"}

// ClearSnooze deletes the snooze fields from an alert's fields.
func ClearSnooze(fields map[string]string) {
	for _, k := range SnoozeFields {
		delete(fields, k)
	}
}

// Running reports whether the sequence says that an evaluation is writing.
func Running(seq controlstate.Entry) bool { return seq.Fields[FieldRunningSince] != "" }

// SetRunning marks the sequence's fields with the evaluation that writes.
func SetRunning(fields map[string]string, evaluationID, since string, alerts int) {
	ClearRunning(fields)
	if evaluationID != "" {
		fields[FieldRunningEvaluation] = evaluationID
	}
	fields[FieldRunningSince], fields[FieldRunningAlerts] = since, strconv.Itoa(alerts)
}

// ClearRunning removes the mark of SetRunning.
func ClearRunning(fields map[string]string) {
	delete(fields, FieldRunningEvaluation)
	delete(fields, FieldRunningSince)
	delete(fields, FieldRunningAlerts)
}

// Status units an alert can hold, as the evaluation planner moves them.
const (
	AssetOpen     = "OPEN"
	AssetAck      = "ACK"
	AssetAccepted = "ACCEPTED"
)

// UnresolvedStatuses are the statuses of an alert that is not resolved: an
// evaluation can move it, and the deletion of its rule closes it.
var UnresolvedStatuses = []string{StatusOpen, StatusAck, StatusAccepted}

// Unresolved counts the status units of balances: of a rule's gauge, its
// alerts that are not resolved; of an alert, one unless it is resolved.
func Unresolved(balances map[string]int64) int64 {
	return balances[AssetOpen] + balances[AssetAck] + balances[AssetAccepted]
}

var (
	// ErrNotFound means the rule does not exist or is already deleted.
	ErrNotFound = errors.New("rulelife: rule not found")
	// ErrDisabled means the rule is turned off: it is not evaluated, on a
	// schedule or on demand.
	ErrDisabled = errors.New("rulelife: rule is disabled")
	// ErrExhausted means the rule's sequence kept moving for every attempt.
	ErrExhausted = errors.New("rulelife: sequence kept changing")
)

// Keys returns the keys of a rule and of its sequence.
func Keys(ruleID string) (rule, seq controlstate.Key) {
	return controlstate.Key{Kind: KindRule, ID: ruleID}, controlstate.Key{Kind: KindSeq, ID: ruleID}
}

// Deleted reports whether a rule or a sequence entry is deleted.
func Deleted(e controlstate.Entry) bool { return e.Fields[FieldState] == StateDeleted }

// Disabled reports whether a rule or a sequence entry is turned off. A
// deleted rule is off too.
func Disabled(e controlstate.Entry) bool { return e.Fields[FieldEnabled] == "false" }

// Evaluable checks, on the sequence an evaluation loaded, that the rule may
// be evaluated: it returns ErrNotFound for a deleted or unknown rule and
// ErrDisabled for a rule turned off. The evaluation also expects that
// sequence version, so a rule turned off after this check makes its commit
// conflict.
func Evaluable(seq controlstate.Entry) error {
	switch {
	case !seq.Exists() || Deleted(seq):
		return ErrNotFound
	case Disabled(seq):
		return ErrDisabled
	}
	return nil
}

// Create creates a rule and its sequence, both active. A rule is on
// unless fields set enabled to "false"; the sequence carries the same flag.
// activity adds fields to the rule.created record, such as a snapshot of the
// rule; nil adds none.
func Create(ctx context.Context, cs controlstate.ControlState, ruleID string, fields map[string]string, activity map[string]string) (controlstate.Versions, error) {
	rule, seq := Keys(ruleID)
	f := maps.Clone(fields)
	if f == nil {
		f = map[string]string{}
	}
	f[FieldState] = StateActive
	if f[FieldEnabled] != "false" {
		f[FieldEnabled] = "true"
	}
	receipt, err := cs.Commit(ctx, controlstate.UnitOfWork{Put: []controlstate.Write{
		{Key: rule, Fields: f},
		{
			Key:    seq,
			Fields: map[string]string{FieldState: StateActive, FieldEnabled: f[FieldEnabled]},
			Record: &controlstate.Record{Kind: "activity", Fields: activityFields(activity, map[string]string{"action": "rule.created", FieldRuleVersion: "1"})},
		},
	}})
	return receipt.Versions, err
}

// Delete deletes a rule. read is the rule and its sequence as the caller just
// loaded them, the first attempt's state; nil loads them. ifMatch is the rule
// version the caller read (the API's If-Match); Absent skips the check. at is
// the deletion time, RFC 3339.
//
// A rule that moved since ifMatch fails with ErrConflict: the caller answers
// 409. A sequence that moved alone, because an evaluation committed in
// between, is re-read and the deletion retried, up to maxAttempts. activity is
// added to the activity record, for example who deleted the rule.
func Delete(ctx context.Context, cs controlstate.ControlState, read controlstate.Snapshot, ruleID string, ifMatch controlstate.Version, at string, maxAttempts int, activity map[string]string) (controlstate.Versions, error) {
	return changeWith(ctx, cs, read, ruleID, ifMatch, at, maxAttempts, "rule.deleted", activity, func(rule, seq map[string]string) bool {
		rule[FieldState] = StateDeleted
		rule[FieldEnabled] = "false"
		rule[FieldDeletedAt] = at
		seq[FieldState] = StateDeleted
		seq[FieldEnabled] = "false"
		return true
	})
}

// Update replaces a rule's definition with fields, with the same If-Match and
// retry rules as Delete, and the same read. The state and deletedAt fields are this package's and
// stay as they are; enabled is taken from fields when set, so one write can
// edit a rule and turn it on or off. activity is added to the activity record.
// A definition equal to the current one writes nothing and returns no versions.
func Update(ctx context.Context, cs controlstate.ControlState, read controlstate.Snapshot, ruleID string, fields map[string]string, ifMatch controlstate.Version, at string, maxAttempts int, activity map[string]string) (controlstate.Versions, error) {
	return changeWith(ctx, cs, read, ruleID, ifMatch, at, maxAttempts, "rule.updated", activity, func(rule, seq map[string]string) bool {
		next := maps.Clone(fields)
		if next == nil {
			next = map[string]string{}
		}
		next[FieldState] = rule[FieldState]
		if v, ok := rule[FieldDeletedAt]; ok {
			next[FieldDeletedAt] = v
		}
		if next[FieldEnabled] != "false" && next[FieldEnabled] != "true" {
			next[FieldEnabled] = rule[FieldEnabled]
		}
		maps.DeleteFunc(next, func(_, v string) bool { return v == "" }) // an absent field, as rule reads back
		if maps.Equal(next, rule) {
			return false
		}
		clear(rule)
		maps.Copy(rule, next)
		seq[FieldEnabled] = next[FieldEnabled]
		return true
	})
}

// changeWith commits a rule change (RFC 0022, option B): it writes the rule
// and takes the next version of its sequence, which records the action.
// mutate edits copies of both fields and returns false when nothing changes.
// The first attempt starts from read when it holds both keys; a retry, after
// a conflict, loads them again.
func changeWith(ctx context.Context, cs controlstate.ControlState, read controlstate.Snapshot, ruleID string, ifMatch controlstate.Version, at string, maxAttempts int, action string, activity map[string]string, mutate func(rule, seq map[string]string) bool) (controlstate.Versions, error) {
	if ruleID == "" || at == "" {
		return nil, fmt.Errorf("%w: rule id and time are required", controlstate.ErrInvalid)
	}
	ruleKey, seqKey := Keys(ruleID)
	_, hasRule := read[ruleKey]
	_, hasSeq := read[seqKey]
	snap := read
	for attempt := range maxAttempts {
		if attempt > 0 || !hasRule || !hasSeq {
			var err error
			if snap, err = cs.Load(ctx, ruleKey, seqKey); err != nil {
				return nil, err
			}
		}
		rule, seq := snap.Get(ruleKey), snap.Get(seqKey)
		if !rule.Exists() || Deleted(rule) {
			return nil, ErrNotFound
		}
		if ifMatch != controlstate.Absent && rule.Version != ifMatch {
			return nil, fmt.Errorf("%w: rule %s is at v%d, the request read v%d", controlstate.ErrConflict, ruleID, rule.Version, ifMatch)
		}
		ruleFields := maps.Clone(rule.Fields)
		seqFields := maps.Clone(seq.Fields)
		if seqFields == nil {
			seqFields = map[string]string{}
		}
		if !mutate(ruleFields, seqFields) {
			return nil, nil
		}
		// An evaluation that is writing judged the former definition: its next
		// batch conflicts, and it reads the sources again.
		ClearRunning(seqFields)
		claim := seq.Write(seqFields)
		claim.Record = &controlstate.Record{Kind: "activity", Fields: activityFields(activity, map[string]string{
			"action": action, "at": at, FieldRuleVersion: fmt.Sprint(rule.Version + 1),
		})}
		receipt, err := cs.Commit(ctx, controlstate.UnitOfWork{Put: []controlstate.Write{rule.Write(ruleFields), claim}})
		if errors.Is(err, controlstate.ErrConflict) {
			continue // the rule or the sequence moved: the next load tells which
		}
		return receipt.Versions, err
	}
	return nil, ErrExhausted
}

// FieldRuleVersion is the version of the rule on a record of its sequence: the
// one a rule change made, or the one an evaluation judged.
const FieldRuleVersion = "ruleVersion"

// FieldNotable marks the records on a rule's sequence that its timeline
// keeps when routine successes are hidden: every rule change, and the
// captures the alert planner marks.
const FieldNotable = "notable"

// activityFields builds a rule change's record: always notable.
func activityFields(extra, own map[string]string) map[string]string {
	out := maps.Clone(extra)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, own)
	out[FieldNotable] = "true"
	return out
}

// BatchSize is the number of alerts CloseAlerts resolves per unit of work.
const BatchSize = 100

// Store is what CloseAlerts needs: commits and a list of the rule's alerts.
type Store interface {
	controlstate.ControlState
	controlstate.Lister
}

// CloseAlerts resolves the open, acknowledged and accepted alerts of a deleted
// rule, with the resolution rule_deleted, and gives back their status units, so
// the rule counts none. No run is left to end an acceptance; its terms stay in
// the alert's history.
// It returns the number of alerts it resolved. It can run again at any time:
// an alert already resolved is skipped, and an alert that moved meanwhile is
// re-read on the next attempt.
func CloseAlerts(ctx context.Context, s Store, ruleID, at string, maxAttempts int) (int, error) {
	closed := 0
	for range maxAttempts {
		conflict := false
		err := sweepUnresolved(ctx, s, ruleID, func(page []controlstate.Entry) error {
			live := slices.DeleteFunc(page, func(e controlstate.Entry) bool { return Unresolved(e.Balances) == 0 })
			if len(live) == 0 {
				return nil
			}
			slices.SortFunc(live, func(a, b controlstate.Entry) int { return cmp.Compare(a.Key.ID, b.Key.ID) })
			_, err := s.Commit(ctx, resolveBatch(at, live))
			switch {
			case err == nil:
				closed += len(live)
			case errors.Is(err, controlstate.ErrConflict):
				conflict = true // an alert moved, or another sweep took it: walk the list again
			default:
				return err
			}
			return nil
		})
		if err != nil {
			return closed, err
		}
		if !conflict {
			return closed, nil
		}
	}
	return closed, ErrExhausted
}

// sweepUnresolved walks the rule's alerts that are not resolved: the status
// filter runs on the ledger, so the resolved ones, which only accumulate, are
// never read.
func sweepUnresolved(ctx context.Context, s controlstate.Lister, ruleID string, fn func(page []controlstate.Entry) error) error {
	return Sweep(ctx, s, KindAlert, controlstate.Match{FieldRule: {ruleID}, FieldStatus: UnresolvedStatuses}, fn)
}

// Sweep walks a list one page of BatchSize entries at a time, so a sweep
// holds one page in memory whatever the number of matches. fn may commit:
// the ledger lists in address order and the cursor resumes after the last
// address read, so an entry fn moved is not read twice in one walk.
func Sweep(ctx context.Context, s controlstate.Lister, kind string, match controlstate.Match, fn func(page []controlstate.Entry) error) error {
	cursor := ""
	for {
		page, next, err := s.ListPage(ctx, kind, match, controlstate.Page{Cursor: cursor, Limit: BatchSize})
		if err != nil {
			return err
		}
		if err := fn(page); err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		cursor = next
	}
}

func resolveBatch(at string, batch []controlstate.Entry) controlstate.UnitOfWork {
	uow := controlstate.UnitOfWork{}
	for _, a := range batch {
		fields := maps.Clone(a.Fields)
		if fields == nil {
			fields = map[string]string{}
		}
		ClearSnooze(fields)
		fields[FieldStatus] = StatusResolved
		fields["resolution"] = ResolutionRuleDeleted
		fields["resolvedAt"] = at
		move := map[string]int64{}
		for _, asset := range []string{AssetOpen, AssetAck, AssetAccepted} {
			if n := a.Balances[asset]; n > 0 {
				move[asset] = -n
			}
		}
		w := a.Write(fields)
		w.Move = move
		// Like every alert transition, it carries its event ID, so the relay
		// publishes RESOLVED_ALERT for an alert a deletion closed.
		w.Record = &controlstate.Record{Kind: "activity", Fields: map[string]string{
			"action": "alert.resolved", "resolution": ResolutionRuleDeleted, "at": at,
			"event": uuid.Must(uuid.NewV7()).String(), "fromVersion": fmt.Sprint(a.Version),
			"fromStatus": a.Fields[FieldStatus], "toStatus": StatusResolved, FieldNotable: "true",
		}}
		uow.Put = append(uow.Put, w)
	}
	return uow
}
