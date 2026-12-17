package ledgerstate

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// A unit of work that breaks a metadata limit fails before the ledger sees
// it, so its key is not consumed.
func TestCommitChecksMetadataLimitsFirst(t *testing.T) {
	s := &Store{ledger: "c", layout: Recon{}, limits: DefaultLimits} // no client: nothing may reach it
	rule := controlstate.Key{Kind: KindRule, ID: "0193c5a2-7f2b-7c3e-9f00-2a6b4c8d1e7f"}
	write := func(v string) controlstate.UnitOfWork {
		return controlstate.UnitOfWork{
			IdempotencyKey: "k",
			Expect:         []controlstate.Precondition{controlstate.ExpectAbsent(rule)},
			Put:            []controlstate.Write{{Key: rule, Fields: map[string]string{"spec": v}}},
		}
	}
	_, err := s.Commit(t.Context(), write(strings.Repeat("x", 17<<10)))
	require.ErrorIs(t, err, controlstate.ErrInvalid)
	assert.Contains(t, err.Error(), "16384")

	s.limits.ValueBytes = 32 << 10
	s.limits.EntityBytes = 8 << 10
	_, err = s.Commit(t.Context(), write(strings.Repeat("x", 17<<10)))
	require.ErrorIs(t, err, controlstate.ErrInvalid, "the cluster's own limits apply")
}

func TestLimitsOfKeepsDefaultsForUnsetFields(t *testing.T) {
	assert.Equal(t, DefaultLimits, limitsOf(nil))
	l := limitsOf(&commonpb.ClusterPolicy{MetadataMaxValueBytes: 1 << 20, IdempotencyTtlMicros: 3_600_000_000})
	assert.Equal(t, uint64(1<<20), l.ValueBytes)
	assert.Equal(t, DefaultLimits.KeyBytes, l.KeyBytes)
	assert.Equal(t, "1h0m0s", l.IdempotencyTTL.String())
}

// A retention of 0 means that the ledger never expires a key, unlike a
// metadata limit of 0. Without a policy, the default holds.
func TestARetentionOfZeroNeverExpires(t *testing.T) {
	assert.Equal(t, "24h0m0s", limitsOf(nil).IdempotencyRetention())
	assert.Equal(t, "1h0m0s", limitsOf(&commonpb.ClusterPolicy{IdempotencyTtlMicros: 3_600_000_000}).IdempotencyRetention())
	l := limitsOf(&commonpb.ClusterPolicy{MetadataMaxValueBytes: 1 << 20})
	assert.Zero(t, l.IdempotencyTTL)
	assert.Equal(t, "forever", l.IdempotencyRetention())
}
