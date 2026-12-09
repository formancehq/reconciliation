package ledgerstate

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// commandBytes is what the Ledger counts against metadata_max_command_bytes
// for one batch: every key and value byte of every transaction's and
// account's metadata, summed over the whole batch (ledger main f919af17d,
// internal/domain/processing/processor.go:285-288).
func commandBytes(requests []*servicepb.Request) int {
	total := 0
	for _, r := range requests {
		tx := r.GetApply().GetAction().GetCreateTransaction()
		for k, v := range tx.GetMetadata() {
			total += len(k) + len(v.GetStringValue())
		}
		for _, md := range tx.GetAccountMetadata() {
			for k, v := range md.GetValues() {
				total += len(k) + len(v.GetStringValue())
			}
		}
	}
	return total
}

func batchOf(t *testing.T, s *Store, uow controlstate.UnitOfWork) []*servicepb.Request {
	t.Helper()
	requests, _, err := s.requests(uow, "cs2:ref")
	require.NoError(t, err)
	if uow.Claim != nil {
		marker, err := s.claimRequest(uow.Claim)
		require.NoError(t, err)
		requests = append([]*servicepb.Request{marker}, requests...)
	}
	return requests
}

// The Ledger counts the metadata limit per command over the whole batch, not
// per transaction: a batch of transactions that each fit can still be
// refused, so checkLimits refuses it first.
func TestCheckLimitsCountsTheWholeBatch(t *testing.T) {
	s := &Store{ledger: "c", layout: Recon{}, limits: DefaultLimits}
	rule := controlstate.Key{Kind: KindRule, ID: "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"}
	uow := controlstate.UnitOfWork{IdempotencyKey: "k"}
	for i := range 80 {
		uow.Records = append(uow.Records, controlstate.Record{Kind: "activity", Subject: rule, Fields: map[string]string{
			"n": fmt.Sprint(i), "note": strings.Repeat("x", 15<<10),
		}})
	}
	requests := batchOf(t, s, uow)
	require.Greater(t, commandBytes(requests), int(DefaultLimits.CommandBytes))
	err := checkLimits(s.limits, requests)
	require.ErrorIs(t, err, controlstate.ErrInvalid)
	assert.Contains(t, err.Error(), "per command")
}

// evidenceOf returns a JSON evidence of about n bytes, shaped like a
// template's.
func evidenceOf(n int) string {
	b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "operation": "balance_bounds", "asset": "USD/2",
		"source": map[string]any{"query": strings.Repeat("x", n-150)}, "excursion": "-100"})
	return string(b)
}

// busyPlans plans evaluations of a period with many failing fingerprints,
// each with evidence and labels: opens, occurrences or both.
func busyPlans(t *testing.T) map[string]controlstate.UnitOfWork {
	t.Helper()
	rule := "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"
	_, seqKey := rulelife.Keys(rule)
	seq := controlstate.Entry{Key: seqKey, Version: 3, Fields: map[string]string{"state": "active", "enabled": "true"}}
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	labels := map[string]string{}
	for i := range 20 {
		labels[fmt.Sprintf("label%02d", i)] = strings.Repeat("v", 30)
	}
	lb, _ := json.Marshal(labels)

	plans := map[string]controlstate.UnitOfWork{}
	for _, c := range []struct {
		opens, occurs, evidence int
	}{
		{0, 200, 4000},
		{200, 0, 4000},
		{200, 200, 1000},
		{150, 150, 2000},
		{400, 400, 4000},
	} {
		st := alertlife.State{Seq: seq}
		var outs []alertlife.Outcome
		for i := range c.opens + c.occurs {
			fp := fmt.Sprintf("asset:CUR%03d/2", i)
			extra := map[string]string{alertlife.FieldEvidence: evidenceOf(c.evidence), "severity": "high", "labels": string(lb)}
			outs = append(outs, alertlife.Outcome{Fingerprint: fp, Amount: "-100", Extra: extra})
			if i < c.opens {
				continue
			}
			k := alertlife.AlertKey(rule, "continuous", fp)
			f := map[string]string{"id": alertlife.AlertUUID(k), "status": "open", "rule": rule, "period": "continuous", "fingerprint": fp,
				"openedAt": at.Add(-time.Hour).Format(time.RFC3339Nano), "firstSeenAt": at.Add(-time.Hour).Format(time.RFC3339Nano), "amount": "-100"}
			for name, v := range extra {
				f[name] = v
			}
			st.Alerts = append(st.Alerts, controlstate.Entry{Key: k, Version: 1, Fields: f, Balances: map[string]int64{"OPEN": 1, "OCC": 1}})
		}
		run := alertlife.Run{RuleID: rule, Period: "continuous", At: at, Trigger: "scheduled", EvaluationID: "0193c5a2-0000-7000-8000-000000000001",
			MaxTransitions: 1000, MaxOccurrences: 1000}
		uow, _, err := alertlife.Plan(run, st, outs, nil)
		require.NoError(t, err)
		plans[fmt.Sprintf("%d opens, %d occurrences, %d B evidence", c.opens, c.occurs, c.evidence)] = uow
	}
	return plans
}

// An evaluation of a busy period fits one Ledger command: the planner keeps
// its batch under the budget, and the batch passes checkLimits.
func TestAnEvaluationFitsOneLedgerCommand(t *testing.T) {
	s := &Store{ledger: "recon-control", layout: Recon{}, limits: DefaultLimits}
	for name, uow := range busyPlans(t) {
		requests := batchOf(t, s, uow)
		assert.LessOrEqual(t, commandBytes(requests), int(DefaultLimits.CommandBytes), name)
		assert.NoError(t, checkLimits(s.limits, requests), name)
	}
}

// UnitOfWork.Bytes, which the planners budget with, is an upper bound of the
// metadata this adapter writes for a unit of work.
func TestUnitBytesBoundTheLedgerBatch(t *testing.T) {
	s := &Store{ledger: "recon-control", layout: Recon{}, limits: DefaultLimits}
	units := busyPlans(t)
	rule := controlstate.Key{Kind: KindRule, ID: "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"}
	units["a rule write with a claim"] = controlstate.UnitOfWork{
		IdempotencyKey: "k",
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule)},
		Put:            []controlstate.Write{{Key: rule, Fields: map[string]string{"template": "balance_bounds", "enabled": "true", "state": "active", "spec": `{"a":"<b>"}`}}},
		Records:        []controlstate.Record{{Kind: "rule.created", Subject: rule, Fields: map[string]string{"by": "x", "notable": "true"}}},
		Claim:          &controlstate.Claim{Ref: "idem:" + strings.Repeat("a", 64), Subject: rule, Fields: map[string]string{"fingerprint": strings.Repeat("f", 64)}},
	}
	units["a guard without a write"] = controlstate.UnitOfWork{
		IdempotencyKey: "k",
		Expect:         []controlstate.Precondition{{Key: rule, Version: 4}},
		Records:        []controlstate.Record{{Kind: "activity", Subject: rule, Fields: map[string]string{"at": "now"}}},
	}
	for name, uow := range units {
		got := commandBytes(batchOf(t, s, uow))
		assert.LessOrEqual(t, got, uow.Bytes(), name)
		t.Logf("%s: %d B on the ledger, %d B estimated", name, got, uow.Bytes())
	}
}
