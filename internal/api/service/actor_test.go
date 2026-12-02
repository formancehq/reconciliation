package service

import (
	"context"
	"testing"

	"github.com/formancehq/reconciliation/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveActor(t *testing.T) {
	t.Parallel()

	t.Run("verified subject is authoritative, declared demoted to a note", func(t *testing.T) {
		ctx := WithSubject(context.Background(), "auth0|alice")
		by, actor, err := resolveActor(ctx, "someone-else@acme.com")
		require.NoError(t, err)
		assert.Equal(t, "auth0|alice", by, "By is the verified subject, not the self-declared name")
		require.NotNil(t, actor)
		assert.Equal(t, models.ActorSourceToken, actor.Source)
		assert.Equal(t, "auth0|alice", actor.Subject)
		assert.Equal(t, "someone-else@acme.com", actor.Declared, "self-declared name preserved as a note")
	})

	t.Run("no subject falls back to the declared name, tagged unverified", func(t *testing.T) {
		by, actor, err := resolveActor(context.Background(), "ops@acme.com")
		require.NoError(t, err)
		assert.Equal(t, "ops@acme.com", by)
		require.NotNil(t, actor)
		assert.Equal(t, models.ActorSourceDeclared, actor.Source)
		assert.Empty(t, actor.Subject)
		assert.Equal(t, "ops@acme.com", actor.Declared)
	})

	t.Run("unauthenticated and unattributed is a validation error, so 400", func(t *testing.T) {
		_, _, err := resolveActor(context.Background(), "   ")
		require.ErrorIs(t, err, ErrValidation)
		assert.Contains(t, err.Error(), "not authenticated")
	})

	t.Run("an authenticated token without a subject cannot declare an actor", func(t *testing.T) {
		_, _, err := resolveActor(WithAuthEnforced(context.Background()), "ceo@acme.com")
		require.ErrorIs(t, err, ErrValidation)
	})
}
