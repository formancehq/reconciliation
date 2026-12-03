package ledger

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Signing is optional unless the cluster requires it (RFC 0022, M1).
func TestSigningPolicy(t *testing.T) {
	assert.NoError(t, signingPolicy(false, false), "unsigned on a cluster that allows it")
	assert.NoError(t, signingPolicy(false, true))
	assert.NoError(t, signingPolicy(true, true))
	assert.ErrorIs(t, signingPolicy(true, false), ErrSignaturesRequired)
}
