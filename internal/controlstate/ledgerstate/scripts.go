package ledgerstate

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// scriptsVersion pins the stored programs. A version is immutable in the
// ledger: change a program, change this version.
const scriptsVersion = "1.3.0"

// padding fills an unused slot of cs_write: zero of V, which posts nothing.
const padding = assetVersion + " 0"

// programs are the adapter's Numscript programs, by name. Provision saves them
// in the ledger's Numscript library; each transaction names one and gives its
// variables. The batch carries no script text, and the audit names the program.
//
// cs_write gives back the units the write moves out, takes the next version,
// then takes the units it moves in: one asset each way.
// cs_record posts from the gauge to itself, to carry the metadata of a claim
// marker.
var programs = map[string]string{
	"cs_write": `vars {
	account $entity
	account $gauge
	monetary $out
	monetary $in
}
send $out (
	source = $entity
	destination = $gauge
)
send [V 1] (
	source = $gauge allowing unbounded overdraft
	destination = $entity
)
send $in (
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

// writeScript references the program that moves the entity to its next
// version, with the unit it gives back and the unit it takes.
// UnitOfWork.Validate refuses a write that moves more than one asset one way.
func writeScript(entity, gauge string, move map[string]int64) *servicepb.ScriptReference {
	vars := map[string]string{"entity": entity, "gauge": gauge, "out": padding, "in": padding}
	for asset, d := range move {
		if d < 0 {
			vars["out"] = fmt.Sprintf("%s %d", asset, -d)
		} else {
			vars["in"] = fmt.Sprintf("%s %d", asset, d)
		}
	}
	return &servicepb.ScriptReference{Name: "cs_write", Version: scriptsVersion, Vars: vars}
}

// recordScript references the program that carries a claim marker.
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
