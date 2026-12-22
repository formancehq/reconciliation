package templates

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"sort"
	"strings"

	"github.com/formancehq/reconciliation/internal/ledgerschema"
	"github.com/formancehq/reconciliation/internal/models"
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

// unmarshalSpec decodes a template spec strictly and returns ErrInvalidSpec-
// wrapped errors so every template's Validate produces a uniform error class.
// An unknown field is refused and named: a misspelled or retired field would
// otherwise be dropped silently and the rule would check something else than
// what its author wrote. So would a key written twice, of which only the last
// one counts.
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
	if key := ledgerschema.DuplicateKey(raw); key != "" {
		return fmt.Errorf("%w: %q is written twice in the same object", ErrInvalidSpec, key)
	}
	return nil
}

// CheckID identifies what a rule checks: its template and its spec, however the
// JSON is written. An acceptance holds for one check, so what a spec says
// besides is left out: how many alerts open, what the evidence shows, and the
// accounts budget.
func CheckID(kind models.TemplateKind, spec json.RawMessage) string {
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(spec))
	dec.UseNumber()
	if err := dec.Decode(&fields); err == nil {
		for _, k := range []string{"maxAlerts", "contextKeys", "maxAccountsScanned"} {
			delete(fields, k)
		}
		if b, err := json.Marshal(fields); err == nil {
			spec = b
		}
	}
	sum := sha256.Sum256(append([]byte(kind+"\n"), spec...))
	return hex.EncodeToString(sum[:16])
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
