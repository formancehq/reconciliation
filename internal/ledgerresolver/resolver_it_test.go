//go:build it

package ledgerresolver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	"github.com/formancehq/reconciliation/internal/ledgerresolver"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/templates"
)

// TestIntegration_ResolverServesATemplate runs a template through the
// resolver the service wires in production (api.provideResolvers): a ledger
// source aggregates postings, a metadata source sums a key across accounts,
// and the create-time guard checks each query. The two agree, then a new
// statement makes them disagree.
func TestIntegration_ResolverServesATemplate(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	addr := os.Getenv("RECON_LEDGER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8888"
	}
	client, err := ledger.NewClient(addr, nil)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	name := "recon-it-resolver-" + uuid.NewString()
	defer func() { _ = ledgertest.DeleteLedger(context.Background(), client, name) }()
	require.NoError(t, ledgertest.CreateLedger(ctx, client, name, []*commonpb.SetMetadataFieldTypeCommand{{
		TargetType: commonpb.TargetType_TARGET_TYPE_ACCOUNT,
		Key:        "closingBalance",
		Type:       commonpb.MetadataType_METADATA_TYPE_INT64,
	}}, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))

	run := uuid.NewString()
	held, statement := "held:"+run, "statement:"+run
	_, err = client.Apply(ctx, &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: name,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{
			Postings: []*commonpb.Posting{{Source: "world", Destination: held, Amount: commonpb.NewUint256FromUint64(1500), Asset: "USD/2"}},
		}}},
	}}})
	require.NoError(t, err)
	closing := func(v int64) {
		require.NoError(t, ledgertest.SaveAccountMetadataValues(ctx, client, name, statement,
			map[string]*commonpb.MetadataValue{"closingBalance": {Type: &commonpb.MetadataValue_IntValue{IntValue: v}}}))
	}
	closing(1500)

	resolver := ledgerresolver.New(ledger.NewReader(client))
	resolvers := engine.Resolvers{Ledger: resolver}
	eng, err := engine.New(resolvers, engine.DefaultLimits)
	require.NoError(t, err)
	ev, err := templates.DefaultRegistry().Get(models.TemplateSourceConsensus)
	require.NoError(t, err)
	spec := json.RawMessage(fmt.Sprintf(`{"sources":[
		{"id":"ledger","ledger":%[1]q,"query":{"$match":{"address":%[2]q}},"asset":"USD/2"},
		{"id":"statement","kind":"account_metadata","ledger":%[1]q,"query":{"$match":{"address":%[3]q}},"metadataKey":"closingBalance","asset":"USD/2"}
	]}`, name, held, statement))
	require.NoError(t, ev.Validate(spec))

	queries, err := ev.Queries(spec)
	require.NoError(t, err)
	for _, q := range queries {
		require.NoError(t, resolver.ValidateQuery(ctx, q.Ledger, q.Query), "the create-time guard accepts %s", q.Query)
	}
	require.Error(t, resolver.ValidateQuery(ctx, "recon-it-missing-"+run, queries[0].Query), "a missing ledger is refused at create time")

	passed := func(c *assert.CollectT) bool {
		out, err := ev.Evaluate(ctx, spec, eng, resolvers, engine.EvalInput{})
		if !assert.NoError(c, err) || !assert.Len(c, out, 1) {
			return false
		}
		return out[0].Passed
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.True(c, passed(c), "1,500 held, 1,500 on the statement")
	}, 10*time.Second, 50*time.Millisecond)

	closing(1400)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.False(c, passed(c), "the statement says 1,400")
	}, 10*time.Second, 50*time.Millisecond)

	accounts, err := resolver.ListAccounts(ctx, name, queries[1].Query, 1)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Equal(t, statement, accounts[0].Address)
	require.Equal(t, name, accounts[0].Ledger)
}

// TestIntegration_AccountDifferences runs account_differences through the
// resolver the service wires in production, on a book with a positive, a
// negative, a zero and an unreadable account. The create-time guard refuses
// the rule until the ledger has its account-asset index.
func TestIntegration_AccountDifferences(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	addr := os.Getenv("RECON_LEDGER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8888"
	}
	client, err := ledger.NewClient(addr, nil)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	name := "recon-it-accounts-" + uuid.NewString()
	defer func() { _ = ledgertest.DeleteLedger(context.Background(), client, name) }()
	require.NoError(t, ledgertest.CreateLedger(ctx, client, name, []*commonpb.SetMetadataFieldTypeCommand{{
		TargetType: commonpb.TargetType_TARGET_TYPE_ACCOUNT, Key: "status", Type: commonpb.MetadataType_METADATA_TYPE_STRING,
	}}, map[string]*commonpb.AccountType{
		"batch": {Name: "batch", Pattern: "batch:{id}", Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_EPHEMERAL},
	}, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	require.NoError(t, client.CreateIndex(ctx, name, &servicepb.CreateIndexRequest{Id: commonpb.AccountMetadataIndexID("status")}))

	// book credits and debits an account, then tags it, in one request.
	post := func(from, to string, amount uint64, asset string) *servicepb.Request {
		return &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
			Ledger: name,
			Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{
				Force:    true,
				Postings: []*commonpb.Posting{{Source: from, Destination: to, Amount: commonpb.NewUint256FromUint64(amount), Asset: asset}},
			}}},
		}}}
	}
	book := func(account string, in, out uint64, metadata map[string]string) {
		t.Helper()
		values := map[string]*commonpb.MetadataValue{"status": {Type: &commonpb.MetadataValue_StringValue{StringValue: "completed"}}}
		for k, v := range metadata {
			values[k] = &commonpb.MetadataValue{Type: &commonpb.MetadataValue_StringValue{StringValue: v}}
		}
		_, err := client.Apply(ctx, post("world", account, in, "EUR/2"), post(account, "bank", out, "EUR/2"),
			ledgertest.AddMetadataRequest(name, account, values))
		require.NoError(t, err)
	}
	book("batch:more", 1_000_000, 997_500, map[string]string{"reportedAmount": "1000000", "network": "visa"})
	book("batch:less", 1_000_000, 1_002_500, map[string]string{"reportedAmount": "1000000"})
	book("batch:within", 1_000_000, 999_000, map[string]string{"reportedAmount": "1000000"})
	book("batch:unreadable", 1_000_000, 999_999, map[string]string{"reportedAmount": "10000.00"})
	book("batch:settled", 1_000_000, 1_000_000, map[string]string{"reportedAmount": "1000000"})
	book("kept", 500, 500, nil) // NORMAL: it keeps its volume at zero
	_, err = client.Apply(ctx, post("world", "batch:other", 5, "USD/2"), ledgertest.AddMetadataRequest(name, "batch:other",
		map[string]*commonpb.MetadataValue{"status": {Type: &commonpb.MetadataValue_StringValue{StringValue: "completed"}}}))
	require.NoError(t, err)

	resolver := ledgerresolver.New(ledger.NewReader(client))
	resolvers := engine.Resolvers{Ledger: resolver}
	eng, err := engine.New(resolvers, engine.DefaultLimits)
	require.NoError(t, err)
	ev, err := templates.DefaultRegistry().Get(models.TemplateAccountDifferences)
	require.NoError(t, err)
	const query = `{"$and":[{"$or":[{"$match":{"address":"batch:*"}},{"$match":{"address":"kept"}}]},{"$match":{"metadata[status]":"completed"}}]}`
	specOf := func(limit, extra string) json.RawMessage {
		t.Helper()
		spec := json.RawMessage(fmt.Sprintf(`{"accounts":{"id":"batches","ledger":%q,"query":%s,"asset":"EUR/2"},"limit":%s,"contextKeys":["network"]%s}`, name, query, limit, extra))
		require.NoError(t, ev.Validate(spec))
		return spec
	}

	sources, err := ev.Queries(specOf(`{"min":"-500","max":"500"}`, ""))
	require.NoError(t, err)
	require.Len(t, sources, 1)
	guard := func() error {
		return resolver.ValidateHoldingsQuery(ctx, sources[0].Ledger, sources[0].Query, sources[0].Asset)
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.NoError(c, resolver.ValidateQuery(ctx, name, sources[0].Query), "the rule's own query is ready")
	}, 15*time.Second, 50*time.Millisecond)
	missing := guard()
	require.ErrorIs(t, missing, ledger.ErrQueryIndex, "no account-asset index yet")
	t.Logf("without the account-asset index: %v", missing)
	require.NoError(t, client.CreateIndex(ctx, name, &servicepb.CreateIndexRequest{Id: &commonpb.IndexID{Kind: &commonpb.IndexID_AccountBuiltin{
		AccountBuiltin: commonpb.AccountBuiltinIndex_ACCT_BUILTIN_INDEX_ASSET,
	}}}))
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.NoError(c, guard()) }, 15*time.Second, 50*time.Millisecond)

	evaluate := func(spec json.RawMessage) templates.Outcome {
		t.Helper()
		out, err := ev.Evaluate(ctx, spec, eng, resolvers, engine.EvalInput{})
		require.NoError(t, err)
		require.Len(t, out, 1)
		return out[0]
	}
	figures := func(o templates.Outcome) []any {
		e := o.Evidence
		return []any{e["accountsRead"], e["accountsZero"], e["accountsWithin"], e["accountsAbove"], e["accountsUnreadable"],
			e["withinPositive"], e["withinNegative"], e["abovePositive"], e["aboveNegative"]}
	}

	// The settled EPHEMERAL batch is not read, and a batch in another asset
	// neither.
	metadata := evaluate(specOf(`{"bps":10,"of":"reportedAmount"}`, ""))
	require.Equal(t, []any{5, 1, 1, 3, 1, "1000", "0", "2501", "-2500"}, figures(metadata))
	require.False(t, metadata.Passed)
	listed := map[string]string{}
	for _, a := range metadata.Accounts {
		listed[a.Account] = a.Balance + " " + a.Reason
	}
	require.Equal(t, map[string]string{
		"batch:more": "2500 over_limit", "batch:less": "-2500 over_limit", "batch:unreadable": "1 reported_amount_unreadable",
	}, listed)
	require.Equal(t, `(address ^= "batch:" or address == "kept") and metadata[status] == "completed" and has asset EUR/2`, metadata.Evidence["ledgerFilter"])

	// The total credited gives the same limits, and reads the fourth batch.
	require.Equal(t, []any{5, 1, 2, 2, 0, "1001", "0", "2500", "-2500"}, figures(evaluate(specOf(`{"bps":10,"ofVolume":"input"}`, ""))))
	require.Equal(t, []any{5, 1, 1, 3, 0, "1", "0", "3500", "-2500"}, figures(evaluate(specOf(`{"min":"-500","max":"500"}`, ""))))

	_, err = ev.Evaluate(ctx, specOf(`{"max":"0"}`, `,"maxAccountsScanned":4`), eng, resolvers, engine.EvalInput{})
	require.ErrorContains(t, err, "matched more than 4 accounts", "over the budget is an error")

	// Written off, the two differences leave the read that follows at once.
	_, err = client.Apply(ctx, post("batch:more", "losses", 2500, "EUR/2"), post("losses", "batch:less", 2500, "EUR/2"))
	require.NoError(t, err)
	require.Equal(t, []any{3, 1, 1, 1, 0, "1", "0", "1000", "0"}, figures(evaluate(specOf(`{"min":"-500","max":"500"}`, ""))))

	// One alert per account. The two written-off batches are EPHEMERAL accounts
	// drained to zero: the query no longer returns them, and a read of their
	// exact address finds no funds, so their alerts resolve. A batch with funds
	// that the query does not select gives no outcome: its alert resolves as
	// not_reported.
	_, err = client.Apply(ctx, post("world", "batch:untagged", 700, "EUR/2"))
	require.NoError(t, err)
	perAccount := specOf(`{"min":"-500","max":"500"}`, `,"alertPer":"account"`)
	fp := func(address string) string { return "ledger:" + name + "|asset:EUR/2|account:" + address }
	out, err := ev.Evaluate(ctx, perAccount, eng, resolvers, engine.EvalInput{
		Active: []string{fp("batch:less"), fp("batch:more"), fp("batch:untagged"), fp("batch:within")},
	})
	require.NoError(t, err)
	got := map[string]templates.Outcome{}
	for _, o := range out {
		got[o.Fingerprint] = o
	}
	require.True(t, got["accounts:batches|asset:EUR/2"].Summary)
	require.False(t, got[fp("batch:within")].Passed, "1,000 is above 500")
	for _, drained := range []string{"batch:more", "batch:less"} {
		require.True(t, got[fp(drained)].Passed, drained)
		t.Logf("%s read by its address: found=%v", drained, got[fp(drained)].Evidence["found"])
	}
	require.NotContains(t, got, fp("batch:untagged"))
}
