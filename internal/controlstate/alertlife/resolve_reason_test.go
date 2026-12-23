package alertlife_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
)

// Without an evaluation to prove that the gap is gone, a resolution says why:
// a note, or the transactions that fixed it.
func TestAResolutionWithoutTheCheckNeedsAReason(t *testing.T) {
	for name, tc := range map[string]struct {
		note, refs string
		ok         bool
	}{
		"nothing":       {},
		"a note":        {note: "booked by hand", ok: true},
		"a transaction": {refs: `["main#42"]`, ok: true},
		"both of them":  {note: "booked", refs: `["main#42"]`, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.eval(fail("a", "-1"))
			a := f.action("a")
			a.Note = tc.note
			if tc.refs != "" {
				a.Extra = map[string]string{alertlife.FieldTransactionRefs: tc.refs}
			}
			_, err := alertlife.Resolve(t.Context(), f.s, a)
			if tc.ok {
				require.NoError(t, err)
				assert.Equal(t, alertlife.StatusResolved, f.alert("a").Fields[alertlife.FieldStatus])
				return
			}
			require.ErrorIs(t, err, alertlife.ErrBadRequest)
			assert.Equal(t, alertlife.StatusOpen, f.alert("a").Fields[alertlife.FieldStatus], "nothing written")
		})
	}
}
