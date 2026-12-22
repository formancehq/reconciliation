package ledgerschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// Query translation: recon's list APIs (query.Builder) and the data-ledger
// resolvers both express filters as the JSON boolean tree query.ParseJSON
// consumes (`{$and|$or|$not|$match|…}`). This walks that tree into a
// commonpb.QueryFilter, preserving the boolean structure. Leaf predicates are
// resource-specific (a rule's id is its address, an alert's id is metadata, a
// data-ledger query uses `address`/`metadata[k]`), so the caller supplies a
// LeafMapper; structural nodes (and/or/not) are handled here.

// LeafMapper maps one leaf predicate (operator, key, value) to a ledger filter.
// A JSON number reaches it as a json.Number, never a float64, so an integer
// keeps every digit (AGENTS.md, invariant 1).
type LeafMapper func(op, key string, value any) (*commonpb.QueryFilter, error)

// The refusals of a query that would check nothing: a rule on it passes
// whatever happens.
var (
	// ErrEmptyQuery is a query with no predicate, or a $and or a $or with no
	// condition: the Ledger reads an empty $and as every account.
	ErrEmptyQuery = errors.New("the query has no predicate, so it would read the whole ledger or nothing")
	// ErrMatchesAll is a sum over every account, such as the address "*": the
	// balances of a whole ledger sum to zero in double entry.
	ErrMatchesAll = errors.New("the query matches every account, so it would sum the whole ledger: narrow it to the accounts to check")
	// ErrMatchesNone is a query no account can match, such as a $and of two
	// addresses.
	ErrMatchesNone = errors.New("no account can match the query: its conditions exclude each other")
)

// IsEmptyQuery reports whether raw holds no predicate: nothing, null, {}, or
// a string wrapping one of those. A malformed query is not empty: its
// translation reports it.
func IsEmptyQuery(raw json.RawMessage) bool {
	node, err := decodeQueryObject(raw)
	return err == nil && node == nil
}

// TranslateQuery converts a query JSON tree to a QueryFilter. A query that
// would check nothing is refused, never sent: ErrEmptyQuery or ErrMatchesNone.
func TranslateQuery(raw json.RawMessage, leaf LeafMapper) (*commonpb.QueryFilter, error) {
	node, err := decodeQueryObject(raw)
	if err != nil {
		return nil, err
	}

	if node == nil {
		return nil, ErrEmptyQuery
	}

	filter, err := translateNode(node, leaf)
	if err != nil {
		return nil, err
	}
	if matchesNone(filter) {
		return nil, ErrMatchesNone
	}

	return filter, nil
}

// TranslateSumQuery is TranslateQuery for a read that sums the accounts
// matched: a query every account matches is refused too, with ErrMatchesAll.
func TranslateSumQuery(raw json.RawMessage, leaf LeafMapper) (*commonpb.QueryFilter, error) {
	filter, err := TranslateQuery(raw, leaf)
	if err != nil {
		return nil, err
	}
	if matchesAll(filter) {
		return nil, ErrMatchesAll
	}

	return filter, nil
}

// matchesAll reports whether every account matches the filter, from its
// addresses alone: a condition on metadata is never taken for granted.
func matchesAll(f *commonpb.QueryFilter) bool {
	switch n := f.GetFilter().(type) {
	case *commonpb.QueryFilter_And:
		return !slices.ContainsFunc(n.And.GetFilters(), func(sub *commonpb.QueryFilter) bool { return !matchesAll(sub) })
	case *commonpb.QueryFilter_Or:
		return slices.ContainsFunc(n.Or.GetFilters(), matchesAll)
	case *commonpb.QueryFilter_Not:
		return matchesNone(n.Not.GetFilter())
	case *commonpb.QueryFilter_Address:
		prefix, ok := n.Address.GetMatch().(*commonpb.AddressMatch_HardcodedPrefix)
		return ok && prefix.HardcodedPrefix == ""
	default:
		return false
	}
}

// matchesNone reports whether no account can match the filter, from its
// addresses alone.
func matchesNone(f *commonpb.QueryFilter) bool {
	switch n := f.GetFilter().(type) {
	case *commonpb.QueryFilter_And:
		if slices.ContainsFunc(n.And.GetFilters(), matchesNone) {
			return true
		}
		addresses := requiredAddresses(f)
		for i, a := range addresses {
			if slices.ContainsFunc(addresses[i+1:], func(b *commonpb.AddressMatch) bool { return !compatible(a, b) }) {
				return true
			}
		}
		return false
	case *commonpb.QueryFilter_Or:
		return !slices.ContainsFunc(n.Or.GetFilters(), func(sub *commonpb.QueryFilter) bool { return !matchesNone(sub) })
	case *commonpb.QueryFilter_Not:
		return matchesAll(n.Not.GetFilter())
	default:
		return false
	}
}

// requiredAddresses returns the address conditions an account must all meet:
// those of a $and, nested ones included.
func requiredAddresses(f *commonpb.QueryFilter) []*commonpb.AddressMatch {
	if a := f.GetAddress(); a != nil {
		return []*commonpb.AddressMatch{a}
	}
	var out []*commonpb.AddressMatch
	for _, sub := range f.GetAnd().GetFilters() {
		out = append(out, requiredAddresses(sub)...)
	}
	return out
}

// compatible reports whether one address can meet both conditions.
func compatible(a, b *commonpb.AddressMatch) bool {
	exactA, exactB := a.GetHardcodedExact(), b.GetHardcodedExact()
	prefixA, prefixB := a.GetHardcodedPrefix(), b.GetHardcodedPrefix()
	switch {
	case exactA != "" && exactB != "":
		return exactA == exactB
	case exactA != "":
		return strings.HasPrefix(exactA, prefixB)
	case exactB != "":
		return strings.HasPrefix(exactB, prefixA)
	default:
		return strings.HasPrefix(prefixA, prefixB) || strings.HasPrefix(prefixB, prefixA)
	}
}

// DuplicateKey returns a key written twice in one object of raw, at any depth,
// or "". encoding/json keeps the last one and drops the others without a word.
// Two keys that differ by case alone count as one, since encoding/json reads
// both into the same field. Malformed JSON is left for its decoding to report.
func DuplicateKey(raw json.RawMessage) string {
	type object struct {
		keys  map[string]bool // nil for an array
		value bool            // the next token is the value of a key
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var open []object
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if len(open) > 0 {
			if in := &open[len(open)-1]; in.keys != nil {
				if key, ok := tok.(string); ok && !in.value {
					folded := strings.ToLower(key)
					if in.keys[folded] {
						return key
					}
					in.keys[folded], in.value = true, true
					continue
				}
				in.value = false
			}
		}
		switch tok {
		case json.Delim('{'):
			open = append(open, object{keys: map[string]bool{}})
		case json.Delim('['):
			open = append(open, object{})
		case json.Delim('}'), json.Delim(']'):
			open = open[:len(open)-1]
		}
	}
}

// decodeQueryObject unmarshals a query into a single-key map, tolerating a value
// that is a JSON string wrapping the object (some template compilers emit that).
func decodeQueryObject(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	// A string-wrapped object: "{\"$match\":...}" → unwrap once.
	var asString string
	if json.Unmarshal(raw, &asString) == nil {
		if asString == "" {
			return nil, nil
		}

		raw = json.RawMessage(asString)
	}

	if key := DuplicateKey(raw); key != "" {
		return nil, fmt.Errorf("decode query %q: %q is written twice", string(raw), key)
	}

	// UseNumber keeps a number as written: a float64 would round an integer
	// past 2^53 to its neighbour, and the filter would test another value.
	var node map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&node); err != nil {
		return nil, fmt.Errorf("decode query %q: %w", string(raw), err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decode query %q: data after the query object", string(raw))
	}

	if len(node) == 0 {
		return nil, nil
	}

	return node, nil
}

func translateNode(node map[string]any, leaf LeafMapper) (*commonpb.QueryFilter, error) {
	op, val, err := singleMapKey(node)
	if err != nil {
		return nil, err
	}

	switch op {
	case "$and", "$or":
		items, ok := val.([]any)
		if !ok {
			return nil, fmt.Errorf("%s expects an array", op)
		}
		if len(items) == 0 {
			return nil, fmt.Errorf("%s has no condition: %w", op, ErrEmptyQuery)
		}

		subs := make([]*commonpb.QueryFilter, 0, len(items))
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s item must be an object", op)
			}
			if len(m) == 0 {
				return nil, fmt.Errorf("%s has an empty condition: %w", op, ErrEmptyQuery)
			}

			sub, serr := translateNode(m, leaf)
			if serr != nil {
				return nil, serr
			}

			subs = append(subs, sub)
		}

		if op == "$and" {
			return FilterAll(subs...), nil
		}

		return FilterAny(subs...), nil

	case "$not":
		m, ok := val.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("$not expects an object")
		}

		sub, serr := translateNode(m, leaf)
		if serr != nil {
			return nil, serr
		}

		return FilterNot(sub), nil

	default:
		m, ok := val.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s expects an object", op)
		}

		key, value, kerr := singleMapKey(m)
		if kerr != nil {
			return nil, kerr
		}

		return leaf(op, key, value)
	}
}

// singleMapKey returns the sole (key, value) of a one-entry map — the shape of
// every query JSON node.
func singleMapKey(m map[string]any) (string, any, error) {
	if len(m) != 1 {
		return "", nil, fmt.Errorf("expected exactly one key, got %d", len(m))
	}

	for k, v := range m {
		return k, v, nil
	}

	return "", nil, nil // unreachable (len checked above)
}
