package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/engine"
)

const batchQuery = `{"$match":{"address":"batch:*"}}`

func holding(address string, in, out int64, metadata map[string]string) engine.Holding {
	return engine.Holding{Address: address, Input: big.NewInt(in), Output: big.NewInt(out), Metadata: metadata}
}

func batches(limit AccountLimit) AccountDifferencesSpec {
	return AccountDifferencesSpec{
		Accounts: V2NamedSource{ID: "batches", Ledger: "books", Query: json.RawMessage(batchQuery), Asset: "EUR/2"},
		Limit:    limit,
	}
}

func evaluateBatches(t *testing.T, spec AccountDifferencesSpec, accounts ...engine.Holding) Outcome {
	t.Helper()
	ev, raw := NewAccountDifferences(), mustJSON(t, spec)
	require.NoError(t, ev.Validate(raw))
	eng, resolvers := newTestEngine(t, &fakeLedger{holdings: map[string][]engine.Holding{"books|" + batchQuery + "|EUR/2": accounts}})
	out, err := ev.Evaluate(t.Context(), raw, eng, resolvers, engine.EvalInput{})
	require.NoError(t, err)
	require.Len(t, out, 1, "one outcome per rule, whatever the number of accounts")
	return out[0]
}

// The rows of an answer: the accounts above their limit, the largest
// difference first on either side, with their context.
func TestAccountDifferences_ListedAccounts(t *testing.T) {
	t.Parallel()
	bps := int64(10)
	spec := batches(AccountLimit{Bps: &bps, Of: "reportedAmount"})
	spec.ContextKeys = []string{"network", "note", "empty"}
	long := strings.Repeat("é", 65) // 130 bytes
	out := evaluateBatches(t, spec,
		holding("batch:a", 10, 0, map[string]string{"reportedAmount": "1999", "network": "visa", "empty": ""}),
		holding("batch:b", 0, 70, map[string]string{"note": long, "network": "cb"}),
		holding("batch:c", 10, 0, map[string]string{"reportedAmount": "-5"}),
		holding("batch:d", 1, 0, map[string]string{"reportedAmount": "1000"}),
	)
	require.False(t, out.Passed)
	got, err := json.Marshal(out.Accounts)
	require.NoError(t, err)
	require.JSONEq(t, `[
		{"account":"batch:b","asset":"EUR/2","balance":"-70","state":"above","reason":"reported_amount_unreadable",
		 "context":{"network":{"value":"cb"},"note":{"value":"`+strings.Repeat("é", 64)+`","cut":true},"empty":{"missing":true}}},
		{"account":"batch:a","asset":"EUR/2","balance":"10","state":"above","reason":"over_limit","reported":"1999","limitApplied":"1",
		 "context":{"network":{"value":"visa"},"note":{"missing":true},"empty":{"value":""}}},
		{"account":"batch:c","asset":"EUR/2","balance":"10","state":"above","reason":"over_limit","reported":"-5","limitApplied":"0",
		 "context":{"network":{"missing":true},"note":{"missing":true},"empty":{"missing":true}}}
	]`, string(got))
	evidence, err := json.Marshal(out.Evidence)
	require.NoError(t, err)
	require.NotContains(t, string(evidence), "batch:", "the evidence goes to the alert, which names no account")
}

func TestAccountDifferences_ListsAtMostFifty(t *testing.T) {
	t.Parallel()
	accounts := make([]engine.Holding, 0, 60)
	for i := range 60 {
		accounts = append(accounts, holding(fmt.Sprintf("batch:%02d", i), int64(i+1), 0, nil))
	}
	out := evaluateBatches(t, batches(AccountLimit{Min: "0", Max: "0"}), accounts...)
	require.Len(t, out.Accounts, 50)
	require.Equal(t, "batch:59", out.Accounts[0].Account, "the largest first")
	require.Equal(t, 60, out.Evidence["accountsAbove"], "the figures count them all")
}

// The evidence keeps a fixed size: a filter too long to fit is left out, since
// a cut one would select other accounts.
func TestAccountDifferences_LongFilterIsLeftOut(t *testing.T) {
	t.Parallel()
	for size, kept := range map[int]bool{maxFilterEvidenceBytes: true, maxFilterEvidenceBytes + 1: false} {
		raw := mustJSON(t, batches(AccountLimit{Max: "0"}))
		eng, resolvers := newTestEngine(t, &filterLedger{filter: strings.Repeat("x", size)})
		out, err := NewAccountDifferences().Evaluate(t.Context(), raw, eng, resolvers, engine.EvalInput{})
		require.NoError(t, err)
		_, present := out[0].Evidence["ledgerFilter"]
		require.Equal(t, kept, present)
		encoded, err := json.Marshal(out[0].Evidence)
		require.NoError(t, err)
		require.Less(t, len(encoded), 4<<10)
	}
}

// The rule's own budget replaces the engine's only when it is lower.
func TestAccountDifferences_Budget(t *testing.T) {
	t.Parallel()
	lower, higher := 7, 20_000
	for want, set := range map[int]*int{100: nil, 7: &lower, 101: &higher} {
		spec := batches(AccountLimit{Max: "0"})
		spec.MaxAccountsScanned = set
		ledger := &budgetLedger{}
		limits := engine.DefaultLimits
		if limits.MaxAccountsScanned = want; set == &lower {
			limits.MaxAccountsScanned = 100
		}
		resolvers := engine.Resolvers{Ledger: ledger}
		eng, err := engine.New(resolvers, limits)
		require.NoError(t, err)
		_, err = NewAccountDifferences().Evaluate(t.Context(), mustJSON(t, spec), eng, resolvers, engine.EvalInput{})
		require.ErrorIs(t, err, errRead, "a failed read fails the run")
		require.Equal(t, want, ledger.limit)
	}
}

type filterLedger struct {
	fakeLedger
	filter string
}

func (l *filterLedger) ListHoldings(_ context.Context, _ string, _ json.RawMessage, _ string, _ int) (engine.Holdings, error) {
	return engine.Holdings{Filter: l.filter}, nil
}

var errRead = errors.New("read")

type budgetLedger struct {
	fakeLedger
	limit int
}

func (l *budgetLedger) ListHoldings(_ context.Context, _ string, _ json.RawMessage, _ string, limit int) (engine.Holdings, error) {
	l.limit = limit
	return engine.Holdings{}, errRead
}

// TestProperty_AccountDifferences checks the template against the documented
// definition, written apart with rationals: each account alone, zero always
// within, |balance| <= |reported| * bps / 10000, and totals by sign.
func TestProperty_AccountDifferences(t *testing.T) {
	t.Parallel()
	r := propRand(7)
	for i := range propCases(10_000) {
		limit := AccountLimit{}
		relative := r.IntN(2) == 0
		bps := int64(r.IntN(10_001))
		lo, hi := new(big.Int).Neg(new(big.Int).Abs(randSigned(r, 40))), new(big.Int).Abs(randSigned(r, 40))
		switch side := r.IntN(3); {
		case relative:
			limit.Bps = &bps
			if side == 0 {
				limit.Of = "reported"
			} else {
				limit.OfVolume = []string{"", volumeInput, volumeOutput}[side]
			}
		case side == 0:
			limit.Min = lo.String()
		case side == 1:
			limit.Max = hi.String()
		default:
			limit.Min, limit.Max = lo.String(), hi.String()
		}

		var accounts []engine.Holding
		want := map[string]any{}
		counts := map[string]int{}
		totals := map[string]*big.Int{"withinPositive": new(big.Int), "withinNegative": new(big.Int), "abovePositive": new(big.Int), "aboveNegative": new(big.Int)}
		var above []string
		for n := range r.IntN(6) {
			balance, reported := randSigned(r, 40), randSigned(r, 60)
			h := engine.Holding{Address: fmt.Sprintf("batch:%d", n), Output: new(big.Int).Abs(randSigned(r, 60)), Metadata: map[string]string{"reported": reported.String()}}
			unreadable := false
			edge := r.IntN(3) == 0 // put the balance on its limit, or one unit off
			off := big.NewInt(int64(r.IntN(3) - 1))
			if !relative && edge {
				balance = new(big.Int).Add([]*big.Int{lo, hi}[r.IntN(2)], off)
			}
			if limit.Of != "" && edge {
				balance = new(big.Int).Mul(new(big.Int).Abs(reported), big.NewInt(bps))
				balance.Quo(balance, big.NewInt(10_000)).Add(balance, off)
			}
			if limit.Of != "" && r.IntN(5) == 0 {
				h.Metadata["reported"], unreadable = []string{"", "12.5", "0x10", "ten"}[r.IntN(4)], true
			}
			if balance.Sign() < 0 && h.Output.CmpAbs(balance) < 0 {
				h.Output.Neg(balance)
			}
			h.Input = new(big.Int).Add(h.Output, balance)
			accounts = append(accounts, h)

			counts["accountsRead"]++
			if balance.Sign() == 0 {
				counts["accountsOk"]++
				continue
			}
			var within bool
			switch {
			case relative && unreadable:
				counts["accountsUnreadable"]++
			case relative:
				base := map[string]*big.Int{"": reported, volumeInput: h.Input, volumeOutput: h.Output}[limit.OfVolume]
				most := new(big.Rat).Mul(new(big.Rat).SetInt(new(big.Int).Abs(base)), big.NewRat(bps, 10_000))
				within = new(big.Rat).SetInt(new(big.Int).Abs(balance)).Cmp(most) <= 0
			default:
				within = (limit.Min == "" || balance.Cmp(lo) >= 0) && (limit.Max == "" || balance.Cmp(hi) <= 0)
			}
			side, sign := "within", "Positive"
			if !within {
				side = "above"
				above = append(above, h.Address)
			}
			if balance.Sign() < 0 {
				sign = "Negative"
			}
			counts[map[string]string{"within": "accountsOk", "above": "accountsAbove"}[side]]++
			if within {
				counts["accountsWithin"]++
			}
			totals[side+sign].Add(totals[side+sign], balance)
		}
		for _, k := range []string{"accountsRead", "accountsOk", "accountsWithin", "accountsAbove", "accountsUnreadable"} {
			want[k] = counts[k]
		}
		for k, v := range totals {
			want[k] = v.String()
		}

		name := fmt.Sprintf("case %d (seed %#x): %s", i, propSeed, mustJSON(t, limit))
		out := evaluateBatches(t, batches(limit), accounts...)
		for k, v := range want {
			require.Equal(t, v, out.Evidence[k], "%s: %s", name, k)
		}
		require.Equal(t, len(above) == 0, out.Passed, name)
		var listed []string
		for _, a := range out.Accounts {
			listed = append(listed, a.Account)
		}
		slices.Sort(listed)
		require.Equal(t, above, listed, name)
	}
}
