package alertlife_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
)

func encodedLen(t *testing.T, f map[string]string) int {
	t.Helper()
	b, err := json.Marshal(f)
	require.NoError(t, err)
	return len(b)
}

// worstEvidence is evidence at its raw bound whose every byte JSON escapes
// in the alert's encoded fields: the most a 4 KiB evidence can cost.
func worstEvidence() string {
	return `{"x":"` + strings.Repeat(`\"`, (alertlife.OutcomeEvidenceBytes-8)/2) + `"}`
}

// An alert used to keep its evidence twice once accepted, next to notes and
// labels with no bound, in one 16 KiB value: past it, every batch the alert
// was part of failed, the rule's evaluations and its deletion sweep with it.
func TestFitAlertKeepsTheFieldsUnderTheBudget(t *testing.T) {
	note := strings.Repeat("n", 1024)
	actor := `{"subject":"` + strings.Repeat("s", 256) + `","declared":"` + strings.Repeat("d", 256) + `","source":"token"}`
	f := map[string]string{
		alertlife.FieldID: "6f3b1e52-5d0e-4a8f-9a57-2f1c4b8e7d10", alertlife.FieldRule: "01937c2e-5b1a-7c3e-9f00-2a6b4c8d1e7f",
		alertlife.FieldPeriod: "2026-11", alertlife.FieldFingerprint: strings.Repeat("f", 512), alertlife.FieldStatus: alertlife.StatusAccepted,
		alertlife.FieldAmount: "-123456789012345678901234567890", alertlife.FieldAcceptedAmount: "-123456789012345678901234567890",
		alertlife.FieldEvidence: worstEvidence(), alertlife.FieldEvidenceSnapshot: worstEvidence(),
		"labels":  `{"` + strings.Repeat("k", 500) + `":"` + strings.Repeat("v", 500) + `"}`,
		"ackNote": note, "note": note, "snoozeNote": note,
		"actor": actor, "resolveActor": actor, "snoozeActor": actor,
		"ackBy": strings.Repeat("a", 256), "acceptedBy": strings.Repeat("a", 256), "snoozedBy": strings.Repeat("a", 256),
		"transactionRefs": `["` + strings.Repeat("r", 1300) + `"]`,
	}
	require.Greater(t, encodedLen(t, f), 16*1024, "the case is past the Ledger's limit before the fit")

	alertlife.FitAlert(f)
	assert.LessOrEqual(t, encodedLen(t, f), alertlife.AlertFieldsBytes)
	for _, k := range []string{alertlife.FieldEvidence, alertlife.FieldEvidenceSnapshot, "labels", "actor", "transactionRefs"} {
		assert.True(t, json.Valid([]byte(f[k])), "%s stays readable JSON", k)
	}
	assert.Contains(t, f[alertlife.FieldEvidenceSnapshot], "evidenceTruncated")
	assert.Equal(t, strings.Repeat("f", 512), f[alertlife.FieldFingerprint], "identity is never cut")
	assert.Equal(t, note, f["ackNote"], "notes are kept whole while the evidence summary is enough")
}

func TestFitAlertLeavesAFittingAlertAlone(t *testing.T) {
	f := map[string]string{alertlife.FieldEvidence: worstEvidence(), "note": "checked"}
	want := map[string]string{alertlife.FieldEvidence: worstEvidence(), "note": "checked"}
	alertlife.FitAlert(f)
	assert.Equal(t, want, f)
}

// The poison note: an acknowledgement with a long note, then an accepted
// evidence copy, then a resolution by a passing run. Every write fits.
func TestAPoisonNoteNoLongerBlocksTheRule(t *testing.T) {
	f := newFixture(t)
	f.eval(alertlife.Outcome{Fingerprint: "a", Amount: "-1", Extra: map[string]string{alertlife.FieldEvidence: worstEvidence()}})
	a := f.action("a")
	a.Note = strings.Repeat("n", 15*1024)
	a.Extra = map[string]string{"ackNote": a.Note}
	_, err := alertlife.Ack(t.Context(), f.s, a)
	require.NoError(t, err)
	assert.LessOrEqual(t, encodedLen(t, f.alert("a").Fields), alertlife.AlertFieldsBytes)

	sum := f.eval(pass("a"))
	assert.Equal(t, 1, sum.Resolved)
	assert.LessOrEqual(t, encodedLen(t, f.alert("a").Fields), alertlife.AlertFieldsBytes)
}
