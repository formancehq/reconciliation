// Package rulelife creates and deletes rules on the controlstate port.
//
// The ledger deletes nothing, so a deleted rule keeps its accounts, its
// captures and its timeline. Deleting is a rule change (RFC 0022, option B):
// one unit of work takes the next version of the rule and of its sequence and
// sets their state to deleted. The sequence step is what stops evaluations:
// one planned on the live rule expected the old sequence version and gets
// ErrConflict, and a re-plan finds the sequence deleted and stops.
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
	// ResolutionRuleDeleted is the resolution of the alerts a deletion closes.
	ResolutionRuleDeleted = "rule_deleted"
)

// Status units an alert can hold, as the evaluation planner moves them.
const (
	AssetOpen = "OPEN"
	AssetAck  = "ACK"
)

var (
	// ErrNotFound means the rule does not exist or is already deleted.
	ErrNotFound = errors.New("rulelife: rule not found")
	// ErrExhausted means the rule's sequence kept moving for every attempt.
	ErrExhausted = errors.New("rulelife: sequence kept changing")
)

// Keys returns the keys of a rule and of its sequence.
func Keys(ruleID string) (rule, seq controlstate.Key) {
	return controlstate.Key{Kind: KindRule, ID: ruleID}, controlstate.Key{Kind: KindSeq, ID: ruleID}
}

// Deleted reports whether a rule or a sequence entry is deleted.
func Deleted(e controlstate.Entry) bool { return e.Fields[FieldState] == StateDeleted }

// Create creates a rule and its sequence, both active. key is the
// idempotency key, derived from the request.
func Create(ctx context.Context, cs controlstate.ControlState, ruleID string, fields map[string]string, key string) (controlstate.Versions, error) {
	rule, seq := Keys(ruleID)
	f := maps.Clone(fields)
	if f == nil {
		f = map[string]string{}
	}
	f[FieldState] = StateActive
	return cs.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: key,
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule), controlstate.ExpectAbsent(seq)},
		Put: []controlstate.Write{
			{Key: rule, Fields: f},
			{Key: seq, Fields: map[string]string{FieldState: StateActive, "last": "rule.created"}},
		},
		Records: []controlstate.Record{{Kind: "activity", Subject: seq, Fields: map[string]string{"action": "rule.created"}}},
	})
}

// Delete deletes a rule. ifMatch is the rule version the caller read (the
// API's If-Match); Absent skips the check. at is the deletion time, RFC 3339.
//
// A rule that moved since ifMatch fails with ErrConflict: the caller answers
// 409. A sequence that moved alone, because an evaluation committed in
// between, is re-read and the deletion retried, up to maxAttempts.
func Delete(ctx context.Context, cs controlstate.ControlState, ruleID string, ifMatch controlstate.Version, at string, maxAttempts int) (controlstate.Versions, error) {
	if ruleID == "" || at == "" {
		return nil, fmt.Errorf("%w: rule id and time are required", controlstate.ErrInvalid)
	}
	ruleKey, seqKey := Keys(ruleID)
	for range maxAttempts {
		snap, err := cs.Load(ctx, ruleKey, seqKey)
		if err != nil {
			return nil, err
		}
		rule, seq := snap.Get(ruleKey), snap.Get(seqKey)
		if !rule.Exists() || Deleted(rule) {
			return nil, ErrNotFound
		}
		if ifMatch != controlstate.Absent && rule.Version != ifMatch {
			return nil, fmt.Errorf("%w: rule %s is at v%d, the request read v%d", controlstate.ErrConflict, ruleID, rule.Version, ifMatch)
		}

		ruleFields := maps.Clone(rule.Fields)
		ruleFields[FieldState] = StateDeleted
		ruleFields[FieldEnabled] = "false"
		ruleFields[FieldDeletedAt] = at
		seqFields := maps.Clone(seq.Fields)
		if seqFields == nil {
			seqFields = map[string]string{}
		}
		seqFields[FieldState] = StateDeleted
		seqFields["last"] = "rule.deleted"

		versions, err := cs.Commit(ctx, controlstate.UnitOfWork{
			IdempotencyKey: fmt.Sprintf("rule-delete:%s:v%d:s%d", ruleID, rule.Version, seq.Version),
			Expect:         []controlstate.Precondition{controlstate.Expect(rule), controlstate.Expect(seq)},
			Put:            []controlstate.Write{{Key: ruleKey, Fields: ruleFields}, {Key: seqKey, Fields: seqFields}},
			Records: []controlstate.Record{{Kind: "activity", Subject: seqKey, Fields: map[string]string{
				"action": "rule.deleted", "at": at, "ruleVersion": fmt.Sprint(rule.Version),
			}}},
		})
		if errors.Is(err, controlstate.ErrConflict) {
			continue // the rule or the sequence moved: the next load tells which
		}
		return versions, err
	}
	return nil, ErrExhausted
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
	closed := 0
	for range maxAttempts {
		alerts, err := s.List(ctx, KindAlert, map[string]string{FieldRule: ruleID})
		if err != nil {
			return closed, err
		}
		alerts = slices.DeleteFunc(alerts, func(e controlstate.Entry) bool { return e.Balances[AssetOpen] == 0 && e.Balances[AssetAck] == 0 })
		if len(alerts) == 0 {
			return closed, nil
		}
		slices.SortFunc(alerts, func(a, b controlstate.Entry) int { return cmp.Compare(a.Key.ID, b.Key.ID) })
		conflict := false
		for batch := range slices.Chunk(alerts, BatchSize) {
			_, err := s.Commit(ctx, resolveBatch(ruleID, at, batch))
			switch {
			case err == nil:
				closed += len(batch)
			case errors.Is(err, controlstate.ErrConflict):
				conflict = true // an alert moved: list again
			default:
				return closed, err
			}
		}
		if !conflict {
			return closed, nil
		}
	}
	return closed, ErrExhausted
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
		uow.Records = append(uow.Records, controlstate.Record{Kind: "activity", Subject: a.Key, Fields: map[string]string{
			"action": "alert.resolved", "resolution": ResolutionRuleDeleted, "at": at,
		}})
	}
	uow.IdempotencyKey = "rule-delete-alerts:" + ruleID + ":" + hex.EncodeToString(h.Sum(nil))
	return uow
}
