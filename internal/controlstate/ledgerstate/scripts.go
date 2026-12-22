package ledgerstate

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// scriptsVersion pins the stored programs. A version is immutable in the
// ledger: change a program, change this version.
const scriptsVersion = "1.2.0"

// padding fills an unused slot of cs_write: zero of V, which posts nothing.
const padding = assetVersion + " 0"

// programs are the adapter's Numscript programs, by name. Provision saves them
// in the ledger's Numscript library; each transaction names one and gives its
// variables. The batch carries no script text, and the audit names the program.
//
// cs_write gives back the units the write moves out, takes the next version,
// then takes the units it moves in. It has controlstate.MaxMoves slots each way.
// cs_record posts from the gauge to itself, to carry metadata.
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
	"cs_record": `vars {
	account $gauge
}
send [CSR 1] (
	source = $gauge allowing unbounded overdraft
	destination = $gauge
)
`,
}

// slots fills the variables prefix1..prefixN, N being controlstate.MaxMoves,
// from the assets of amounts with the given sign, in asset order so that a
// replay is byte-equal. UnitOfWork.Validate refuses a write with more.
func slots(vars map[string]string, prefix string, amounts map[string]int64, positive bool) {
	i := 0
	for _, a := range slices.Sorted(maps.Keys(amounts)) {
		d := amounts[a]
		if (d > 0) != positive {
			continue
		}
		if d < 0 {
			d = -d
		}
		i++
		vars[fmt.Sprintf("%s%d", prefix, i)] = fmt.Sprintf("%s %d", a, d)
	}
	for i < controlstate.MaxMoves {
		i++
		vars[fmt.Sprintf("%s%d", prefix, i)] = padding
	}
}

// writeScript references the program that moves the entity to its next
// version, with the units it gives back and takes.
func writeScript(entity, gauge string, move map[string]int64) *servicepb.ScriptReference {
	vars := map[string]string{"entity": entity, "gauge": gauge}
	slots(vars, "out", move, false)
	slots(vars, "in", move, true)
	return &servicepb.ScriptReference{Name: "cs_write", Version: scriptsVersion, Vars: vars}
}

// recordScript references the program that carries a record or a marker.
func recordScript(gauge string) *servicepb.ScriptReference {
	return &servicepb.ScriptReference{Name: "cs_record", Version: scriptsVersion, Vars: map[string]string{"gauge": gauge}}
}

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
