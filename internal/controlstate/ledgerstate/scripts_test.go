package ledgerstate

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// evaluationUOW is a typical evaluation: the capture on the sequence, one
// alert transition and twenty occurrences.
func evaluationUOW() controlstate.UnitOfWork {
	rule := "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"
	seq := controlstate.Key{Kind: KindEval, ID: rule}
	moving := controlstate.Key{Kind: KindAlert, ID: alertID(rule, "continuous", "9c4e1a7b3f20d5e8")}
	u := controlstate.UnitOfWork{IdempotencyKey: "k",
		Expect:  []controlstate.Precondition{{Key: seq, Version: 7}, {Key: moving, Version: 2}},
		Put:     []controlstate.Write{{Key: seq, Fields: map[string]string{"last": "capture"}}, {Key: moving, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"ACCEPTED": -1, "OPEN": 1, "OCC": 1}}},
		Records: []controlstate.Record{{Kind: "capture", Subject: seq, Fields: map[string]string{"verdict": "fail"}}}}
	for i := range 20 {
		k := controlstate.Key{Kind: KindAlert, ID: alertID(rule, "continuous", fmt.Sprintf("%016x", i))}
		u.Expect = append(u.Expect, controlstate.Precondition{Key: k, Version: 1})
		u.Put = append(u.Put, controlstate.Write{Key: k, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"OCC": 1}})
	}
	return u
}

func batchBytes(t *testing.T, m ScriptMode) int {
	t.Helper()
	s := &Store{ledger: "recon-control", layout: Recon{}, limits: DefaultLimits, scripts: m}
	reqs, _, err := s.requests(evaluationUOW(), "cs2:ref")
	require.NoError(t, err)
	b, err := (&servicepb.ApplyBatch{Requests: reqs, IdempotencyKey: "cs2:x"}).MarshalVT()
	require.NoError(t, err)
	return len(b)
}

// Every transaction of a typical evaluation fits a program: none falls back
// to an inline script, and a stored program sends no script text.
func TestScriptModesBatchSize(t *testing.T) {
	inline, vars, stored := batchBytes(t, ScriptsInline), batchBytes(t, ScriptsVars), batchBytes(t, ScriptsStored)
	t.Logf("typical evaluation batch: inline %d B, vars %d B, stored %d B", inline, vars, stored)
	assert.Less(t, stored, inline)
	s := &Store{ledger: "c", layout: Recon{}, limits: DefaultLimits, scripts: ScriptsStored}
	reqs, _, err := s.requests(evaluationUOW(), "cs2:ref")
	require.NoError(t, err)
	for i, r := range reqs {
		tx := r.GetApply().GetAction().GetCreateTransaction()
		assert.Nil(t, tx.GetScript(), "request %d fell back to an inline script", i)
		assert.NotNil(t, tx.GetScriptReference(), "request %d", i)
	}
}

func TestWriteVarsFallsBackWhenTooManyAssets(t *testing.T) {
	_, ok := writeVars("e", "g", map[string]int64{"A": 1, "B": 1, "C": 1})
	assert.False(t, ok)
	v, ok := writeVars("e", "g", map[string]int64{"ACCEPTED": -1, "OPEN": 1, "OCC": 1})
	require.True(t, ok)
	assert.Equal(t, map[string]string{"entity": "e", "gauge": "g", "out1": "ACCEPTED 1", "out2": "V 0", "in1": "OCC 1", "in2": "OPEN 1"}, v)
}

// alertID builds the key ID of an alert: rule, period, fingerprint hash.
func alertID(ruleID, period, fpHash string) string { return ruleID + ":" + period + ":" + fpHash }
