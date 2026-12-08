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
// The state field is projected, so a list leaves deleted rules out with one
// exact match (state=active) instead of loading them. Delete also sets
// enabled=false, so a scheduler that lists enabled rules never sees them.
//
// The rule's open and acknowledged alerts are resolved afterwards by
// CloseAlerts, in batches: their number has no bound, so they cannot ride on
// the deletion itself. Until it ends, the rule's gauge still counts them,
// which is how a sweep that stopped half-way is found again.
package rulelife

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"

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
	FieldRule      = "rule" // the alert's rule, projected
	FieldStatus    = "status"

	StateActive  = "active"
	StateDeleted = "deleted"

	StatusResolved = "resolved"
	// StatusOpen and StatusAck are the statuses of an active alert, the ones
	// CloseAlerts resolves.
	StatusOpen = "open"
	StatusAck  = "ack"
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

// Status units an alert can hold, as the evaluation planner moves them.
const (
	AssetOpen = "OPEN"
	AssetAck  = "ACK"
)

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

// Create creates a rule and its sequence, both active. A rule is on unless
// fields set enabled to "false"; the sequence carries the same flag. key is
// the idempotency key, derived from the request.
func Create(ctx context.Context, cs controlstate.ControlState, ruleID string, fields map[string]string, key string) (controlstate.Versions, error) {
	return CreateWith(ctx, cs, ruleID, fields, key, nil)
}

// CreateWith is Create with extra fields on the rule.created activity, such
// as the rule's revision and a snapshot of it.
func CreateWith(ctx context.Context, cs controlstate.ControlState, ruleID string, fields map[string]string, key string, activity map[string]string) (controlstate.Versions, error) {
	rule, seq := Keys(ruleID)
	f := maps.Clone(fields)
	if f == nil {
		f = map[string]string{}
	}
	f[FieldState] = StateActive
	if f[FieldEnabled] != "false" {
		f[FieldEnabled] = "true"
	}
	return cs.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: key,
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule), controlstate.ExpectAbsent(seq)},
		Put: []controlstate.Write{
			{Key: rule, Fields: f},
			{Key: seq, Fields: map[string]string{FieldState: StateActive, FieldEnabled: f[FieldEnabled], "last": "rule.created"}},
		},
		Records: []controlstate.Record{{Kind: "activity", Subject: seq, Fields: activityFields(activity, map[string]string{"action": "rule.created"})}},
	})
}

// Delete deletes a rule. read is the rule and its sequence as the caller just
// loaded them, the first attempt's state; nil loads them. ifMatch is the rule
// version the caller read (the API's If-Match); Absent skips the check. at is
// the deletion time, RFC 3339.
//
// A rule that moved since ifMatch fails with ErrConflict: the caller answers
// 409. A sequence that moved alone, because an evaluation committed in
// between, is re-read and the deletion retried, up to maxAttempts.
func Delete(ctx context.Context, cs controlstate.ControlState, read controlstate.Snapshot, ruleID string, ifMatch controlstate.Version, at string, maxAttempts int) (controlstate.Versions, error) {
	return changeWith(ctx, cs, read, ruleID, ifMatch, at, maxAttempts, "rule.deleted", nil, func(rule, seq map[string]string) bool {
		rule[FieldState] = StateDeleted
		rule[FieldEnabled] = "false"
		rule[FieldDeletedAt] = at
		seq[FieldState] = StateDeleted
		seq[FieldEnabled] = "false"
		return true
	})
}

// SetEnabled turns a rule on or off, with the same If-Match and retry rules
// as Delete. The sequence carries the flag too, so a scheduled tick or an
// evaluation planned while the rule was on conflicts, re-reads the sequence
// and stops. Alerts are left as they are: turning a rule off stops new
// evidence, it does not settle what was found. Setting the flag the rule
// already has writes nothing and returns no versions.
func SetEnabled(ctx context.Context, cs controlstate.ControlState, ruleID string, enabled bool, ifMatch controlstate.Version, at string, maxAttempts int) (controlstate.Versions, error) {
	flag, action := "false", "rule.disabled"
	if enabled {
		flag, action = "true", "rule.enabled"
	}
	return changeWith(ctx, cs, nil, ruleID, ifMatch, at, maxAttempts, action, nil, func(rule, seq map[string]string) bool {
		if rule[FieldEnabled] == flag && seq[FieldEnabled] == flag {
			return false
		}
		rule[FieldEnabled] = flag
		seq[FieldEnabled] = flag
		return true
	})
}

// Update replaces a rule's definition with fields, with the same If-Match and
// retry rules as Delete, and the same read. The state and deletedAt fields are this package's and
// stay as they are; enabled is taken from fields when set, so one write can
// edit a rule and turn it on or off. activity is added to the activity record,
// for example the new revision. A definition equal to the current one writes
// nothing and returns no versions.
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
		seqFields["last"] = action

		// The key hashes what this change writes: two different changes on
		// the same versions are two intents, which conflict on the version
		// reference instead of sharing a key.
		intent := sha256.New()
		_, _ = fmt.Fprint(intent, at) // a hash never fails to write
		for _, m := range []map[string]string{ruleFields, activity} {
			for _, k := range slices.Sorted(maps.Keys(m)) {
				_, _ = fmt.Fprintf(intent, ";%s=%s", k, m[k])
			}
		}
		versions, err := cs.Commit(ctx, controlstate.UnitOfWork{
			IdempotencyKey: fmt.Sprintf("%s:%s:v%d:s%d:%s", action, ruleID, rule.Version, seq.Version, hex.EncodeToString(intent.Sum(nil))[:16]),
			Expect:         []controlstate.Precondition{controlstate.Expect(rule), controlstate.Expect(seq)},
			Put:            []controlstate.Write{{Key: ruleKey, Fields: ruleFields}, {Key: seqKey, Fields: seqFields}},
			Records: []controlstate.Record{{Kind: "activity", Subject: seqKey, Fields: activityFields(activity, map[string]string{
				"action": action, "at": at, "ruleVersion": fmt.Sprint(rule.Version),
			})}},
		})
		if errors.Is(err, controlstate.ErrConflict) {
			continue // the rule or the sequence moved: the next load tells which
		}
		return versions, err
	}
	return nil, ErrExhausted
}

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

// CloseAlerts resolves the open and acknowledged alerts of a deleted rule,
// with the resolution rule_deleted, and gives back their status units, so the
// rule's gauge counts none. Accepted and resolved alerts stay as they are.
// It returns the number of alerts it resolved. It can run again at any time:
// an alert already resolved is skipped, and an alert that moved meanwhile is
// re-read on the next attempt.
func CloseAlerts(ctx context.Context, s Store, ruleID, at string, maxAttempts int) (int, error) {
	ruleKey, _ := Keys(ruleID)
	snap, err := s.Load(ctx, ruleKey)
	if err != nil {
		return 0, err
	}
	if !Deleted(snap.Get(ruleKey)) {
		return 0, fmt.Errorf("%w: rule %s is not deleted", controlstate.ErrInvalid, ruleID)
	}
	return CloseDeletedAlerts(ctx, s, ruleID, at, maxAttempts)
}

// CloseDeletedAlerts is CloseAlerts for a caller that knows the rule is
// deleted, because it just committed the deletion: it skips the read of the
// rule.
func CloseDeletedAlerts(ctx context.Context, s Store, ruleID, at string, maxAttempts int) (int, error) {
	closed := 0
	for range maxAttempts {
		conflict := false
		err := sweepActive(ctx, s, ruleID, func(page []controlstate.Entry) error {
			live := slices.DeleteFunc(page, func(e controlstate.Entry) bool { return e.Balances[AssetOpen] == 0 && e.Balances[AssetAck] == 0 })
			if len(live) == 0 {
				return nil
			}
			slices.SortFunc(live, func(a, b controlstate.Entry) int { return cmp.Compare(a.Key.ID, b.Key.ID) })
			_, err := s.Commit(ctx, resolveBatch(ruleID, at, live))
			switch {
			case err == nil:
				closed += len(live)
			case errors.Is(err, controlstate.ErrConflict), errors.Is(err, controlstate.ErrKeyReused):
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

// sweepActive walks the rule's open alerts, then its acknowledged ones: the
// status filter runs on the ledger, so the rule's resolved and accepted
// alerts, which only accumulate, are never read.
func sweepActive(ctx context.Context, s controlstate.Lister, ruleID string, fn func(page []controlstate.Entry) error) error {
	for _, status := range []string{StatusOpen, StatusAck} {
		if err := Sweep(ctx, s, KindAlert, map[string]string{FieldRule: ruleID, FieldStatus: status}, fn); err != nil {
			return err
		}
	}
	return nil
}

// Sweep walks a list one page of BatchSize entries at a time, so a sweep
// holds one page in memory whatever the number of matches. fn may commit:
// the ledger lists in address order and the cursor resumes after the last
// address read, so an entry fn moved is not read twice in one walk.
func Sweep(ctx context.Context, s controlstate.Lister, kind string, match map[string]string, fn func(page []controlstate.Entry) error) error {
	cursor := ""
	for {
		page, next, err := s.ListPage(ctx, kind, match, cursor, BatchSize)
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

func resolveBatch(ruleID, at string, batch []controlstate.Entry) controlstate.UnitOfWork {
	h := sha256.New()
	uow := controlstate.UnitOfWork{}
	for _, a := range batch {
		_, _ = fmt.Fprintf(h, "%s@%d;", a.Key, a.Version) // a hash never fails to write
		fields := maps.Clone(a.Fields)
		if fields == nil {
			fields = map[string]string{}
		}
		ClearSnooze(fields)
		fields[FieldStatus] = StatusResolved
		fields["resolution"] = ResolutionRuleDeleted
		fields["resolvedAt"] = at
		move := map[string]int64{}
		for _, asset := range []string{AssetOpen, AssetAck} {
			if n := a.Balances[asset]; n > 0 {
				move[asset] = -n
			}
		}
		uow.Expect = append(uow.Expect, controlstate.Expect(a))
		uow.Put = append(uow.Put, controlstate.Write{Key: a.Key, Fields: fields, Move: move})
		// Like every alert transition, it carries its event ID, so the relay
		// publishes RESOLVED_ALERT for an alert a deletion closed.
		uow.Records = append(uow.Records, controlstate.Record{Kind: "activity", Subject: a.Key, Fields: map[string]string{
			"action": "alert.resolved", "resolution": ResolutionRuleDeleted, "at": at,
			"event": uuid.Must(uuid.NewV7()).String(), "fromVersion": fmt.Sprint(a.Version),
			"fromStatus": a.Fields[FieldStatus], "toStatus": StatusResolved, FieldNotable: "true",
		}})
	}
	uow.IdempotencyKey = "rule-delete-alerts:" + ruleID + ":" + hex.EncodeToString(h.Sum(nil)) + ":" + at
	return uow
}
