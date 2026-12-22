package alertlife_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/controlstatetest"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// A rule that is deleted cannot be evaluated: its alerts are resolved without
// the check, like a rule that is off (workflows.md, "Manual resolution").
func TestResolveCheckedOnADeletedRuleSkipsTheCheck(t *testing.T) {
	f := newFixture(t)
	f.eval(fail("a", "-1"))
	_, err := rulelife.Delete(t.Context(), f.s, nil, f.rule, controlstate.Absent, f.clock.Format(time.RFC3339), 3, nil)
	require.NoError(t, err)
	f.reads = 0
	_, err = f.checkedResolve(nil, nil)
	require.NoError(t, err)
	assert.Zero(t, f.reads, "a deleted rule is not evaluated")
	a := f.alert("a")
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, alertlife.ResolutionManual, a.Fields[alertlife.FieldResolution])
}

// A rule deleted or turned off while the checking evaluation runs makes its
// commit conflict; the retry finds it not evaluable and resolves the alert
// without the check, instead of answering that the rule is gone.
func TestResolveCheckedWhenTheRuleStopsDuringTheCheck(t *testing.T) {
	for name, stop := range map[string]func(f *fixture) error{
		"deleted": func(f *fixture) error {
			_, err := rulelife.Delete(t.Context(), f.s, nil, f.rule, controlstate.Absent, f.clock.Format(time.RFC3339), 3, nil)
			return err
		},
		"turned off": func(f *fixture) error {
			_, err := controlstatetest.SetEnabled(t.Context(), f.s, f.rule, false, controlstate.Absent, f.clock.Format(time.RFC3339))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.eval(fail("a", "-1"))
			rs := &racingStore{Store: f.s, before: func() { require.NoError(t, stop(f)) }}
			_, err := alertlife.ResolveCheckedRun(t.Context(), rs, f.action("a"), func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
				return nil, nil
			}, 3, alertlife.Run{})
			require.NoError(t, err)
			a := f.alert("a")
			assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
			assert.Equal(t, alertlife.ResolutionManual, a.Fields[alertlife.FieldResolution])
		})
	}
}
