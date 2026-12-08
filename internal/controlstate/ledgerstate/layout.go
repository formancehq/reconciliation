package ledgerstate

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerschema"
)

// Layout maps the port's keys to ledger accounts: where an entity lives,
// which gauge it posts from, which transaction reference takes a version,
// and what the ledger must declare and index.
type Layout interface {
	Address(k controlstate.Key) (string, error)
	// Prefix is the address prefix every entity of a kind starts with, and
	// no entity of another kind does.
	Prefix(kind string) (string, error)
	Gauge(k controlstate.Key) (string, error)
	// Reference is the transaction reference that takes version v of k.
	Reference(k controlstate.Key, v controlstate.Version) string
	// Guards returns the two TRANSIENT accounts of the guard without a write.
	Guards() (string, string)
	// Projected lists the fields of a kind also written as metadata keys of
	// their own, so that list filters reach them.
	Projected(kind string) []string
	// RecordProjected lists the fields of a record kind also written as
	// transaction metadata of their own, indexed, so that Records filters
	// reach them. RecordProjected("") lists the fields projected for every
	// kind, the only ones a filter without a kind reaches.
	RecordProjected(kind string) []string
	// TxMetadata is the extra transaction metadata of every write about k.
	TxMetadata(k controlstate.Key) map[string]string
	AccountTypes() map[string]*commonpb.AccountType
	AccountIndexes() []string
	TxIndexes() []string
}

func transient(name, pattern string) *commonpb.AccountType {
	return &commonpb.AccountType{Name: name, Pattern: pattern, Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_TRANSIENT}
}

// Recon is the reconciliation chart of RFC 0022 (9959818):
//
//	pool:rule:{ruleId}                            gauge, NORMAL
//	rule:{ruleId}                                 key {rule, ruleId}
//	eval:rule:{ruleId}                            key {eval, ruleId}
//	alert:rule:{ruleId}:per:{period}:fp:{fpHash}  key {alert, ruleId:period:fpHash}
//	guard:a, guard:b                              TRANSIENT
//	pool:relay                                    gauge of the relay cursors, NORMAL
//	relay:{name}                                  key {relay, name}: the event relay's cursor
//
// Every transaction carries the indexed transaction metadata rule.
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
// so a malformed key fails with ErrInvalid and does not consume the
// idempotency key of a rejected batch.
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

func (Recon) Guards() (string, string) { return "guard:a", "guard:b" }

func (Recon) Projected(kind string) []string {
	switch kind {
	case KindRule:
		return []string{"template", "enabled", "state"}
	case KindAlert:
		return []string{"id", "status", "rule", "period", "fingerprint", "severity"}
	}
	return nil
}

// RecordProjected projects a capture's period and verdict, the filters of a
// rule's capture list, and notable on every record, the filter of a rule's
// timeline.
func (Recon) RecordProjected(kind string) []string {
	if kind == "capture" {
		return []string{recordNotable, "period", "verdict"}
	}
	return []string{recordNotable}
}

// recordNotable is rulelife.FieldNotable, the field that keeps a record in a
// rule's timeline when its routine successes are hidden.
const recordNotable = "notable"

func (r Recon) TxMetadata(k controlstate.Key) map[string]string {
	rule, err := r.rule(k)
	if err != nil {
		return nil
	}
	return map[string]string{ledgerschema.RecordMetaRule: rule}
}

func (Recon) AccountTypes() map[string]*commonpb.AccountType {
	uuid := map[string]*commonpb.SegmentType{"rule": {Constraint: &commonpb.SegmentType_Uuid{Uuid: &commonpb.UUIDConstraint{}}}}
	normal := func(name, pattern string, segs map[string]*commonpb.SegmentType) *commonpb.AccountType {
		return &commonpb.AccountType{Name: name, Pattern: pattern, Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_NORMAL, SegmentTypes: segs}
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
		"guard-a":     transient("guard-a", "guard:a"),
		"guard-b":     transient("guard-b", "guard:b"),
	}
}

func (Recon) AccountIndexes() []string {
	return []string{"template", "enabled", "state", "id", "status", "rule", "period", "fingerprint", "severity"}
}
func (Recon) TxIndexes() []string {
	return []string{ledgerschema.RecordMetaRule, ledgerschema.RecordMetaKind, "period", "verdict", recordNotable}
}
