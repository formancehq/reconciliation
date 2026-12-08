package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/models"
)

func TestResolveActor(t *testing.T) {
	t.Parallel()

	t.Run("the verified subject is the actor", func(t *testing.T) {
		ctx := WithSubject(context.Background(), "auth0|alice")
		by, actor, err := resolveActor(ctx)
		require.NoError(t, err)
		assert.Equal(t, "auth0|alice", by)
		require.NotNil(t, actor)
		assert.Equal(t, models.ActorSourceToken, actor.Source)
		assert.Equal(t, "auth0|alice", actor.Subject)
		assert.Empty(t, actor.Declared)
	})

	t.Run("without authentication the actor is anonymous", func(t *testing.T) {
		by, actor, err := resolveActor(context.Background())
		require.NoError(t, err)
		assert.Equal(t, AnonymousActor, by)
		require.NotNil(t, actor)
		assert.Equal(t, models.ActorSourceAnonymous, actor.Source)
		assert.Empty(t, actor.Subject)
		assert.Empty(t, actor.Declared)
	})

	t.Run("an authenticated token without a subject is a validation error, so 400", func(t *testing.T) {
		_, _, err := resolveActor(WithAuthEnforced(context.Background()))
		require.ErrorIs(t, err, ErrValidation)
		assert.Contains(t, err.Error(), "names no subject")
	})
}
