package templates

// Shared harness for the property tests of the five arithmetic templates.
//
// Every property test generates random but reproducible cases (fixed seed,
// math/rand/v2 PCG), evaluates them through the public Evaluator contract
// against an in-memory ledger, and compares every outcome with an independent
// reference written from docs/technical/templates.md. The reference uses
// math/big only and never calls the templates' own helpers (no
// roundAwayFromZero, ratDecimal, pow10, assetPrecision, parse* or
// fingerprintFor), so a shared bug cannot hide on both sides.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/formancehq/reconciliation/internal/engine"
)

// propSeed fixes every property run. Change it only on purpose: a failure
// report quotes the case index under this seed.
const propSeed uint64 = 0x5EC0_2026_1201

// propRand returns the deterministic generator of one property test. Each test
// owns a stream so adding cases to one does not reshuffle another.
func propRand(stream uint64) *rand.Rand {
	return rand.New(rand.NewPCG(propSeed, stream))
}

// propCases scales the number of cases down under -short and under the race
// detector.
func propCases(n int) int {
	if testing.Short() || propRaceEnabled {
		return n / 10
	}
	return n
}

// propFailures stops a property test after a few failures so a regression
// reports its first reproducers rather than thousands of lines.
type propFailures struct {
	t     *testing.T
	count int
}

func (f *propFailures) fail(format string, args ...any) {
	f.t.Helper()
	f.count++
	f.t.Errorf(format, args...)
	if f.count >= 5 {
		f.t.FailNow()
	}
}

// --- random values -----------------------------------------------------------

var (
	// propPrecisions covers no suffix (0), the common precisions and the
	// grammar's maximum, 255.
	propPrecisions = []int{0, 0, 1, 2, 2, 3, 4, 6, 8, 18, 128, 255}
	// propBases repeats USD so that assets differing only by precision (USD,
	// USD/2, USD/4) meet often; the last one is the 17-character maximum.
	propBases = []string{"USD", "USD", "USD", "EUR", "JPY", "BTC", "ETH", "USDC", "X", "A1234567890123456"}
)

func randPrecision(r *rand.Rand) int {
	if r.IntN(10) == 0 {
		return 1 + r.IntN(255)
	}
	return propPrecisions[r.IntN(len(propPrecisions))]
}

// refAsset builds an asset code; precision 0 is the bare code, never "/0".
func refAsset(base string, precision int) string {
	if precision == 0 {
		return base
	}
	return base + "/" + strconv.Itoa(precision)
}

// refPrecision reads the precision of an asset code, written independently of
// the template's assetPrecision.
func refPrecision(asset string) int {
	i := strings.Index(asset, "/")
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(asset[i+1:])
	if err != nil {
		panic(err)
	}
	return n
}

func randAsset(r *rand.Rand) string {
	return refAsset(propBases[r.IntN(len(propBases))], randPrecision(r))
}

// randAssetPool returns 1–5 distinct asset codes, often sharing a base.
func randAssetPool(r *rand.Rand) []string {
	n := 1 + r.IntN(5)
	pool := make([]string, 0, n)
	for len(pool) < n {
		a := randAsset(r)
		if !slices.Contains(pool, a) {
			pool = append(pool, a)
		}
	}
	return pool
}

// randMagnitude returns a non-negative integer of 0 to maxDigits digits,
// biased toward the small values where coincidences (ties, exact boundaries)
// happen.
func randMagnitude(r *rand.Rand, maxDigits int) *big.Int {
	var digits int
	switch r.IntN(8) {
	case 0:
		return big.NewInt(int64(r.IntN(3)))
	case 1, 2:
		digits = 1 + r.IntN(4)
	default:
		digits = 1 + r.IntN(maxDigits)
	}
	b := make([]byte, digits)
	b[0] = byte('1' + r.IntN(9))
	for i := 1; i < digits; i++ {
		b[i] = byte('0' + r.IntN(10))
	}
	n, ok := new(big.Int).SetString(string(b), 10)
	if !ok {
		panic("randMagnitude")
	}
	return n
}

func randSigned(r *rand.Rand, maxDigits int) *big.Int {
	n := randMagnitude(r, maxDigits)
	if r.IntN(2) == 0 {
		n.Neg(n)
	}
	return n
}

// randCoefficient returns a non-zero int64, including both extremes the spec
// accepts (±MaxInt64; MinInt64 is refused).
func randCoefficient(r *rand.Rand) int64 {
	switch r.IntN(10) {
	case 0:
		return 1<<63 - 1
	case 1:
		return -(1<<63 - 1)
	case 2:
		c := r.Int64N(1<<62) + 1
		if r.IntN(2) == 0 {
			c = -c
		}
		return c
	case 3, 4, 5:
		return 1
	case 6, 7:
		return -1
	default:
		c := r.Int64N(1000) + 1
		if r.IntN(2) == 0 {
			c = -c
		}
		return c
	}
}

// randDecimal returns a strictly positive plain decimal string with at most
// 18 fractional digits.
func randDecimal(r *rand.Rand) string {
	var intPart string
	switch r.IntN(3) {
	case 0:
		intPart = "0"
	default:
		intPart = randMagnitude(r, 6).String()
		if intPart == "0" {
			intPart = strconv.Itoa(1 + r.IntN(9))
		}
	}
	frac := r.IntN(19)
	if frac == 0 {
		if intPart == "0" {
			return "1"
		}
		return intPart
	}
	b := make([]byte, frac)
	for i := range b {
		b[i] = byte('0' + r.IntN(10))
	}
	if intPart == "0" && strings.Trim(string(b), "0") == "" {
		b[frac-1] = byte('1' + r.IntN(9))
	}
	return intPart + "." + string(b)
}

// --- independent reference arithmetic ----------------------------------------

func refPow10(n int) *big.Int {
	out := big.NewInt(1)
	ten := big.NewInt(10)
	for range n {
		out.Mul(out, ten)
	}
	return out
}

// refDecimal parses a plain decimal string into an exact fraction.
func refDecimal(s string) *big.Rat {
	intPart, frac, _ := strings.Cut(s, ".")
	n, ok := new(big.Int).SetString(intPart+frac, 10)
	if !ok {
		panic("refDecimal: " + s)
	}
	return new(big.Rat).SetFrac(n, refPow10(len(frac)))
}

// refDecimalString renders a non-negative terminating fraction exactly, with
// no trailing zeros and no trailing dot. It fails loudly on a fraction that
// does not terminate within 60 digits rather than rounding.
func refDecimalString(x *big.Rat) string {
	if x.Sign() < 0 {
		panic("refDecimalString: negative")
	}
	scaled := new(big.Rat).Set(x)
	k := 0
	for !scaled.IsInt() {
		scaled.Mul(scaled, big.NewRat(10, 1))
		k++
		if k > 60 {
			panic("refDecimalString: non-terminating " + x.String())
		}
	}
	digits := scaled.Num().String()
	if k == 0 {
		return digits
	}
	for len(digits) <= k {
		digits = "0" + digits
	}
	out := digits[:len(digits)-k] + "." + digits[len(digits)-k:]
	out = strings.TrimRight(out, "0")
	return strings.TrimSuffix(out, ".")
}

// refRoundAway divides num by den (den != 0) and rounds the quotient away
// from zero.
func refRoundAway(num, den *big.Int) *big.Int {
	a, b := new(big.Int).Set(num), new(big.Int).Set(den)
	if b.Sign() < 0 {
		a.Neg(a)
		b.Neg(b)
	}
	negative := a.Sign() < 0
	a.Abs(a)
	// ceil(a / b) for a >= 0, b > 0.
	q := new(big.Int).Add(a, b)
	q.Sub(q, big.NewInt(1))
	q.Div(q, b)
	if negative {
		q.Neg(q)
	}
	return q
}

// refReduce returns num/den in lowest terms with a positive denominator, as
// two decimal strings.
func refReduce(num, den *big.Int) (string, string) {
	n, d := new(big.Int).Set(num), new(big.Int).Set(den)
	if d.Sign() < 0 {
		n.Neg(n)
		d.Neg(d)
	}
	g := new(big.Int).GCD(nil, nil, new(big.Int).Abs(n), d)
	if g.Sign() != 0 {
		n.Quo(n, g)
		d.Quo(d, g)
	}
	return n.String(), d.String()
}

// refBand is a rate or ratio band as exact fractions plus the rendered bounds.
type refBand struct {
	constraint RateConstraint
	min, max   *big.Rat
}

// randBand draws a valid band in one of the two accepted shapes.
func randBand(r *rand.Rand) refBand {
	if r.IntN(2) == 0 {
		target := randDecimal(r)
		var bps int
		switch r.IntN(6) {
		case 0:
			bps = 0
		case 1:
			bps = 9999
		case 2:
			bps = 1
		default:
			bps = r.IntN(10_000)
		}
		t := refDecimal(target)
		minimum := new(big.Rat).Mul(t, big.NewRat(int64(10_000-bps), 10_000))
		maximum := new(big.Rat).Mul(t, big.NewRat(int64(10_000+bps), 10_000))
		return refBand{constraint: RateConstraint{Target: target, ToleranceBps: &bps}, min: minimum, max: maximum}
	}
	a, b := randDecimal(r), randDecimal(r)
	if r.IntN(8) == 0 {
		b = a // min == max
	}
	if refDecimal(a).Cmp(refDecimal(b)) > 0 {
		a, b = b, a
	}
	return refBand{constraint: RateConstraint{Min: a, Max: b}, min: refDecimal(a), max: refDecimal(b)}
}

func (b refBand) evidence() map[string]any {
	return map[string]any{"min": refDecimalString(b.min), "max": refDecimalString(b.max)}
}

// --- in-memory world ----------------------------------------------------------

// propWorld is one case's ledger: every source reads its own (ledger, query).
type propWorld struct {
	r      *rand.Rand
	ledger *fakeLedger
}

func newPropWorld(r *rand.Rand) *propWorld {
	return &propWorld{r: r, ledger: &fakeLedger{
		balances: map[string]map[string]*big.Int{},
		accounts: map[string][]engine.Account{},
	}}
}

func propQuery(id string) json.RawMessage {
	return json.RawMessage(`{"$match":{"address":"` + id + `"}}`)
}

func (w *propWorld) label(id string) string {
	if w.r.IntN(3) == 0 {
		return "Label of " + id
	}
	return ""
}

// ledgerSource declares a ledger-kind source holding exactly `holds` (a copy:
// the reference keeps its own values).
func (w *propWorld) ledgerSource(id, asset string, holds map[string]*big.Int) V2NamedSource {
	s := V2NamedSource{ID: id, Label: w.label(id), Ledger: "l-" + id, Query: propQuery(id), Asset: asset}
	if w.r.IntN(2) == 0 {
		s.Kind = SourceLedger
	}
	held := make(map[string]*big.Int, len(holds))
	for a, v := range holds {
		held[a] = new(big.Int).Set(v)
	}
	w.ledger.balances[s.Ledger+"|"+string(s.Query)] = held
	return s
}

// metadataSource declares an account_metadata source whose matched accounts
// sum to total; zero accounts means the source reports nothing (total must
// then be 0).
func (w *propWorld) metadataSource(id, asset string, total *big.Int, accounts int) V2NamedSource {
	s := V2NamedSource{
		ID: id, Label: w.label(id), Kind: SourceAccountMetadata,
		Ledger: "m-" + id, Query: propQuery(id), MetadataKey: "synced_balance", Asset: asset,
	}
	rest := new(big.Int).Set(total)
	accts := make([]engine.Account, 0, accounts)
	for i := range accounts {
		part := new(big.Int).Set(rest)
		if i < accounts-1 {
			part = randSigned(w.r, 30)
		}
		rest.Sub(rest, part)
		accts = append(accts, engine.Account{
			Address:  fmt.Sprintf("mirror:%s:%d", id, i),
			Metadata: map[string]string{"synced_balance": part.String()},
		})
	}
	w.ledger.accounts[s.Ledger+"|"+string(s.Query)] = accts
	return s
}

// refHolding is the reference's view of one source on one asset.
type refHolding struct {
	balance *big.Int
	present bool
}

// fixedSource draws a source on one declared asset: ledger or metadata kind,
// present or missing, with unrelated assets around it (same base, other
// precision) that must never leak into the value.
func (w *propWorld) fixedSource(id, asset string, balance *big.Int, present bool) V2NamedSource {
	if !present {
		balance = new(big.Int)
	}
	if w.r.IntN(4) == 0 {
		accounts := 0
		if present {
			accounts = 1 + w.r.IntN(3)
		}
		return w.metadataSource(id, asset, balance, accounts)
	}
	holds := map[string]*big.Int{}
	if present {
		holds[asset] = balance
	}
	for range w.r.IntN(3) {
		noise := randAsset(w.r)
		if noise != asset {
			holds[noise] = randSigned(w.r, 40)
		}
	}
	return w.ledgerSource(id, asset, holds)
}

func (w *propWorld) engine(t *testing.T) (*engine.Engine, engine.Resolvers) {
	t.Helper()
	return newTestEngine(t, w.ledger)
}

// refSourceEvidence is the documented source snapshot.
func refSourceEvidence(s V2NamedSource, asset string, h refHolding) map[string]any {
	kind := string(s.Kind)
	if kind == "" {
		kind = "ledger"
	}
	out := map[string]any{
		"id": s.ID, "kind": kind, "asset": asset,
		"balance": h.balance.String(), "present": h.present,
	}
	if s.Label != "" {
		out["label"] = s.Label
	}
	return out
}

// refOutcome is the reference's expected outcome.
type refOutcome struct {
	fingerprint string
	passed      bool
	evidence    map[string]any
}

// evalTwice validates spec, evaluates it twice and checks the two runs are
// byte-identical (determinism). It returns the first run.
func evalTwice(t *testing.T, f *propFailures, ev Evaluator, spec json.RawMessage, w *propWorld, ctx string) ([]Outcome, bool) {
	t.Helper()
	if err := ev.Validate(spec); err != nil {
		f.fail("%s: generated spec rejected: %v\nspec: %s", ctx, err, spec)
		return nil, false
	}
	eng, resolvers := w.engine(t)
	first, err := ev.Evaluate(context.Background(), spec, eng, resolvers, engine.EvalInput{})
	if err != nil {
		f.fail("%s: Evaluate: %v\nspec: %s", ctx, err, spec)
		return nil, false
	}
	second, err := ev.Evaluate(context.Background(), spec, eng, resolvers, engine.EvalInput{})
	if err != nil {
		f.fail("%s: second Evaluate: %v", ctx, err)
		return nil, false
	}
	a, b := outcomesJSON(t, first), outcomesJSON(t, second)
	if !bytes.Equal(a, b) {
		f.fail("%s: two evaluations differ\nfirst:  %s\nsecond: %s", ctx, a, b)
		return nil, false
	}
	return first, true
}

func outcomesJSON(t *testing.T, outcomes []Outcome) []byte {
	t.Helper()
	b, err := json.Marshal(outcomes)
	if err != nil {
		t.Fatalf("marshal outcomes: %v", err)
	}
	return b
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// compareOutcomes checks count, order, fingerprints, verdicts and the full
// evidence (byte-for-byte as JSON) against the reference.
func compareOutcomes(t *testing.T, f *propFailures, ctx string, spec json.RawMessage, got []Outcome, want []refOutcome) bool {
	t.Helper()
	if len(got) != len(want) {
		f.fail("%s: %d outcomes, want %d\nspec: %s\ngot: %s", ctx, len(got), len(want), spec, jsonOf(t, got))
		return false
	}
	for i := range want {
		if got[i].Fingerprint != want[i].fingerprint {
			f.fail("%s: outcome %d fingerprint %q, want %q\nspec: %s", ctx, i, got[i].Fingerprint, want[i].fingerprint, spec)
			return false
		}
		if got[i].Passed != want[i].passed {
			f.fail("%s: outcome %d (%s) passed=%v, want %v\nspec: %s\nevidence: %s",
				ctx, i, want[i].fingerprint, got[i].Passed, want[i].passed, spec, jsonOf(t, got[i].Evidence))
			return false
		}
		g, w := jsonOf(t, got[i].Evidence), jsonOf(t, want[i].evidence)
		if g != w {
			f.fail("%s: outcome %d (%s) evidence differs\nspec: %s\ngot:  %s\nwant: %s", ctx, i, want[i].fingerprint, spec, g, w)
			return false
		}
	}
	return true
}

// refAbs returns |x| as a new value.
func refAbs(x *big.Int) *big.Int { return new(big.Int).Abs(x) }

// randToleranceNear picks a tolerance that often sits exactly on |gap|, one
// below or one above it, so the inclusive comparison is exercised.
func randToleranceNear(r *rand.Rand, gap *big.Int) string {
	abs := refAbs(gap)
	var tol *big.Int
	switch r.IntN(6) {
	case 0:
		tol = new(big.Int)
	case 1, 2:
		tol = new(big.Int).Set(abs)
	case 3:
		tol = new(big.Int).Sub(abs, big.NewInt(1))
	case 4:
		tol = new(big.Int).Add(abs, big.NewInt(1))
	default:
		tol = randMagnitude(r, 70)
	}
	if tol.Sign() < 0 || len(tol.String()) > 78 {
		tol = randMagnitude(r, 70)
	}
	return tol.String()
}

// randTolerances draws per-asset tolerances for plan p: each asset of the
// universe gets either no entry, so it is checked exactly, or a tolerance near
// its own gap. Under the wildcard an entry may also name an asset no source
// holds, which must not create an outcome.
func randTolerances(r *rand.Rand, p *sourcePlan, gapOf map[string]*big.Int) Tolerances {
	if r.IntN(8) == 0 {
		return nil
	}
	out := Tolerances{}
	for _, a := range p.universe() {
		if r.IntN(4) == 0 {
			continue
		}
		out[a] = randToleranceNear(r, gapOf[a])
	}
	if p.wildcard && r.IntN(4) == 0 {
		if a := randAsset(r); !slices.Contains(p.universe(), a) {
			out[a] = randMagnitude(r, 20).String()
		}
	}
	return out
}

// refTolerance is the documented lookup: the asset's own entry, or 0 (exact)
// when it has none.
func refTolerance(tolerances Tolerances, asset string) *big.Int {
	v, ok := tolerances[asset]
	if !ok {
		return new(big.Int)
	}
	n, ok := new(big.Int).SetString(v, 10)
	if !ok {
		panic("refTolerance: " + v)
	}
	return n
}

// --- source plans ------------------------------------------------------------

// sourcePlan is the reference's description of a set of sources, drawn before
// they are registered so a test can adjust balances (to land exactly on a
// bound) first.
type sourcePlan struct {
	ids      []string
	wildcard bool
	asset    string // fixed mode only
	holdings map[string]map[string]refHolding
}

func propIDs(r *rand.Rand, n int) []string {
	ids := make([]string, n)
	for i := range ids {
		// Random-looking but valid IDs, so request order and lexicographic
		// order differ.
		ids[i] = fmt.Sprintf("%c%d_s", 'a'+rune(r.IntN(26)), i)
	}
	return ids
}

// planSources draws holdings for ids: in fixed mode one declared asset, each
// source missing with probability 1/8; in wildcard mode a pool of assets, each
// source holding a random subset (a held zero is present).
func planSources(r *rand.Rand, ids []string, wildcard bool, maxDigits int) *sourcePlan {
	p := &sourcePlan{ids: ids, wildcard: wildcard, holdings: map[string]map[string]refHolding{}}
	if wildcard {
		pool := randAssetPool(r)
		for _, id := range ids {
			p.holdings[id] = map[string]refHolding{}
			for _, a := range pool {
				if r.IntN(4) != 0 {
					p.holdings[id][a] = refHolding{balance: randSigned(r, maxDigits), present: true}
				}
			}
		}
		return p
	}
	p.asset = randAsset(r)
	for _, id := range ids {
		h := refHolding{balance: new(big.Int), present: false}
		if r.IntN(8) != 0 {
			h = refHolding{balance: randSigned(r, maxDigits), present: true}
		}
		p.holdings[id] = map[string]refHolding{p.asset: h}
	}
	return p
}

// at is the documented reading of a source on an asset: a balance not held is
// an explicit zero with present=false.
func (p *sourcePlan) at(id, asset string) refHolding {
	if h, ok := p.holdings[id][asset]; ok && h.present {
		return h
	}
	return refHolding{balance: new(big.Int), present: false}
}

// universe is the asset axis: the declared asset in fixed mode, the sorted
// union of held assets under the wildcard.
func (p *sourcePlan) universe() []string {
	if !p.wildcard {
		return []string{p.asset}
	}
	var out []string
	for _, id := range p.ids {
		for a, h := range p.holdings[id] {
			if h.present && !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (p *sourcePlan) register(w *propWorld) []V2NamedSource {
	out := make([]V2NamedSource, 0, len(p.ids))
	for _, id := range p.ids {
		if p.wildcard {
			holds := map[string]*big.Int{}
			for a, h := range p.holdings[id] {
				if h.present {
					holds[a] = h.balance
				}
			}
			out = append(out, w.ledgerSource(id, AssetWildcard, holds))
			continue
		}
		h := p.at(id, p.asset)
		out = append(out, w.fixedSource(id, p.asset, h.balance, h.present))
	}
	return out
}

// --- edge-case helpers ----------------------------------------------------------

func edgeSource(id, asset string) V2NamedSource {
	return V2NamedSource{ID: id, Ledger: "l-" + id, Query: propQuery(id), Asset: asset}
}

// edgeLedger builds a ledger from id → asset → integer string.
func edgeLedger(t *testing.T, reads map[string]map[string]string) *fakeLedger {
	t.Helper()
	l := &fakeLedger{balances: map[string]map[string]*big.Int{}}
	for id, assets := range reads {
		held := map[string]*big.Int{}
		for a, v := range assets {
			n, ok := new(big.Int).SetString(v, 10)
			if !ok {
				t.Fatalf("edgeLedger: %q", v)
			}
			held[a] = n
		}
		l.balances["l-"+id+"|"+string(propQuery(id))] = held
	}
	return l
}

// edgeEval validates and evaluates spec, failing the test on either error.
func edgeEval(t *testing.T, ev Evaluator, spec any, l *fakeLedger) []Outcome {
	t.Helper()
	raw := mustJSON(t, spec)
	if err := ev.Validate(raw); err != nil {
		t.Fatalf("Validate: %v\nspec: %s", err, raw)
	}
	eng, resolvers := newTestEngine(t, l)
	out, err := ev.Evaluate(context.Background(), raw, eng, resolvers, engine.EvalInput{})
	if err != nil {
		t.Fatalf("Evaluate: %v\nspec: %s", err, raw)
	}
	return out
}

// tenPow returns 10^n as a decimal string.
func tenPow(n int) string { return refPow10(n).String() }

// decAdd adds a small delta to a decimal integer string.
func decAdd(s string, delta int64) string {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic(s)
	}
	return n.Add(n, big.NewInt(delta)).String()
}

// propStats counts the situations a property run produced, so a generator
// change that stops reaching a boundary fails loudly instead of silently
// testing less.
type propStats map[string]int

func (s propStats) report(t *testing.T, required ...string) {
	t.Helper()
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, " %s=%d", k, s[k])
	}
	t.Logf("coverage:%s", b.String())
	if testing.Short() || propRaceEnabled {
		return
	}
	for _, k := range required {
		if s[k] == 0 {
			t.Errorf("the generator never produced %q", k)
		}
	}
}

// ratOf reads an {numerator, denominator} evidence object.
func ratOf(v any) *big.Rat {
	m := v.(map[string]any)
	n, _ := new(big.Int).SetString(m["numerator"].(string), 10)
	d, _ := new(big.Int).SetString(m["denominator"].(string), 10)
	return new(big.Rat).SetFrac(n, d)
}

// countBand classifies a ratio or rate outcome against its band.
func countBand(stats propStats, o Outcome, key string, band refBand) {
	if reason, ok := o.Evidence["undefinedReason"].(string); ok {
		stats["undefined:"+reason]++
		return
	}
	observed := ratOf(o.Evidence[key])
	switch {
	case observed.Cmp(band.min) == 0 || observed.Cmp(band.max) == 0:
		stats["on a bound"]++
	case o.Passed:
		stats["inside"]++
	default:
		stats["outside"]++
	}
	if gap := GapAmount(o.Evidence); gap == "1" || gap == "-1" {
		stats["gap ±1"]++
	}
	if observed.Sign() < 0 {
		stats["negative"]++
	}
}
