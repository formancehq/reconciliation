package templates

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"sort"
	"strings"

	"github.com/formancehq/reconciliation/internal/engine"
)

// zeroIfNil normalises a missing per-asset balance to 0. Shared by every
// template that diffs/aggregates balances across an asset union (a source
// absent for an asset reads as 0).
func zeroIfNil(v *big.Int) *big.Int {
	if v == nil {
		return big.NewInt(0)
	}
	return v
}

// ErrResolverUnavailable is returned when a template requires a resolver
// (ledger) the engine wasn't wired with. Distinct from ErrInvalidSpec so
// callers can decide whether the operator's config is wrong (404-class) vs the
// engine's wiring is wrong (500-class).
var ErrResolverUnavailable = errors.New("required resolver is not configured")

// hasMeaningfulJSON returns true iff the RawMessage holds a non-null, non-empty
// JSON value. Marshalling a struct with a nil json.RawMessage field produces
// `null` (4 bytes) on round-trip — so `len(raw) > 0` is not enough; we also
// reject the literal `null` token.
func hasMeaningfulJSON(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	return strings.TrimSpace(string(raw)) != "null"
}

// fingerprintFor builds a deterministic fingerprint string from a sequence of
// (axis, value) pairs. The axes are joined by '|' in input order — so callers
// MUST pass axes in the canonical order for the template (e.g. always
// "asset" before "account").
func fingerprintFor(pairs ...string) string {
	if len(pairs)%2 != 0 {
		panic("fingerprintFor: pairs must have even length")
	}
	var out string
	for i := 0; i < len(pairs); i += 2 {
		if i > 0 {
			out += "|"
		}
		out += pairs[i] + ":" + pairs[i+1]
	}
	return out
}

// sortedKeys returns the keys of a map[string]V in lexicographic order. Used
// to keep Outcome iteration order deterministic so fingerprints are stable
// across runs.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// unionAssets returns the lex-sorted union of asset codes across the input maps.
func unionAssets[V any](maps ...map[string]V) []string {
	seen := map[string]struct{}{}
	for _, m := range maps {
		for k := range m {
			seen[k] = struct{}{}
		}
	}
	return sortedKeys(seen)
}

// requireResolvers checks that every resolver the caller names is wired up
// before the template tries to call it. Calling AggregateBalance / etc. on a
// nil interface value panics with a nil-pointer dereference, which surfaces
// to the API as a 500 with no useful detail — this returns a clear error
// instead so the operator sees "engine resolver X is not configured".
func requireResolvers(r engine.Resolvers, needs ...string) error {
	for _, name := range needs {
		switch name {
		case "ledger":
			if r.Ledger == nil {
				return fmt.Errorf("%w: ledger", ErrResolverUnavailable)
			}
		default:
			return fmt.Errorf("%w: unknown resolver %q", ErrResolverUnavailable, name)
		}
	}
	return nil
}

// unmarshalSpec decodes a template spec strictly and returns ErrInvalidSpec-
// wrapped errors so every template's Validate produces a uniform error class.
// An unknown field is refused and named: a misspelled or retired field would
// otherwise be dropped silently and the rule would check something else than
// what its author wrote.
func unmarshalSpec(raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: spec is empty", ErrInvalidSpec)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		if field, ok := unknownField(err); ok {
			if field == "tolerance" && hasJSONField(into, "tolerances") {
				return fmt.Errorf("%w: tolerance was replaced by tolerances, a map of asset to an integer in minor units (field: tolerance)", ErrInvalidSpec)
			}
			return fmt.Errorf("%w: unknown field %q", ErrInvalidSpec, field)
		}
		return fmt.Errorf("%w: %v", ErrInvalidSpec, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: spec must be a single JSON value", ErrInvalidSpec)
	}
	return nil
}

// unknownField extracts the field name from encoding/json's unknown-field
// error, which has no typed form.
func unknownField(err error) (string, bool) {
	rest, ok := strings.CutPrefix(err.Error(), "json: unknown field ")
	if !ok {
		return "", false
	}
	return strings.Trim(rest, `"`), true
}

// hasJSONField reports whether the struct v points to has a field encoded
// under name.
func hasJSONField(v any, name string) bool {
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return false
	}
	for f := range t.Fields() {
		if tag, _, _ := strings.Cut(f.Tag.Get("json"), ","); tag == name {
			return true
		}
	}
	return false
}
