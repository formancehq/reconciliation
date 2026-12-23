package alertlife_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/controlstatetest"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// readStore is memstate that counts the reads. A read can fail, and a
// competing write can land right after the first one.
type readStore struct {
	*memstate.Store
	loads, lists int
	loadErr      error
	afterLoad    func()
}

func (s *readStore) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	s.loads++
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	snap, err := s.Store.Load(ctx, keys...)
	if f := s.afterLoad; f != nil {
		s.afterLoad = nil
		f()
	}
	return snap, err
}

func (s *readStore) List(ctx context.Context, kind string, match controlstate.Match) ([]controlstate.Entry, error) {
	s.lists++
	return s.Store.List(ctx, kind, match)
}

func evaluateOn(t *testing.T, s rulelife.Store, run alertlife.Run, outcomes ...alertlife.Outcome) (controlstatetest.Summary, []string, error) {
	t.Helper()
	var seen []string
	sum, err := controlstatetest.Evaluate(t.Context(), s, run, func(_ context.Context, _ controlstate.Entry, active []string) ([]alertlife.Outcome, error) {
		seen = active
		return outcomes, nil
	}, 3)
	return sum, seen, err
}

// A rule without an active alert is evaluated in one read.
func TestARuleWithoutActiveAlertsListsNone(t *testing.T) {
	f := newFixture(t)
	s := &readStore{Store: f.s}
	_, _, err := evaluateOn(t, s, f.run(), pass("a"))
	require.NoError(t, err)
	assert.Equal(t, 1, s.loads)
	assert.Zero(t, s.lists)

	// So is a rule whose alerts are all resolved.
	f.eval(fail("a", "-1"))
	f.eval(pass("a"))
	*s = readStore{Store: f.s}
	_, _, err = evaluateOn(t, s, f.run(), pass("a"))
	require.NoError(t, err)
	assert.Zero(t, s.lists)

	// A resolved alert that fails again still reopens: LoadFailing reads it.
	sum, _, err := evaluateOn(t, s, f.run(), fail("a", "-1"))
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Reopened)
	assert.Zero(t, s.lists)
}

// An active alert of any status is listed, in one more read, so the evaluation
// can resolve it.
func TestARuleWithAnActiveAlertListsIt(t *testing.T) {
	for name, act := range map[string]func(t *testing.T, f *fixture){
		"open": func(*testing.T, *fixture) {},
		"acknowledged": func(t *testing.T, f *fixture) {
			_, err := alertlife.Ack(t.Context(), f.s, f.action("a"))
			require.NoError(t, err)
		},
		"accepted": func(t *testing.T, f *fixture) {
			_, err := alertlife.Accept(t.Context(), f.s, f.action("a"), alertlife.AcceptOptions{})
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.eval(fail("a", "-1"))
			act(t, f)
			s := &readStore{Store: f.s}
			sum, active, err := evaluateOn(t, s, f.run(), pass("a"))
			require.NoError(t, err)
			assert.Equal(t, []string{"a"}, active)
			assert.Equal(t, 1, sum.Resolved)
			assert.Equal(t, 1, s.loads)
			assert.Equal(t, 1, s.lists)
		})
	}
}

// Race: another evaluation opens an alert right after the counts were read at
// zero. It took the sequence, so the commit conflicts, and the next attempt
// finds the alert.
func TestAnAlertOpenedAfterTheReadIsNotMissed(t *testing.T) {
	f := newFixture(t)
	s := &readStore{Store: f.s}
	s.afterLoad = func() { f.eval(fail("a", "-1")) }
	sum, active, err := evaluateOn(t, s, f.run(), pass("a"))
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, active, "the second attempt sees it")
	assert.Equal(t, 1, sum.Resolved)
}

// A state that cannot be read is never taken for a rule without alerts.
func TestAnUnreadableStateStopsTheEvaluation(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	boom := errors.New("ledger unreachable")
	_, _, err := evaluateOn(t, &readStore{Store: f.s, loadErr: boom}, f.run(), pass("a"))
	require.ErrorIs(t, err, boom)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}
