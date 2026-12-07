package service

import (
	"context"
	"fmt"

	"github.com/formancehq/reconciliation/internal/models"
)

// subjectCtxKey carries the caller's verified access-token subject. It is set by
// the HTTP layer's subjectMiddleware (see internal/api) and read here so the
// service layer never has to know about HTTP or JWTs.
type subjectCtxKey struct{}

// WithSubject binds the verified end-user subject onto a context. Exported so the
// HTTP middleware (a different package) and tests can populate it.
func WithSubject(ctx context.Context, subject string) context.Context {
	return context.WithValue(ctx, subjectCtxKey{}, subject)
}

// SubjectFromContext returns the verified subject bound by subjectMiddleware and
// whether one was present. Empty/absent means the caller was not authenticated
// (e.g. auth disabled in local dev).
func SubjectFromContext(ctx context.Context) (string, bool) {
	s, ok := ctx.Value(subjectCtxKey{}).(string)
	return s, ok && s != ""
}

// authEnforcedCtxKey marks a request that went through enforced token
// authentication: its actor must come from the token, never from `by`.
type authEnforcedCtxKey struct{}

// WithAuthEnforced marks the context of a request authenticated upstream.
func WithAuthEnforced(ctx context.Context) context.Context {
	return context.WithValue(ctx, authEnforcedCtxKey{}, true)
}

func authEnforced(ctx context.Context) bool {
	on, _ := ctx.Value(authEnforcedCtxKey{}).(bool)
	return on
}

// AnonymousActor is the actor recorded when the caller is not authenticated
// (auth disabled, as in local development): nobody vouches for an identity, so
// none is recorded.
const AnonymousActor = "anonymous"

// resolveActor decides the actor of a lifecycle transition and records its
// provenance (EN-1930, P1.2). The actor comes from the caller's token, never
// from the request: alert actions carry no `by` (RFC 0022). With auth enforced,
// a token that names no subject is refused. With auth off, the action is
// recorded as AnonymousActor, tagged as such.
//
// The returned `by` is what lands in the model's By field (so read paths and
// the UI keep working); the returned Actor is the tamper-evident provenance
// that travels inside the signed metadata alongside it.
func resolveActor(ctx context.Context) (string, *models.Actor, error) {
	if subject, ok := SubjectFromContext(ctx); ok {
		if len(subject) > MaxActorBytes {
			return "", nil, fmt.Errorf("%w: the access token's subject is %d bytes, at most %d", ErrValidation, len(subject), MaxActorBytes)
		}
		return subject, &models.Actor{
			Subject: subject,
			Source:  models.ActorSourceToken,
		}, nil
	}

	if authEnforced(ctx) {
		return "", nil, fmt.Errorf("%w: the access token names no subject (sub or client_id), so the action cannot be attributed", ErrValidation)
	}

	return AnonymousActor, &models.Actor{Source: models.ActorSourceAnonymous}, nil
}
