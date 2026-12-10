package controlstatetest

import (
	"context"
	"maps"
	"strconv"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// SetEnabled turns a rule on or off the way the API does (PATCH /rules/{id}
// with enabled): it reads the rule, and writes its definition back with the
// flag changed, through rulelife.Update. ifMatch is the rule version the
// caller read; Absent skips the check. The flag the rule already has writes
// nothing.
func SetEnabled(ctx context.Context, cs controlstate.ControlState, ruleID string, enabled bool, ifMatch controlstate.Version, at string) (controlstate.Versions, error) {
	ruleKey, seqKey := rulelife.Keys(ruleID)
	read, err := cs.Load(ctx, ruleKey, seqKey)
	if err != nil {
		return nil, err
	}
	fields := maps.Clone(read.Get(ruleKey).Fields)
	if fields == nil {
		fields = map[string]string{}
	}
	fields[rulelife.FieldEnabled] = strconv.FormatBool(enabled)
	return rulelife.Update(ctx, cs, read, ruleID, fields, ifMatch, at, 3, nil)
}
