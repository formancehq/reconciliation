package ledgerstate

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// An entity's address names it: a list and the event feed read the key back
// from it. A gauge, or an address outside the chart, names none.
func TestReconReadsTheKeyBackFromTheAddress(t *testing.T) {
	const rule = "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"
	for _, k := range []controlstate.Key{
		{Kind: KindRule, ID: rule}, {Kind: KindEval, ID: rule},
		{Kind: KindAlert, ID: alertID(rule, "2026-12", "9c4e1a7b3f20d5e8")}, {Kind: KindRelay, ID: "events"},
	} {
		addr, err := Recon{}.Address(k)
		require.NoError(t, err)
		got, ok := Recon{}.KeyOf(addr)
		assert.True(t, ok, addr)
		assert.Equal(t, k, got)
	}
	for _, addr := range []string{"pool:rule:" + rule, "pool:relay", "rule:x", "eval:other:" + rule, "alert:rule:" + rule + ":day:2026-12:fp:ab", ""} {
		_, ok := Recon{}.KeyOf(addr)
		assert.False(t, ok, addr)
	}
}

// A write sends only the fields it changes, and the ones it removes as empty
// values. A write that changes none sends no account metadata.
func TestAWriteSendsOnlyWhatChanges(t *testing.T) {
	s := &Store{ledger: "c", layout: Recon{}, limits: DefaultLimits}
	e := controlstate.Entry{Key: controlstate.Key{Kind: KindRule, ID: "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"}, Version: 3,
		Fields: map[string]string{"state": "active", "spec": "{}", "description": "d"}}
	sent := func(w controlstate.Write) map[string]map[string]string {
		out := map[string]map[string]string{}
		for addr, md := range batchOf(t, s, controlstate.UnitOfWork{Put: []controlstate.Write{w}})[0].GetApply().GetAction().GetCreateTransaction().GetAccountMetadata() {
			out[addr] = commonpb.MetadataToMap(md.GetValues())
		}
		return out
	}
	assert.Equal(t, map[string]map[string]string{"rule:" + e.Key.ID: {"state": "deleted", "description": "", "deletedAt": "t"}},
		sent(e.Write(map[string]string{"state": "deleted", "spec": "{}", "deletedAt": "t"})))
	assert.Empty(t, sent(e.Write(e.Fields)))
}
