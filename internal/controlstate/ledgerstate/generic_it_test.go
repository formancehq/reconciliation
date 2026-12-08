//go:build it

package ledgerstate_test

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

var plainSegment = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// segment keeps a plain value as it is and hex-encodes anything else behind
// an underscore, which plain values never contain.
func segment(s string) string {
	if plainSegment.MatchString(s) {
		return s
	}
	return "_" + hex.EncodeToString([]byte(s))
}

func transientType(name, pattern string) *commonpb.AccountType {
	return &commonpb.AccountType{Name: name, Pattern: pattern, Persistence: commonpb.AccountTypePersistence_ACCOUNT_TYPE_TRANSIENT}
}

// Generic is a layout for any key, used by the contract suite: the address
// is <ns>:<kind>:<id segments>, each ":"-separated segment of the ID kept
// readable, and one gauge serves the whole namespace. Project lists, per
// kind, the fields projected and indexed for List; ProjectRecords, per record
// kind, those projected and indexed for Records, the "" entry for every kind.
type Generic struct {
	NS             string
	Project        map[string][]string
	ProjectRecords map[string][]string
}

func (g Generic) Address(k controlstate.Key) (string, error) {
	parts := []string{g.NS, segment(k.Kind)}
	for _, p := range strings.Split(k.ID, ":") {
		parts = append(parts, segment(p))
	}
	return strings.Join(parts, ":"), nil
}
func (g Generic) Prefix(kind string) (string, error) {
	if kind == "" {
		return "", fmt.Errorf("%w: empty kind", controlstate.ErrInvalid)
	}
	return g.NS + ":" + segment(kind) + ":", nil
}
func (g Generic) Gauge(controlstate.Key) (string, error) { return g.NS + ":pool", nil }
func (g Generic) Reference(k controlstate.Key, v controlstate.Version) string {
	addr, _ := g.Address(k)
	return fmt.Sprintf("%s:v%d", addr, v)
}
func (g Generic) Guards() (string, string)                    { return g.NS + ":guard:a", g.NS + ":guard:b" }
func (g Generic) Projected(kind string) []string              { return g.Project[kind] }
func (Generic) TxMetadata(controlstate.Key) map[string]string { return nil }
func (g Generic) AccountTypes() map[string]*commonpb.AccountType {
	a, b := g.Guards()
	return map[string]*commonpb.AccountType{
		g.NS + "-guard-a": transientType(g.NS+"-guard-a", a),
		g.NS + "-guard-b": transientType(g.NS+"-guard-b", b),
	}
}
func (g Generic) AccountIndexes() []string {
	var out []string
	for _, fields := range g.Project {
		for _, f := range fields {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out
}
func (g Generic) RecordProjected(kind string) []string {
	if kind == "" {
		return g.ProjectRecords[""]
	}
	return slices.Concat(g.ProjectRecords[""], g.ProjectRecords[kind])
}
func (g Generic) TxIndexes() []string {
	var out []string
	for _, fields := range g.ProjectRecords {
		for _, f := range fields {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out
}

// alertID builds the key ID of an alert: rule, period, fingerprint hash.
func alertID(ruleID, period, fpHash string) string { return ruleID + ":" + period + ":" + fpHash }
