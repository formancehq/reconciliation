package ledgerstate

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// Layout maps the port's keys to ledger accounts: where an entity lives,
// which gauge it posts from, which transaction reference takes a version,
// and what the ledger must declare and index.
type Layout interface {
	Address(k controlstate.Key) (string, error)
	// Prefix is the address prefix every entity of a kind starts with, and
	// no entity of another kind does.
	Prefix(kind string) (string, error)
	// KeyOf reads an entity's key back from its address; false for an address
	// that holds no entity, such as a gauge.
	KeyOf(address string) (controlstate.Key, bool)
	// Gauge is the account k posts from. The key of k's counts
	// (controlstate.CountsOf) gives the same one.
	Gauge(k controlstate.Key) (string, error)
	// Reference is the transaction reference that takes version v of k.
	Reference(k controlstate.Key, v controlstate.Version) string
	// Indexed lists the fields of a kind that a list can filter on.
	Indexed(kind string) []string
	// RecordIndexed lists the fields of a record kind that Records can filter
	// on. RecordIndexed("") lists those of every kind, the only ones a filter
	// without a kind reaches.
	RecordIndexed(kind string) []string
	AccountTypes() map[string]*commonpb.AccountType
	AccountIndexes() []string
	TxIndexes() []string
}

// Recon is the reconciliation chart of RFC 0022 (9959818):
//
//	pool:rule:{ruleId}                            gauge
//	rule:{ruleId}                                 key {rule, ruleId}
//	eval:rule:{ruleId}                            key {eval, ruleId}
//	alert:rule:{ruleId}:per:{period}:fp:{fpHash}  key {alert, ruleId:period:fpHash}
//	pool:relay                                    gauge of the relay cursors
//	relay:{name}                                  key {relay, name}: the event relay's cursor
//
// No transaction carries its rule: no read filters transactions on it, and an
// alert keeps its rule on its account, where the alert list filters.
type Recon struct{}

const (
	KindRule  = "rule"
	KindEval  = "eval"
	KindAlert = "alert"
	// KindRelay is a cursor of the event relay. It belongs to no rule.
	KindRelay = "relay"
)

func (Recon) rule(k controlstate.Key) (string, error) {
	switch k.Kind {
	case KindRule, KindEval:
		return k.ID, nil
	case KindAlert:
		r, _, ok := strings.Cut(k.ID, ":")
		if !ok {
			return "", fmt.Errorf("%w: alert id %q is not rule:period:fp", controlstate.ErrInvalid, k.ID)
		}
		return r, nil
	default:
		return "", fmt.Errorf("%w: kind %q is not in the reconciliation chart", controlstate.ErrInvalid, k.Kind)
	}
}

var (
	reconUUID   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	reconPeriod = regexp.MustCompile(`^[0-9A-Za-z-]+$`)
	reconFP     = regexp.MustCompile(`^([0-9a-f]{2})+$`)
	reconName   = regexp.MustCompile(`^[a-z]+$`)
)

// Address validates each segment against the chart before the ledger sees it,
// so a malformed key fails with ErrInvalid and costs no batch.
func (r Recon) Address(k controlstate.Key) (string, error) {
	invalid := func() (string, error) {
		return "", fmt.Errorf("%w: %s is outside the reconciliation chart", controlstate.ErrInvalid, k)
	}
	switch k.Kind {
	case KindRule, KindEval:
		if !reconUUID.MatchString(k.ID) {
			return invalid()
		}
		if k.Kind == KindRule {
			return "rule:" + k.ID, nil
		}
		return "eval:rule:" + k.ID, nil
	case KindAlert:
		p := strings.Split(k.ID, ":")
		if len(p) != 3 || !reconUUID.MatchString(p[0]) || !reconPeriod.MatchString(p[1]) || !reconFP.MatchString(p[2]) {
			return invalid()
		}
		return fmt.Sprintf("alert:rule:%s:per:%s:fp:%s", p[0], p[1], p[2]), nil
	case KindRelay:
		if !reconName.MatchString(k.ID) {
			return invalid()
		}
		return "relay:" + k.ID, nil
	}
	_, err := r.rule(k)
	return "", err
}

// KeyOf implements Layout.
func (r Recon) KeyOf(address string) (controlstate.Key, bool) {
	var k controlstate.Key
	switch p := strings.Split(address, ":"); {
	case len(p) == 2 && (p[0] == KindRule || p[0] == KindRelay):
		k = controlstate.Key{Kind: p[0], ID: p[1]}
	case len(p) == 3 && p[0] == KindEval:
		k = controlstate.Key{Kind: KindEval, ID: p[2]}
	case len(p) == 7 && p[0] == KindAlert:
		k = controlstate.Key{Kind: KindAlert, ID: p[2] + ":" + p[4] + ":" + p[6]}
	default:
		return controlstate.Key{}, false
	}
	// Only the address that the key maps to is an entity.
	a, err := r.Address(k)
	return k, err == nil && a == address
}

func (Recon) Prefix(kind string) (string, error) {
	switch kind {
	case KindRule:
		return "rule:", nil
	case KindEval:
		return "eval:rule:", nil
	case KindAlert:
		return "alert:rule:", nil
	case KindRelay:
		return "relay:", nil
	}
	return "", fmt.Errorf("%w: kind %q is not in the reconciliation chart", controlstate.ErrInvalid, kind)
}

func (r Recon) Gauge(k controlstate.Key) (string, error) {
	if k.Kind == controlstate.KindCounts {
		k.Kind = KindRule // every counted group is a rule
	}
	if _, err := r.Address(k); err != nil {
		return "", err
	}
	if k.Kind == KindRelay {
		return "pool:relay", nil
	}
	rule, _ := r.rule(k)
	return "pool:rule:" + rule, nil
}

func (Recon) Reference(k controlstate.Key, v controlstate.Version) string {
	return fmt.Sprintf("%s:%s:v%d", k.Kind, k.ID, v)
}

func (Recon) Indexed(kind string) []string {
	switch kind {
	case KindRule:
		return []string{"template", "enabled", "state"}
	case KindAlert:
		return []string{"id", "status", "rule", "period", "fingerprint", "severity"}
	}
	return nil
}

// RecordIndexed gives a capture's period and verdict, the filters of a rule's
// capture list, and notable on every record, the filter of a rule's timeline.
func (Recon) RecordIndexed(kind string) []string {
	if kind == "capture" {
		return []string{recordNotable, "period", "verdict"}
	}
	return []string{recordNotable}
}

// recordNotable is rulelife.FieldNotable, the field that keeps a record in a
// rule's timeline when its routine successes are hidden.
const recordNotable = "notable"

func (Recon) AccountTypes() map[string]*commonpb.AccountType {
	uuid := map[string]*commonpb.SegmentType{"rule": {Constraint: &commonpb.SegmentType_Uuid{Uuid: &commonpb.UUIDConstraint{}}}}
	normal := func(name, pattern string, segs map[string]*commonpb.SegmentType) *commonpb.AccountType {
		return &commonpb.AccountType{Name: name, Pattern: pattern, SegmentTypes: segs}
	}
	alertSegs := map[string]*commonpb.SegmentType{
		"rule":   uuid["rule"],
		"period": {Constraint: &commonpb.SegmentType_Regex{Regex: `^[0-9A-Za-z-]+$`}},
		"fp":     {Constraint: &commonpb.SegmentType_Bytes{Bytes: &commonpb.BytesConstraint{}}},
	}
	return map[string]*commonpb.AccountType{
		"gauge":       normal("gauge", "pool:rule:{rule}", uuid),
		"rule":        normal("rule", "rule:{rule}", uuid),
		"eval":        normal("eval", "eval:rule:{rule}", uuid),
		"alert":       normal("alert", "alert:rule:{rule}:per:{period}:fp:{fp}", alertSegs),
		"relay":       normal("relay", "relay:{name}", map[string]*commonpb.SegmentType{"name": {Constraint: &commonpb.SegmentType_Regex{Regex: `^[a-z]+$`}}}),
		"relay-gauge": normal("relay-gauge", "pool:relay", nil),
	}
}

func (Recon) AccountIndexes() []string {
	return []string{"template", "enabled", "state", "id", "status", "rule", "period", "fingerprint", "severity"}
}
func (Recon) TxIndexes() []string {
	return []string{"period", "verdict", recordNotable}
}
