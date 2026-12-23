package controlstate

import (
	"context"
	"errors"
)

// ErrClaimed means another unit of work holds the claim: this one was refused
// as a whole, and nothing was written.
var ErrClaimed = errors.New("controlstate: claim already held")

// Claim is an idempotency marker (RFC 0022, Idempotency-Key storage). Its Ref
// is unique for the life of the store: a second unit of work that carries the
// same Ref is refused with ErrClaimed. A unit of work that is refused for any
// reason leaves its Ref free.
//
// The marker writes no entity, version or balance. On a ledger, it is one
// unit of the record asset from the gauge of the unit's first entity back to
// itself.
type Claim struct {
	Ref string
	// Fields are stored with the marker, such as the request fingerprint,
	// and never change.
	Fields map[string]string
}

// Claimed is a committed claim marker. On a ledger, Seq is its transaction ID.
type Claimed struct {
	Claim
	Seq uint64
}

// ClaimStore reads claim markers.
type ClaimStore interface {
	// LookupClaim returns the marker that holds ref, and false when none
	// does.
	LookupClaim(ctx context.Context, ref string) (Claimed, bool, error)
}

// ClaimIntent is the claim a request asks for: the first unit of work that
// the request commits through a Claiming store carries it.
type ClaimIntent struct {
	claim     Claim
	committed bool
}

// NewClaimIntent returns the intent to claim ref, with the given marker
// fields.
func NewClaimIntent(ref string, fields map[string]string) *ClaimIntent {
	return &ClaimIntent{claim: Claim{Ref: ref, Fields: fields}}
}

// Committed reports whether this request committed its marker.
func (i *ClaimIntent) Committed() bool { return i.committed }

type claimIntentKey struct{}

// WithClaimIntent binds a claim intent to a request's context.
func WithClaimIntent(ctx context.Context, in *ClaimIntent) context.Context {
	return context.WithValue(ctx, claimIntentKey{}, in)
}

func claimIntentFrom(ctx context.Context) *ClaimIntent {
	in, _ := ctx.Value(claimIntentKey{}).(*ClaimIntent)
	return in
}

// AnnotateClaim adds a field to the marker of the request bound to ctx, if
// any, such as the ID of the entity the request creates: a replay reads the
// entity back by it. Call it before the request's first commit.
func AnnotateClaim(ctx context.Context, field, value string) {
	if in := claimIntentFrom(ctx); in != nil {
		in.claim.Fields[field] = value
	}
}

// Claiming wraps a store so that the first unit of work a request commits
// carries the request's claim intent, when its context has one. A request
// commits its units of work one after the other.
//
// A unit of work marked Partial is left out: a request cut short after it has
// no marker, so sending it again runs it again. It must be safe to repeat.
//
// The claim is part of the unit's content, so two requests with different Refs
// are never taken for one another.
func Claiming(next Store) Store { return claiming{Store: next} }

type claiming struct{ Store }

func (c claiming) Commit(ctx context.Context, uow UnitOfWork) (Receipt, error) {
	in := claimIntentFrom(ctx)
	if in == nil || in.committed || uow.Partial {
		return c.Store.Commit(ctx, uow)
	}
	uow.Claim = &in.claim
	r, err := c.Store.Commit(ctx, uow)
	in.committed = err == nil
	return r, err
}
