package ledgerstate

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
)

// evaluationUOW is a typical evaluation: the capture on the sequence, one
// alert transition and twenty occurrences.
func evaluationUOW() controlstate.UnitOfWork {
	rule := "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"
	seq := controlstate.Key{Kind: KindEval, ID: rule}
	moving := controlstate.Key{Kind: KindAlert, ID: alertID(rule, "continuous", "9c4e1a7b3f20d5e8")}
	u := controlstate.UnitOfWork{IdempotencyKey: "k",
		Expect:  []controlstate.Precondition{{Key: seq, Version: 7}, {Key: moving, Version: 2}},
		Put:     []controlstate.Write{{Key: seq, Fields: map[string]string{"last": "capture"}}, {Key: moving, Fields: map[string]string{"status": "open"}, Move: map[string]int64{"ACCEPTED": -1, "OPEN": 1}}},
		Records: []controlstate.Record{{Kind: "capture", Subject: seq, Fields: map[string]string{"verdict": "fail"}}}}
	for i := range 20 {
		k := controlstate.Key{Kind: KindAlert, ID: alertID(rule, "continuous", fmt.Sprintf("%016x", i))}
		u.Expect = append(u.Expect, controlstate.Precondition{Key: k, Version: 1})
		u.Put = append(u.Put, controlstate.Write{Key: k, Fields: map[string]string{"status": "open", "occurrences": "2"}})
	}
	return u
}

// Every transaction names a stored program at the pinned version and carries no
// script text.
func TestRequestsNameStoredPrograms(t *testing.T) {
	s := &Store{ledger: "c", layout: Recon{}, limits: DefaultLimits}
	u := evaluationUOW()
	u.Records = append(u.Records, controlstate.Record{Kind: "activity", Subject: controlstate.Key{Kind: KindRule, ID: "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"}})
	reqs, _, err := s.requests(u, "cs2:ref")
	require.NoError(t, err)
	names := map[string]int{}
	for i, r := range reqs {
		tx := r.GetApply().GetAction().GetCreateTransaction()
		assert.Nil(t, tx.GetScript(), "request %d", i)
		assert.Equal(t, scriptsVersion, tx.GetScriptReference().GetVersion(), "request %d", i)
		assert.Contains(t, programs, tx.GetScriptReference().GetName())
		names[tx.GetScriptReference().GetName()]++
	}
	assert.Equal(t, map[string]int{"cs_write": 22, "cs_record": 1}, names)
}

func TestWriteScriptFillsEverySlot(t *testing.T) {
	for _, tc := range []struct {
		move    map[string]int64
		out, in string
	}{
		{nil, "V 0", "V 0"},
		{map[string]int64{"OPEN": 1}, "V 0", "OPEN 1"},
		{map[string]int64{"ACK": -1}, "ACK 1", "V 0"},
		{map[string]int64{"ACCEPTED": -1, "OPEN": 1}, "ACCEPTED 1", "OPEN 1"},
	} {
		assert.Equal(t, map[string]string{"entity": "e", "gauge": "g", "out": tc.out, "in": tc.in}, writeScript("e", "g", tc.move).GetVars())
	}
}

// alertID builds the key ID of an alert: rule, period, fingerprint hash.
func alertID(ruleID, period, fpHash string) string { return ruleID + ":" + period + ":" + fpHash }
