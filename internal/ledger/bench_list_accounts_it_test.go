//go:build it

package ledger

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// TestIntegration_BenchListAccounts measures what an account_metadata source
// pays to read its accounts: the page size of the stream, and the per-asset
// balances accountFromProto derives from every account although that source
// only sums a metadata value.
//
// RECON_BENCH_ACCOUNTS accounts (10000) each hold two assets and an indexed
// INT64 metadata value. Each point is the median of RECON_BENCH_REPS reads (10).
// Run with RECON_BENCH=1.
func TestIntegration_BenchListAccounts(t *testing.T) {
	if os.Getenv("RECON_BENCH") == "" {
		t.Skip("set RECON_BENCH=1")
	}
	accounts, reps := benchEnv("RECON_BENCH_ACCOUNTS", 10000), benchEnv("RECON_BENCH_REPS", 10)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	client, err := NewClient(itAddr(), nil)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	ledgerName := "recon-bench-accounts-" + uuid.NewString()
	defer func() { _ = ledgertest.DeleteLedger(context.Background(), client, ledgerName) }()
	require.NoError(t, ledgertest.CreateLedger(ctx, client, ledgerName,
		[]*commonpb.SetMetadataFieldTypeCommand{{
			TargetType: commonpb.TargetType_TARGET_TYPE_ACCOUNT,
			Key:        "n",
			Type:       commonpb.MetadataType_METADATA_TYPE_INT64,
		}},
		nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	require.NoError(t, client.CreateIndex(ctx, ledgerName,
		&servicepb.CreateIndexRequest{Id: commonpb.AccountMetadataIndexID("n")}))

	const batch = 200
	seedStart := time.Now()
	for from := 0; from < accounts; from += batch {
		var reqs []*servicepb.Request
		for i := from; i < min(from+batch, accounts); i++ {
			addr := fmt.Sprintf("bench:%06d", i)
			reqs = append(reqs, mintRequest(ledgerName, addr), ledgertest.AddMetadataRequest(ledgerName, addr,
				map[string]*commonpb.MetadataValue{"n": {Type: &commonpb.MetadataValue_IntValue{IntValue: int64(i)}}}))
		}
		_, err := client.Apply(ctx, reqs...)
		require.NoError(t, err, "seed from %d", from)
	}
	t.Logf("seeded %d accounts in %s", accounts, time.Since(seedStart).Round(time.Millisecond))

	query := []byte(`{"$and":[{"$match":{"address":"bench:*"}},{"$exists":{"metadata[n]":true}}]}`)
	filter, err := schemaFilter(query)
	require.NoError(t, err)

	read := func(size int) (all []*commonpb.Account, pages int) {
		var cursor string
		for {
			page, next, err := client.ListAccountsPage(ctx, ledgerName, filter, cursor, size)
			require.NoError(t, err)
			all, pages = append(all, page...), pages+1
			if next == "" {
				return all, pages
			}
			cursor = next
		}
	}
	// The index catches up with the writes: wait until every account is listed.
	require.Eventually(t, func() bool { got, _ := read(1000); return len(got) == accounts }, 5*time.Minute, time.Second)

	for _, size := range []int{200, 1000} {
		var times []time.Duration
		var pages int
		for range reps {
			start := time.Now()
			got, n := read(size)
			times = append(times, time.Since(start))
			require.Len(t, got, accounts)
			pages = n
		}
		t.Logf("page size %4d: %3d pages, median %s, min %s", size, pages, median(times), slices.Min(times))
	}

	all, _ := read(1000)
	project := func(withBalances bool) time.Duration {
		var times []time.Duration
		for range reps {
			start := time.Now()
			out := make([]Account, 0, len(all))
			for _, a := range all {
				p := Account{Address: a.GetAddress(), Ledger: ledgerName, Metadata: commonpb.MetadataToMap(a.GetMetadata())}
				if withBalances {
					p.Balances = commonpb.BalancesByAsset(a)
				}
				out = append(out, p)
			}
			times = append(times, time.Since(start))
			require.Len(t, out, accounts)
		}
		return median(times)
	}
	with, without := project(true), project(false)
	t.Logf("projection of %d accounts: with balances %s, without %s", accounts, with, without)
}

func mintRequest(ledgerName, account string) *servicepb.Request {
	posting := func(asset string, amount uint64) *commonpb.Posting {
		return &commonpb.Posting{Source: "world", Destination: account, Amount: commonpb.NewUint256FromUint64(amount), Asset: asset}
	}
	return &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: ledgerName,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{
			CreateTransaction: &servicepb.CreateTransactionPayload{Postings: []*commonpb.Posting{posting("USD/2", 100), posting("EUR/2", 200)}},
		}},
	}}}
}

func schemaFilter(query []byte) (*commonpb.QueryFilter, error) {
	return schema.TranslateQuery(query, dataLedgerLeaf)
}

func benchEnv(name string, def int) int {
	var v int
	if _, err := fmt.Sscan(os.Getenv(name), &v); err != nil || v <= 0 {
		return def
	}
	return v
}

func median(d []time.Duration) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[len(s)/2]
}
