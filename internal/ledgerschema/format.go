package ledgerschema

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// FormatFilter renders an account filter in the Ledger's text form, as
// `GET /v3/{ledger}/accounts?filter=` and the Ledger CLI read it:
//
//	address ^= "batch:" and metadata[status] == "completed" and has asset EUR/2
//
// ok is false when the text form cannot hold the filter: its strings have no
// escape, so a value with both kinds of quotes has no rendering. It covers the
// conditions the data-ledger query dialect builds, plus `has asset`. The
// grammar is the Ledger's internal/pkg/filterexpr, on main 9a9b2ed25.
func FormatFilter(f *commonpb.QueryFilter) (text string, ok bool) {
	text, _, ok = formatFilter(f)
	return text, ok
}

// Precedence of the operators, lowest first: an operand that binds less than
// its operator takes parentheses.
const (
	precedenceOr = iota
	precedenceAnd
	precedenceNot
	precedenceLeaf
)

func formatFilter(f *commonpb.QueryFilter) (string, int, bool) {
	switch v := f.GetFilter().(type) {
	case *commonpb.QueryFilter_And:
		s, ok := formatOperands(v.And.GetFilters(), " and ", precedenceAnd)
		return s, precedenceAnd, ok
	case *commonpb.QueryFilter_Or:
		s, ok := formatOperands(v.Or.GetFilters(), " or ", precedenceOr)
		return s, precedenceOr, ok
	case *commonpb.QueryFilter_Not:
		s, ok := formatOperands([]*commonpb.QueryFilter{v.Not.GetFilter()}, "", precedenceNot)
		return "not " + s, precedenceNot, ok
	case *commonpb.QueryFilter_AccountHasAsset:
		s := "has asset " + v.AccountHasAsset.GetAssetBase()
		if p := v.AccountHasAsset.GetPrecision(); p != 0 {
			s += "/" + strconv.FormatUint(uint64(p), 10)
		}
		return s, precedenceLeaf, true
	case *commonpb.QueryFilter_Address:
		s, ok := formatAddress(v.Address)
		return s, precedenceLeaf, ok
	case *commonpb.QueryFilter_Field:
		s, ok := formatField(v.Field)
		return s, precedenceLeaf, ok
	}
	return "", precedenceLeaf, false
}

func formatOperands(filters []*commonpb.QueryFilter, join string, precedence int) (string, bool) {
	parts := make([]string, 0, len(filters))
	for _, f := range filters {
		s, p, ok := formatFilter(f)
		if !ok {
			return "", false
		}
		if p < precedence {
			s = "(" + s + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, join), len(parts) > 0
}

func formatAddress(m *commonpb.AddressMatch) (string, bool) {
	if m.GetRole() != commonpb.AddressRole_ADDRESS_ROLE_ANY {
		return "", false
	}
	op, value := "", ""
	switch v := m.GetMatch().(type) {
	case *commonpb.AddressMatch_HardcodedExact:
		op, value = "==", v.HardcodedExact
	case *commonpb.AddressMatch_HardcodedPrefix:
		op, value = "^=", v.HardcodedPrefix
	default:
		return "", false
	}
	quoted, ok := quoteFilterString(value)
	return "address " + op + " " + quoted, ok
}

func formatField(c *commonpb.FieldCondition) (string, bool) {
	key := c.GetField().GetMetadata()
	if !bareFilterKey.MatchString(key) || slices.Contains(filterKeywords, key) {
		quoted, ok := quoteFilterString(key)
		if !ok {
			return "", false
		}
		key = quoted
	}
	field := "metadata[" + key + "]"
	switch v := c.GetCondition().(type) {
	case *commonpb.FieldCondition_StringCond:
		s, isLiteral := v.StringCond.GetValue().(*commonpb.StringCondition_Hardcoded)
		if !isLiteral {
			return "", false
		}
		// Always quoted: a bare true or 12 is a boolean or an integer.
		quoted, ok := quoteFilterString(s.Hardcoded)
		return field + " == " + quoted, ok
	case *commonpb.FieldCondition_BoolCond:
		b, isLiteral := v.BoolCond.GetValue().(*commonpb.BoolCondition_Hardcoded)
		if !isLiteral {
			return "", false
		}
		return fmt.Sprintf("%s == %t", field, b.Hardcoded), true
	case *commonpb.FieldCondition_ExistsCond:
		return field + " exists", !v.ExistsCond.GetIncludeNull()
	case *commonpb.FieldCondition_IntCond:
		return formatIntRange(field, v.IntCond)
	}
	return "", false
}

// formatIntRange renders the ranges the query dialect builds: one bound, or
// two equal ones.
func formatIntRange(field string, c *commonpb.IntCondition) (string, bool) {
	switch {
	case c.Min != nil && c.Max != nil:
		return fmt.Sprintf("%s == %d", field, c.GetMin()),
			c.GetMin() == c.GetMax() && !c.GetMinExclusive() && !c.GetMaxExclusive()
	case c.Min != nil && c.GetMinExclusive():
		return fmt.Sprintf("%s > %d", field, c.GetMin()), true
	case c.Min != nil:
		return fmt.Sprintf("%s >= %d", field, c.GetMin()), true
	case c.Max != nil && c.GetMaxExclusive():
		return fmt.Sprintf("%s < %d", field, c.GetMax()), true
	case c.Max != nil:
		return fmt.Sprintf("%s <= %d", field, c.GetMax()), true
	}
	return "", false
}

var bareFilterKey = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// filterKeywords are the words the Ledger's lexer never reads as a key.
var filterKeywords = []string{
	"and", "or", "not", "in", "between", "metadata", "address", "source", "destination", "ledger", "exists", "true", "false",
}

func quoteFilterString(s string) (string, bool) {
	switch {
	case !strings.Contains(s, `"`):
		return `"` + s + `"`, true
	case !strings.Contains(s, `'`):
		return `'` + s + `'`, true
	}
	return "", false
}
