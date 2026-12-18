package templates

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
)

// account_differences asserts that every account of one set is within its
// limit, each one checked alone: an account at +2,500 and an account at -2,500
// are two differences, and their sum proves nothing. Every other template reads
// the aggregate of a set, where the two cancel out.
//
// With alertPer "rule", the default, it gives one outcome for the whole set
// (ADR-004), whatever the number of accounts above their limit. With alertPer
// "account", it gives one outcome per account above its limit, one per account
// of an active alert that is back within it or gone, and a summary outcome
// that opens no alert. In this file, "above" means outside the limit, on
// either side.

const (
	// maxContextKeys and maxContextValueBytes bound what a row copies from the
	// metadata of its account.
	maxContextKeys       = 8
	maxContextValueBytes = 128
	// maxListedAccounts bounds the accounts in the answer of an evaluation.
	maxListedAccounts = 50
	// maxLargestAccounts bounds the accounts a summary names.
	maxLargestAccounts = 5
	// maxAccountEvidenceBytes bounds the evidence of one account's alert:
	// context values are cut to fit.
	maxAccountEvidenceBytes = 1024
	// recheckChunk bounds the addresses of one exact read.
	recheckChunk = 100
	// maxFilterEvidenceBytes bounds the filter kept in the evidence. A longer
	// one is left out: cut, it would select other accounts.
	maxFilterEvidenceBytes = 2048
	// maxAmountDigits bounds an amount read from metadata, as it bounds a limit.
	maxAmountDigits = 78

	bpsScale = 10_000
)

// Values of AccountLimit.OfVolume.
const (
	volumeInput  = "input"
	volumeOutput = "output"
)

// operationAccountDifference names the evidence of one account's alert, apart
// from the evidence of the whole set.
const operationAccountDifference = "account_difference"

// Values of AccountDifferencesSpec.AlertPer.
const (
	AlertPerRule    = "rule"
	AlertPerAccount = "account"
)

// States of a listed account, and the reasons it is above its limit.
const (
	accountAbove  = "above"
	accountWithin = "within"
	accountZero   = "zero"

	reasonOverLimit                = "over_limit"
	reasonReportedAmountUnreadable = "reported_amount_unreadable"
)

// AccountLimit is the limit of each account, in one of two forms and never
// both: inclusive bounds around zero, or a share of an amount of its own.
type AccountLimit struct {
	Min string `json:"min,omitempty"`
	Max string `json:"max,omitempty"`

	// Bps is the share, in basis points, of the amount named by Of, a metadata
	// key of the account, or OfVolume, its total credited or debited.
	Bps      *int64 `json:"bps,omitempty"`
	Of       string `json:"of,omitempty"`
	OfVolume string `json:"ofVolume,omitempty"`
}

// AccountDifferencesSpec is the typed spec for account_differences.
type AccountDifferencesSpec struct {
	Accounts    V2NamedSource `json:"accounts"`
	Limit       AccountLimit  `json:"limit"`
	ContextKeys []string      `json:"contextKeys,omitempty"`
	// MaxAccountsScanned lowers the engine's accounts budget for this rule.
	MaxAccountsScanned *int `json:"maxAccountsScanned,omitempty"`
	// AlertPer is "rule", one alert for the set (the default), or "account",
	// one alert per account above its limit.
	AlertPer string `json:"alertPer,omitempty"`
}

// perAccount reports whether the rule has one alert per account.
func (spec *AccountDifferencesSpec) perAccount() bool { return spec.AlertPer == AlertPerAccount }

// AccountDifference is one account above its limit.
type AccountDifference struct {
	Account string `json:"account"`
	Asset   string `json:"asset"`
	Balance string `json:"balance"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	// Reported and LimitApplied are set with a limit in basis points, when the
	// reported amount reads. LimitApplied is rounded down, for display only.
	Reported     string                  `json:"reported,omitempty"`
	LimitApplied string                  `json:"limitApplied,omitempty"`
	Context      map[string]ContextValue `json:"context,omitempty"`
}

// ContextValue is the value of one context key on an account.
type ContextValue struct {
	Value *string `json:"value,omitempty"`
	// Cut says that Value is the start of a longer one.
	Cut bool `json:"cut,omitempty"`
	// Missing says that the account does not carry the key.
	Missing bool `json:"missing,omitempty"`
}

type AccountDifferences struct{}

func NewAccountDifferences() *AccountDifferences { return &AccountDifferences{} }

func (*AccountDifferences) Kind() models.TemplateKind { return models.TemplateAccountDifferences }

// accountLimit is a parsed AccountLimit: bounds, or a share when bps is set.
type accountLimit struct {
	bounds resolvedBound
	bps    *big.Int
	of     string
	volume string
}

// resolve parses the limit. Validate and Evaluate both call it, so an accepted
// spec cannot fail later.
func (l AccountLimit) resolve() (accountLimit, error) {
	fixed := l.Min != "" || l.Max != ""
	relative := l.Bps != nil || l.Of != "" || l.OfVolume != ""
	switch {
	case fixed && relative:
		return accountLimit{}, fmt.Errorf("%w: limit takes min and max, or bps, never both: split the accounts between two rules (field: limit)", ErrInvalidSpec)
	case fixed:
		return l.resolveBounds()
	case relative:
		return l.resolveShare()
	}
	return accountLimit{}, fmt.Errorf("%w: limit must set min or max, or bps (field: limit)", ErrInvalidSpec)
}

func (l AccountLimit) resolveBounds() (accountLimit, error) {
	minimum, err := parseSignedInteger(l.Min, "limit.min")
	if err != nil {
		return accountLimit{}, err
	}
	maximum, err := parseSignedInteger(l.Max, "limit.max")
	if err != nil {
		return accountLimit{}, err
	}
	// The read skips an account that holds nothing, so a limit that refuses
	// zero would pass on an emptied account.
	if minimum != nil && minimum.Sign() > 0 {
		return accountLimit{}, fmt.Errorf("%w: limit.min must be zero or less, because an account at zero is always within its limit (got %s) (field: limit.min)", ErrInvalidSpec, minimum)
	}
	if maximum != nil && maximum.Sign() < 0 {
		return accountLimit{}, fmt.Errorf("%w: limit.max must be zero or more, because an account at zero is always within its limit (got %s) (field: limit.max)", ErrInvalidSpec, maximum)
	}
	return accountLimit{bounds: resolvedBound{Min: minimum, Max: maximum}}, nil
}

func (l AccountLimit) resolveShare() (accountLimit, error) {
	if l.Bps == nil {
		return accountLimit{}, fmt.Errorf("%w: limit.bps is required with of or ofVolume (field: limit.bps)", ErrInvalidSpec)
	}
	if *l.Bps < 0 || *l.Bps > bpsScale {
		return accountLimit{}, fmt.Errorf("%w: limit.bps must be between 0 and %d (got %d) (field: limit.bps)", ErrInvalidSpec, bpsScale, *l.Bps)
	}
	if (l.Of == "") == (l.OfVolume == "") {
		return accountLimit{}, fmt.Errorf("%w: limit.bps needs exactly one of of, a metadata key, and ofVolume (fields: limit.of, limit.ofVolume)", ErrInvalidSpec)
	}
	if l.OfVolume != "" && l.OfVolume != volumeInput && l.OfVolume != volumeOutput {
		return accountLimit{}, fmt.Errorf("%w: limit.ofVolume must be %q or %q (got %q) (field: limit.ofVolume)", ErrInvalidSpec, volumeInput, volumeOutput, l.OfVolume)
	}
	return accountLimit{bps: big.NewInt(*l.Bps), of: l.Of, volume: l.OfVolume}, nil
}

// evidence renders the limit in force, in the form the spec gave it.
func (l accountLimit) evidence() map[string]any {
	if l.bps == nil {
		return l.bounds.evidence()
	}
	out := map[string]any{"bps": l.bps.Int64()}
	if l.of != "" {
		out["of"] = l.of
	} else {
		out["ofVolume"] = l.volume
	}
	return out
}

// reported is the amount a limit in basis points is a share of. ok is false
// when the account's metadata does not give a base-10 integer.
func (l accountLimit) reported(h engine.Holding) (amount *big.Int, ok bool) {
	switch l.volume {
	case volumeInput:
		return h.Input, true
	case volumeOutput:
		return h.Output, true
	}
	raw := strings.TrimSpace(h.Metadata[l.of])
	if len(raw) > maxAmountDigits+1 { // one for a sign
		return nil, false
	}
	return new(big.Int).SetString(raw, 10)
}

// accountVerdict is one account against its limit. An account at zero has
// neither within nor above set.
type accountVerdict struct {
	balance    *big.Int
	within     bool
	above      bool
	unreadable bool
	reported   *big.Int
	applied    *big.Int
}

// check compares one account with its limit, with no division and no rounding.
// Zero is always within, so an unreadable amount only fails an account that
// still holds something.
func (l accountLimit) check(h engine.Holding) accountVerdict {
	v := accountVerdict{balance: h.Balance()}
	if v.balance.Sign() == 0 {
		return v
	}
	if l.bps == nil {
		v.within, _ = l.bounds.within(v.balance)
		v.above = !v.within
		return v
	}
	reported, ok := l.reported(h)
	if !ok {
		v.above, v.unreadable = true, true
		return v
	}
	share := new(big.Int).Abs(reported)
	share.Mul(share, l.bps)
	scaled := new(big.Int).Abs(v.balance)
	scaled.Mul(scaled, big.NewInt(bpsScale))
	v.reported, v.applied = reported, new(big.Int).Quo(share, big.NewInt(bpsScale))
	v.within = scaled.Cmp(share) <= 0
	v.above = !v.within
	return v
}

func (t *AccountDifferences) Validate(raw json.RawMessage) error {
	var spec AccountDifferencesSpec
	if err := unmarshalSpec(raw, &spec); err != nil {
		return err
	}
	if err := spec.Accounts.validateAt("accounts"); err != nil {
		return err
	}
	if kind := spec.Accounts.effectiveKind(); kind != SourceLedger {
		return fmt.Errorf("%w: Source %q kind must be %q, because the balance of each account is checked (got %q) (field: accounts.kind)",
			ErrInvalidSpec, spec.Accounts.displayLabel(), SourceLedger, kind)
	}
	if spec.Accounts.wildcard() {
		return fmt.Errorf("%w: Source %q must name one asset, because a limit in minor units means nothing across currencies: use one rule per asset (field: accounts.asset)",
			ErrInvalidSpec, spec.Accounts.displayLabel())
	}
	if _, err := spec.Limit.resolve(); err != nil {
		return err
	}
	if len(spec.ContextKeys) > maxContextKeys {
		return fmt.Errorf("%w: contextKeys must contain at most %d keys (got %d) (field: contextKeys)", ErrInvalidSpec, maxContextKeys, len(spec.ContextKeys))
	}
	for i, key := range spec.ContextKeys {
		if key == "" {
			return fmt.Errorf("%w: contextKeys[%d] is empty (field: contextKeys[%d])", ErrInvalidSpec, i, i)
		}
		if slices.Contains(spec.ContextKeys[:i], key) {
			return fmt.Errorf("%w: contextKeys names %q twice (field: contextKeys[%d])", ErrInvalidSpec, key, i)
		}
	}
	if spec.AlertPer != "" && spec.AlertPer != AlertPerRule && spec.AlertPer != AlertPerAccount {
		return fmt.Errorf("%w: alertPer must be %q or %q (got %q) (field: alertPer)", ErrInvalidSpec, AlertPerRule, AlertPerAccount, spec.AlertPer)
	}
	if most := engine.DefaultLimits.MaxAccountsScanned; spec.MaxAccountsScanned != nil && (*spec.MaxAccountsScanned < 1 || *spec.MaxAccountsScanned > most) {
		return fmt.Errorf("%w: maxAccountsScanned must be between 1 and %d (got %d) (field: maxAccountsScanned)", ErrInvalidSpec, most, *spec.MaxAccountsScanned)
	}
	return nil
}

func (t *AccountDifferences) Queries(raw json.RawMessage) ([]SourceSpec, error) {
	var spec AccountDifferencesSpec
	if err := unmarshalSpec(raw, &spec); err != nil {
		return nil, err
	}
	source := spec.Accounts.sourceSpec()
	source.Holdings = true
	return []SourceSpec{source}, nil
}

func (t *AccountDifferences) Evaluate(
	ctx context.Context,
	raw json.RawMessage,
	eng *engine.Engine,
	resolvers engine.Resolvers,
	in engine.EvalInput,
) ([]Outcome, error) {
	var spec AccountDifferencesSpec
	if err := unmarshalSpec(raw, &spec); err != nil {
		return nil, err
	}
	if err := requireResolvers(resolvers, "ledger"); err != nil {
		return nil, err
	}
	limit, err := spec.Limit.resolve()
	if err != nil {
		return nil, err
	}
	budget := eng.MaxAccountsScanned()
	if spec.MaxAccountsScanned != nil {
		budget = min(budget, *spec.MaxAccountsScanned)
	}

	source := spec.Accounts
	read, err := resolvers.Ledger.ListHoldings(ctx, source.Ledger, source.Query, source.Asset, budget)
	if err != nil {
		return nil, fmt.Errorf("resolve Source %q: %w", source.displayLabel(), err)
	}

	tally := newAccountTally()
	above := make([]accountAboveLimit, 0)
	var perAccount []Outcome
	active := map[string]bool{}
	for _, fp := range in.Active {
		active[fp] = true
	}
	for _, h := range read.Accounts {
		v := limit.check(h)
		tally.add(v)
		if v.above {
			above = append(above, accountAboveLimit{holding: h, verdict: v})
		}
		if fp := spec.accountFingerprint(h.Address); spec.perAccount() && (v.above || active[fp]) {
			perAccount = append(perAccount, Outcome{Fingerprint: fp, Passed: !v.above, Evidence: spec.accountEvidence(h, v, limit)})
			delete(active, fp)
		}
	}
	if spec.perAccount() {
		gone, err := spec.recheck(ctx, resolvers.Ledger, active)
		if err != nil {
			return nil, fmt.Errorf("resolve Source %q: read the accounts of active alerts: %w", source.displayLabel(), err)
		}
		perAccount = append(perAccount, gone...)
	}

	evidence := tally.evidence()
	evidence["schemaVersion"] = 2
	evidence["operation"] = string(models.TemplateAccountDifferences)
	evidence["asset"] = source.Asset
	evidence["source"] = accountsSourceEvidence(source)
	evidence["limit"] = limit.evidence()
	if read.Filter != "" && len(read.Filter) <= maxFilterEvidenceBytes {
		evidence["ledgerFilter"] = read.Filter
	}
	if spec.perAccount() {
		evidence["alertPer"] = AlertPerAccount
		evidence["largest"] = spec.rows(above, maxLargestAccounts)
		summary := Outcome{
			Fingerprint: fingerprintFor("accounts", source.ID, "asset", source.Asset),
			Passed:      len(above) == 0, Evidence: evidence, Summary: true,
		}
		return append([]Outcome{summary}, perAccount...), nil
	}
	return []Outcome{{
		Fingerprint: fingerprintFor("accounts", source.ID, "asset", source.Asset),
		Passed:      len(above) == 0,
		Evidence:    evidence,
		Accounts:    spec.list(above),
	}}, nil
}

func accountsSourceEvidence(source V2NamedSource) map[string]any {
	out := map[string]any{"id": source.ID, "kind": string(source.effectiveKind()), "ledger": source.Ledger, "asset": source.Asset}
	if source.Label != "" {
		out["label"] = source.Label
	}
	return out
}

// accountTally counts the accounts of a run. Every account read is in exactly
// one of zero, within and above; unreadable counts some of those above. The
// totals are kept by sign and never netted.
type accountTally struct {
	read, zero, within, above, unreadable int

	withinPositive, withinNegative, abovePositive, aboveNegative *big.Int
}

func newAccountTally() *accountTally {
	return &accountTally{
		withinPositive: new(big.Int), withinNegative: new(big.Int),
		abovePositive: new(big.Int), aboveNegative: new(big.Int),
	}
}

func (t *accountTally) add(v accountVerdict) {
	t.read++
	positive, negative := t.withinPositive, t.withinNegative
	switch {
	case v.above:
		t.above++
		positive, negative = t.abovePositive, t.aboveNegative
	case v.within:
		t.within++
	default:
		t.zero++
		return
	}
	if v.unreadable {
		t.unreadable++
	}
	total := positive
	if v.balance.Sign() < 0 {
		total = negative
	}
	total.Add(total, v.balance)
}

func (t *accountTally) evidence() map[string]any {
	return map[string]any{
		"accountsRead":       t.read,
		"accountsZero":       t.zero,
		"accountsWithin":     t.within,
		"accountsAbove":      t.above,
		"accountsUnreadable": t.unreadable,
		"withinPositive":     t.withinPositive.String(),
		"withinNegative":     t.withinNegative.String(),
		"abovePositive":      t.abovePositive.String(),
		"aboveNegative":      t.aboveNegative.String(),
	}
}

type accountAboveLimit struct {
	holding engine.Holding
	verdict accountVerdict
}

// list renders the first accounts above their limit, the largest difference
// first, on either side of zero.
func (spec *AccountDifferencesSpec) list(above []accountAboveLimit) []AccountDifference {
	return spec.rows(above, maxListedAccounts)
}

// rows renders at most n accounts above their limit, the largest difference
// first.
func (spec *AccountDifferencesSpec) rows(above []accountAboveLimit, n int) []AccountDifference {
	sorted := slices.Clone(above)
	slices.SortFunc(sorted, func(a, b accountAboveLimit) int {
		return cmp.Or(b.verdict.balance.CmpAbs(a.verdict.balance), cmp.Compare(a.holding.Address, b.holding.Address))
	})
	sorted = sorted[:min(len(sorted), n)]
	out := make([]AccountDifference, 0, len(sorted))
	for _, a := range sorted {
		out = append(out, spec.row(a.holding, a.verdict, maxContextValueBytes))
	}
	return out
}

// row renders one account, its context values cut at cut bytes.
func (spec *AccountDifferencesSpec) row(h engine.Holding, v accountVerdict, cut int) AccountDifference {
	row := AccountDifference{
		Account: h.Address, Asset: spec.Accounts.Asset, Balance: v.balance.String(),
		Context: accountContext(h.Metadata, spec.ContextKeys, cut),
	}
	switch {
	case v.above:
		row.State, row.Reason = accountAbove, reasonOverLimit
		if v.unreadable {
			row.Reason = reasonReportedAmountUnreadable
		}
	case v.within:
		row.State = accountWithin
	default:
		row.State = accountZero
	}
	if v.reported != nil {
		row.Reported, row.LimitApplied = v.reported.String(), v.applied.String()
	}
	return row
}

// AccountAlert reports whether a fingerprint is the one of an account's alert
// of account_differences, with one alert per account.
func AccountAlert(fingerprint string) bool {
	return strings.HasPrefix(fingerprint, "ledger:") && strings.Contains(fingerprint, "|account:")
}

// accountFingerprint is the fingerprint of one account's alert. It names the
// ledger, the asset and the address, the address last, so recheck reads it
// back. Another grouping would get a function of its own, and leave these
// fingerprints as they are.
func (spec *AccountDifferencesSpec) accountFingerprint(address string) string {
	return spec.accountPrefix() + address
}

func (spec *AccountDifferencesSpec) accountPrefix() string {
	return fingerprintFor("ledger", spec.Accounts.Ledger, "asset", spec.Accounts.Asset, "account", "")
}

// accountEvidence is the evidence of one account's alert, under
// maxAccountEvidenceBytes: its context values are cut shorter until it fits.
func (spec *AccountDifferencesSpec) accountEvidence(h engine.Holding, v accountVerdict, limit accountLimit) map[string]any {
	for cut := maxContextValueBytes; ; cut /= 2 {
		row := spec.row(h, v, cut)
		ev := map[string]any{
			"schemaVersion": 2, "operation": operationAccountDifference,
			"ledger": spec.Accounts.Ledger, "account": row.Account, "asset": row.Asset, "balance": row.Balance,
			"state": row.State, "limit": limit.evidence(),
		}
		if row.Reason != "" {
			ev["reason"] = row.Reason
		}
		if row.Reported != "" {
			ev["reported"], ev["limitApplied"] = row.Reported, row.LimitApplied
		}
		if row.Context != nil {
			ev["context"] = row.Context
		}
		if b, err := json.Marshal(ev); cut == 0 || (err == nil && len(b) <= maxAccountEvidenceBytes) {
			return ev
		}
	}
}

// recheck reads the exact address of each active alert the query no longer
// returned. An account that is at zero, or that the ledger no longer returns
// (an EPHEMERAL account drained to zero), passes: its alert resolves as auto.
// An account that still holds funds gives no outcome: it left the rule's
// selection, a tag removed or the query edited, and its alert resolves as
// not_reported. A failed read fails the evaluation. An alert of another
// ledger, asset or form of fingerprint gives no outcome either.
func (spec *AccountDifferencesSpec) recheck(ctx context.Context, ledger engine.LedgerResolver, active map[string]bool) ([]Outcome, error) {
	prefix := spec.accountPrefix()
	var addresses []string
	for fp := range active {
		if address, ok := strings.CutPrefix(fp, prefix); ok && address != "" {
			addresses = append(addresses, address)
		}
	}
	slices.Sort(addresses)
	var out []Outcome
	for chunk := range slices.Chunk(addresses, recheckChunk) {
		matches := make([]map[string]any, 0, len(chunk))
		for _, address := range chunk {
			matches = append(matches, map[string]any{"$match": map[string]any{"address": address}})
		}
		query, err := json.Marshal(map[string]any{"$or": matches})
		if err != nil {
			return nil, err
		}
		read, err := ledger.ListHoldings(ctx, spec.Accounts.Ledger, query, spec.Accounts.Asset, len(chunk))
		if err != nil {
			return nil, err
		}
		held := map[string]engine.Holding{}
		for _, h := range read.Accounts {
			held[h.Address] = h
		}
		for _, address := range chunk {
			h, found := held[address]
			if found && h.Balance().Sign() != 0 {
				continue
			}
			if !found {
				h = engine.Holding{Address: address, Input: new(big.Int), Output: new(big.Int)}
			}
			ev := spec.accountEvidence(h, accountVerdict{balance: new(big.Int)}, accountLimit{})
			ev["found"] = found
			delete(ev, "limit")
			out = append(out, Outcome{Fingerprint: spec.accountFingerprint(address), Passed: true, Evidence: ev})
		}
	}
	return out, nil
}

// accountContext copies the context keys of one account. A missing key is
// shown as missing: it never changes the verdict.
func accountContext(metadata map[string]string, keys []string, cut int) map[string]ContextValue {
	if len(keys) == 0 {
		return nil
	}
	out := make(map[string]ContextValue, len(keys))
	for _, key := range keys {
		value, present := metadata[key]
		if !present {
			out[key] = ContextValue{Missing: true}
			continue
		}
		short := cutBytes(value, cut)
		out[key] = ContextValue{Value: &short, Cut: len(short) < len(value)}
	}
	return out
}

// cutBytes keeps at most limit bytes of s, and never half a character.
func cutBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
