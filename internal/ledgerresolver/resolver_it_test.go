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
