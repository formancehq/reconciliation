package ledgerstate

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// ScriptMode chooses how the adapter sends its Numscript. The postings are the
// same in every mode; only what the ledger receives and compiles differs.
type ScriptMode int

const (
	// ScriptsInline sends each transaction's script with its addresses and
	// amounts written in, so every script text is different.
	ScriptsInline ScriptMode = iota
	// ScriptsVars sends one of a few constant programs with its variables,
	// so the ledger compiles each program once and caches it.
	ScriptsVars
	// ScriptsStored saves the programs in the ledger's Numscript library at
	// Provision, at a pinned version, and references them by name: the batch
	// carries no script text, and the audit names the program.
	ScriptsStored
)

// ParseScriptMode reads "inline", "vars" or "stored".
func ParseScriptMode(s string) (ScriptMode, error) {
	switch s {
	case "inline":
		return ScriptsInline, nil
	case "vars":
		return ScriptsVars, nil
	case "stored":
		return ScriptsStored, nil
	}
	return 0, fmt.Errorf("script mode %q: want inline, vars or stored", s)
}

// scriptsVersion pins the stored programs. A version is immutable in the
// ledger: change a program, change this version. 1.1.0: cs_guard and
// cs_bump_hold read balances instead of using TRANSIENT accounts.
const scriptsVersion = "1.1.0"

// maxSlots is the number of assets a program moves out, and in, at most. The
// planner moves at most two each way (a reopen from accepted gives back
// ACCEPTED and takes OPEN and OCC); a write that moves more falls back to an
// inline script. An unused slot sends zero of V, which posts nothing.
const maxSlots = 2

const padding = assetVersion + " 0"

// programs are the adapter's Numscript programs, by name. Each one does what
// its inline counterpart does (writeScript, bumpScript, holdScript,
// guardScript, the record self-posting).
var programs = map[string]string{
	"cs_write": `vars {
	account $entity
	account $gauge
	monetary $out1
	monetary $out2
	monetary $in1
	monetary $in2
}
send $out1 (
	source = $entity
	destination = $gauge
)
send $out2 (
	source = $entity
	destination = $gauge
)
send [V 1] (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
send $in1 (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
send $in2 (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
`,
	"cs_bump": `vars {
	account $entity
	account $gauge
	monetary $add1
	monetary $add2
}
send $add1 (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
send $add2 (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
`,
	"cs_bump_hold": `vars {
	account $entity
	account $gauge
	asset $held
	monetary $add1
	monetary $add2
	monetary $have = balance($entity, $held)
}
save $have - [$held 1] from $entity
send $add1 (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
send $add2 (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
`,
	"cs_guard": `vars {
	account $entity
	account $gauge
	monetary $n
	monetary $v = balance($entity, V)
}
send [CSR 1] (
	source = $gauge allowing unbounded overdraft
	destination = $gauge
)
save $v - $n from $entity
save $n - $v from $entity
`,
	"cs_record": `vars {
	account $gauge
}
send [CSR 1] (
	source = $gauge allowing unbounded overdraft
	destination = $gauge
)
`,
}

// slots fills n monetary variables named prefix1..prefixN from the assets of
// amounts with the given sign, in asset order. It reports false when they do
// not fit.
func slots(vars map[string]string, prefix string, amounts map[string]int64, positive bool) bool {
	i := 0
	for _, a := range slices.Sorted(maps.Keys(amounts)) {
		d := amounts[a]
		if (d > 0) != positive || d == 0 {
			continue
		}
		if i == maxSlots {
			return false
		}
		i++
		if d < 0 {
			d = -d
		}
		vars[fmt.Sprintf("%s%d", prefix, i)] = fmt.Sprintf("%s %d", a, d)
	}
	for ; i < maxSlots; i++ {
		vars[fmt.Sprintf("%s%d", prefix, i+1)] = padding
	}
	return true
}

func writeVars(entity, gauge string, move map[string]int64) (map[string]string, bool) {
	v := map[string]string{"entity": entity, "gauge": gauge}
	return v, slots(v, "out", move, false) && slots(v, "in", move, true)
}

func bumpVars(entity, gauge string, add map[string]int64) (map[string]string, bool) {
	v := map[string]string{"entity": entity, "gauge": gauge}
	return v, slots(v, "add", add, true)
}

// setScript puts on the payload either the inline script or the program and
// its variables, by the store's mode. vars nil means the program does not fit:
// the inline script goes.
func (s *Store) setScript(p *servicepb.CreateTransactionPayload, program string, vars map[string]string, inline string) {
	switch {
	case s.scripts == ScriptsInline || vars == nil:
		p.Script = &commonpb.Script{Plain: inline}
	case s.scripts == ScriptsVars:
		p.Script = &commonpb.Script{Plain: programs[program], Vars: vars}
	default:
		p.ScriptReference = &servicepb.ScriptReference{Name: program, Version: scriptsVersion, Vars: vars}
	}
}

// SetScriptMode chooses how the store sends its Numscript. ScriptsStored needs
// Provision to save the programs first.
func (s *Store) SetScriptMode(m ScriptMode) { s.scripts = m }

// saveScripts saves the programs in the ledger's library at scriptsVersion.
// A version already saved is kept: versions are immutable.
func (s *Store) saveScripts(ctx context.Context) error {
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		if err := s.client.SaveNumscript(ctx, s.ledger, name, programs[name], scriptsVersion); err != nil {
			return fmt.Errorf("save numscript %s@%s: %w", name, scriptsVersion, err)
		}
	}
	return nil
}
