package alertlife_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
)

// Every action returns the alert as a store reads it back: fields, version
// and status unit. Given the alert as read, it loads nothing.
func TestAnActionReturnsTheAlertAsStored(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-100"))
	until := f.clock.Add(24 * time.Hour)
	for _, step := range []struct {
		name string
		act  func(cs controlstate.ControlState, a alertlife.Action) (controlstate.Entry, error)
	}{
		{"snooze", func(cs controlstate.ControlState, a alertlife.Action) (controlstate.Entry, error) {
			return alertlife.Snooze(t.Context(), cs, a, until)
		}},
		{"unsnooze", func(cs controlstate.ControlState, a alertlife.Action) (controlstate.Entry, error) {
			return alertlife.Unsnooze(t.Context(), cs, a)
		}},
		{"unsnooze again", func(cs controlstate.ControlState, a alertlife.Action) (controlstate.Entry, error) {
			return alertlife.Unsnooze(t.Context(), cs, a)
		}},
		{"ack", func(cs controlstate.ControlState, a alertlife.Action) (controlstate.Entry, error) {
			return alertlife.Ack(t.Context(), cs, a)
		}},
		{"accept", func(cs controlstate.ControlState, a alertlife.Action) (controlstate.Entry, error) {
			return alertlife.Accept(t.Context(), cs, a, alertlife.AcceptOptions{Continuous: true, ExpiresAt: &until, MarginBps: 1000})
		}},
	} {
		a := f.action("a")
		a.Alert = f.alert("a")
		s := &readStore{Store: f.s}
		got, err := step.act(s, a)
		require.NoError(t, err, step.name)
		assert.Equal(t, f.alert("a"), got, step.name)
		assert.Zero(t, s.loads+s.lists, step.name)
	}

	f.eval(fail("b", "-100"))
	a := f.action("b")
	a.Alert = f.alert("b")
	got, err := alertlife.Resolve(t.Context(), f.s, a)
	require.NoError(t, err)
	assert.Equal(t, f.alert("b"), got, "a resolved alert holds no unit")
}

// An alert that moved after the caller read it refuses the action, with or
// without If-Match.
func TestAnActionOnAnAlertThatMovedSinceItWasReadConflicts(t *testing.T) {
	f := newFixture(t)
	f.eval(seen("a", "-100", `{"n":1}`))
	a := f.action("a")
	a.Alert = f.alert("a")
	f.eval(seen("a", "-200", `{"n":2}`))
	_, err := alertlife.Ack(t.Context(), f.s, a)
	require.ErrorIs(t, err, controlstate.ErrConflict)
	assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus])
}
