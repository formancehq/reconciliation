package controlstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
)

// ErrClaimed means another commit holds the claim's Ref: the unit of work
// was refused as a whole and nothing was written. The error is a
// *ClaimedError, which names the marker that holds the Ref.
var ErrClaimed = errors.New("controlstate: claim already held")

// ClaimedError is the refusal of a unit of work whose claim Ref is held.
type ClaimedError struct {
	Ref string
	// Seq is the position of the marker that holds Ref; on a ledger, its
	// transaction ID. Zero when the store could not name it.
	Seq uint64
}

func (e *ClaimedError) Error() string {
	return fmt.Sprintf("%s: %q by marker %d", ErrClaimed, e.Ref, e.Seq)
}

func (e *ClaimedError) Is(target error) bool { return target == ErrClaimed }

// Bounds of a claim, so that its marker fits a Ledger transaction with room
// to spare: the reference with its prefix, and the fields as metadata (the
// Ledger allows 16 KiB per value, 64 KiB and 128 entries per entity). Each
// field is bounded, and so are all of them together, names included: sixteen
// fields of 4 KiB would fill the 64 KiB of the entity before their names.
const (
	MaxClaimRef        = 128
	MaxClaimFields     = 16
	MaxClaimFieldBytes = 4 << 10
	MaxClaimBytes      = 32 << 10
)

// Claim is an idempotency marker (RFC 0022, Idempotency-Key storage). Its Ref
// is unique for the life of the store: a second unit of work that carries
// the same Ref is refused with a *ClaimedError. A unit of work that is
// refused for any reason leaves its Ref free.
//
// The marker writes no entity, version or balance. On a ledger, it is one
// unit of the record asset from Subject's gauge back to itself.
type Claim struct {
	Ref     string
	Subject Key
	// Fields are stored with the marker, such as the request fingerprint,
	// and never change. Names are lowercase letters, digits and '_'.
	Fields map[string]string
}

func (c *Claim) validate() error {
	if c.Ref == "" || len(c.Ref) > MaxClaimRef {
		return fmt.Errorf("%w: claim reference of %d bytes", ErrInvalid, len(c.Ref))
	}
	if len(c.Fields) > MaxClaimFields {
		return fmt.Errorf("%w: claim with %d fields, at most %d", ErrInvalid, len(c.Fields), MaxClaimFields)
	}
	total := 0
	for k, v := range c.Fields {
		if !validClaimField(k) {
			return fmt.Errorf("%w: claim field name %q", ErrInvalid, k)
		}
		if len(v) > MaxClaimFieldBytes {
			return fmt.Errorf("%w: claim field %q of %d bytes, at most %d", ErrInvalid, k, len(v), MaxClaimFieldBytes)
		}
		total += len(k) + len(v)
	}
	if total > MaxClaimBytes {
		return fmt.Errorf("%w: claim fields of %d bytes together, at most %d", ErrInvalid, total, MaxClaimBytes)
	}
	return validKey(c.Subject)
}

func validClaimField(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

// Claimed is a committed claim marker.
type Claimed struct {
	Ref    string
	Seq    uint64
	Fields map[string]string
}

// ClaimStore reads claim markers.
type ClaimStore interface {
	// LookupClaim returns the marker that holds ref, and false when none
	// does.
	LookupClaim(ctx context.Context, ref string) (Claimed, bool, error)
	// ReadClaim returns the marker at the position a *ClaimedError names.
	ReadClaim(ctx context.Context, seq uint64) (Claimed, error)
}

// ClaimIntent is the claim a request asks for: the first unit of work the
// request commits through a Claiming store carries it.
type ClaimIntent struct {
	ref    string
	fields map[string]string

	mu        sync.Mutex
	seq       uint64
	claimed   bool
	claimedBy uint64
	subject   Key
}

// NewClaimIntent returns the intent to claim ref, with the given marker
// fields.
func NewClaimIntent(ref string, fields map[string]string) *ClaimIntent {
	return &ClaimIntent{ref: ref, fields: maps.Clone(fields)}
}

// Ref is the reference the intent claims.
func (i *ClaimIntent) Ref() string { return i.ref }

// Committed returns the position of the marker this request committed, and
// zero when it committed none.
func (i *ClaimIntent) Committed() uint64 {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.seq
}

// ClaimedBy reports whether a commit of this request was refused because
// another request holds the Ref, with the position of that request's marker
// (zero when the store could not name it).
func (i *ClaimIntent) ClaimedBy() (uint64, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.claimedBy, i.claimed
}

// Subject returns the first entity the request read or wrote, which a
// claim-only marker hangs on.
func (i *ClaimIntent) Subject() (Key, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.subject, i.subject != Key{}
}

// AnnotateClaim adds a field to the marker of the request bound to ctx, if
// any, such as the ID of the entity the request creates: a replay reads the
// entity back by it. Call it before the request's first commit; later calls
// change nothing stored.
func AnnotateClaim(ctx context.Context, field, value string) {
	in := ClaimIntentFrom(ctx)
	if in == nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.fields == nil {
		in.fields = map[string]string{}
	}
	in.fields[field] = value
}

func (i *ClaimIntent) note(k Key) {
	if validKey(k) != nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.subject == (Key{}) {
		i.subject = k
	}
}

func (i *ClaimIntent) settle(r Receipt, err error) {
	var ce *ClaimedError
	switch {
	case err == nil:
		i.seq = r.Claim
	case errors.As(err, &ce):
		i.claimed, i.claimedBy = true, ce.Seq
	}
}

type claimIntentKey struct{}

// WithClaimIntent binds a claim intent to a request's context.
func WithClaimIntent(ctx context.Context, in *ClaimIntent) context.Context {
	return context.WithValue(ctx, claimIntentKey{}, in)
}

// ClaimIntentFrom returns the claim intent bound to ctx, or nil.
func ClaimIntentFrom(ctx context.Context) *ClaimIntent {
	in, _ := ctx.Value(claimIntentKey{}).(*ClaimIntent)
	return in
}

// Claiming wraps a store so that the first unit of work a request commits
// carries the request's claim intent, when its context has one. Riding on
// the first commit, the marker lands before anything else the request
// writes: a request that finds its Ref held has written nothing.
//
// The claim's Ref goes into the unit's idempotency key, so two requests with
// different Refs never share a batch key. Loads and lists note the first
// entity the request reads, for a claim-only marker (CommitClaim).
func Claiming(next Store) Store { return claiming{Store: next} }

type claiming struct{ Store }

// Unwrap returns the wrapped store, for its optional capabilities.
func (c claiming) Unwrap() Store { return c.Store }

func (c claiming) Load(ctx context.Context, keys ...Key) (Snapshot, error) {
	if in := ClaimIntentFrom(ctx); in != nil && len(keys) > 0 {
		in.note(keys[0])
	}
	return c.Store.Load(ctx, keys...)
}

func (c claiming) List(ctx context.Context, kind string, match map[string]string) ([]Entry, error) {
	out, err := c.Store.List(ctx, kind, match)
	if in := ClaimIntentFrom(ctx); in != nil && len(out) > 0 {
		in.note(out[0].Key)
	}
	return out, err
}

// Commit and CommitReceipt pass a unit of work through unchanged unless it
// is the first of a request with a claim intent.
func (c claiming) Commit(ctx context.Context, uow UnitOfWork) (Versions, error) {
	in, subject, ok := c.pending(ctx, uow)
	if !ok {
		return c.Store.Commit(ctx, uow)
	}
	defer in.mu.Unlock()
	r, err := c.claim(ctx, in, subject, uow)
	return r.Versions, err
}

func (c claiming) CommitReceipt(ctx context.Context, uow UnitOfWork) (Receipt, error) {
	in, subject, ok := c.pending(ctx, uow)
	if !ok {
		return CommitReceipt(ctx, c.Store, uow)
	}
	defer in.mu.Unlock()
	return c.claim(ctx, in, subject, uow)
}

// pending returns the request's intent, locked, when uow is the first unit
// of work the request commits and has a subject to hang the marker on.
func (c claiming) pending(ctx context.Context, uow UnitOfWork) (*ClaimIntent, Key, bool) {
	in := ClaimIntentFrom(ctx)
	if in == nil || uow.Claim != nil {
		return nil, Key{}, false
	}
	subject, ok := claimSubject(uow)
	if !ok {
		return nil, Key{}, false
	}
	in.mu.Lock()
	if in.seq != 0 || in.claimed {
		in.mu.Unlock()
		return nil, Key{}, false
	}
	return in, subject, true
}

// claim commits uow with the intent's marker. The caller holds in.mu.
func (c claiming) claim(ctx context.Context, in *ClaimIntent, subject Key, uow UnitOfWork) (Receipt, error) {
	uow.Claim = &Claim{Ref: in.ref, Subject: subject, Fields: maps.Clone(in.fields)}
	uow.IdempotencyKey = claimedKey(uow.IdempotencyKey, in.ref)
	r, err := CommitReceipt(ctx, c.Store, uow)
	in.settle(r, err)
	return r, err
}

// CommitClaim commits the intent's marker alone, with extra fields, on the
// first entity the request read: a request that wrote nothing records its
// outcome this way. It settles the intent like a claimed commit.
func CommitClaim(ctx context.Context, cs ControlState, in *ClaimIntent, extra map[string]string) (Receipt, error) {
	subject, ok := in.Subject()
	if !ok {
		return Receipt{}, fmt.Errorf("%w: claim %q has no subject", ErrInvalid, in.ref)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	fields := maps.Clone(in.fields)
	if fields == nil {
		fields = map[string]string{}
	}
	maps.Copy(fields, extra)
	h := sha256.New()
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		_, _ = fmt.Fprintf(h, "%d:%s=%d:%s;", len(k), k, len(fields[k]), fields[k])
	}
	uow := UnitOfWork{
		IdempotencyKey: claimedKey("claim:"+hex.EncodeToString(h.Sum(nil)), in.ref),
		Claim:          &Claim{Ref: in.ref, Subject: subject, Fields: fields},
	}
	r, err := CommitReceipt(ctx, cs, uow)
	in.settle(r, err)
	return r, err
}

func claimedKey(key, ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return key + "|claim:" + hex.EncodeToString(sum[:8])
}

// claimSubject is the entity the marker of a unit of work hangs on: its
// first write, else its first bump, record or precondition.
func claimSubject(uow UnitOfWork) (Key, bool) {
	switch {
	case len(uow.Put) > 0:
		return uow.Put[0].Key, true
	case len(uow.Bumps) > 0:
		return uow.Bumps[0].Key, true
	case len(uow.Records) > 0:
		return uow.Records[0].Subject, true
	case len(uow.Expect) > 0:
		return uow.Expect[0].Key, true
	}
	return Key{}, false
}
