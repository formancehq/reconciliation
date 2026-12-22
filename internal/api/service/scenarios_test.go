package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// TestRandomScenarios plays random lives of a few rules: evaluations, ticks,
// rule edits, what people do on alerts, balances that move, and other actions
// that land in the middle of each one. The store fails, loses an answer, or
// the process dies after a write. Whatever happened, the stored state must
// hold together, and a quiet evaluation must give what a few lines of
// arithmetic give.
//
// A scenario depends on its number alone, so a failure plays again with
// -run 'TestRandomScenarios/<number>$'. RECON_SCENARIOS plays more of them.
func TestRandomScenarios(t *testing.T) {
	n := 60
	if v := os.Getenv("RECON_SCENARIOS"); v != "" {
		var err error
		n, err = strconv.Atoi(v)
		require.NoError(t, err)
	}
	for i := range uint64(n) {
		t.Run(strconv.FormatUint(i, 10), func(t *testing.T) {
			t.Parallel()
			newScenario(t, memstate.New(), i).play(60)
		})
	}
}

// scenario is one random life. Every random choice comes from random, and no
// step depends on an ID, which differs on each run.
type scenario struct {
	t      *testing.T
	random *rand.Rand
	svc    *PortService
	cs     controlstate.Store // under the faults
	data   *scenarioData
	clock  time.Time
	rules  []uuid.UUID // in creation order, the deleted ones included
	trace  []string

	// quiet stops the faults and the concurrent actions.
	quiet bool
	// depth counts the actions under way, each inside the one before.
	depth int
	// died is the depth of the action whose process died: its next calls to the
	// store fail.
	died int
}

func newScenario(t *testing.T, cs controlstate.Store, seed uint64) *scenario {
	s := &scenario{
		t: t, random: rand.New(rand.NewPCG(seed, 7)), cs: cs, clock: time.Date(2026, 3, 27, 22, 0, 0, 0, time.UTC),
		data: &scenarioData{assets: map[string]int64{}, accounts: map[string]int64{}},
	}
	s.data.afterRead = func() {
		if !s.quiet && s.depth <= 2 && s.random.IntN(4) == 0 {
			s.step()
		}
	}
	s.svc = NewPortService(&faultyStore{Store: cs, s: s}, templates.DefaultRegistry(), s.data, WithPortClock(func() time.Time { return s.clock }))
	// The store's own limit, or a few alerts a batch.
	s.svc.batchEntries = []int{0, 20, 40}[seed%3]
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the last actions, nested ones first:\n%s", strings.Join(s.trace[max(0, len(s.trace)-25):], "\n"))
		}
	})
	return s
}

func (s *scenario) play(steps int) {
	for i := range steps {
		s.step()
		s.checkAlerts()
		if i%6 == 5 {
			s.settle()
			s.checkAlerts()
			s.checkCaptures()
		}
	}
}

// step does one random action, and records it in the trace.
func (s *scenario) step() {
	s.depth++
	defer func() {
		if s.died == s.depth {
			s.died = 0
		}
		s.depth--
	}()
	s.clock = s.clock.Add(time.Duration(s.random.IntN(90)) * time.Minute)

	ctx, die := s.t.Context(), s.random.IntN(100)
	if die < 6 && len(s.rules) < 4 {
		s.createRule(ctx)
		return
	}
	if die < 22 {
		s.moveBalances()
		return
	}
	if len(s.rules) == 0 {
		return
	}
	i := s.random.IntN(len(s.rules))
	id := s.rules[i]
	switch {
	case die < 45:
		_, err := s.svc.EvaluateRule(ctx, id, EvaluateRuleRequest{})
		s.did(err, "evaluate rule %d", i)
	case die < 52:
		outcome, err := s.svc.EvaluateScheduled(ctx, id, s.clock.Truncate(time.Hour))
		s.did(err, "tick of rule %d: %s", i, outcome)
	case die < 58:
		n, err := s.svc.ExpireAcceptances(ctx, id)
		s.did(err, "expire %d acceptances of rule %d", n, i)
	case die < 62:
		rule, err := s.svc.GetRule(ctx, id)
		if err == nil {
			limit := s.limit()
			_, err = s.svc.PatchRule(ctx, id, store.RulePatch{TemplateSpec: scenarioSpec(s.t, rule.TemplateKind, limit)})
			s.did(err, "limit of rule %d becomes %d", i, limit)
		}
	case die < 65:
		on := s.random.IntN(3) > 0
		_, err := s.svc.PatchRule(ctx, id, store.RulePatch{Enabled: &on})
		s.did(err, "rule %d enabled: %t", i, on)
	case die < 66:
		s.did(s.svc.DeleteRule(ctx, id), "delete rule %d", i)
	default:
		s.actOnAlert(ctx)
	}
}

func (s *scenario) did(err error, format string, args ...any) {
	s.trace = append(s.trace, fmt.Sprintf("%*s%s %s -> %v", 2*s.depth, "", s.clock.Format("01-02T15:04"), fmt.Sprintf(format, args...), err))
}

func (s *scenario) limit() int64 { return int64(s.random.IntN(3) * 100) }

func (s *scenario) createRule(ctx context.Context) {
	kind := []models.TemplateKind{models.TemplateBalanceBounds, models.TemplateAccountDifferences}[s.random.IntN(2)]
	period := []models.PeriodType{models.PeriodTypeContinuous, models.PeriodTypeContinuous, models.PeriodTypeDaily}[s.random.IntN(3)]
	limit := s.limit()
	rule, err := s.svc.CreateRule(ctx, &CreateRuleRequest{Name: "r", TemplateKind: kind, TemplateSpec: scenarioSpec(s.t, kind, limit), PeriodType: period})
	if err == nil {
		s.rules = append(s.rules, rule.ID)
	}
	s.did(err, "create a %s %s rule, limit %d", period, kind, limit)
}

func (s *scenario) moveBalances() {
	for range 1 + s.random.IntN(4) {
		v := int64(s.random.IntN(5) * 75)
		s.data.assets[scenarioAsset(s.random.IntN(scenarioItems))] = v
		account := fmt.Sprintf("a:%d", s.random.IntN(scenarioItems))
		s.data.accounts[account] = v - 50
		if s.random.IntN(6) == 0 {
			delete(s.data.accounts, account)
		}
	}
	s.data.down = s.random.IntN(12) == 0
	s.did(nil, "balances: %v %v, down: %t", s.data.assets, s.data.accounts, s.data.down)
}

// actOnAlert does what a person can do on one of the alerts, whatever its
// status, sometimes with an If-Match.
func (s *scenario) actOnAlert(ctx context.Context) {
	alerts := s.alerts(nil)
	if len(alerts) == 0 {
		return
	}
	e := alerts[s.random.IntN(len(alerts))]
	id, name := uuid.MustParse(e.Fields[alertlife.FieldID]), s.name(e)
	if s.random.IntN(3) == 0 {
		ctx = WithIfMatch(ctx, fmt.Sprintf(`"%d"`, e.Version))
	}
	switch s.random.IntN(6) {
	case 0:
		_, err := s.svc.AckAlert(ctx, id, &AckAlertRequest{Note: "n"})
		s.did(err, "acknowledge %s", name)
	case 1:
		_, err := s.svc.ResolveAlert(ctx, id, &ResolveAlertRequest{Note: "n"})
		s.did(err, "resolve %s", name)
	case 2, 3:
		req := &AcceptAlertRequest{Note: "n"}
		if rule, err := s.svc.GetRule(ctx, uuid.MustParse(e.Fields[alertlife.FieldRule])); err == nil && isContinuous(rule.PeriodType) {
			until := s.clock.Add(time.Duration(1+s.random.IntN(48)) * time.Hour)
			req.ExpiresAt = &until
		}
		if s.random.IntN(2) == 0 {
			req.Mode, req.MarginBps = alertlife.AcceptUpTo, 5000
		}
		_, err := s.svc.AcceptAlert(ctx, id, req)
		s.did(err, "accept %s %s", name, req.Mode)
	case 4:
		_, err := s.svc.SnoozeAlert(ctx, id, &SnoozeAlertRequest{Until: s.clock.Add(5 * time.Hour)})
		s.did(err, "snooze %s", name)
	case 5:
		_, err := s.svc.UnsnoozeAlert(ctx, id, &UnsnoozeAlertRequest{})
		s.did(err, "unsnooze %s", name)
	}
}

// alerts returns the stored alerts that match, in an order that does not
// depend on their IDs.
func (s *scenario) alerts(match controlstate.Match) []controlstate.Entry {
	entries, err := s.cs.List(context.Background(), rulelife.KindAlert, match)
	if err != nil {
		s.t.Error(err)
	}
	slices.SortFunc(entries, func(a, b controlstate.Entry) int { return cmp.Compare(s.name(a), s.name(b)) })
	return entries
}

// name tells an alert from the others in the trace.
func (s *scenario) name(e controlstate.Entry) string {
	rule := slices.IndexFunc(s.rules, func(id uuid.UUID) bool { return id.String() == e.Fields[alertlife.FieldRule] })
	return fmt.Sprintf("rule %d, %s, %s", rule, e.Fields[alertlife.FieldPeriod], e.Fields[alertlife.FieldFingerprint])
}

// checkAlerts checks every alert against its records: one record a version,
// each from the status the one before left, no event ID twice, and a last
// status, a balance and a count of occurrences that agree with them. Their
// times may go back: an evaluation keeps the one it started at, before what a
// person did meanwhile.
func (s *scenario) checkAlerts() {
	s.t.Helper()
	balances := map[string]map[string]int64{
		alertlife.StatusOpen: {alertlife.AssetOpen: 1}, alertlife.StatusAck: {alertlife.AssetAck: 1},
		alertlife.StatusAccepted: {alertlife.AssetAccepted: 1}, alertlife.StatusResolved: {},
	}
	events := map[string]bool{}
	for _, e := range s.alerts(nil) {
		name, status := s.name(e), e.Fields[alertlife.FieldStatus]
		_, err := alertOf(e)
		require.NoError(s.t, err, name)
		held := maps.Clone(e.Balances)
		maps.DeleteFunc(held, func(_ string, n int64) bool { return n == 0 })
		require.Len(s.t, held, len(balances[status]), "%s is %s and holds %v", name, status, held)
		for asset, n := range balances[status] {
			require.Equal(s.t, n, held[asset], "%s is %s and holds %v", name, status, held)
		}

		records := s.records(e.Key)
		require.Len(s.t, records, int(e.Version), name)
		occurrences, last := 0, ""
		for i, r := range records {
			_, err := alertEventOf(uuid.New(), r)
			require.NoError(s.t, err, name)
			require.Equal(s.t, strconv.Itoa(i), r.Fields["fromVersion"], name)
			require.Equal(s.t, last, r.Fields["fromStatus"], "%s: record %d", name, i)
			require.False(s.t, events[r.Fields["event"]], "%s: record %d has the event ID of another", name, i)
			events[r.Fields["event"]], last = true, r.Fields["toStatus"]
			// The end of an acceptance reopens an alert without a new failure.
			reopened := r.Fields["action"] == "alert.reopened" && (r.Fields["reason"] != alertlife.ReasonAcceptanceExpiry || r.Fields["evaluation"] != "")
			if reopened || r.Fields["action"] == "alert.opened" || r.Fields["action"] == "alert.occurred" {
				occurrences++
			}
		}
		require.Equal(s.t, status, last, name)
		require.Equal(s.t, strconv.Itoa(occurrences), e.Fields[alertlife.FieldOccurrences], name)
	}
}

// checkCaptures checks the captures of every rule against its changes: each
// judged the definition in force, on a reading no older than the one before,
// while the rule was on, and a change of verdict is notable.
func (s *scenario) checkCaptures() {
	s.t.Helper()
	for i, id := range s.rules {
		_, seq := rulelife.Keys(id.String())
		var (
			revision, verdict string
			on                bool
			read              time.Time
		)
		for _, r := range s.records(seq) {
			if r.Kind == "activity" {
				if r.Fields["revision"] != "" {
					var snapshot struct{ Enabled bool }
					require.NoError(s.t, json.Unmarshal([]byte(r.Fields["snapshot"]), &snapshot))
					revision, on = r.Fields["revision"], snapshot.Enabled
				}
				on = on && r.Fields["action"] != "rule.deleted"
				continue
			}
			c, err := captureOf(id, r)
			require.NoError(s.t, err)
			require.True(s.t, on, "rule %d: a capture while it was off", i)
			require.Equal(s.t, revision, r.Fields[captureRuleRevision], "rule %d: a capture judged another definition", i)
			readAt, err := time.Parse(time.RFC3339Nano, r.Fields["readEndedAt"])
			require.NoError(s.t, err)
			require.False(s.t, readAt.Before(read), "rule %d: a capture on an older reading than the one before", i)
			if string(c.Verdict) != verdict {
				require.Equal(s.t, "true", r.Fields[rulelife.FieldNotable], "rule %d: a new verdict is notable", i)
			}
			verdict, read = string(c.Verdict), readAt
		}
	}
}

// records returns the records of an entry, oldest first.
func (s *scenario) records(key controlstate.Key) []controlstate.Recorded {
	s.t.Helper()
	var out []controlstate.Recorded
	for cursor := ""; ; {
		page, next, err := s.cs.Records(s.t.Context(), key, controlstate.RecordQuery{OldestFirst: true}, cursor, 500)
		require.NoError(s.t, err)
		if out = append(out, page...); next == "" {
			return out
		}
		cursor = next
	}
}

// settle evaluates every rule once more with nothing in the way: whatever a
// failure or a crash left, one evaluation puts it right.
func (s *scenario) settle() {
	s.t.Helper()
	down := s.data.down
	s.quiet, s.data.down = true, false
	defer func() { s.quiet, s.data.down = false, down }()
	for i, id := range s.rules {
		rule, err := s.svc.GetRule(s.t.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			require.NoError(s.t, s.svc.DeleteRule(s.t.Context(), id), "a second DELETE finishes the first")
			require.Empty(s.t, s.alerts(controlstate.Match{alertlife.FieldRule: {id.String()}, alertlife.FieldStatus: {alertlife.StatusOpen, alertlife.StatusAck}}),
				"rule %d is deleted", i)
			continue
		}
		require.NoError(s.t, err)
		if rule.Enabled {
			s.settleRule(i, rule)
		}
	}
}

func (s *scenario) settleRule(i int, rule *models.Rule) {
	s.t.Helper()
	ctx, id := s.t.Context(), rule.ID.String()
	period := controlstate.Match{alertlife.FieldRule: {id}, alertlife.FieldPeriod: {rule.PeriodType.PeriodID(s.clock)}}
	before := map[string]controlstate.Entry{}
	for _, e := range s.alerts(period) {
		before[e.Fields[alertlife.FieldFingerprint]] = e
	}
	gaps := s.data.gaps(s.t, rule)
	want, opened := map[string]string{}, 0
	for fingerprint, gap := range gaps {
		if want[fingerprint] = nextStatus(s.t, before[fingerprint], gap, maxOf(s.t, rule), s.clock); want[fingerprint] == alertlife.StatusOpen &&
			before[fingerprint].Fields[alertlife.FieldStatus] != alertlife.StatusOpen {
			opened++
		}
	}

	c, err := s.svc.EvaluateRule(ctx, rule.ID, EvaluateRuleRequest{})
	require.NoError(s.t, err, "rule %d", i)
	_, seq := rulelife.Keys(id)
	after, err := s.cs.Load(ctx, alertlife.MetaKey(id), seq)
	require.NoError(s.t, err)
	require.False(s.t, rulelife.Running(after.Get(seq)), "rule %d is still marked as running", i)
	meta := after.Get(alertlife.MetaKey(id)).Fields[alertlife.FieldStatus]
	if rule.TemplateKind == models.TemplateAccountDifferences && opened > scenarioMaxAlerts {
		require.Equal(s.t, models.VerdictError, c.Verdict, "rule %d opens %d alerts", i, opened)
		require.NotContains(s.t, []string{"", alertlife.StatusResolved}, meta, "rule %d", i)
		return
	}
	require.Contains(s.t, []string{"", alertlife.StatusResolved}, meta, "rule %d: its evaluation succeeded", i)
	verdict := models.VerdictPass
	if len(gaps) > 0 {
		verdict = models.VerdictFail
	}
	require.Equal(s.t, verdict, c.Verdict, "rule %d: %v", i, c.Error)

	got := map[string]string{}
	period[alertlife.FieldStatus] = []string{alertlife.StatusOpen, alertlife.StatusAck, alertlife.StatusAccepted}
	for _, e := range s.alerts(period) {
		fingerprint := e.Fields[alertlife.FieldFingerprint]
		got[fingerprint] = e.Fields[alertlife.FieldStatus]
		assert.Equal(s.t, strconv.FormatInt(gaps[fingerprint], 10), e.Fields[alertlife.FieldAmount], s.name(e))
	}
	require.Equal(s.t, want, got, "rule %d", i)
}

// nextStatus is what an evaluation that finds the gap, above the rule's limit,
// makes of an alert.
func nextStatus(t *testing.T, e controlstate.Entry, gap int64, ruleMax string, now time.Time) string {
	t.Helper()
	f := e.Fields
	switch f[alertlife.FieldStatus] {
	case alertlife.StatusAck:
		return alertlife.StatusAck
	case alertlife.StatusAccepted:
	default:
		return alertlife.StatusOpen
	}
	if v := f[alertlife.FieldExpiresAt]; v != "" {
		until, err := time.Parse(time.RFC3339Nano, v)
		require.NoError(t, err)
		if !now.Before(until) {
			return alertlife.StatusOpen
		}
	}
	// The limit is what the scenarios edit, and the evidence says under which
	// one the gap accepted was found.
	var evidence struct{ Limit, EffectiveBounds struct{ Max string } }
	require.NoError(t, json.Unmarshal([]byte(f[alertlife.FieldEvidence]), &evidence))
	if cmp.Or(evidence.Limit.Max, evidence.EffectiveBounds.Max) != ruleMax {
		return alertlife.StatusOpen
	}
	accepted, err := strconv.ParseInt(f[alertlife.FieldAcceptedAmount], 10, 64)
	require.NoError(t, err)
	if gap == accepted {
		return alertlife.StatusAccepted
	}
	if f[alertlife.FieldAcceptMode] == alertlife.AcceptUpTo {
		limit, err := strconv.ParseInt(cmp.Or(f[alertlife.FieldAcceptLimit], f[alertlife.FieldAcceptedAmount]), 10, 64)
		require.NoError(t, err)
		if limit > 0 && 0 < gap && gap <= limit || limit < 0 && limit <= gap && gap < 0 {
			return alertlife.StatusAccepted
		}
	}
	return alertlife.StatusOpen
}

// maxOf is the limit of a rule of scenarioSpec.
func maxOf(t *testing.T, rule *models.Rule) string {
	t.Helper()
	var spec struct {
		Limit  struct{ Max string }
		Bounds map[string]struct{ Max string }
	}
	require.NoError(t, json.Unmarshal(rule.TemplateSpec, &spec))
	return cmp.Or(spec.Limit.Max, spec.Bounds[scenarioAsset(0)].Max)
}

// scenarioItems is how many assets and accounts the monitored ledger can hold,
// and scenarioMaxAlerts how many alerts one evaluation of a rule per account
// opens: fewer, so some evaluations open too many.
const (
	scenarioItems     = 7
	scenarioMaxAlerts = 5
)

func scenarioAsset(i int) string { return fmt.Sprintf("A%d/2", i) }

// scenarioSpec is a rule with one limit: on the balance of each asset, or on
// the balance of each account, which must not be negative either.
func scenarioSpec(t *testing.T, kind models.TemplateKind, limit int64) json.RawMessage {
	source := map[string]any{"id": "s", "ledger": "l", "query": map[string]any{"$match": map[string]string{"address": "a:*"}}, "asset": "*"}
	spec := map[string]any{}
	if kind == models.TemplateBalanceBounds {
		bounds := map[string]any{}
		for i := range scenarioItems {
			bounds[scenarioAsset(i)] = map[string]string{"max": strconv.FormatInt(limit, 10)}
		}
		spec["source"], spec["bounds"] = source, bounds
	} else {
		source["asset"] = "EUR/2"
		spec["accounts"], spec["alertPer"], spec["maxAlerts"] = source, "account", scenarioMaxAlerts
		spec["limit"] = map[string]string{"max": strconv.FormatInt(limit, 10), "min": "0"}
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Error(err)
	}
	return raw
}

// scenarioData is the monitored ledger: a balance per asset for
// balance_bounds, a balance per account for account_differences.
type scenarioData struct {
	engine.LedgerResolver // the reads no scenario makes

	assets, accounts map[string]int64
	down             bool
	// afterRead runs between a read and what the evaluation does with it.
	afterRead func()
}

func (d *scenarioData) AggregateBalance(context.Context, string, json.RawMessage) (map[string]*big.Int, error) {
	if d.down {
		return nil, errors.New("the ledger is down")
	}
	out := map[string]*big.Int{}
	for asset, v := range d.assets {
		out[asset] = big.NewInt(v)
	}
	d.afterRead()
	return out, nil
}

func (d *scenarioData) ListHoldings(_ context.Context, _ string, query json.RawMessage, _ string, _ int) (engine.Holdings, error) {
	if d.down {
		return engine.Holdings{}, errors.New("the ledger is down")
	}
	// A second read asks for the accounts it names: "$or" of addresses.
	var named struct {
		Or []struct {
			Match struct {
				Address string `json:"address"`
			} `json:"$match"`
		} `json:"$or"`
	}
	if err := json.Unmarshal(query, &named); err != nil {
		return engine.Holdings{}, err
	}
	asked := map[string]bool{}
	for _, m := range named.Or {
		asked[m.Match.Address] = true
	}
	var out []engine.Holding
	for _, account := range slices.Sorted(maps.Keys(d.accounts)) {
		if named.Or != nil && !asked[account] {
			continue
		}
		v := d.accounts[account]
		out = append(out, engine.Holding{Address: account, Input: big.NewInt(max(v, 0)), Output: big.NewInt(max(-v, 0))})
	}
	if named.Or == nil {
		d.afterRead()
	}
	return engine.Holdings{Accounts: out}, nil
}

// gaps is what a rule must find on the current balances: the amount of each
// failure, under its fingerprint.
func (d *scenarioData) gaps(t *testing.T, rule *models.Rule) map[string]int64 {
	t.Helper()
	type limit struct {
		Max int64 `json:"max,string"`
	}
	var spec struct {
		Bounds map[string]limit `json:"bounds"`
		Limit  limit            `json:"limit"`
	}
	require.NoError(t, json.Unmarshal(rule.TemplateSpec, &spec))
	out := map[string]int64{}
	if rule.TemplateKind == models.TemplateBalanceBounds {
		for asset, v := range d.assets {
			if v > spec.Bounds[asset].Max {
				out["asset:"+asset] = v - spec.Bounds[asset].Max
			}
		}
		return out
	}
	for account, v := range d.accounts {
		if v > spec.Limit.Max || v < 0 {
			out["ledger:l|asset:EUR/2|account:"+account] = v
		}
	}
	return out
}

// faultyStore puts between the service and the store what a scenario may
// meet: another action first, a store that is unavailable, an answer lost
// after the write, a process that dies after it.
type faultyStore struct {
	controlstate.Store
	s *scenario
}

var errDied = errors.New("the process died")

func (f *faultyStore) before() error {
	s := f.s
	if s.died > 0 && s.died == s.depth {
		return errDied
	}
	if s.quiet || s.depth > 2 {
		return nil
	}
	switch die := s.random.IntN(100); {
	case die < 12:
		s.step()
	case die < 14:
		return fmt.Errorf("%w: by the scenario", controlstate.ErrUnavailable)
	}
	return nil
}

func (f *faultyStore) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	if err := f.before(); err != nil {
		return nil, err
	}
	return f.Store.Load(ctx, keys...)
}

func (f *faultyStore) List(ctx context.Context, kind string, match controlstate.Match) ([]controlstate.Entry, error) {
	if err := f.before(); err != nil {
		return nil, err
	}
	return f.Store.List(ctx, kind, match)
}

func (f *faultyStore) ListPage(ctx context.Context, kind string, match controlstate.Match, page controlstate.Page) ([]controlstate.Entry, string, error) {
	if err := f.before(); err != nil {
		return nil, "", err
	}
	return f.Store.ListPage(ctx, kind, match, page)
}

func (f *faultyStore) Commit(ctx context.Context, u controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if err := f.before(); err != nil {
		return controlstate.Receipt{}, err
	}
	receipt, err := f.Store.Commit(ctx, u)
	s := f.s
	if err != nil || s.quiet {
		return receipt, err
	}
	switch die := s.random.IntN(100); {
	case die < 3:
		s.did(nil, "the answer to a write is lost")
		return controlstate.Receipt{}, fmt.Errorf("%w: the answer is lost", controlstate.ErrUnavailable)
	case die < 6:
		s.did(nil, "the process dies after a write")
		s.died = s.depth
		return controlstate.Receipt{}, errDied
	}
	return receipt, nil
}
