package ledgerstate

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
)

// No read filters the control ledger's transactions on their rule: Records
// goes through cs_subject, the event relay through cs_record_kind. So no
// transaction carries a rule metadata value and no index is kept for one,
// which would be storage for nothing. Alerts keep their rule on the account,
// where the alert list filters on it.
func TestReconWritesNoRuleOnTransactions(t *testing.T) {
	const ruleID = "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"
	s := &Store{ledger: "c", layout: Recon{}, limits: DefaultLimits}
	rule := controlstate.Key{Kind: KindRule, ID: ruleID}
	eval := controlstate.Key{Kind: KindEval, ID: ruleID}
	alert := controlstate.Key{Kind: KindAlert, ID: ruleID + ":2026-12-09:ab"}
	uow := controlstate.UnitOfWork{IdempotencyKey: "k",
		Expect: []controlstate.Precondition{controlstate.ExpectAbsent(rule), controlstate.ExpectAbsent(eval), controlstate.ExpectAbsent(alert)},
		Put: []controlstate.Write{
			{Key: rule, Fields: map[string]string{"state": "active"}},
			{Key: eval, Fields: map[string]string{"n": "0"}},
			{Key: alert, Fields: map[string]string{"status": "open", "rule": ruleID}, Move: map[string]int64{"OPEN": 1}},
		},
		Records: []controlstate.Record{{Kind: "capture", Subject: eval, Fields: map[string]string{"verdict": "fail", "period": "2026-12-09"}}},
	}
	requests := batchOf(t, s, uow)
	require.NotEmpty(t, requests)
	for _, r := range requests {
		tx := r.GetApply().GetAction().GetCreateTransaction()
		assert.NotContains(t, tx.GetMetadata(), "rule", "transaction %q", tx.GetReference())
	}
	assert.False(t, slices.Contains(s.txIndexes(), "rule"), "no transaction index on rule: %v", s.txIndexes())
	assert.Contains(t, Recon{}.AccountIndexes(), "rule", "the alert list still filters accounts on their rule")
}
