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

// Generic is a layout for any key, used by the contract suite: the address
// is <ns>:<kind>:<id segments>, each ":"-separated segment of the ID kept
// readable, and each group of entities has its gauge. Index lists, per
// kind, the fields indexed for List; IndexRecords, per record kind, those
// indexed for Records, the "" entry for every kind.
type Generic struct {
	NS           string
	Index        map[string][]string
	IndexRecords map[string][]string
}

func (g Generic) Address(k controlstate.Key) (string, error) {
	parts := []string{g.NS, segment(k.Kind)}
	for _, p := range strings.Split(k.ID, ":") {
		parts = append(parts, segment(p))
	}
	return strings.Join(parts, ":"), nil
}
func (g Generic) KeyOf(address string) (controlstate.Key, bool) {
	p := strings.Split(address, ":")
	if len(p) < 3 || p[0] != g.NS {
		return controlstate.Key{}, false
	}
	for i, seg := range p[1:] {
		if enc, ok := strings.CutPrefix(seg, "_"); ok {
			b, err := hex.DecodeString(enc)
			if err != nil {
				return controlstate.Key{}, false
			}
			p[i+1] = string(b)
		}
	}
	return controlstate.Key{Kind: p[1], ID: strings.Join(p[2:], ":")}, true
}
func (g Generic) Prefix(kind string) (string, error) {
	if kind == "" {
		return "", fmt.Errorf("%w: empty kind", controlstate.ErrInvalid)
	}
	return g.NS + ":" + segment(kind) + ":", nil
}
func (g Generic) Gauge(k controlstate.Key) (string, error) {
	return g.NS + ":pool:" + segment(controlstate.CountsOf(k).ID), nil
}
func (g Generic) Reference(k controlstate.Key, v controlstate.Version) string {
	addr, _ := g.Address(k)
	return fmt.Sprintf("%s:v%d", addr, v)
}
func (g Generic) Indexed(kind string) []string                   { return g.Index[kind] }
func (g Generic) AccountTypes() map[string]*commonpb.AccountType { return nil }
func (g Generic) AccountIndexes() []string {
	var out []string
	for _, fields := range g.Index {
		for _, f := range fields {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out
}
func (g Generic) RecordIndexed(kind string) []string {
	if kind == "" {
		return g.IndexRecords[""]
	}
	return slices.Concat(g.IndexRecords[""], g.IndexRecords[kind])
}
func (g Generic) TxIndexes() []string {
	var out []string
	for _, fields := range g.IndexRecords {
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
