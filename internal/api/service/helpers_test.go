package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/templates"
)

// orchestrationLedger serves per-ledger aggregate balances, keyed by ledger
// name, so a ledger-to-ledger parity rule reads a distinct balance for each
// side. Tests change the balances between evaluations to drive the alerts.
type orchestrationLedger struct {
	balances map[string]map[string]*big.Int // ledger → asset → amount
	holdings []engine.Holding               // what the rule's query returns, an error when nil
	// cells are the accounts an exact read ("$or" of addresses) returns.
	cells   map[string]engine.Holding
	failErr error
}

func (f *orchestrationLedger) AggregateBalance(_ context.Context, ledger string, _ json.RawMessage) (map[string]*big.Int, error) {
	if f.failErr != nil {
		return nil, f.failErr
	}
	out := map[string]*big.Int{}
	for k, v := range f.balances[ledger] {
		out[k] = new(big.Int).Set(v)
	}
	return out, nil
}

func (f *orchestrationLedger) ListHoldings(_ context.Context, _ string, query json.RawMessage, _ string, _ int) (engine.Holdings, error) {
	if f.holdings == nil {
		return engine.Holdings{}, errors.New("no holdings")
	}
	var exact struct {
		Or []struct {
			Match struct {
				Address string `json:"address"`
			} `json:"$match"`
		} `json:"$or"`
	}
	if json.Unmarshal(query, &exact) == nil && exact.Or != nil {
		var out []engine.Holding
		for _, m := range exact.Or {
			if h, ok := f.cells[m.Match.Address]; ok {
				out = append(out, h)
			}
		}
		return engine.Holdings{Accounts: out}, nil
	}
	return engine.Holdings{Accounts: f.holdings}, nil
}

func (f *orchestrationLedger) ListAccounts(context.Context, string, json.RawMessage, int) ([]engine.Account, error) {
	return nil, errors.New("ListAccounts not implemented")
}

// paritySpec builds a two-source parity check, abs(left - right) <=
// tolerance per asset, as a balance_equation with two wildcard sources.
func paritySpec(t *testing.T, leftLedger, rightLedger, query string, tol map[string]int64) json.RawMessage {
	t.Helper()
	tolerances := templates.Tolerances{}
	for asset, v := range tol {
		tolerances[asset] = strconv.FormatInt(v, 10)
	}
	spec := templates.BalanceEquationSpec{
		Sources: []templates.V2NamedSource{
			{ID: "left", Ledger: leftLedger, Query: json.RawMessage(query), Asset: templates.AssetWildcard},
			{ID: "right", Ledger: rightLedger, Query: json.RawMessage(query), Asset: templates.AssetWildcard},
		},
		Terms: []templates.BalanceEquationTerm{
			{Source: "left", Coefficient: 1},
			{Source: "right", Coefficient: -1},
		},
		Tolerances: tolerances,
	}
	b, err := json.Marshal(spec)
	require.NoError(t, err)
	return b
}

// newPortOn builds a PortService on a fresh in-memory control state, reading
// the given ledger.
func newPortOn(t *testing.T, l engine.LedgerResolver) (*PortService, *memstate.Store) {
	t.Helper()
	cs := memstate.New()
	res := engine.Resolvers{Ledger: l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	return NewPortService(cs, eng, templates.DefaultRegistry(), res), cs
}

// requireNothingStored checks that the control state holds no record: no
// rule change, capture or alert transition was committed.
func requireNothingStored(t *testing.T, cs *memstate.Store) {
	t.Helper()
	for _, kind := range []string{"activity", "capture"} {
		recs, err := cs.Feed(context.Background(), kind, 0, 10)
		require.NoError(t, err)
		require.Empty(t, recs, "nothing is written")
	}
}

type retainedOutcomeEvidence struct {
	Asset            string `json:"asset"`
	Residual         string `json:"residual"`
	AbsoluteResidual string `json:"absoluteResidual"`
	Tolerance        string `json:"tolerance"`
}

type retainedOutcome struct {
	Fingerprint string                  `json:"fingerprint"`
	Passed      bool                    `json:"passed"`
	Evidence    retainedOutcomeEvidence `json:"evidence"`
}

func decodeRetainedOutcomes(t *testing.T, evidence json.RawMessage) []retainedOutcome {
	t.Helper()
	var outcomes []retainedOutcome
	require.NoError(t, json.Unmarshal(evidence, &outcomes))
	return outcomes
}

// A cron schedule's expression is validated at create time.
func TestCreateRuleRequest_Validate_CronSchedule(t *testing.T) {
	base := func() *CreateRuleRequest {
		return &CreateRuleRequest{Name: "r", TemplateKind: models.TemplateBalanceBounds, TemplateSpec: json.RawMessage(`{}`)}
	}
	cases := map[string]struct {
		sched   *models.Schedule
		wantErr bool
	}{
		"valid cron":         {&models.Schedule{Kind: models.ScheduleCron, Expr: "*/15 * * * *"}, false},
		"valid cron with tz": {&models.Schedule{Kind: models.ScheduleCron, Expr: "0 9 * * *", TZ: "America/New_York"}, false},
		"invalid cron expr":  {&models.Schedule{Kind: models.ScheduleCron, Expr: "not a cron"}, true},
		"cron without expr":  {&models.Schedule{Kind: models.ScheduleCron}, true},
		"on_demand skips":    {&models.Schedule{Kind: models.ScheduleOnDemand}, false},
		"nil schedule":       {nil, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := base()
			req.Schedule = tc.sched
			err := req.Validate()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// patchErr keeps the error of PatchRule, for a test that checks only that.
func patchErr(_ *models.Rule, err error) error { return err }

// holdingsAbove returns n accounts that each hold 10.00.
func holdingsAbove(n int) []engine.Holding {
	out := make([]engine.Holding, n)
	for i := range out {
		out[i] = engine.Holding{Address: fmt.Sprintf("batch:%04d", i), Input: big.NewInt(1000), Output: new(big.Int)}
	}
	return out
}
