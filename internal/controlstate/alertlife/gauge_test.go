package alertlife_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// gaugedStore is memstate with the gauges of the Ledger adapter. It counts
// the reads.
type gaugedStore struct {
	*memstate.Store
	loads, gauges, lists int
	gaugeErr             error
	afterGauge           func()
}

func (s *gaugedStore) reads() int { return s.loads + s.gauges + s.lists }

func (s *gaugedStore) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	s.loads++
	return s.Store.Load(ctx, keys...)
}

func (s *gaugedStore) List(ctx context.Context, kind string, match map[string]string) ([]controlstate.Entry, error) {
	s.lists++
	return s.Store.List(ctx, kind, match)
}

func (s *gaugedStore) Gauges(ctx context.Context, keys ...controlstate.Key) (map[controlstate.Key]map[string]int64, error) {
	s.gauges++
	if s.gaugeErr != nil {
		return nil, s.gaugeErr
	}
	out := map[controlstate.Key]map[string]int64{}
	for _, k := range keys {
		alerts, err := s.Store.List(ctx, rulelife.KindAlert, map[string]string{alertlife.FieldRule: k.ID})
		if err != nil {
			return nil, err
		}
		for _, a := range alerts {
			if out[k] == nil {
				out[k] = map[string]int64{}
			}
			for asset, n := range a.Balances {
				out[k][asset] += n
			}
		}
	}
	if s.afterGauge != nil {
		s.afterGauge()
	}
	return out, nil
}

func evaluateOn(t *testing.T, s rulelife.Store, run alertlife.Run, outcomes ...alertlife.Outcome) (alertlife.Summary, []string, error) {
	t.Helper()
	var seen []string
	sum, err := alertlife.Evaluate(t.Context(), s, run, func(_ context.Context, _ controlstate.Entry, active []string) ([]alertlife.Outcome, error) {
		seen = active
		return outcomes, nil
	}, 3)
	return sum, seen, err
}

// A rule without an active alert is evaluated in two reads: its state, then
// its gauge.
func TestARuleWithoutActiveAlertsListsNone(t *testing.T) {
	f := newFixture(t)
	s := &gaugedStore{Store: f.s}
	_, _, err := evaluateOn(t, s, f.run(), pass("a"))
	require.NoError(t, err)
	assert.Equal(t, 2, s.reads())
	assert.Zero(t, s.lists)

	// So is a rule whose alerts are all resolved.
	f.eval(fail("a", "-1"))
	f.eval(pass("a"))
	*s = gaugedStore{Store: f.s}
	_, _, err = evaluateOn(t, s, f.run(), pass("a"))
	require.NoError(t, err)
	assert.Zero(t, s.lists)

	// A resolved alert that fails again still reopens: LoadFailing reads it.
	sum, _, err := evaluateOn(t, s, f.run(), fail("a", "-1"))
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Reopened)
	assert.Zero(t, s.lists)
}

// An active alert of any status is listed, so the evaluation can resolve it.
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
			s := &gaugedStore{Store: f.s}
			sum, active, err := evaluateOn(t, s, f.run(), pass("a"))
			require.NoError(t, err)
			assert.Equal(t, []string{"a"}, active)
			assert.Equal(t, 1, sum.Resolved)
			assert.Equal(t, 3, s.lists)
		})
	}
}

// Race: another evaluation opens an alert right after the gauge was read at
// zero. It took the sequence, so the commit conflicts, and the next attempt
// finds the alert.
func TestAnAlertOpenedAfterTheGaugeIsNotMissed(t *testing.T) {
	f := newFixture(t)
	s := &gaugedStore{Store: f.s}
	s.afterGauge = func() {
		s.afterGauge = nil
		f.eval(fail("a", "-1"))
	}
	sum, active, err := evaluateOn(t, s, f.run(), pass("a"))
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, active, "the second attempt sees it")
	assert.Equal(t, 1, sum.Resolved)
}

// A gauge that cannot be read is never taken for zero.
func TestAnUnreadableGaugeStopsTheEvaluation(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	boom := errors.New("ledger unreachable")
	_, _, err := evaluateOn(t, &gaugedStore{Store: f.s, gaugeErr: boom}, f.run(), pass("a"))
	require.ErrorIs(t, err, boom)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}
