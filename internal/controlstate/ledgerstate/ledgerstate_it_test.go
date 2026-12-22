//go:build it

package ledgerstate_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/controlstatetest"
	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

func ledgerAddr() string {
	if addr := os.Getenv("RECON_LEDGER_ADDR"); addr != "" {
		return addr
	}
	return "127.0.0.1:8888"
}

// newStore creates a ledger of its own, deleted afterwards, on the layout.
func newStore(t testing.TB, layout ledgerstate.Layout, enforcement commonpb.ChartEnforcementMode) (*ledgerstate.Store, *ledger.Client, string) {
	t.Helper()
	client, err := ledger.NewClient(ledgerAddr(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	name := "recon-it-cs2-" + uuid.NewString()[:8]
	require.NoError(t, ledgertest.CreateLedger(context.Background(), client, name, nil, layout.AccountTypes(), enforcement))
	t.Cleanup(func() { _ = ledgertest.DeleteLedger(context.Background(), client, name) })

	store := ledgerstate.New(client, name, layout)
	require.NoError(t, store.Provision(context.Background()))
	return store, client, name
}

// TestIntegration_ControlStateContract runs the controlstate contract suite
// against a real Ledger v3 on the generic layout.
func TestIntegration_ControlStateContract(t *testing.T) {
	store, _, _ := newStore(t, Generic{NS: "cs", Project: map[string][]string{
		"rule":  {"state", "enabled"},
		"alert": {"status", "rule", "period"},
	}, ProjectRecords: map[string][]string{"capture": {"period"}, "": {"notable"}}}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT)
	controlstatetest.Run(t, func(*testing.T) controlstatetest.Store { return store })
}

// TestIntegration_ReconChart runs one alert's life on the reconciliation chart
// in STRICT mode and checks what the gauge and the alert hold at each step.
func TestIntegration_ReconChart(t *testing.T) {
	store, client, name := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	ctx := t.Context()
	rid := uuid.NewString()
	rule := controlstate.Key{Kind: ledgerstate.KindRule, ID: rid}
	eval := controlstate.Key{Kind: ledgerstate.KindEval, ID: rid}
	alert := controlstate.Key{Kind: ledgerstate.KindAlert, ID: alertID(rid, "2026-11", "9c4e1a7b3f20d5e8")}
	commit := func(uow controlstate.UnitOfWork) {
		t.Helper()
		uow.IdempotencyKey = uuid.NewString()
		_, err := store.Commit(ctx, uow)
		require.NoError(t, err)
	}
	gauge := func() map[string]string {
		t.Helper()
		acct, err := ledgertest.GetAccount(ctx, client, name, "pool:rule:"+rid)
		require.NoError(t, err)
		out := map[string]string{}
		for _, v := range acct.GetVolumes() {
			b, err := v.GetVolumes().GetBalance().ToBigInt()
			require.NoError(t, err)
			out[v.GetAsset()] = b.String()
		}
		return out
	}
	load := func(k controlstate.Key) controlstate.Entry {
		t.Helper()
		snap, err := store.Load(ctx, k)
		require.NoError(t, err)
		return snap.Get(k)
	}

	commit(controlstate.UnitOfWork{
		Expect: []controlstate.Precondition{controlstate.ExpectAbsent(rule), controlstate.ExpectAbsent(eval)},
		Put: []controlstate.Write{
			{Key: rule, Fields: map[string]string{"template": "balance_bounds", "enabled": "true"}},
			{Key: eval, Fields: map[string]string{"lastVerdict": "none"}},
		},
	})
	commit(controlstate.UnitOfWork{
		Expect:  []controlstate.Precondition{controlstate.Expect(load(eval)), controlstate.ExpectAbsent(alert)},
		Put:     []controlstate.Write{{Key: eval, Fields: map[string]string{"lastVerdict": "fail"}}, {Key: alert, Fields: map[string]string{"status": "open", "rule": rid, "period": "2026-11", "occurrences": "1"}, Move: map[string]int64{"OPEN": 1}}},
		Records: []controlstate.Record{{Kind: "capture", Subject: eval, Fields: map[string]string{"verdict": "fail"}}},
	})
	assert.Equal(t, map[string]string{"V": "-4", "OPEN": "-1"}, gauge())

	commit(controlstate.UnitOfWork{
		Expect: []controlstate.Precondition{controlstate.Expect(load(alert))},
		Put:    []controlstate.Write{{Key: alert, Fields: map[string]string{"status": "open", "rule": rid, "period": "2026-11", "lastSeenAt": "t2", "occurrences": "2"}}},
	})
	a := load(alert)
	assert.Equal(t, controlstate.Version(2), a.Version, "an occurrence takes a version")
	assert.Equal(t, map[string]int64{"OPEN": 1}, a.Balances)
	assert.Equal(t, int64(2), occurrences(a))
	assert.Equal(t, "t2", a.Fields["lastSeenAt"])

	commit(controlstate.UnitOfWork{
		Expect: []controlstate.Precondition{controlstate.Expect(a)},
		Put:    []controlstate.Write{{Key: alert, Fields: map[string]string{"status": "ack"}, Move: map[string]int64{"OPEN": -1, "ACK": 1}}},
	})
	assert.Equal(t, map[string]string{"V": "-6", "OPEN": "0", "ACK": "-1"}, gauge())

	acct, err := ledgertest.GetAccount(ctx, client, name, "alert:rule:"+rid+":per:2026-11:fp:9c4e1a7b3f20d5e8")
	require.NoError(t, err)
	md := commonpb.MetadataToMap(acct.GetMetadata())
	assert.Equal(t, "ack", md["status"], "status is projected for list filters")
	assert.Equal(t, "", md["period"], "a projected field the write dropped is cleared, not left stale")

	// STRICT: an address outside the chart is refused.
	bad := controlstate.Key{Kind: ledgerstate.KindAlert, ID: alertID(rid, "2026_11", "9c4e")}
	_, err = store.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: uuid.NewString(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(bad)},
		Put:            []controlstate.Write{{Key: bad, Fields: map[string]string{"status": "open"}}},
	})
	require.ErrorIs(t, err, controlstate.ErrInvalid, "the layout refuses a key outside the chart before the ledger sees it")

	// The ledger's STRICT chart is the second line: an address the layout let
	// through by mistake is refused, and not reported as a conflict.
	_, err = ledgertest.ApplyIdempotent(ctx, client, uuid.NewString(), &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: name,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{
			Script: &commonpb.Script{Plain: "send [V 1] (\n\tsource = @pool:rule:" + rid + " allowing unbounded overdraft\n\tdestination = @alert:rule:" + rid + ":per:2026_11:fp:9c4e\n)\n"},
		}}},
	}}})
	require.ErrorContains(t, err, "account not matching type")
	t.Logf("refused: %v", err)
}

// TestIntegration_RejectedBatchFreesItsReferences checks that a batch the
// ledger rejects leaves none of its transaction references taken: the write
// on A sits before the stale write on B in the same batch, and A's reference
// is free again once the batch is rejected.
func TestIntegration_RejectedBatchFreesItsReferences(t *testing.T) {
	store, client, name := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	ctx := t.Context()

	// The adapter orders the batch by key, so A's transaction comes first.
	ids := []string{uuid.NewString(), uuid.NewString()}
	if ids[0] > ids[1] {
		ids[0], ids[1] = ids[1], ids[0]
	}
	a := controlstate.Key{Kind: ledgerstate.KindRule, ID: ids[0]}
	b := controlstate.Key{Kind: ledgerstate.KindRule, ID: ids[1]}
	fields := map[string]string{"template": "balance_bounds", "enabled": "true"}

	_, err := store.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: uuid.NewString(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(b)},
		Put:            []controlstate.Write{{Key: b, Fields: fields}},
	})
	require.NoError(t, err)

	// A is new, B is stale: B's reference rule:{b}:v1 is already taken.
	rejectedKey := uuid.NewString()
	_, err = store.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: rejectedKey,
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(a), controlstate.ExpectAbsent(b)},
		Put:            []controlstate.Write{{Key: a, Fields: fields}, {Key: b, Fields: fields}},
	})
	require.ErrorIs(t, err, controlstate.ErrConflict)
	t.Logf("rejected: %v", err)

	snap, err := store.Load(ctx, a)
	require.NoError(t, err)
	assert.False(t, snap.Get(a).Exists(), "nothing of the rejected batch was applied")
	var refs []string
	require.NoError(t, ledgertest.ListTransactionsFunc(ctx, client, name, nil, func(tx *commonpb.Transaction) error {
		refs = append(refs, tx.GetReference())
		return nil
	}))
	assert.NotContains(t, refs, "rule:"+ids[0]+":v1", "no transaction holds A's reference")
	assert.Contains(t, refs, "rule:"+ids[1]+":v1", "the listing sees committed references")

	// A's reference is free: the same write, re-planned under a new key, commits.
	receipt, err := store.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: uuid.NewString(),
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(a)},
		Put:            []controlstate.Write{{Key: a, Fields: fields}},
	})
	require.NoError(t, err, "a rejected batch must leave its references free")
	assert.Equal(t, controlstate.Version(1), receipt.Versions[a])

	// The rejected batch's idempotency key stays consumed.
	_, err = store.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: rejectedKey,
		Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(a), controlstate.ExpectAbsent(b)},
		Put:            []controlstate.Write{{Key: a, Fields: fields}, {Key: b, Fields: fields}},
	})
	require.Error(t, err, "replaying the rejected key returns its first outcome")
	t.Logf("replay of the rejected key: %v", err)
}

// TestIntegration_ReconRuleDeletion deletes a rule on the reconciliation chart
// in STRICT mode: the rule leaves the active list, its open alert is resolved
// and its gauge counts no open alert, while its accounts stay.
func TestIntegration_ReconRuleDeletion(t *testing.T) {
	store, client, name := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	ctx := t.Context()
	rid := uuid.NewString()
	_, err := rulelife.Create(ctx, store, rid, map[string]string{"template": "balance_bounds", "enabled": "true"}, uuid.NewString(), nil)
	require.NoError(t, err)
	_, seq := rulelife.Keys(rid)
	snap, err := store.Load(ctx, seq)
	require.NoError(t, err)
	alert := controlstate.Key{Kind: ledgerstate.KindAlert, ID: alertID(rid, "2026-11", "9c4e1a7b3f20d5e8")}
	acked := controlstate.Key{Kind: ledgerstate.KindAlert, ID: alertID(rid, "2026-11", "5d2f8e0a6b4c1973")}
	_, err = store.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: uuid.NewString(),
		Expect:         []controlstate.Precondition{controlstate.Expect(snap.Get(seq)), controlstate.ExpectAbsent(alert), controlstate.ExpectAbsent(acked)},
		Put: []controlstate.Write{
			{Key: seq, Fields: map[string]string{"state": "active", "last": "capture"}},
			{Key: alert, Fields: map[string]string{"status": "open", "rule": rid, "period": "2026-11"}, Move: map[string]int64{"OPEN": 1}},
			{Key: acked, Fields: map[string]string{"status": "ack", "rule": rid, "period": "2026-11"}, Move: map[string]int64{"ACK": 1}},
		},
	})
	require.NoError(t, err)

	_, err = rulelife.Delete(ctx, store, nil, rid, controlstate.Absent, "2026-11-30T10:00:00Z", 3)
	require.NoError(t, err)
	n, err := rulelife.CloseAlerts(ctx, store, rid, "2026-11-30T10:00:00Z", 3)
	require.NoError(t, err)
	assert.Equal(t, 2, n, "the sweep lists the open, then the acknowledged alerts, on the ledger")
	n, err = rulelife.CloseAlerts(ctx, store, rid, "2026-11-30T10:00:00Z", 3)
	require.NoError(t, err)
	assert.Zero(t, n, "a second sweep finds nothing")

	active, err := store.List(ctx, ledgerstate.KindRule, map[string]string{"state": "active"})
	require.NoError(t, err)
	assert.Empty(t, active)
	open, err := store.List(ctx, ledgerstate.KindAlert, map[string]string{"rule": rid, "status": "open"})
	require.NoError(t, err)
	assert.Empty(t, open)
	_, err = store.List(ctx, ledgerstate.KindAlert, map[string]string{"evidence": "x"})
	require.ErrorIs(t, err, controlstate.ErrInvalid, "a list filters on projected fields only")

	acct, err := ledgertest.GetAccount(ctx, client, name, "pool:rule:"+rid)
	require.NoError(t, err)
	for _, v := range acct.GetVolumes() {
		if v.GetAsset() == "OPEN" {
			b, err := v.GetVolumes().GetBalance().ToBigInt()
			require.NoError(t, err)
			assert.Zero(t, b.Sign(), "the gauge counts no open alert")
		}
	}
	rule, err := ledgertest.GetAccount(ctx, client, name, "rule:"+rid)
	require.NoError(t, err)
	assert.Equal(t, "deleted", commonpb.MetadataToMap(rule.GetMetadata())["state"], "the rule account stays, marked deleted")
}

// TestIntegration_ReconAlertLifecycle runs the planner and the alert actions
// on the reconciliation chart in STRICT mode: open, occurrence, acknowledge,
// accept, an occurrence the acceptance absorbs, a new amount that reopens it,
// a pass that resolves it, and a read failure that opens evaluation.failed.
// The rule's gauge counts nothing open at the end.
func TestIntegration_ReconAlertLifecycle(t *testing.T) {
	store, client, name := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	ctx := t.Context()
	rid := uuid.NewString()
	_, err := rulelife.Create(ctx, store, rid, map[string]string{"template": "balance_bounds"}, uuid.NewString(), nil)
	require.NoError(t, err)
	clock := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	evaluate := func(outcomes []alertlife.Outcome, evalErr error) alertlife.Summary {
		t.Helper()
		clock = clock.Add(5 * time.Minute)
		sum, err := alertlife.Evaluate(ctx, store, alertlife.Run{RuleID: rid, Period: "2026-11", At: clock, Trigger: "manual"},
			func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) {
				return outcomes, evalErr
			}, 3)
		require.NoError(t, err)
		return sum
	}
	key := alertlife.AlertKey(rid, "2026-11", "usd")
	alert := func() controlstate.Entry {
		t.Helper()
		snap, err := store.Load(ctx, key)
		require.NoError(t, err)
		return snap.Get(key)
	}
	action := func() alertlife.Action {
		clock = clock.Add(time.Minute)
		return alertlife.Action{Key: key, Actor: "ops@acme", Note: "checked", At: clock}
	}
	usd := func(amount string) []alertlife.Outcome {
		return []alertlife.Outcome{{Fingerprint: "usd", Amount: amount}}
	}

	assert.Equal(t, 1, evaluate(usd("-50"), nil).Opened)
	assert.Equal(t, 1, evaluate(usd("-50"), nil).Occurred)
	assert.Equal(t, map[string]int64{"OPEN": 1}, alert().Balances)
	assert.Equal(t, int64(2), occurrences(alert()))
	assert.Equal(t, controlstate.Version(2), alert().Version)

	acked, err := alertlife.Ack(ctx, store, action())
	require.NoError(t, err)
	assert.Equal(t, alert(), acked, "the action returns the alert as the ledger stores it")
	exp := clock.Add(24 * time.Hour)
	_, err = alertlife.Accept(ctx, store, action(), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &exp})
	require.NoError(t, err)
	assert.Equal(t, 1, evaluate(usd("-50"), nil).Kept, "the acceptance absorbs the same amount")
	assert.Equal(t, 1, evaluate(usd("-90"), nil).Reopened, "a new amount reopens")
	assert.Equal(t, alertlife.ReasonAmountChanged, alert().Fields[alertlife.FieldReopenReason])
	assert.Equal(t, 1, evaluate([]alertlife.Outcome{{Fingerprint: "usd", Passed: true}}, nil).Resolved)

	assert.Equal(t, "error", evaluate(nil, errors.New("ledger unavailable")).Verdict)
	open, err := store.List(ctx, ledgerstate.KindAlert, map[string]string{"rule": rid, "status": "open"})
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, alertlife.MetaEvaluationFailed, open[0].Fields[alertlife.FieldFingerprint])
	evaluate(nil, nil)

	acct, err := ledgertest.GetAccount(ctx, client, name, "pool:rule:"+rid)
	require.NoError(t, err)
	for _, v := range acct.GetVolumes() {
		switch v.GetAsset() {
		case "OPEN", "ACK", "ACCEPTED":
			b, err := v.GetVolumes().GetBalance().ToBigInt()
			require.NoError(t, err)
			assert.Zero(t, b.Sign(), "the gauge counts no %s alert at the end", v.GetAsset())
		}
	}
	a := alert()
	assert.Equal(t, alertlife.StatusResolved, a.Fields[alertlife.FieldStatus])
	assert.Equal(t, int64(4), occurrences(a), "occurrences: two runs, one kept, one reopen")
}

// TestIntegration_ReconCheckedResolveAndExpiry checks, on the STRICT chart,
// that a checked resolution is refused while the gap is there and lands with
// its capture once it is gone, and that the expiry sweep reopens an
// acceptance past its expiresAt through a status-filtered list.
func TestIntegration_ReconCheckedResolveAndExpiry(t *testing.T) {
	store, _, _ := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	ctx := t.Context()
	rid := uuid.NewString()
	_, err := rulelife.Create(ctx, store, rid, map[string]string{"template": "balance_bounds"}, uuid.NewString(), nil)
	require.NoError(t, err)
	clock := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	found := func(outcomes ...alertlife.Outcome) alertlife.Evaluator {
		return func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) { return outcomes, nil }
	}
	_, err = alertlife.Evaluate(ctx, store, alertlife.Run{RuleID: rid, Period: "2026-11", At: clock, Trigger: "manual"},
		found(alertlife.Outcome{Fingerprint: "a", Amount: "-1"}, alertlife.Outcome{Fingerprint: "b", Amount: "-2"}), 3)
	require.NoError(t, err)
	load := func(fp string) controlstate.Entry {
		k := alertlife.AlertKey(rid, "2026-11", fp)
		snap, err := store.Load(ctx, k)
		require.NoError(t, err)
		return snap.Get(k)
	}
	act := func(fp string) alertlife.Action {
		clock = clock.Add(time.Minute)
		return alertlife.Action{Key: alertlife.AlertKey(rid, "2026-11", fp), Actor: "ops@acme", Note: "booked", At: clock}
	}

	_, err = alertlife.ResolveCheckedRun(ctx, store, act("a"), found(alertlife.Outcome{Fingerprint: "a", Amount: "-1"}, alertlife.Outcome{Fingerprint: "b", Amount: "-2"}), 3, alertlife.Run{})
	require.ErrorIs(t, err, alertlife.ErrStillFailing)
	_, err = alertlife.ResolveCheckedRun(ctx, store, act("a"), found(alertlife.Outcome{Fingerprint: "a", Passed: true}, alertlife.Outcome{Fingerprint: "b", Amount: "-2"}), 3, alertlife.Run{})
	require.NoError(t, err)
	assert.Equal(t, alertlife.ResolutionManual, load("a").Fields[alertlife.FieldResolution])

	exp := clock.Add(10 * time.Minute)
	_, err = alertlife.Accept(ctx, store, act("b"), alertlife.AcceptOptions{Continuous: true, ExpiresAt: &exp, Limit: "-5"})
	require.NoError(t, err)
	assert.Equal(t, "-5", load("b").Fields[alertlife.FieldAcceptLimit], "the ceiling is stored on the alert")
	n, err := alertlife.ExpireAcceptances(ctx, store, rid, clock.Add(time.Hour), 3)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	b := load("b")
	assert.Equal(t, alertlife.StatusOpen, b.Fields[alertlife.FieldStatus])
	assert.Equal(t, map[string]int64{"OPEN": 1}, b.Balances, "the checked resolution was a real evaluation: b failed once more")
	assert.Equal(t, int64(2), occurrences(b))
}

// TestIntegration_Discover reads the protocol and the cluster policy before
// anything else.
func TestIntegration_Discover(t *testing.T) {
	store, _, _ := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	d, err := store.Discover(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "40", d.ProtocolVersion)
	assert.Positive(t, d.Limits.ValueBytes)
	assert.Positive(t, d.Limits.EntriesPerEntity)
	t.Logf("ledger %s: %+v", d.ServerVersion, d.Limits)
}

// TestIntegration_ReconOversizedEvidenceCommits: an evaluation whose outcomes
// carry 40 KB of evidence each commits on the reconciliation chart: the
// planner truncates the evidence below the Ledger's 16 KiB per value, instead
// of the batch failing the metadata limit and the control failing silently.
func TestIntegration_ReconOversizedEvidenceCommits(t *testing.T) {
	store, _, _ := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	ctx := t.Context()
	rid := uuid.NewString()
	_, err := rulelife.Create(ctx, store, rid, map[string]string{"template": "balance_bounds"}, uuid.NewString(), nil)
	require.NoError(t, err)
	big := `{"residual":"-50","rows":"` + strings.Repeat("x", 40_000) + `"}`
	var outcomes []alertlife.Outcome
	for _, fp := range []string{"usd", "eur", "gbp", "chf"} {
		outcomes = append(outcomes, alertlife.Outcome{Fingerprint: fp, Amount: "-50", Extra: map[string]string{alertlife.FieldEvidence: big}})
	}
	sum, err := alertlife.Evaluate(ctx, store, alertlife.Run{RuleID: rid, Period: "2026-11", At: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC), Trigger: "manual"},
		func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) { return outcomes, nil }, 3)
	require.NoError(t, err)
	assert.Equal(t, 4, sum.Opened)
	snap, err := store.Load(ctx, alertlife.AlertKey(rid, "2026-11", "usd"))
	require.NoError(t, err)
	assert.Contains(t, snap.Get(alertlife.AlertKey(rid, "2026-11", "usd")).Fields[alertlife.FieldEvidence], `"evidenceTruncated":true`)
}

// TestIntegration_ABusyPeriodFitsOneCommand: an evaluation commits as one
// batch, and the Ledger counts its metadata limit per command over the whole
// batch. A busy period, 200 alerts that fail again with 4 KB of evidence each,
// used to plan more than 1 MiB under both caps: the Ledger refused it on
// every run, so nothing moved in the period. The planner now records the
// occurrences that fit and lets the others wait, and alert writes past the
// budget open alert.cap instead of being refused.
func TestIntegration_ABusyPeriodFitsOneCommand(t *testing.T) {
	store, _, _ := newStore(t, ledgerstate.Recon{}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_STRICT)
	ctx := t.Context()
	rid := uuid.NewString()
	_, err := rulelife.Create(ctx, store, rid, map[string]string{"template": "balance_bounds"}, uuid.NewString(), nil)
	require.NoError(t, err)
	// Each outcome carries its evidence and 20 labels, as a fan-out rule's do.
	labels := map[string]string{}
	for i := range 20 {
		labels[fmt.Sprintf("label%02d", i)] = strings.Repeat("v", 30)
	}
	lb, err := json.Marshal(labels)
	require.NoError(t, err)
	outcomes := func(n, evidence int) []alertlife.Outcome {
		ev := `{"residual":"-50","rows":"` + strings.Repeat("x", evidence) + `"}`
		out := make([]alertlife.Outcome, n)
		for i := range out {
			out[i] = alertlife.Outcome{Fingerprint: fmt.Sprintf("asset:CUR%03d/2", i), Amount: "-50", Extra: map[string]string{
				alertlife.FieldEvidence: ev, "labels": string(lb),
			}}
		}
		return out
	}
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	evaluate := func(outs []alertlife.Outcome) alertlife.Summary {
		t.Helper()
		at = at.Add(time.Minute)
		sum, err := alertlife.Evaluate(ctx, store, alertlife.Run{RuleID: rid, Period: "continuous", At: at, Trigger: "manual"},
			func(context.Context, controlstate.Entry, []string) ([]alertlife.Outcome, error) { return outs, nil }, 3)
		require.NoError(t, err)
		require.NoError(t, sum.Failure, "the batch is not refused")
		return sum
	}

	// 200 new failures with 4 KB of evidence: past the budget, alert.cap.
	sum := evaluate(outcomes(200, 4000))
	assert.True(t, sum.Capped)
	assert.Equal(t, alertlife.VerdictFail, sum.Verdict)

	// The same 200 alerts open with a small evidence, then fail again with
	// 4 KB each: the occurrences that fit are recorded, the others wait.
	sum = evaluate(outcomes(200, 100))
	require.False(t, sum.Capped)
	require.Equal(t, 200, sum.Opened)
	sum = evaluate(outcomes(200, 4000))
	assert.Equal(t, alertlife.VerdictFail, sum.Verdict)
	assert.Equal(t, 200, sum.Occurred)
	assert.Positive(t, sum.Skipped)
	assert.Less(t, sum.Skipped, 200)
}

// occurrences reads the count of an alert.
func occurrences(e controlstate.Entry) int64 {
	n, _ := strconv.ParseInt(e.Fields[alertlife.FieldOccurrences], 10, 64)
	return n
}
