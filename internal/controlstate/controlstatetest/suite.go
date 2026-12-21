// Package controlstatetest is the contract suite every controlstate adapter
// must pass: the in-memory reference adapter, the Ledger v3 adapter, and a
// future Ledger key-value adapter.
//
// The suite replays, at the port level, the races reproduced against a live
// ledger in the 2026-10-07 review:
//
//   - a repeat failure that overwrites an acknowledgement (StaleVersion and
//     GuardWithoutWrite);
//   - two evaluations that open the same alert twice (CreateIfAbsent and
//     ConcurrentCreates);
//   - overlapping evaluations of one rule (ConcurrentEvaluationsOfOneRule).
//
// The third reproduced defect, an accepted alert that reopens on the next
// failing run, is planner logic, not storage: the evaluation planner tests
// cover it.
package controlstatetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
)

// Store is the adapter under test.
//
// List must at least match the fields rulelife filters on: a rule's state and
// enabled, an alert's rule and status.
type Store = controlstate.Store

// Run runs the contract. newStore is called once per subtest. It may return
// a shared store: every subtest uses its own random keys.
func Run(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, s Store)
	}{
		{"LoadMissingKeyIsAbsent", testLoadMissingKeyIsAbsent},
		{"CreateIfAbsent", testCreateIfAbsent},
		{"ConcurrentCreates", testConcurrentCreates},
		{"StaleVersion", testStaleVersion},
		{"GuardWithoutWrite", testGuardWithoutWrite},
		{"FailedCommitWritesNothing", testFailedCommitWritesNothing},
		{"RecordsLandWithCommit", testRecordsLandWithCommit},
		{"ConcurrentEvaluationsOfOneRule", testConcurrentEvaluationsOfOneRule},
		{"RetryAfterConflictWithNewKey", testRetryAfterConflictWithNewKey},
		{"RejectedKeyStaysConsumed", testRejectedKeyStaysConsumed},
		{"ReplayReturnsFirstOutcome", testReplayReturnsFirstOutcome},
		{"KeyReusedWithDifferentContent", testKeyReusedWithDifferentContent},
		{"InvalidUnitOfWork", testInvalidUnitOfWork},
		{"LoadReturnsCopies", testLoadReturnsCopies},
		{"CommitReturnsNewVersions", testCommitReturnsNewVersions},
		{"StatusMoveGuardsTheStatus", testStatusMoveGuardsTheStatus},
		{"BumpKeepsTheVersion", testBumpKeepsTheVersion},
		{"RuleChangeInvalidatesEvaluation", testRuleChangeInvalidatesEvaluation},
		{"RuleChangeRetriesPastEvaluation", testRuleChangeRetriesPastEvaluation},
		{"TwoSchedulersCommitATickOnce", testTwoSchedulersCommitATickOnce},
		{"OlderTickStopsAfterANewerOne", testOlderTickStopsAfterANewerOne},
		{"DeletedRuleLeavesTheActiveList", testDeletedRuleLeavesTheActiveList},
		{"DeleteRequiresTheVersionRead", testDeleteRequiresTheVersionRead},
		{"DeleteStopsEvaluations", testDeleteStopsEvaluations},
		{"DeleteClosesTheRuleAlerts", testDeleteClosesTheRuleAlerts},
		{"DisabledRuleLeavesTheSchedulerList", testDisabledRuleLeavesTheSchedulerList},
		{"DisableStopsAScheduledTickInFlight", testDisableStopsAScheduledTickInFlight},
		{"TurningARuleOnOrOffRequiresTheVersionRead", testTurningARuleOnOrOffRequiresTheVersionRead},
		{"ListPageWalksEveryMatchOnce", testListPageWalksEveryMatchOnce},
		{"RecordsPageNewestFirst", testRecordsPageNewestFirst},
		{"RecordsFilterOnAField", testRecordsFilterOnAField},
		{"RecordsBetweenTimes", testRecordsBetweenTimes},
		{"RecordsBetweenSequences", testRecordsBetweenSequences},
		{"BumpHoldGuardsTheStatus", testBumpHoldGuardsTheStatus},
		{"ReceiptNamesTheRecords", testReceiptNamesTheRecords},
		{"FeedReadsRecordsInCommitOrder", testFeedReadsRecordsInCommitOrder},
		{"ClaimLandsWithTheWrite", testClaimLandsWithTheWrite},
		{"HeldClaimRefusesTheUnit", testHeldClaimRefusesTheUnit},
		{"RefusedUnitFreesItsClaim", testRefusedUnitFreesItsClaim},
		{"ClaimOnlyUnit", testClaimOnlyUnit},
		{"ConcurrentClaimsOneWinner", testConcurrentClaimsOneWinner},
		{"ClaimingRidesOnTheFirstCommit", testClaimingRidesOnTheFirstCommit},
		{"HeldClaimWinsOverAStaleVersion", testHeldClaimWinsOverAStaleVersion},
		{"ClaimFieldsAreBounded", testClaimFieldsAreBounded},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, newStore(t)) })
	}
}

func newKey(kind string) controlstate.Key {
	return controlstate.Key{Kind: kind, ID: uuid.NewString()}
}

func newIdemKey() string { return "contract-" + uuid.NewString() }

func load(t *testing.T, s Store, k controlstate.Key) controlstate.Entry {
	t.Helper()
	snap, err := s.Load(t.Context(), k)
	require.NoError(t, err)
	return snap.Get(k)
}

// commitErr drops the versions for scenarios that only check the outcome.
func commitErr(ctx context.Context, s Store, uow controlstate.UnitOfWork) error {
	_, err := s.Commit(ctx, uow)
	return err
}

// records reads every record about subject, oldest first.
func records(t *testing.T, s Store, subject controlstate.Key) []controlstate.Record {
	t.Helper()
	var out []controlstate.Record
	cursor := ""
	for {
		page, next, err := s.Records(t.Context(), subject, controlstate.RecordQuery{}, cursor, 0)
		require.NoError(t, err)
		for _, r := range page {
			out = append(out, r.Record)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	slices.Reverse(out)
	return out
}

// create commits a new entity and returns it at version 1.
func create(t *testing.T, s Store, k controlstate.Key, fields map[string]string) controlstate.Entry {
	t.Helper()
	got, err := s.Commit(t.Context(), controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
		Put:            []controlstate.Write{{Key: k, Fields: fields}},
	})
	require.NoError(t, err)
	require.Equal(t, controlstate.Versions{k: 1}, got)
	e := load(t, s, k)
	require.Equal(t, controlstate.Version(1), e.Version)
	return e
}

// replace commits new fields over the loaded entry.
func replace(e controlstate.Entry, fields map[string]string) controlstate.UnitOfWork {
	return controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(e)},
		Put:            []controlstate.Write{{Key: e.Key, Fields: fields}},
	}
}

func testLoadMissingKeyIsAbsent(t *testing.T, s Store) {
	k := newKey("alert")
	snap, err := s.Load(t.Context(), k)
	require.NoError(t, err)
	e := snap.Get(k)
	assert.False(t, e.Exists())
	assert.Equal(t, controlstate.Absent, e.Version)
	assert.Nil(t, e.Fields)

	empty, err := s.Load(t.Context())
	require.NoError(t, err)
	assert.Empty(t, empty)
}

// Race: two evaluations of one rule both see "no alert" and both open it.
func testCreateIfAbsent(t *testing.T, s Store) {
	k := newKey("alert")
	create(t, s, k, map[string]string{"status": "OPEN", "by": "first"})

	err := commitErr(t.Context(), s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
		Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"status": "OPEN", "by": "second"}}},
	})
	require.ErrorIs(t, err, controlstate.ErrConflict)

	e := load(t, s, k)
	assert.Equal(t, controlstate.Version(1), e.Version)
	assert.Equal(t, "first", e.Fields["by"])
}

func testConcurrentCreates(t *testing.T, s Store) {
	const writers = 8
	k := newKey("alert")
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			errs[i] = commitErr(context.WithoutCancel(t.Context()), s, controlstate.UnitOfWork{
				IdempotencyKey: newIdemKey(),
				Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
				Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"status": "OPEN"}}},
				Records:        []controlstate.Record{{Kind: "activity", Subject: k, Fields: map[string]string{"event": "opened"}}},
			})
		})
	}
	wg.Wait()

	assertOneWinner(t, errs)
	assert.Equal(t, controlstate.Version(1), load(t, s, k).Version)
	assert.Len(t, records(t, s, k), 1, "only the winning open leaves a record")
}

// Race: an evaluation reads OPEN, an operator acknowledges, then the
// evaluation writes its repeat failure over the acknowledgement.
func testStaleVersion(t *testing.T, s Store) {
	k := newKey("alert")
	readByEvaluation := create(t, s, k, map[string]string{"status": "OPEN", "occurrences": "1"})

	readByOperator := load(t, s, k)
	require.NoError(t, commitErr(t.Context(), s, replace(readByOperator, map[string]string{"status": "ACK", "occurrences": "1"})))

	err := commitErr(t.Context(), s, replace(readByEvaluation, map[string]string{"status": "OPEN", "occurrences": "2"}))
	require.ErrorIs(t, err, controlstate.ErrConflict)

	e := load(t, s, k)
	assert.Equal(t, controlstate.Version(2), e.Version)
	assert.Equal(t, "ACK", e.Fields["status"], "the acknowledgement survives")
}

// A precondition with no write on its key guards the state a unit of work
// depends on without changing it, like the Numscript kept guard.
func testGuardWithoutWrite(t *testing.T, s Store) {
	alert := newKey("alert")
	token := newKey("token")
	readAlert := create(t, s, alert, map[string]string{"status": "OPEN"})
	readToken := create(t, s, token, map[string]string{"run": "1"})

	require.NoError(t, commitErr(t.Context(), s, replace(readAlert, map[string]string{"status": "ACK"})))

	err := commitErr(t.Context(), s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(readAlert), controlstate.Expect(readToken)},
		Put:            []controlstate.Write{{Key: token, Fields: map[string]string{"run": "2"}}},
	})
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.Equal(t, controlstate.Version(1), load(t, s, token).Version, "the guarded write did not land")
}

func testFailedCommitWritesNothing(t *testing.T, s Store) {
	rule := newKey("rule")
	alert := newKey("alert")
	readRule := create(t, s, rule, map[string]string{"name": "before"})
	readAlert := create(t, s, alert, map[string]string{"status": "OPEN"})
	require.NoError(t, commitErr(t.Context(), s, replace(readAlert, map[string]string{"status": "ACK"})))

	err := commitErr(t.Context(), s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(readRule), controlstate.Expect(readAlert)},
		Put: []controlstate.Write{
			{Key: rule, Fields: map[string]string{"name": "after"}},
			{Key: alert, Fields: map[string]string{"status": "RESOLVED"}},
		},
		Records: []controlstate.Record{{Kind: "capture", Subject: rule, Fields: map[string]string{"verdict": "pass"}}},
	})
	require.ErrorIs(t, err, controlstate.ErrConflict)

	r := load(t, s, rule)
	assert.Equal(t, controlstate.Version(1), r.Version)
	assert.Equal(t, "before", r.Fields["name"])
	assert.Equal(t, "ACK", load(t, s, alert).Fields["status"])
	assert.Empty(t, records(t, s, rule), "no record from a failed commit")
}

func testRecordsLandWithCommit(t *testing.T, s Store) {
	rule := newKey("rule")
	e := create(t, s, rule, map[string]string{"name": "r"})

	for i, verdict := range []string{"fail", "pass"} {
		require.NoError(t, commitErr(t.Context(), s, controlstate.UnitOfWork{
			IdempotencyKey: newIdemKey(),
			Expect:         []controlstate.Precondition{controlstate.Expect(e)},
			Put:            []controlstate.Write{{Key: rule, Fields: map[string]string{"name": "r", "runs": strconv.Itoa(i + 1)}}},
			Records:        []controlstate.Record{{Kind: "capture", Subject: rule, Fields: map[string]string{"verdict": verdict}}},
		}))
		e = load(t, s, rule)
	}

	rs := records(t, s, rule)
	require.Len(t, rs, 2)
	assert.Equal(t, "capture", rs[0].Kind)
	assert.Equal(t, rule, rs[0].Subject)
	assert.Equal(t, "fail", rs[0].Fields["verdict"], "oldest first")
	assert.Equal(t, "pass", rs[1].Fields["verdict"])
	assert.Empty(t, records(t, s, newKey("rule")))
}

// Race: a scheduled run and a manual evaluate of the same rule overlap. Each
// evaluation moves the rule's token, so only one of them commits.
func testConcurrentEvaluationsOfOneRule(t *testing.T, s Store) {
	const evaluations = 8
	token := newKey("token")
	rule := newKey("rule")
	read := create(t, s, token, map[string]string{"run": "1"})

	errs := make([]error, evaluations)
	var wg sync.WaitGroup
	for i := range evaluations {
		wg.Go(func() {
			errs[i] = commitErr(context.WithoutCancel(t.Context()), s, controlstate.UnitOfWork{
				IdempotencyKey: newIdemKey(),
				Expect:         []controlstate.Precondition{controlstate.Expect(read)},
				Put:            []controlstate.Write{{Key: token, Fields: map[string]string{"run": "2"}}},
				Records:        []controlstate.Record{{Kind: "capture", Subject: rule, Fields: map[string]string{"evaluation": uuid.NewString()}}},
			})
		})
	}
	wg.Wait()

	assertOneWinner(t, errs)
	assert.Equal(t, controlstate.Version(2), load(t, s, token).Version)
	assert.Len(t, records(t, s, rule), 1, "one capture per token move")
}

func testRetryAfterConflictWithNewKey(t *testing.T, s Store) {
	k := newKey("rule")
	stale := create(t, s, k, map[string]string{"name": "v1"})
	require.NoError(t, commitErr(t.Context(), s, replace(load(t, s, k), map[string]string{"name": "v2"})))

	require.ErrorIs(t, commitErr(t.Context(), s, replace(stale, map[string]string{"name": "mine"})), controlstate.ErrConflict)

	require.NoError(t, commitErr(t.Context(), s, replace(load(t, s, k), map[string]string{"name": "mine"})))
	e := load(t, s, k)
	assert.Equal(t, controlstate.Version(3), e.Version)
	assert.Equal(t, "mine", e.Fields["name"])
}

// Ledger v3 consumes the idempotency key of a rejected batch. The contract
// makes that the rule for every adapter, so a retry always re-plans.
func testRejectedKeyStaysConsumed(t *testing.T, s Store) {
	k := newKey("rule")
	stale := create(t, s, k, map[string]string{"name": "v1"})
	require.NoError(t, commitErr(t.Context(), s, replace(load(t, s, k), map[string]string{"name": "v2"})))

	rejected := replace(stale, map[string]string{"name": "mine"})
	require.ErrorIs(t, commitErr(t.Context(), s, rejected), controlstate.ErrConflict)

	// Same key, same content: the first outcome again.
	require.ErrorIs(t, commitErr(t.Context(), s, rejected), controlstate.ErrConflict)

	// Same key, re-planned content: the key is spent.
	replanned := replace(load(t, s, k), map[string]string{"name": "mine"})
	replanned.IdempotencyKey = rejected.IdempotencyKey
	require.ErrorIs(t, commitErr(t.Context(), s, replanned), controlstate.ErrKeyReused)
	assert.Equal(t, "v2", load(t, s, k).Fields["name"])
}

// A lost response is resolved by replaying the same unit of work. The replay
// must not write again, even after a later commit moved the entity on.
func testReplayReturnsFirstOutcome(t *testing.T, s Store) {
	k := newKey("rule")
	e := create(t, s, k, map[string]string{"name": "v1"})

	first := replace(e, map[string]string{"name": "v2"})
	first.Records = []controlstate.Record{{Kind: "activity", Subject: k, Fields: map[string]string{"event": "updated"}}}
	require.NoError(t, commitErr(t.Context(), s, first))

	require.NoError(t, commitErr(t.Context(), s, replace(load(t, s, k), map[string]string{"name": "v3"})))

	require.NoError(t, commitErr(t.Context(), s, first), "replay inside the retention window")
	got := load(t, s, k)
	assert.Equal(t, controlstate.Version(3), got.Version)
	assert.Equal(t, "v3", got.Fields["name"], "the replay did not write again")
	assert.Len(t, records(t, s, k), 1, "the replay did not append again")
}

func testKeyReusedWithDifferentContent(t *testing.T, s Store) {
	k := newKey("rule")
	e := create(t, s, k, map[string]string{"name": "v1"})

	uow := replace(e, map[string]string{"name": "v2"})
	require.NoError(t, commitErr(t.Context(), s, uow))

	other := replace(load(t, s, k), map[string]string{"name": "v3"})
	other.IdempotencyKey = uow.IdempotencyKey
	require.ErrorIs(t, commitErr(t.Context(), s, other), controlstate.ErrKeyReused)

	got := load(t, s, k)
	assert.Equal(t, controlstate.Version(2), got.Version)
	assert.Equal(t, "v2", got.Fields["name"])
}

func testInvalidUnitOfWork(t *testing.T, s Store) {
	a, b := newKey("alert"), newKey("alert")
	put := func(k controlstate.Key) controlstate.Write {
		return controlstate.Write{Key: k, Fields: map[string]string{"status": "OPEN"}}
	}
	for name, uow := range map[string]controlstate.UnitOfWork{
		"empty idempotency key": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(a)},
			Put:    []controlstate.Write{put(a)},
		},
		"nothing to commit": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(a)},
		},
		"write without precondition": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(a)},
			Put:    []controlstate.Write{put(a), put(b)},
		},
		"absent precondition without a write": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(a), controlstate.ExpectAbsent(b)},
			Put:    []controlstate.Write{put(b)},
		},
		"two preconditions on one key": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(a), {Key: a, Version: 1}},
			Put:    []controlstate.Write{put(a)},
		},
		"two writes to one key": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(a)},
			Put:    []controlstate.Write{put(a), put(a)},
		},
		"incomplete key": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(controlstate.Key{Kind: "alert"})},
			Put:    []controlstate.Write{put(controlstate.Key{Kind: "alert"})},
		},
		"record without kind": {
			Records: []controlstate.Record{{Subject: a}},
		},
		"held bump on a key the unit writes": {
			Expect: []controlstate.Precondition{controlstate.ExpectAbsent(a)},
			Put:    []controlstate.Write{put(a)},
			Bumps:  []controlstate.Bump{{Key: a, Add: map[string]int64{"OCC": 1}, Hold: "OPEN"}},
		},
		"held bump that adds nothing": {
			Bumps: []controlstate.Bump{{Key: a, Hold: "OPEN"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			key := newIdemKey()
			if name != "empty idempotency key" {
				uow.IdempotencyKey = key
			}
			require.ErrorIs(t, commitErr(t.Context(), s, uow), controlstate.ErrInvalid)

			// Validation runs before acceptance, so the key is still free.
			require.NoError(t, commitErr(t.Context(), s, controlstate.UnitOfWork{
				IdempotencyKey: key,
				Records:        []controlstate.Record{{Kind: "activity", Subject: newKey("rule")}},
			}))
		})
	}
	assert.False(t, load(t, s, a).Exists())
	assert.False(t, load(t, s, b).Exists())
}

func testLoadReturnsCopies(t *testing.T, s Store) {
	k := newKey("rule")
	fields := map[string]string{"name": "v1"}
	create(t, s, k, fields)
	fields["name"] = "mutated after commit"

	e := load(t, s, k)
	e.Fields["name"] = "mutated after load"
	assert.Equal(t, "v1", load(t, s, k).Fields["name"])
}

func assertOneWinner(t *testing.T, errs []error) {
	t.Helper()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, controlstate.ErrConflict):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	assert.Equal(t, 1, won, "exactly one writer commits")
}

// Commit returns the version of every entity it wrote, for the ETag. A
// guarded key that is not written is not in the result. A replay returns the
// first result.
func testCommitReturnsNewVersions(t *testing.T, s Store) {
	rule := newKey("rule")
	token := newKey("token")

	created := controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule), controlstate.ExpectAbsent(token)},
		Put: []controlstate.Write{
			{Key: rule, Fields: map[string]string{"name": "v1"}},
			{Key: token, Fields: map[string]string{"run": "1"}},
		},
	}
	got, err := s.Commit(t.Context(), created)
	require.NoError(t, err)
	assert.Equal(t, controlstate.Versions{rule: 1, token: 1}, got)

	update := controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(load(t, s, rule)), controlstate.Expect(load(t, s, token))},
		Put:            []controlstate.Write{{Key: rule, Fields: map[string]string{"name": "v2"}}},
	}
	got, err = s.Commit(t.Context(), update)
	require.NoError(t, err)
	assert.Equal(t, controlstate.Versions{rule: 2}, got, "the guarded token is not written")
	assert.Equal(t, load(t, s, rule).Version, got[rule], "the result matches what Load returns")

	require.NoError(t, commitErr(t.Context(), s, replace(load(t, s, rule), map[string]string{"name": "v3"})))
	got, err = s.Commit(t.Context(), update)
	require.NoError(t, err)
	assert.Equal(t, controlstate.Versions{rule: 2}, got, "a replay returns the first result")

	got, err = s.Commit(t.Context(), replace(controlstate.Entry{Key: rule, Version: 1}, map[string]string{"name": "stale"}))
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.Nil(t, got)
}

// A status transition moves the alert's status unit. Giving back a unit the
// alert does not hold fails, even at the right version: the move proves the
// status it leaves.
func testStatusMoveGuardsTheStatus(t *testing.T, s Store) {
	k := newKey("alert")
	_, err := s.Commit(t.Context(), controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
		Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"OPEN": 1}}},
	})
	require.NoError(t, err)
	opened := load(t, s, k)
	assert.Equal(t, map[string]int64{"OPEN": 1}, opened.Balances)

	ack := controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(opened)},
		Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"status": "ack"}, Move: map[string]int64{"OPEN": -1, "ACK": 1}}},
	}
	require.NoError(t, commitErr(t.Context(), s, ack))
	acked := load(t, s, k)
	assert.Equal(t, controlstate.Version(2), acked.Version)
	assert.Equal(t, map[string]int64{"ACK": 1}, acked.Balances)

	err = commitErr(t.Context(), s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(acked)},
		Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"status": "ack"}, Move: map[string]int64{"OPEN": -1, "ACK": 1}}},
	})
	require.ErrorIs(t, err, controlstate.ErrConflict, "the alert is no longer open")
	got := load(t, s, k)
	assert.Equal(t, controlstate.Version(2), got.Version)
	assert.Equal(t, map[string]int64{"ACK": 1}, got.Balances)
}

// A repeat failure bumps the alert's occurrences without changing its
// version, so an acknowledgement planned on the version read still commits.
func testBumpKeepsTheVersion(t *testing.T, s Store) {
	k := newKey("alert")
	readByOperator := create(t, s, k, map[string]string{"status": "open"})

	for i := range 2 {
		require.NoError(t, commitErr(t.Context(), s, controlstate.UnitOfWork{
			IdempotencyKey: newIdemKey(),
			Bumps:          []controlstate.Bump{{Key: k, Add: map[string]int64{"OCC": 1}, Live: map[string]string{"lastSeenAt": strconv.Itoa(i)}}},
		}))
	}
	bumped := load(t, s, k)
	assert.Equal(t, controlstate.Version(1), bumped.Version)
	assert.Equal(t, map[string]int64{"OCC": 2}, bumped.Balances)
	assert.Equal(t, "1", bumped.Live["lastSeenAt"])

	require.NoError(t, commitErr(t.Context(), s, replace(readByOperator, map[string]string{"status": "ack"})))
	got := load(t, s, k)
	assert.Equal(t, controlstate.Version(2), got.Version)
	assert.Equal(t, map[string]int64{"OCC": 2}, got.Balances, "a write keeps the counters")
	assert.Equal(t, "1", got.Live["lastSeenAt"], "a write keeps the live fields")
}

// ruleChange is the unit of work of a rule update (RFC 0022, option B): it
// writes the rule and also takes the next version of the rule's sequence, the
// counter every evaluation claims, so the change has its place among the
// evaluations and an evaluation planned on the old rule cannot commit.
func ruleChange(rule, seq controlstate.Entry, fields map[string]string) controlstate.UnitOfWork {
	return controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(rule), controlstate.Expect(seq)},
		Put: []controlstate.Write{
			{Key: rule.Key, Fields: fields},
			{Key: seq.Key, Fields: map[string]string{"last": "rule.updated"}},
		},
		Records: []controlstate.Record{{Kind: "activity", Subject: seq.Key, Fields: map[string]string{"action": "rule.updated", "threshold": fields["threshold"]}}},
	}
}

func evaluation(seq controlstate.Entry, verdict string) controlstate.UnitOfWork {
	return controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(seq)},
		Put:            []controlstate.Write{{Key: seq.Key, Fields: map[string]string{"last": "capture"}}},
		Records:        []controlstate.Record{{Kind: "capture", Subject: seq.Key, Fields: map[string]string{"verdict": verdict}}},
	}
}

// Race: an evaluation reads the rule, the rule changes, then the evaluation
// commits a capture computed on the old rule. The rule change took the next
// version of the sequence, so the evaluation fails and re-plans.
func testRuleChangeInvalidatesEvaluation(t *testing.T, s Store) {
	id := uuid.NewString()
	rule, seq := controlstate.Key{Kind: "rule", ID: id}, controlstate.Key{Kind: "eval", ID: id}
	create(t, s, rule, map[string]string{"threshold": "1000"})
	create(t, s, seq, map[string]string{"last": "created"})

	planned := load(t, s, seq) // the evaluation reads the rule and the sequence
	require.NoError(t, commitErr(t.Context(), s, ruleChange(load(t, s, rule), load(t, s, seq), map[string]string{"threshold": "2000"})))

	require.ErrorIs(t, commitErr(t.Context(), s, evaluation(planned, "fail")), controlstate.ErrConflict, "a capture computed on the old rule cannot commit")

	// Re-planned on the new rule, it commits after the change.
	require.NoError(t, commitErr(t.Context(), s, evaluation(load(t, s, seq), "pass")))
	rs := records(t, s, seq)
	require.Len(t, rs, 2)
	assert.Equal(t, "rule.updated", rs[0].Fields["action"], "the change has its place in the rule's sequence")
	assert.Equal(t, "pass", rs[1].Fields["verdict"])
	assert.Equal(t, controlstate.Version(3), load(t, s, seq).Version)
}

// Race: an evaluation commits between the rule change's read and its commit.
// The change conflicts on the sequence only; the rule itself did not move,
// so the API re-reads the sequence and retries instead of answering 409.
func testRuleChangeRetriesPastEvaluation(t *testing.T, s Store) {
	id := uuid.NewString()
	rule, seq := controlstate.Key{Kind: "rule", ID: id}, controlstate.Key{Kind: "eval", ID: id}
	readRule := create(t, s, rule, map[string]string{"threshold": "1000"})
	staleSeq := create(t, s, seq, map[string]string{"last": "created"})

	require.NoError(t, commitErr(t.Context(), s, evaluation(staleSeq, "fail")))
	require.ErrorIs(t, commitErr(t.Context(), s, ruleChange(readRule, staleSeq, map[string]string{"threshold": "2000"})), controlstate.ErrConflict)

	// The If-Match on the rule still holds: same rule version, fresh sequence.
	require.Equal(t, readRule.Version, load(t, s, rule).Version)
	require.NoError(t, commitErr(t.Context(), s, ruleChange(readRule, load(t, s, seq), map[string]string{"threshold": "2000"})))
	assert.Equal(t, "2000", load(t, s, rule).Fields["threshold"])
	assert.Equal(t, controlstate.Version(2), load(t, s, rule).Version)
	assert.Equal(t, controlstate.Version(3), load(t, s, seq).Version)
}

// tickPlan builds a scheduled capture of tk, and counts how many times the
// sources were read (one plan = one read of the sources).
func tickPlan(tk string, reads *int, mu *sync.Mutex) tick.Plan {
	return func(_ context.Context, seq controlstate.Entry) (controlstate.UnitOfWork, error) {
		mu.Lock()
		*reads++
		mu.Unlock()
		return controlstate.UnitOfWork{
			Expect:  []controlstate.Precondition{controlstate.Expect(seq)},
			Put:     []controlstate.Write{{Key: seq.Key, Fields: map[string]string{"last": "capture", tick.Field: tk}}},
			Records: []controlstate.Record{{Kind: "capture", Subject: seq.Key, Fields: map[string]string{"tick": tk}}},
		}, nil
	}
}

// Race (RFC 0022, Unresolved Question 8): two scheduler replicas run the same
// tick, for example during a lease handover. Both read the sources, but only
// one capture claims the next version of the rule's sequence; the other gets
// a conflict, re-reads the sequence, finds its tick and stops. One capture,
// one version step, and no error on either side.
func testTwoSchedulersCommitATickOnce(t *testing.T, s Store) {
	seq := controlstate.Key{Kind: "eval", ID: uuid.NewString()}
	create(t, s, seq, map[string]string{"last": "created"})
	const tk = "2026-11-27T15:15:00Z"

	var (
		mu    sync.Mutex
		reads int
		// Both replicas load before either commits, so both plan on v1.
		loaded sync.WaitGroup
		wg     sync.WaitGroup
	)
	loaded.Add(2)
	outcomes := make([]tick.Outcome, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			base := tickPlan(tk, &reads, &mu)
			first := true
			plan := func(ctx context.Context, e controlstate.Entry) (controlstate.UnitOfWork, error) {
				if first {
					first = false
					loaded.Done()
					loaded.Wait()
				}
				return base(ctx, e)
			}
			outcomes[i], errs[i] = tick.Commit(t.Context(), s, seq, tk, "replica-"+strconv.Itoa(i), plan, 3)
		}()
	}
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.ElementsMatch(t, []tick.Outcome{tick.Committed, tick.AlreadyDone}, outcomes, "one replica commits, the other stops")
	assert.Equal(t, 2, reads, "the loser read the sources once and did not plan again")

	e := load(t, s, seq)
	assert.Equal(t, controlstate.Version(2), e.Version, "one step of the sequence for the tick")
	assert.Equal(t, tk, e.Fields[tick.Field])
	captures := 0
	for _, r := range records(t, s, seq) {
		if r.Kind == "capture" {
			captures++
			assert.Equal(t, tk, r.Fields["tick"])
		}
	}
	assert.Equal(t, 1, captures, "one capture for the tick")
}

// A replica that wakes up late, after a newer tick was captured, does not
// capture the older one: the sequence already moved past it.
func testOlderTickStopsAfterANewerOne(t *testing.T, s Store) {
	seq := controlstate.Key{Kind: "eval", ID: uuid.NewString()}
	create(t, s, seq, map[string]string{"last": "created"})
	var (
		mu    sync.Mutex
		reads int
	)
	got, err := tick.Commit(t.Context(), s, seq, "2026-11-27T15:30:00Z", "replica-a", tickPlan("2026-11-27T15:30:00Z", &reads, &mu), 3)
	require.NoError(t, err)
	require.Equal(t, tick.Committed, got)

	got, err = tick.Commit(t.Context(), s, seq, "2026-11-27T15:15:00Z", "replica-b", tickPlan("2026-11-27T15:15:00Z", &reads, &mu), 3)
	require.NoError(t, err)
	assert.Equal(t, tick.AlreadyDone, got)
	assert.Equal(t, 1, reads, "the late replica did not read the sources")
	assert.Equal(t, controlstate.Version(2), load(t, s, seq).Version)
}

const deletedAt = "2026-11-30T10:00:00Z"

// newRule creates an active rule and its sequence through rulelife.
func newRule(t *testing.T, s Store) string {
	t.Helper()
	id := uuid.NewString()
	_, err := rulelife.Create(t.Context(), s, id, map[string]string{"template": "balance_bounds", "enabled": "true"}, newIdemKey(), nil)
	require.NoError(t, err)
	return id
}

func ids(es []controlstate.Entry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Key.ID)
	}
	return out
}

// The ledger keeps a deleted rule's account and history. The API leaves it
// out of a list with one exact match on the projected state, and the
// scheduler, which lists enabled rules, no longer sees it.
func testDeletedRuleLeavesTheActiveList(t *testing.T, s Store) {
	kept, gone := newRule(t, s), newRule(t, s)
	_, err := rulelife.Delete(t.Context(), s, nil, gone, controlstate.Absent, deletedAt, 3)
	require.NoError(t, err)

	active, err := s.List(t.Context(), rulelife.KindRule, map[string]string{rulelife.FieldState: rulelife.StateActive})
	require.NoError(t, err)
	assert.Contains(t, ids(active), kept)
	assert.NotContains(t, ids(active), gone, "a deleted rule leaves the default list")

	enabled, err := s.List(t.Context(), rulelife.KindRule, map[string]string{rulelife.FieldEnabled: "true"})
	require.NoError(t, err)
	assert.NotContains(t, ids(enabled), gone, "the scheduler no longer sees it")

	deleted, err := s.List(t.Context(), rulelife.KindRule, map[string]string{rulelife.FieldState: rulelife.StateDeleted})
	require.NoError(t, err)
	assert.Contains(t, ids(deleted), gone, "a deleted rule can still be listed on purpose")
	assert.NotContains(t, ids(deleted), kept)

	rule, _ := rulelife.Keys(gone)
	e := load(t, s, rule)
	assert.Equal(t, controlstate.Version(2), e.Version, "the rule account stays, one version later")
	assert.Equal(t, "balance_bounds", e.Fields["template"], "with its definition")
	assert.Equal(t, deletedAt, e.Fields[rulelife.FieldDeletedAt])
}

// A delete carries the rule version the caller read (If-Match), like any rule
// change. A second delete finds nothing to delete.
func testDeleteRequiresTheVersionRead(t *testing.T, s Store) {
	id := newRule(t, s)
	rule, _ := rulelife.Keys(id)
	read := load(t, s, rule)
	require.NoError(t, commitErr(t.Context(), s, replace(read, map[string]string{"template": "balance_bounds", "enabled": "false", rulelife.FieldState: rulelife.StateActive})))

	_, err := rulelife.Delete(t.Context(), s, nil, id, read.Version, deletedAt, 3)
	require.ErrorIs(t, err, controlstate.ErrConflict, "the rule changed since it was read")
	assert.False(t, rulelife.Deleted(load(t, s, rule)))

	_, err = rulelife.Delete(t.Context(), s, nil, id, load(t, s, rule).Version, deletedAt, 3)
	require.NoError(t, err)
	_, err = rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, deletedAt, 3)
	require.ErrorIs(t, err, rulelife.ErrNotFound)
	_, err = rulelife.Delete(t.Context(), s, nil, uuid.NewString(), controlstate.Absent, deletedAt, 3)
	require.ErrorIs(t, err, rulelife.ErrNotFound)
}

// Race: an evaluation reads the rule, the rule is deleted, then the
// evaluation commits. The deletion took the next version of the sequence, so
// the capture fails; the scheduler's next tick finds the rule deleted and
// writes nothing.
func testDeleteStopsEvaluations(t *testing.T, s Store) {
	id := newRule(t, s)
	_, seq := rulelife.Keys(id)
	planned := load(t, s, seq)

	_, err := rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, deletedAt, 3)
	require.NoError(t, err)
	require.ErrorIs(t, commitErr(t.Context(), s, evaluation(planned, "fail")), controlstate.ErrConflict, "a capture planned on the live rule cannot commit")

	var (
		mu    sync.Mutex
		reads int
	)
	got, err := tick.Commit(t.Context(), s, seq, "2026-11-30T10:15:00Z", "replica-a", tickPlan("2026-11-30T10:15:00Z", &reads, &mu), 3)
	require.NoError(t, err)
	assert.Equal(t, tick.RuleDeleted, got)
	assert.Zero(t, reads, "a deleted rule's sources are not read")

	var actions []string
	for _, r := range records(t, s, seq) {
		actions = append(actions, r.Kind+":"+r.Fields["action"])
	}
	assert.Equal(t, []string{"activity:rule.created", "activity:rule.deleted"}, actions, "the deletion has its place in the rule's sequence")
}

func openAlert(t *testing.T, s Store, ruleID string, status string, move map[string]int64) controlstate.Key {
	t.Helper()
	k := controlstate.Key{Kind: rulelife.KindAlert, ID: ruleID + ":" + uuid.NewString()}
	_, err := s.Commit(t.Context(), controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
		Put:            []controlstate.Write{{Key: k, Fields: map[string]string{rulelife.FieldStatus: status, rulelife.FieldRule: ruleID}, Move: move}},
	})
	require.NoError(t, err)
	return k
}

// A deleted rule's open and acknowledged alerts are resolved with the
// resolution rule_deleted: they leave the default alert list and the rule's
// counts, and stay in its history. Accepted alerts and other rules' alerts
// are left alone. The sweep can run again.
func testDeleteClosesTheRuleAlerts(t *testing.T, s Store) {
	id, other := newRule(t, s), newRule(t, s)
	open := openAlert(t, s, id, "open", map[string]int64{"OPEN": 1})
	acked := openAlert(t, s, id, "ack", map[string]int64{"ACK": 1})
	accepted := openAlert(t, s, id, "accepted", map[string]int64{"ACCEPTED": 1})
	otherOpen := openAlert(t, s, other, "open", map[string]int64{"OPEN": 1})
	require.NoError(t, commitErr(t.Context(), s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Bumps:          []controlstate.Bump{{Key: open, Add: map[string]int64{"OCC": 3}}},
	}))

	_, err := rulelife.CloseAlerts(t.Context(), s, id, deletedAt, 3)
	require.ErrorIs(t, err, controlstate.ErrInvalid, "a live rule's alerts are not swept")

	_, err = rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, deletedAt, 3)
	require.NoError(t, err)
	n, err := rulelife.CloseAlerts(t.Context(), s, id, deletedAt, 3)
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	stillOpen, err := s.List(t.Context(), rulelife.KindAlert, map[string]string{rulelife.FieldRule: id, rulelife.FieldStatus: "open"})
	require.NoError(t, err)
	assert.Empty(t, stillOpen, "the deleted rule's alerts leave the open list")

	for _, k := range []controlstate.Key{open, acked} {
		e := load(t, s, k)
		assert.Equal(t, rulelife.StatusResolved, e.Fields[rulelife.FieldStatus])
		assert.Equal(t, rulelife.ResolutionRuleDeleted, e.Fields["resolution"])
		assert.Zero(t, e.Balances["OPEN"]+e.Balances["ACK"], "the status unit went back to the gauge")
		assert.Len(t, records(t, s, k), 1, "the resolution is in the alert's history")
	}
	assert.Equal(t, map[string]int64{"OCC": 3}, load(t, s, open).Balances, "occurrences stay")
	assert.Equal(t, "accepted", load(t, s, accepted).Fields[rulelife.FieldStatus])
	assert.Equal(t, "open", load(t, s, otherOpen).Fields[rulelife.FieldStatus], "another rule's alert is untouched")

	n, err = rulelife.CloseAlerts(t.Context(), s, id, deletedAt, 3)
	require.NoError(t, err)
	assert.Zero(t, n, "a second sweep finds nothing")
}

// A rule turned off, as PATCH /rules/{id} does, stays in the default list,
// where the console shows it as off, but leaves the scheduler's list. Its alerts are left as they are.
// Turning it on again brings it back, and both changes are in its sequence.
func testDisabledRuleLeavesTheSchedulerList(t *testing.T, s Store) {
	id := newRule(t, s)
	alert := openAlert(t, s, id, "open", map[string]int64{"OPEN": 1})
	_, err := SetEnabled(t.Context(), s, id, false, controlstate.Absent, deletedAt)
	require.NoError(t, err)

	active, err := s.List(t.Context(), rulelife.KindRule, map[string]string{rulelife.FieldState: rulelife.StateActive})
	require.NoError(t, err)
	assert.Contains(t, ids(active), id, "a rule turned off is still listed")
	enabled, err := s.List(t.Context(), rulelife.KindRule, map[string]string{rulelife.FieldEnabled: "true"})
	require.NoError(t, err)
	assert.NotContains(t, ids(enabled), id, "the scheduler no longer sees it")
	off, err := s.List(t.Context(), rulelife.KindRule, map[string]string{rulelife.FieldState: rulelife.StateActive, rulelife.FieldEnabled: "false"})
	require.NoError(t, err)
	assert.Contains(t, ids(off), id)

	_, seq := rulelife.Keys(id)
	require.ErrorIs(t, rulelife.Evaluable(load(t, s, seq)), rulelife.ErrDisabled, "Run now is refused too")
	assert.Equal(t, "open", load(t, s, alert).Fields[rulelife.FieldStatus], "turning a rule off settles no alert")

	_, err = SetEnabled(t.Context(), s, id, true, controlstate.Absent, deletedAt)
	require.NoError(t, err)
	require.NoError(t, rulelife.Evaluable(load(t, s, seq)))
	enabled, err = s.List(t.Context(), rulelife.KindRule, map[string]string{rulelife.FieldEnabled: "true"})
	require.NoError(t, err)
	assert.Contains(t, ids(enabled), id)

	var actions []string
	for _, r := range records(t, s, seq) {
		actions = append(actions, r.Fields["action"])
	}
	assert.Equal(t, []string{"rule.created", "rule.updated", "rule.updated"}, actions)
}

// Race: the scheduler lists the rule while it is on, reads its sources, and
// the rule is turned off before the capture commits. The capture conflicts on
// the sequence; the scheduler re-reads it, finds the rule off and stops,
// without a second read and without a capture.
func testDisableStopsAScheduledTickInFlight(t *testing.T, s Store) {
	id := newRule(t, s)
	_, seq := rulelife.Keys(id)
	const tk = "2026-11-30T10:15:00Z"
	var (
		mu    sync.Mutex
		reads int
	)
	base := tickPlan(tk, &reads, &mu)
	plan := func(ctx context.Context, e controlstate.Entry) (controlstate.UnitOfWork, error) {
		uow, err := base(ctx, e)
		if reads == 1 { // the rule is turned off while the sources are read
			_, offErr := SetEnabled(ctx, s, id, false, controlstate.Absent, deletedAt)
			require.NoError(t, offErr)
		}
		return uow, err
	}
	got, err := tick.Commit(t.Context(), s, seq, tk, "replica-a", plan, 3)
	require.NoError(t, err)
	assert.Equal(t, tick.RuleDisabled, got)
	assert.Equal(t, 1, reads, "the scheduler stops after the conflict, without reading again")
	for _, r := range records(t, s, seq) {
		assert.NotEqual(t, "capture", r.Kind, "no capture for a rule turned off")
	}

	got, err = tick.Commit(t.Context(), s, seq, "2026-11-30T10:20:00Z", "replica-a", base, 3)
	require.NoError(t, err)
	assert.Equal(t, tick.RuleDisabled, got, "later ticks stop before reading")
	assert.Equal(t, 1, reads)
}

// Turning a rule on or off carries the version read, like any rule change.
// Asking for the state it already has writes nothing. A deleted rule cannot
// be turned on again.
func testTurningARuleOnOrOffRequiresTheVersionRead(t *testing.T, s Store) {
	id := newRule(t, s)
	rule, _ := rulelife.Keys(id)
	read := load(t, s, rule)

	got, err := SetEnabled(t.Context(), s, id, true, read.Version, deletedAt)
	require.NoError(t, err)
	assert.Empty(t, got, "already on: nothing written")
	assert.Equal(t, read.Version, load(t, s, rule).Version)

	_, err = SetEnabled(t.Context(), s, id, false, read.Version, deletedAt)
	require.NoError(t, err)
	_, err = SetEnabled(t.Context(), s, id, true, read.Version, deletedAt)
	require.ErrorIs(t, err, controlstate.ErrConflict, "the rule changed since it was read")
	assert.True(t, rulelife.Disabled(load(t, s, rule)))

	_, err = rulelife.Delete(t.Context(), s, nil, id, controlstate.Absent, deletedAt, 3)
	require.NoError(t, err)
	_, err = SetEnabled(t.Context(), s, id, true, controlstate.Absent, deletedAt)
	require.ErrorIs(t, err, rulelife.ErrNotFound, "a deleted rule cannot be turned on")
}

// testListPageWalksEveryMatchOnce: a list read page by page returns every
// match exactly once, and only matches.
func testListPageWalksEveryMatchOnce(t *testing.T, s Store) {
	ctx := t.Context()
	want := map[string]bool{}
	for range 5 {
		id := uuid.NewString()
		_, err := rulelife.Create(ctx, s, id, nil, newIdemKey(), nil)
		require.NoError(t, err)
		want[id] = true
	}
	off := uuid.NewString()
	_, err := rulelife.Create(ctx, s, off, map[string]string{rulelife.FieldEnabled: "false"}, newIdemKey(), nil)
	require.NoError(t, err)

	got := map[string]bool{}
	cursor, pages := "", 0
	for {
		// The store may be shared with other scenarios: their rules show up too.
		page, next, err := s.ListPage(ctx, rulelife.KindRule, map[string]string{rulelife.FieldEnabled: "true"}, cursor, 2)
		require.NoError(t, err)
		require.LessOrEqual(t, len(page), 2)
		pages++
		for _, e := range page {
			require.False(t, got[e.Key.ID], "listed twice: %s", e.Key.ID)
			got[e.Key.ID] = true
		}
		if next == "" {
			break
		}
		cursor = next
	}
	for id := range want {
		assert.True(t, got[id], "rule %s missing from the pages", id)
	}
	assert.False(t, got[off], "a rule that does not match is listed")
	assert.GreaterOrEqual(t, pages, 3)
}

// testRecordsPageNewestFirst: records come back newest first, one kind at a
// time when asked, and a cursor resumes after the last record read.
func testRecordsPageNewestFirst(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	e := create(t, s, rule, map[string]string{"n": "0"})
	for i := 1; i <= 3; i++ {
		u := replace(e, map[string]string{"n": strconv.Itoa(i)})
		u.Records = []controlstate.Record{
			{Kind: "capture", Subject: rule, Fields: map[string]string{"n": strconv.Itoa(i)}},
			{Kind: "activity", Subject: rule, Fields: map[string]string{"n": strconv.Itoa(i)}},
		}
		require.NoError(t, commitErr(ctx, s, u))
		e = load(t, s, rule)
	}
	page, next, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture"}, "", 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.Equal(t, "3", page[0].Fields["n"])
	assert.Equal(t, "2", page[1].Fields["n"])
	assert.Greater(t, page[0].Seq, page[1].Seq)
	require.NotEmpty(t, next)
	page, next, err = s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture"}, next, 2)
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, "1", page[0].Fields["n"])
	assert.Empty(t, next)
	all, _, err := s.Records(ctx, rule, controlstate.RecordQuery{}, "", 10)
	require.NoError(t, err)
	assert.Len(t, all, 6)
}

// testRecordsFilterOnAField: a filter on a record field keeps the matching
// records only and pages like an unfiltered read. A field of every kind
// filters without a kind. The suite's layouts project a capture's "period"
// and every record's "notable".
func testRecordsFilterOnAField(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	e := create(t, s, rule, map[string]string{"n": "0"})
	for i := 1; i <= 5; i++ {
		u := replace(e, map[string]string{"n": strconv.Itoa(i)})
		u.Records = []controlstate.Record{{Kind: "capture", Subject: rule, Fields: map[string]string{"n": strconv.Itoa(i), "period": "p" + strconv.Itoa(i%2)}}}
		if i == 2 {
			u.Records[0].Fields["notable"] = "true"
			u.Records = append(u.Records, controlstate.Record{Kind: "activity", Subject: rule, Fields: map[string]string{"n": "2a", "notable": "true"}})
		}
		require.NoError(t, commitErr(ctx, s, u))
		e = load(t, s, rule)
	}
	odd := map[string]string{"period": "p1"}
	page, next, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", Match: odd}, "", 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.Equal(t, []string{"5", "3"}, []string{page[0].Fields["n"], page[1].Fields["n"]})
	require.NotEmpty(t, next)
	page, next, err = s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", Match: odd}, next, 2)
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, "1", page[0].Fields["n"])
	assert.Empty(t, next)
	none, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", Match: map[string]string{"period": "p9"}}, "", 10)
	require.NoError(t, err)
	assert.Empty(t, none)
	notable, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Match: map[string]string{"notable": "true"}}, "", 10)
	require.NoError(t, err)
	require.Len(t, notable, 2, "both kinds carry it")
	got := []string{notable[0].Kind + ":" + notable[0].Fields["n"], notable[1].Kind + ":" + notable[1].Fields["n"]}
	assert.ElementsMatch(t, []string{"capture:2", "activity:2a"}, got)
}

// testRecordsBetweenTimes: every record reads back with its commit time, and
// From and To keep the records committed in [From, To).
func testRecordsBetweenTimes(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	e := create(t, s, rule, map[string]string{"n": "0"})
	for i := 1; i <= 3; i++ {
		u := replace(e, map[string]string{"n": strconv.Itoa(i)})
		u.Records = []controlstate.Record{{Kind: "capture", Subject: rule, Fields: map[string]string{"n": strconv.Itoa(i)}}}
		require.NoError(t, commitErr(ctx, s, u))
		e = load(t, s, rule)
	}
	all, _, err := s.Records(ctx, rule, controlstate.RecordQuery{}, "", 10)
	require.NoError(t, err)
	require.Len(t, all, 3)
	for i, r := range all {
		require.False(t, r.At.IsZero(), "record %d has no commit time", i)
	}
	require.True(t, all[0].At.After(all[1].At) && all[1].At.After(all[2].At), "commit times follow the sequence: %v", []time.Time{all[0].At, all[1].At, all[2].At})
	ns := func(rs []controlstate.Recorded) []string {
		out := make([]string, 0, len(rs))
		for _, r := range rs {
			out = append(out, r.Fields["n"])
		}
		return out
	}
	between, _, err := s.Records(ctx, rule, controlstate.RecordQuery{From: all[1].At, To: all[0].At}, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ns(between), "From is inclusive, To exclusive")
	since, _, err := s.Records(ctx, rule, controlstate.RecordQuery{From: all[1].At}, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"3", "2"}, ns(since))
	before, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", To: all[1].At}, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"1"}, ns(before))
	page, next, err := s.Records(ctx, rule, controlstate.RecordQuery{From: all[2].At}, "", 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"3", "2"}, ns(page))
	page, next, err = s.Records(ctx, rule, controlstate.RecordQuery{From: all[2].At}, next, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"1"}, ns(page))
	assert.Empty(t, next)
}

// testRecordsBetweenSequences: After and Before keep the records whose Seq
// is strictly between them, OldestFirst reverses the order, and a page walk
// keeps both.
func testRecordsBetweenSequences(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	e := create(t, s, rule, map[string]string{"n": "0"})
	for i := 1; i <= 5; i++ {
		u := replace(e, map[string]string{"n": strconv.Itoa(i)})
		u.Records = []controlstate.Record{{Kind: "capture", Subject: rule, Fields: map[string]string{"n": strconv.Itoa(i)}}}
		require.NoError(t, commitErr(ctx, s, u))
		e = load(t, s, rule)
	}
	all, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture"}, "", 10)
	require.NoError(t, err)
	require.Len(t, all, 5)
	seq := func(n int) uint64 { return all[5-n].Seq } // all is newest first: n=5 at index 0
	ns := func(rs []controlstate.Recorded) []string {
		out := make([]string, 0, len(rs))
		for _, r := range rs {
			out = append(out, r.Fields["n"])
		}
		return out
	}

	between, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", After: seq(1), Before: seq(5)}, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"4", "3", "2"}, ns(between), "After and Before are exclusive")

	since, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", After: seq(2), OldestFirst: true}, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"3", "4", "5"}, ns(since), "oldest first after a Seq")

	upTo, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", Before: seq(3)}, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"2", "1"}, ns(upTo))

	q := controlstate.RecordQuery{Kind: "capture", After: seq(1), OldestFirst: true}
	page, next, err := s.Records(ctx, rule, q, "", 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"2", "3"}, ns(page))
	require.NotEmpty(t, next)
	page, next, err = s.Records(ctx, rule, q, next, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"4", "5"}, ns(page))
	if next != "" {
		page, next, err = s.Records(ctx, rule, q, next, 2)
		require.NoError(t, err)
		assert.Empty(t, page)
	}
	assert.Empty(t, next)

	none, _, err := s.Records(ctx, rule, controlstate.RecordQuery{Kind: "capture", After: seq(5)}, "", 10)
	require.NoError(t, err)
	assert.Empty(t, none)
}

// testBumpHoldGuardsTheStatus: an occurrence that holds the alert's status
// unit lands while the alert keeps it, also across a write that keeps it, and
// fails with ErrConflict once a resolution gave it back. The failed unit of
// work writes nothing, not even its record.
func testBumpHoldGuardsTheStatus(t *testing.T, s Store) {
	ctx := t.Context()
	k := newKey("alert")
	require.NoError(t, commitErr(ctx, s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
		Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"OPEN": 1}}},
	}))
	occurrence := func() controlstate.UnitOfWork {
		return controlstate.UnitOfWork{
			IdempotencyKey: newIdemKey(),
			Bumps:          []controlstate.Bump{{Key: k, Add: map[string]int64{"OCC": 1}, Hold: "OPEN"}},
			Records:        []controlstate.Record{{Kind: "capture", Subject: k, Fields: map[string]string{"verdict": "fail"}}},
		}
	}
	require.NoError(t, commitErr(ctx, s, occurrence()))
	opened := load(t, s, k)
	require.NoError(t, commitErr(ctx, s, replace(opened, map[string]string{"status": "open", "snoozed": "true"})))
	require.NoError(t, commitErr(ctx, s, occurrence()), "a write that keeps the unit keeps the occurrence valid")

	snoozed := load(t, s, k)
	require.NoError(t, commitErr(ctx, s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.Expect(snoozed)},
		Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"status": "resolved"}, Move: map[string]int64{"OPEN": -1}}},
	}))
	err := commitErr(ctx, s, occurrence())
	require.ErrorIs(t, err, controlstate.ErrConflict, "the resolution took the unit")
	got := load(t, s, k)
	assert.Equal(t, int64(2), got.Balances["OCC"], "the failed occurrence added nothing")
	assert.Zero(t, got.Balances["OPEN"])
	assert.Len(t, records(t, s, k), 2, "nor recorded anything")
}

// testReceiptNamesTheRecords: a receipt gives the position of each record, as
// Records reads it back, without a read; a replay says it is one and gives
// the same positions.
func testReceiptNamesTheRecords(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	other := newKey("rule")
	uow := controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule)},
		Put:            []controlstate.Write{{Key: rule, Fields: map[string]string{"n": "1"}}},
		Records: []controlstate.Record{
			{Kind: "activity", Subject: rule, Fields: map[string]string{"on": "write"}},
			{Kind: "capture", Subject: other, Fields: map[string]string{"on": "own"}},
		},
	}
	r, err := controlstate.CommitReceipt(ctx, s, uow)
	require.NoError(t, err)
	assert.False(t, r.Replayed)
	assert.Equal(t, controlstate.Versions{rule: 1}, r.Versions)
	require.Len(t, r.Records, 2)
	for i, subject := range []controlstate.Key{rule, other} {
		page, _, err := s.Records(ctx, subject, controlstate.RecordQuery{}, "", 10)
		require.NoError(t, err)
		require.Len(t, page, 1)
		assert.Equal(t, page[0].Seq, r.Records[i], "record %d", i)
	}
	again, err := controlstate.CommitReceipt(ctx, s, uow)
	require.NoError(t, err)
	assert.True(t, again.Replayed)
	assert.Equal(t, r.Records, again.Records)
}

// testFeedReadsRecordsInCommitOrder: the feed returns every record, of every
// subject, oldest first, after a sequence, with its subject. A record about a
// bumped key lands with the bump (the occurrence's event), and the receipt
// names it like any other. The store may be shared, so the scenario keeps
// only its own subjects.
func testFeedReadsRecordsInCommitOrder(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	alert := newKey("alert")
	first, err := controlstate.CommitReceipt(ctx, s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule), controlstate.ExpectAbsent(alert)},
		Put: []controlstate.Write{
			{Key: rule, Fields: map[string]string{"n": "1"}},
			{Key: alert, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"OPEN": 1}},
		},
		Records: []controlstate.Record{{Kind: "activity", Subject: alert, Fields: map[string]string{"event": "opened"}}},
	})
	require.NoError(t, err)
	require.Len(t, first.Records, 1)
	second, err := controlstate.CommitReceipt(ctx, s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Bumps:          []controlstate.Bump{{Key: alert, Add: map[string]int64{"OCC": 1}, Hold: "OPEN"}},
		Records: []controlstate.Record{
			{Kind: "capture", Subject: rule, Fields: map[string]string{"event": "capture"}},
			{Kind: "activity", Subject: alert, Fields: map[string]string{"event": "occurred"}},
		},
	})
	require.NoError(t, err)
	require.Len(t, second.Records, 2)
	assert.Equal(t, controlstate.Version(1), load(t, s, alert).Version, "the record on a bump writes no version")

	mine := func(after uint64, limit int) []controlstate.Recorded {
		t.Helper()
		var out []controlstate.Recorded
		for {
			page, err := s.Feed(ctx, after, limit)
			require.NoError(t, err)
			if len(page) == 0 {
				return out
			}
			for i, r := range page {
				if i > 0 {
					require.Greater(t, r.Seq, page[i-1].Seq, "oldest first")
				}
				require.Greater(t, r.Seq, after)
				if r.Subject == rule || r.Subject == alert {
					out = append(out, r)
				}
			}
			after = page[len(page)-1].Seq
		}
	}
	got := mine(first.Records[0]-1, 1)
	require.Len(t, got, 3)
	assert.Equal(t, "opened", got[0].Fields["event"])
	assert.Equal(t, alert, got[0].Subject)
	assert.Equal(t, first.Records[0], got[0].Seq)
	events := map[string]controlstate.Recorded{got[1].Fields["event"]: got[1], got[2].Fields["event"]: got[2]}
	assert.Equal(t, rule, events["capture"].Subject)
	assert.Equal(t, "capture", events["capture"].Kind)
	assert.Equal(t, alert, events["occurred"].Subject)
	assert.Equal(t, second.Records[0], events["capture"].Seq)
	assert.Equal(t, second.Records[1], events["occurred"].Seq)
	assert.Empty(t, mine(max(second.Records[0], second.Records[1]), 10), "nothing after the last record")
}

func newClaimRef() string { return "contract-" + uuid.NewString() }

// testClaimLandsWithTheWrite: a claim commits with its unit of work, the
// receipt names its marker, and a replay returns the same marker. The marker
// is no record: Records and Feed never return it.
func testClaimLandsWithTheWrite(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	ref := newClaimRef()
	uow := controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule)},
		Put:            []controlstate.Write{{Key: rule, Fields: map[string]string{"n": "1"}}},
		Records:        []controlstate.Record{{Kind: "activity", Subject: rule, Fields: map[string]string{"on": "create"}}},
		Claim:          &controlstate.Claim{Ref: ref, Subject: rule, Fields: map[string]string{"fp": "abc"}},
	}
	r, err := controlstate.CommitReceipt(ctx, s, uow)
	require.NoError(t, err)
	require.NotZero(t, r.Claim)
	require.Len(t, r.Records, 1)
	assert.NotEqual(t, r.Claim, r.Records[0])

	got, found, err := s.LookupClaim(ctx, ref)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, controlstate.Claimed{Ref: ref, Seq: r.Claim, Fields: map[string]string{"fp": "abc"}}, got)
	bySeq, err := s.ReadClaim(ctx, r.Claim)
	require.NoError(t, err)
	assert.Equal(t, got, bySeq)

	_, found, err = s.LookupClaim(ctx, newClaimRef())
	require.NoError(t, err)
	assert.False(t, found)

	again, err := controlstate.CommitReceipt(ctx, s, uow)
	require.NoError(t, err)
	assert.True(t, again.Replayed)
	assert.Equal(t, r.Claim, again.Claim)

	assert.Len(t, records(t, s, rule), 1, "the marker is not a record")
	feed, err := s.Feed(ctx, r.Claim-1, 10)
	require.NoError(t, err)
	for _, rec := range feed {
		assert.NotEqual(t, r.Claim, rec.Seq, "the feed skips the marker")
	}
}

// testHeldClaimRefusesTheUnit: a second unit of work with the same Ref,
// under another key and on another entity, is refused as a whole, and the
// refusal names the marker that holds the Ref.
func testHeldClaimRefusesTheUnit(t *testing.T, s Store) {
	ctx := t.Context()
	first, other := newKey("rule"), newKey("rule")
	ref := newClaimRef()
	r, err := controlstate.CommitReceipt(ctx, s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(first)},
		Put:            []controlstate.Write{{Key: first, Fields: map[string]string{"n": "1"}}},
		Claim:          &controlstate.Claim{Ref: ref, Subject: first},
	})
	require.NoError(t, err)

	_, err = controlstate.CommitReceipt(ctx, s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(other)},
		Put:            []controlstate.Write{{Key: other, Fields: map[string]string{"n": "1"}}},
		Claim:          &controlstate.Claim{Ref: ref, Subject: other},
	})
	require.ErrorIs(t, err, controlstate.ErrClaimed)
	assert.NotErrorIs(t, err, controlstate.ErrConflict, "a held claim is no conflict to re-plan")
	var ce *controlstate.ClaimedError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, r.Claim, ce.Seq)
	assert.False(t, load(t, s, other).Exists(), "nothing of the refused unit landed")
}

// testRefusedUnitFreesItsClaim: a unit of work refused on a precondition
// leaves its Ref free for the next one.
func testRefusedUnitFreesItsClaim(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	e := create(t, s, rule, map[string]string{"n": "1"})
	require.NoError(t, commitErr(ctx, s, replace(e, map[string]string{"n": "2"})))
	ref := newClaimRef()
	stale := replace(e, map[string]string{"n": "3"}) // expects version 1, the entity is at 2
	stale.Claim = &controlstate.Claim{Ref: ref, Subject: rule}
	require.ErrorIs(t, commitErr(ctx, s, stale), controlstate.ErrConflict)
	_, found, err := s.LookupClaim(ctx, ref)
	require.NoError(t, err)
	assert.False(t, found)

	ok := replace(load(t, s, rule), map[string]string{"n": "3"})
	ok.Claim = &controlstate.Claim{Ref: ref, Subject: rule}
	r, err := controlstate.CommitReceipt(ctx, s, ok)
	require.NoError(t, err)
	assert.NotZero(t, r.Claim)
}

// testClaimOnlyUnit: a unit of work may hold a claim alone; it writes no
// version, and its fields read back by reference and by position.
func testClaimOnlyUnit(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	create(t, s, rule, map[string]string{"n": "1"})
	ref := newClaimRef()
	fields := map[string]string{"fp": "f1", "status": "409", "body": `{"errorCode":"CONFLICT","errorMessage":"réconciliation €"}`}
	r, err := controlstate.CommitReceipt(ctx, s, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Claim:          &controlstate.Claim{Ref: ref, Subject: rule, Fields: fields},
	})
	require.NoError(t, err)
	require.NotZero(t, r.Claim)
	assert.Equal(t, controlstate.Version(1), load(t, s, rule).Version, "a marker writes no version")

	got, found, err := s.LookupClaim(ctx, ref)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, r.Claim, got.Seq)
	assert.Equal(t, fields, got.Fields)
	byPos, err := s.ReadClaim(ctx, r.Claim)
	require.NoError(t, err)
	assert.Equal(t, got, byPos)

	_, err = s.ReadClaim(ctx, r.Claim+1_000_000)
	assert.Error(t, err, "no marker there")
}

// testConcurrentClaimsOneWinner: requests racing on one Ref, each on its own
// entity, commit exactly once; the others are refused on the marker.
func testConcurrentClaimsOneWinner(t *testing.T, s Store) {
	ctx := t.Context()
	ref := newClaimRef()
	const n = 4
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			k := newKey("rule")
			_, errs[i] = s.Commit(ctx, controlstate.UnitOfWork{
				IdempotencyKey: newIdemKey(),
				Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(k)},
				Put:            []controlstate.Write{{Key: k, Fields: map[string]string{"i": strconv.Itoa(i)}}},
				Claim:          &controlstate.Claim{Ref: ref, Subject: k},
			})
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, controlstate.ErrClaimed):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	assert.Equal(t, 1, won, "exactly one request commits")
}

// testClaimingRidesOnTheFirstCommit: through Claiming, the first commit of a
// request carries its intent and the later ones do not. A second request
// with the same Ref is refused at its first commit and learns the marker.
func testClaimingRidesOnTheFirstCommit(t *testing.T, s Store) {
	cs := controlstate.Claiming(s)
	ref := newClaimRef()
	in := controlstate.NewClaimIntent(ref, map[string]string{"fp": "f"})
	ctx := controlstate.WithClaimIntent(t.Context(), in)
	rule := newKey("rule")
	_, err := cs.Load(ctx, rule)
	require.NoError(t, err)
	_, err = cs.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule)},
		Put:            []controlstate.Write{{Key: rule, Fields: map[string]string{"n": "1"}}},
	})
	require.NoError(t, err)
	seq := in.Committed()
	require.NotZero(t, seq)
	subject, ok := in.Subject()
	require.True(t, ok)
	assert.Equal(t, rule, subject)
	_, err = cs.Commit(ctx, replace(load(t, s, rule), map[string]string{"n": "2"}))
	require.NoError(t, err, "a later commit carries no marker")
	assert.Equal(t, seq, in.Committed())

	again := controlstate.NewClaimIntent(ref, map[string]string{"fp": "f"})
	actx := controlstate.WithClaimIntent(t.Context(), again)
	other := newKey("rule")
	err = commitErr(actx, cs, controlstate.UnitOfWork{
		IdempotencyKey: newIdemKey(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(other)},
		Put:            []controlstate.Write{{Key: other, Fields: map[string]string{"n": "1"}}},
	})
	require.ErrorIs(t, err, controlstate.ErrClaimed)
	by, claimed := again.ClaimedBy()
	require.True(t, claimed)
	assert.Equal(t, seq, by)
	assert.Zero(t, again.Committed())

	// A request that wrote nothing records its outcome on a claim-only marker.
	refused := controlstate.NewClaimIntent(newClaimRef(), map[string]string{"fp": "g"})
	rctx := controlstate.WithClaimIntent(t.Context(), refused)
	_, err = cs.Load(rctx, rule)
	require.NoError(t, err)
	r, err := controlstate.CommitClaim(rctx, cs, refused, map[string]string{"status": "409"})
	require.NoError(t, err)
	assert.Equal(t, r.Claim, refused.Committed())
	got, err := s.ReadClaim(t.Context(), r.Claim)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"fp": "g", "status": "409"}, got.Fields)
}

// testHeldClaimWinsOverAStaleVersion: the replay of a request that already
// wrote an entity is stale on that entity too; the refusal must name the
// claim, so the caller replays instead of re-planning.
func testHeldClaimWinsOverAStaleVersion(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	e := create(t, s, rule, map[string]string{"n": "1"})
	ref := newClaimRef()
	first := replace(e, map[string]string{"n": "2"})
	first.Claim = &controlstate.Claim{Ref: ref, Subject: rule}
	require.NoError(t, commitErr(ctx, s, first))
	again := replace(e, map[string]string{"n": "2"})
	again.Claim = &controlstate.Claim{Ref: ref, Subject: rule}
	require.ErrorIs(t, commitErr(ctx, s, again), controlstate.ErrClaimed)
}

// testClaimFieldsAreBounded: a claim whose fields would not fit a marker is
// refused before anything is written, and its Ref stays free. Fields each
// within their bound can still be too long together: sixteen of them would
// fill the Ledger's 64 KiB per entity with no room for their names.
func testClaimFieldsAreBounded(t *testing.T, s Store) {
	ctx := t.Context()
	rule := newKey("rule")
	create(t, s, rule, map[string]string{"n": "1"})
	ref := newClaimRef()
	together := map[string]string{}
	for i := range controlstate.MaxClaimBytes/controlstate.MaxClaimFieldBytes + 1 {
		together[fmt.Sprintf("f%d", i)] = strings.Repeat("x", controlstate.MaxClaimFieldBytes)
	}
	for name, fields := range map[string]map[string]string{
		"value too long":           {"body": strings.Repeat("x", controlstate.MaxClaimFieldBytes+1)},
		"bad name":                 {"Body#1": "x"},
		"values too long together": together,
	} {
		_, err := controlstate.CommitReceipt(ctx, s, controlstate.UnitOfWork{
			IdempotencyKey: newIdemKey(),
			Claim:          &controlstate.Claim{Ref: ref, Subject: rule, Fields: fields},
		})
		require.ErrorIs(t, err, controlstate.ErrInvalid, name)
	}
	_, found, err := s.LookupClaim(ctx, ref)
	require.NoError(t, err)
	assert.False(t, found)
}
