package templates

import (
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
	// maxContextKeys and maxContextValueBytes bound what the evidence of one
	// account copies from its metadata.
	maxContextKeys       = 8
	maxContextValueBytes = 128
	// maxAccountEvidenceBytes bounds the evidence of one account's alert:
	// context values are cut to fit.
	maxAccountEvidenceBytes = 1024
	// recheckChunk bounds the addresses of one exact read.
	recheckChunk = 100
	bpsScale     = 10_000
)

// MaxAlertsPerEvaluation bounds AccountDifferencesSpec.MaxAlerts: each alert
// sends an event.
const MaxAlertsPerEvaluation = 5000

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

// States of an account in the evidence of its alert, and the reasons it is
// above its limit.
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
	Accounts    Source       `json:"accounts"`
	Limit       AccountLimit `json:"limit"`
	ContextKeys []string     `json:"contextKeys,omitempty"`
	// MaxAccountsScanned lowers the engine's accounts budget for this rule.
	MaxAccountsScanned *int `json:"maxAccountsScanned,omitempty"`
	// AlertPer is "rule", one alert for the set (the default), or "account",
	// one alert per account above its limit.
	AlertPer string `json:"alertPer,omitempty"`
	// MaxAlerts is how many alerts one evaluation opens at most, with one alert
	// per account.
	MaxAlerts *int `json:"maxAlerts,omitempty"`
}

// MaxAlerts returns how many alerts the rule lets one evaluation open, and 0
// when its spec does not say.
func MaxAlerts(kind models.TemplateKind, raw json.RawMessage) int {
	var spec AccountDifferencesSpec
	if kind != models.TemplateAccountDifferences || json.Unmarshal(raw, &spec) != nil || spec.MaxAlerts == nil {
		return 0
	}
	return *spec.MaxAlerts
}

// perAccount reports whether the rule has one alert per account.
func (spec *AccountDifferencesSpec) perAccount() bool { return spec.AlertPer == AlertPerAccount }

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
	bounds bounds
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
	b, err := parseBounds(BalanceBound{Min: l.Min, Max: l.Max}, "limit")
	switch {
	case err != nil:
		return accountLimit{}, err
	// The read skips an account that holds nothing, so a limit that refuses
	// zero would pass on an emptied account.
	case b.min != nil && b.min.Sign() > 0:
		return accountLimit{}, fmt.Errorf("%w: limit.min must be zero or less, because an account at zero is always within its limit (got %s) (field: limit.min)", ErrInvalidSpec, b.min)
	case b.max != nil && b.max.Sign() < 0:
		return accountLimit{}, fmt.Errorf("%w: limit.max must be zero or more, because an account at zero is always within its limit (got %s) (field: limit.max)", ErrInvalidSpec, b.max)
	}
	return accountLimit{bounds: b}, nil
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

// accountVerdict is one account against its limit.
type accountVerdict struct {
	balance       *big.Int
	state, reason string
	// reported and applied are set with a limit in basis points, when the
	// reported amount reads. applied is rounded down, for display only.
	reported, applied *big.Int
}

// check compares one account with its limit, with no division and no rounding.
// Zero is always within, so an unreadable amount only fails an account that
// still holds something.
func (l accountLimit) check(h engine.Holding) accountVerdict {
	v := accountVerdict{balance: h.Balance(), state: accountZero}
	if v.balance.Sign() == 0 {
		return v
	}
	var within bool
	if l.bps == nil {
		within = l.bounds.excursion(v.balance).Sign() == 0
	} else {
		reported, ok := l.reported(h)
		if !ok {
			v.state, v.reason = accountAbove, reasonReportedAmountUnreadable
			return v
		}
		scale := big.NewInt(bpsScale)
		share := new(big.Int).Abs(reported)
		share.Mul(share, l.bps)
		within = new(big.Int).Mul(new(big.Int).Abs(v.balance), scale).Cmp(share) <= 0
		v.reported, v.applied = reported, new(big.Int).Quo(share, scale)
	}
	if within {
		v.state = accountWithin
	} else {
		v.state, v.reason = accountAbove, reasonOverLimit
	}
	return v
}

func (*AccountDifferences) parse(raw json.RawMessage) (spec AccountDifferencesSpec, limit accountLimit, err error) {
	if err := unmarshalSpec(raw, &spec); err != nil {
		return spec, limit, err
	}
	if err := spec.Accounts.validate("accounts"); err != nil {
		return spec, limit, err
	}
	if limit, err = spec.Limit.resolve(); err != nil {
		return spec, limit, err
	}
	refuse := func(format string, args ...any) (AccountDifferencesSpec, accountLimit, error) {
		return spec, limit, fmt.Errorf("%w: %s", ErrInvalidSpec, fmt.Sprintf(format, args...))
	}
	name := spec.Accounts.displayLabel()
	switch {
	case spec.Accounts.kind() != SourceLedger:
		return refuse("Source %q kind must be %q, because the balance of each account is checked (got %q) (field: accounts.kind)", name, SourceLedger, spec.Accounts.kind())
	case spec.Accounts.wildcard():
		return refuse("Source %q must name one asset, because a limit in minor units means nothing across currencies: use one rule per asset (field: accounts.asset)", name)
	case len(spec.ContextKeys) > maxContextKeys:
		return refuse("contextKeys must contain at most %d keys (got %d) (field: contextKeys)", maxContextKeys, len(spec.ContextKeys))
	case spec.AlertPer != "" && spec.AlertPer != AlertPerRule && spec.AlertPer != AlertPerAccount:
		return refuse("alertPer must be %q or %q (got %q) (field: alertPer)", AlertPerRule, AlertPerAccount, spec.AlertPer)
	case spec.MaxAlerts != nil && !spec.perAccount():
		return refuse("maxAlerts needs alertPer %q: with one alert per rule there is nothing to limit (field: maxAlerts)", AlertPerAccount)
	case outside(spec.MaxAlerts, MaxAlertsPerEvaluation):
		return refuse("maxAlerts must be between 1 and %d (got %d) (field: maxAlerts)", MaxAlertsPerEvaluation, *spec.MaxAlerts)
	case outside(spec.MaxAccountsScanned, engine.MaxAccountsScanned):
		return refuse("maxAccountsScanned must be between 1 and %d (got %d) (field: maxAccountsScanned)", engine.MaxAccountsScanned, *spec.MaxAccountsScanned)
	}
	for i, key := range spec.ContextKeys {
		if key == "" || slices.Contains(spec.ContextKeys[:i], key) {
			return refuse("contextKeys must name each key once, and none empty (got %q) (field: contextKeys[%d])", key, i)
		}
	}
	return spec, limit, nil
}

// outside reports an optional number that is not between 1 and most.
func outside(n *int, most int) bool { return n != nil && (*n < 1 || *n > most) }

func (t *AccountDifferences) Validate(raw json.RawMessage) error {
	_, _, err := t.parse(raw)
	return err
}

func (t *AccountDifferences) Queries(raw json.RawMessage) ([]Source, error) {
	spec, _, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	spec.Accounts.Holdings = true
	return []Source{spec.Accounts}, nil
}

func (t *AccountDifferences) Evaluate(ctx context.Context, raw json.RawMessage, ledger engine.LedgerResolver, alerted []string) ([]Outcome, error) {
	spec, limit, err := t.parse(raw)
	if err != nil {
		return nil, err
	}
	budget := engine.MaxAccountsScanned
	if spec.MaxAccountsScanned != nil {
		budget = *spec.MaxAccountsScanned
	}
	source := spec.Accounts
	accounts, err := ledger.ListHoldings(ctx, source.Ledger, source.Query, source.Asset, budget)
	if err != nil {
		return nil, fmt.Errorf("resolve Source %q: %w", source.displayLabel(), err)
	}

	tally := newAccountTally()
	limitEvidence := limit.evidence()
	summary := Outcome{Fingerprint: fingerprintFor("accounts", source.ID, "asset", source.Asset), Summary: spec.perAccount()}
	outcomes := []Outcome{summary}
	active := map[string]bool{}
	for _, fp := range alerted {
		active[fp] = true
	}
	for _, h := range accounts {
		v := limit.check(h)
		tally.add(v)
		if fp := spec.accountFingerprint(h.Address); spec.perAccount() && (v.state == accountAbove || active[fp]) {
			outcomes = append(outcomes, spec.accountOutcome(h, v, limitEvidence))
			delete(active, fp)
		}
	}
	if spec.perAccount() {
		gone, err := spec.recheck(ctx, ledger, active)
		if err != nil {
			return nil, fmt.Errorf("resolve Source %q: read the accounts of active alerts: %w", source.displayLabel(), err)
		}
		outcomes = append(outcomes, gone...)
	}

	evidence := tally.evidence()
	evidence["schemaVersion"] = 2
	evidence["operation"] = string(models.TemplateAccountDifferences)
	evidence["asset"] = source.Asset
	evidence["source"] = accountsSourceEvidence(source)
	evidence["limit"] = limitEvidence
	if spec.perAccount() {
		evidence["alertPer"] = AlertPerAccount
	}
	outcomes[0].Passed, outcomes[0].Evidence, outcomes[0].Finding = tally.above == 0, evidence, tally.finding()
	return outcomes, nil
}

func accountsSourceEvidence(source Source) map[string]any {
	out := map[string]any{"id": source.ID, "kind": string(source.kind()), "ledger": source.Ledger, "asset": source.Asset}
	if source.Label != "" {
		out["label"] = source.Label
	}
	return out
}

// accountTally counts the accounts of a run. Every account read is in exactly
// one of ok (within its limit, zero included) and above; within counts those
// of ok not at zero, unreadable some of those above. The totals are kept by sign and never netted: an
// account at zero adds nothing to them.
type accountTally struct {
	read, ok, within, above, unreadable int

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
	if v.reason == reasonReportedAmountUnreadable {
		t.unreadable++
	}
	positive, negative := t.withinPositive, t.withinNegative
	switch v.state {
	case accountAbove:
		t.above++
		positive, negative = t.abovePositive, t.aboveNegative
	case accountWithin:
		t.ok++
		t.within++
	default:
		t.ok++
	}
	if v.balance.Sign() < 0 {
		positive = negative
	}
	positive.Add(positive, v.balance)
}

func (t *accountTally) evidence() map[string]any {
	return map[string]any{
		"accountsRead":       t.read,
		"accountsOk":         t.ok,
		"accountsWithin":     t.within,
		"accountsAbove":      t.above,
		"accountsUnreadable": t.unreadable,
		"withinPositive":     t.withinPositive.String(),
		"withinNegative":     t.withinNegative.String(),
		"abovePositive":      t.abovePositive.String(),
		"aboveNegative":      t.aboveNegative.String(),
	}
}

// finding tells the accounts above their limit from those of another run. The
// accounts within it are left out: they move all the time.
func (t *accountTally) finding() string {
	return fmt.Sprintf("%d above, %d unreadable, %s %s", t.above, t.unreadable, t.abovePositive, t.aboveNegative)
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

// accountOutcome is the outcome of one account's alert. Its evidence stays
// under maxAccountEvidenceBytes: the context values are cut shorter until it
// fits.
func (spec *AccountDifferencesSpec) accountOutcome(h engine.Holding, v accountVerdict, limit map[string]any) Outcome {
	ev := map[string]any{
		"schemaVersion": 2, "operation": operationAccountDifference,
		"ledger": spec.Accounts.Ledger, "account": h.Address, "asset": spec.Accounts.Asset, "balance": v.balance.String(),
		"state": v.state,
	}
	if limit != nil {
		ev["limit"] = limit
	}
	if v.reason != "" {
		ev["reason"] = v.reason
	}
	if v.reported != nil {
		ev["reported"], ev["limitApplied"] = v.reported.String(), v.applied.String()
	}
	for cut := maxContextValueBytes; len(spec.ContextKeys) > 0; cut /= 2 {
		ev["context"] = accountContext(h.Metadata, spec.ContextKeys, cut)
		if b, err := json.Marshal(ev); cut == 0 || (err == nil && len(b) <= maxAccountEvidenceBytes) {
			break
		}
	}
	return Outcome{Fingerprint: spec.accountFingerprint(h.Address), Passed: v.state != accountAbove, Gap: v.balance.String(), Evidence: ev}
}

// recheck reads the exact address of each active alert the query no longer
// returned. An account that is at zero, or that the ledger does not
// know, passes: its alert resolves as auto.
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
		accounts, err := ledger.ListHoldings(ctx, spec.Accounts.Ledger, query, spec.Accounts.Asset, len(chunk))
		if err != nil {
			return nil, err
		}
		held := map[string]engine.Holding{}
		for _, h := range accounts {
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
			out = append(out, spec.accountOutcome(h, accountVerdict{balance: new(big.Int), state: accountZero}, nil))
		}
	}
	return out, nil
}

// accountContext copies the context keys of one account. A missing key is
// shown as missing: it never changes the verdict.
func accountContext(metadata map[string]string, keys []string, cut int) map[string]ContextValue {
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
