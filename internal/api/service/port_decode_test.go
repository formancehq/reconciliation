package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

func storedAlert(status string, fields map[string]string) controlstate.Entry {
	f := map[string]string{
		alertlife.FieldID: uuid.NewString(), alertlife.FieldRule: uuid.NewString(),
		alertlife.FieldStatus: status, alertlife.FieldFingerprint: "asset:USD/2",
	}
	for k, v := range fields {
		f[k] = v
	}
	return controlstate.Entry{Key: controlstate.Key{Kind: rulelife.KindAlert, ID: "a"}, Version: 1, Fields: f}
}

// A stored field that does not read back is an error, never a zero or a
// dropped value (precision rule): the alert would otherwise show an accepted
// margin of 0, no labels or no transaction references, as if that were true.
func TestAlertOfRefusesAnUnreadableField(t *testing.T) {
	t.Parallel()

	cases := map[string]controlstate.Entry{
		"margin":    storedAlert(alertlife.StatusAccepted, map[string]string{alertlife.FieldAcceptMarginBps: "ten"}),
		"labels":    storedAlert(alertlife.StatusOpen, map[string]string{alertLabels: `{"team":`}),
		"refs":      storedAlert(alertlife.StatusResolved, map[string]string{alertlife.FieldResolution: alertlife.ResolutionManual, alertTxRefs: `["l:1"`}),
		"ack actor": storedAlert(alertlife.StatusAck, map[string]string{"ackBy": "ana", alertActor: `{"source":`}),
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := alertOf(e)
			require.Error(t, err)
		})
	}
}

// Absent fields stay absent: an accepted alert without a margin reads 0, and
// one with labels and references reads them back.
func TestAlertOfReadsWhatIsStored(t *testing.T) {
	t.Parallel()

	a, err := alertOf(storedAlert(alertlife.StatusAccepted, nil))
	require.NoError(t, err)
	assert.Zero(t, a.Resolution.AcceptMarginBps)

	a, err = alertOf(storedAlert(alertlife.StatusAccepted, map[string]string{alertlife.FieldAcceptMarginBps: "25", alertLabels: `{"team":"ops"}`}))
	require.NoError(t, err)
	assert.Equal(t, int64(25), a.Resolution.AcceptMarginBps)
	assert.Equal(t, map[string]string{"team": "ops"}, a.Labels)

	a, err = alertOf(storedAlert(alertlife.StatusResolved, map[string]string{alertlife.FieldResolution: alertlife.ResolutionManual, alertTxRefs: `["l:1"]`}))
	require.NoError(t, err)
	assert.Len(t, a.Resolution.TransactionRefs, 1)
}
