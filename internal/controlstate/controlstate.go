// Package controlstate is the storage port for reconciliation's mutable
// control state: rule definitions, alert state and evaluation tokens.
//
// The service builds a UnitOfWork and an adapter commits it in one atomic
// call. The Ledger v3 adapter maps it to one ApplyBatch. The draft Ledger
// key-value store (ledger PR #2487) has no compare-and-swap and no listing,
// so a key-value adapter keeps preconditions, moves and bumps on ledger
// accounts and only moves Fields and Live values to Put, in the same Apply.
// That adapter must store the version inside each value, so that a Load
// which reads accounts and values separately can detect a torn read. The
// switch replaces an adapter and leaves the service untouched (RFC 0022,
// docs/drafts/rfc-kv-store-control-state.md).
//
// Every adapter must pass the contract suite in package controlstatetest.
package controlstate

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Errors returned by Commit. Adapters wrap them, so callers use errors.Is.
var (
	// ErrConflict means a precondition did not hold: an entity was not at the
	// expected version, or existed when it was expected absent. Nothing was
	// written. The caller re-loads, re-plans, and commits with a new key.
	ErrConflict = errors.New("controlstate: precondition failed")
	// ErrKeyReused means the idempotency key was already used by a unit of
	// work with a different content. Nothing was written. Two intents share
	// one identity: this is a bug in the caller, never a reason to retry
	// with a fresh key.
	ErrKeyReused = errors.New("controlstate: idempotency key reused with a different content")
	// ErrInvalid means the unit of work is malformed. It is detected before
	// the commit is accepted, so the idempotency key is not consumed.
	ErrInvalid = errors.New("controlstate: invalid unit of work")
	// ErrUnavailable means the store could not take the unit of work or
	// answer the read for a transient cause: maintenance, an unhealthy
	// cluster, a stale proposal, a lost connection. A commit's outcome may be
	// unknown. Retry the same unit of work with the same key: the store
	// replays it if it landed, and commits it otherwise.
	ErrUnavailable = errors.New("controlstate: store unavailable")
	// ErrRejected means the store refused the unit of work for a reason that
	// another attempt will not change, such as a chart or metadata limit the
	// unit breaks. Its key is consumed. It points at a bug in the caller or a
	// store set up for another layout: never retry it.
	ErrRejected = errors.New("controlstate: unit of work rejected")
)

// Key names one mutable entity.
type Key struct {
	Kind string // for example "rule", "alert", "token"
	ID   string
}

func (k Key) String() string { return k.Kind + "/" + k.ID }

// Version is the version of an entity. Version 0 means the entity does not
// exist. The first write creates version 1, and every later write adds one.
type Version uint64

// Absent is the version of an entity that does not exist.
const Absent Version = 0

// Entry is the current state of one entity.
type Entry struct {
	Key     Key
	Version Version
	Fields  map[string]string // nil when the entity is absent
	// Balances holds the entity's units per asset, other than its version:
	// a status unit (OPEN, ACK, ACCEPTED) or a counter (OCC). Nil when empty.
	Balances map[string]int64
	// Live holds the fields a Bump sets without changing the version, such
	// as lastSeenAt. Nil when empty.
	Live map[string]string
}

// Exists reports whether the entity exists.
func (e Entry) Exists() bool { return e.Version != Absent }

// Snapshot holds the entries returned by one Load.
type Snapshot map[Key]Entry

// Get returns the entry for k. A key that Load did not return reads as absent.
func (s Snapshot) Get(k Key) Entry {
	if e, ok := s[k]; ok {
		return e
	}
	return Entry{Key: k}
}

// Precondition requires an entity to be at a version when the unit of work
// commits. Version Absent requires the entity not to exist.
type Precondition struct {
	Key     Key
	Version Version
}

// Expect builds the precondition that the entry is still as it was loaded.
func Expect(e Entry) Precondition { return Precondition{Key: e.Key, Version: e.Version} }

// ExpectAbsent builds the precondition that k does not exist. It must come with
// a write that creates k in the same unit of work.
func ExpectAbsent(k Key) Precondition { return Precondition{Key: k, Version: Absent} }

// Write replaces the fields of an entity. Its key must carry a precondition
// in the same unit of work, so every write proves the state it replaces.
//
// Move changes the entity's balance of each asset in the same write: +1 takes
// a unit, -1 gives one back. A unit the entity does not hold cannot be given
// back: the unit of work then fails with ErrConflict. A status transition is
// a move, so it also proves the status it leaves.
type Write struct {
	Key    Key
	Fields map[string]string
	Move   map[string]int64
}

// Bump adds to a counter of an entity and sets live fields, without changing
// its version, so a concurrent write on the same entity does not conflict.
// An evaluation uses it for an alert's occurrences and lastSeenAt.
type Bump struct {
	Key  Key
	Add  map[string]int64  // asset -> positive amount
	Live map[string]string // fields set as they are
	// Hold, when set, is an asset the entity must hold at least one unit of
	// when the unit of work commits, or it fails with ErrConflict. It proves
	// a status without its version: an occurrence holds the alert's status
	// unit, so a resolution that took it makes the evaluation re-plan, while
	// a write that keeps it (a snooze, a note) does not.
	Hold string
}

// Record is an immutable fact committed with the unit of work, such as a
// capture or an activity entry. Records are appended, never replaced.
type Record struct {
	Kind    string // for example "capture", "activity"
	Subject Key    // the entity the record is about
	Fields  map[string]string
}

// Versions holds the version of every entity a unit of work wrote, as it
// stands right after that unit of work. The API exposes it as an ETag.
type Versions map[Key]Version

// UnitOfWork is committed atomically: every precondition holds and every
// write and record lands, or nothing does.
type UnitOfWork struct {
	// IdempotencyKey identifies this commit attempt. Derive it from the
	// business identity and the versions read, never from a random value.
	// Replaying the same key with the same content returns the first
	// outcome without writing again, for at least the adapter's retention
	// window (24 hours on Ledger v3). A key whose commit was rejected stays
	// consumed: re-plan with a new key.
	IdempotencyKey string
	Expect         []Precondition
	Put            []Write
	Bumps          []Bump
	Records        []Record
	// Claim, when set, commits an idempotency marker with the unit of work:
	// the unit lands with its marker, or neither does. A marker whose Ref
	// another commit holds refuses the whole unit with a *ClaimedError. A
	// unit of work may hold a claim and nothing else.
	Claim *Claim
}

// Validate checks the rules every adapter enforces before it accepts a unit
// of work. It returns an error wrapping ErrInvalid.
func (u UnitOfWork) Validate() error {
	if u.IdempotencyKey == "" {
		return fmt.Errorf("%w: empty idempotency key", ErrInvalid)
	}
	if len(u.Put) == 0 && len(u.Records) == 0 && len(u.Bumps) == 0 && u.Claim == nil {
		return fmt.Errorf("%w: nothing to commit", ErrInvalid)
	}
	if u.Claim != nil {
		if err := u.Claim.validate(); err != nil {
			return err
		}
	}
	expected := make(map[Key]Version, len(u.Expect))
	for _, p := range u.Expect {
		if err := validKey(p.Key); err != nil {
			return err
		}
		if _, dup := expected[p.Key]; dup {
			return fmt.Errorf("%w: two preconditions on %s", ErrInvalid, p.Key)
		}
		expected[p.Key] = p.Version
	}
	written := make(map[Key]bool, len(u.Put))
	for _, w := range u.Put {
		if err := validKey(w.Key); err != nil {
			return err
		}
		if written[w.Key] {
			return fmt.Errorf("%w: two writes to %s", ErrInvalid, w.Key)
		}
		written[w.Key] = true
		if _, ok := expected[w.Key]; !ok {
			return fmt.Errorf("%w: write to %s without a precondition", ErrInvalid, w.Key)
		}
		for asset, d := range w.Move {
			if err := validAsset(asset); err != nil {
				return err
			}
			if d == 0 {
				return fmt.Errorf("%w: zero move of %s on %s", ErrInvalid, asset, w.Key)
			}
		}
	}
	bumped := make(map[Key]bool, len(u.Bumps))
	for _, b := range u.Bumps {
		if err := validKey(b.Key); err != nil {
			return err
		}
		if bumped[b.Key] {
			return fmt.Errorf("%w: two bumps of %s", ErrInvalid, b.Key)
		}
		bumped[b.Key] = true
		if len(b.Add) == 0 {
			return fmt.Errorf("%w: bump of %s adds nothing", ErrInvalid, b.Key)
		}
		for asset, d := range b.Add {
			if err := validAsset(asset); err != nil {
				return err
			}
			if d <= 0 {
				return fmt.Errorf("%w: bump of %s by %d on %s", ErrInvalid, asset, d, b.Key)
			}
		}
		if b.Hold != "" {
			if err := validAsset(b.Hold); err != nil {
				return err
			}
			// Adapters order a held bump differently against a write to the
			// same entity (memstate checks the state before the unit, the
			// ledger after the write), so the combination is refused.
			if written[b.Key] {
				return fmt.Errorf("%w: bump of %s holds a status the same unit writes", ErrInvalid, b.Key)
			}
			// The ledger proves the hold inside the bump's transaction, which
			// needs a posting: the counters it adds.
			if len(b.Add) == 0 {
				return fmt.Errorf("%w: bump of %s holds a status but adds to no counter", ErrInvalid, b.Key)
			}
		}
	}
	// An absent precondition only guards a create. A ledger can prove that an
	// entity exists at a version, not that it is still absent without
	// creating it, so every adapter requires the create alongside.
	for k, v := range expected {
		if v == Absent && !written[k] {
			return fmt.Errorf("%w: absent precondition on %s without a write", ErrInvalid, k)
		}
	}
	for _, r := range u.Records {
		if r.Kind == "" {
			return fmt.Errorf("%w: record without a kind", ErrInvalid)
		}
		if err := validKey(r.Subject); err != nil {
			return err
		}
	}
	return nil
}

// Versions returns the versions the writes of u produce: each written key
// moves from its expected version to the next one. Every adapter returns
// this from Commit, including on a replay.
func (u UnitOfWork) Versions() Versions {
	expected := make(map[Key]Version, len(u.Expect))
	for _, p := range u.Expect {
		expected[p.Key] = p.Version
	}
	out := make(Versions, len(u.Put))
	for _, w := range u.Put {
		out[w.Key] = expected[w.Key] + 1
	}
	return out
}

// VersionAsset is the asset a Ledger adapter counts versions in, and
// RecordAsset the one its record transactions post. Neither can be moved or
// bumped directly.
const (
	VersionAsset = "V"
	RecordAsset  = "CSR"
)

// validAsset accepts a Ledger asset name without precision, other than the
// version asset: [A-Z][A-Z0-9]{0,16}.
func validAsset(a string) error {
	if a == VersionAsset || a == RecordAsset || len(a) == 0 || len(a) > 17 || a[0] < 'A' || a[0] > 'Z' {
		return fmt.Errorf("%w: asset %q", ErrInvalid, a)
	}
	for _, c := range a[1:] {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return fmt.Errorf("%w: asset %q", ErrInvalid, a)
		}
	}
	return nil
}

func validKey(k Key) error {
	if k.Kind == "" || k.ID == "" {
		return fmt.Errorf("%w: incomplete key %q", ErrInvalid, k)
	}
	return nil
}

// ControlState commits every precondition, write and record of a unit of
// work atomically, or none of them.
type ControlState interface {
	// Load returns the current entries of the given keys. A missing entity
	// is returned with version Absent. The returned fields are copies.
	Load(ctx context.Context, keys ...Key) (Snapshot, error)
	// Commit returns the new versions of the written entities when the unit
	// of work landed, or was already landed under the same key with the same
	// content. It returns an error wrapping ErrConflict, ErrKeyReused or
	// ErrInvalid otherwise.
	Commit(ctx context.Context, uow UnitOfWork) (Versions, error)
}

// Receipt is what a store reports about a committed unit of work, read from
// the commit's own response: no re-read is needed.
type Receipt struct {
	Versions Versions
	// Records holds the position (Recorded.Seq) of each record of the unit
	// of work, in the order given; on a ledger, its transaction ID.
	Records []uint64
	// Replayed is true when the store returned the outcome of an earlier
	// commit under the same key instead of applying the unit of work again.
	Replayed bool
	// Claim is the position of the unit of work's claim marker, zero when it
	// has none; on a ledger, its transaction ID.
	Claim uint64
}

// ReceiptCommitter is the optional capability of returning a Receipt. Commit
// behaves the same; CommitReceipt also says where the records landed.
type ReceiptCommitter interface {
	CommitReceipt(ctx context.Context, uow UnitOfWork) (Receipt, error)
}

// CommitReceipt commits through the store's ReceiptCommitter when it has
// one, else through Commit with a receipt that holds the versions only.
func CommitReceipt(ctx context.Context, cs ControlState, uow UnitOfWork) (Receipt, error) {
	if rc, ok := cs.(ReceiptCommitter); ok {
		return rc.CommitReceipt(ctx, uow)
	}
	v, err := cs.Commit(ctx, uow)
	return Receipt{Versions: v}, err
}

// Lister lists the entities of one kind whose fields equal the given values,
// so that an API can leave deleted rules or closed alerts out of a result
// without loading every entity. An adapter answers only from the fields it
// indexes (on Ledger v3, the fields its layout projects to account
// metadata); a match on another field fails with ErrInvalid. The result
// reflects every commit that returned before the call, in no given order.
type Lister interface {
	List(ctx context.Context, kind string, match map[string]string) ([]Entry, error)
	// ListPage reads one page of the same list. cursor is the next value a
	// previous page returned, empty for the first page; next is empty on the
	// last page. limit bounds the page; 0 means the adapter's default. A
	// sweep reads page by page instead of loading every match at once.
	ListPage(ctx context.Context, kind string, match map[string]string, cursor string, limit int) (entries []Entry, next string, err error)
}

// Recorded is a record as read back, with its position: Seq grows with every
// record committed (the transaction ID on a ledger), so it orders records and
// names the write that carried one. At is when its unit of work committed
// (the transaction timestamp on a ledger, to the microsecond).
type Recorded struct {
	Record
	Seq uint64
	At  time.Time
}

// RecordQuery narrows Records. Kind keeps one kind of record; empty keeps
// all. Match keeps the records whose fields equal its values; an adapter may
// refuse with ErrInvalid a field it does not index (a ledger filters only the
// fields its layout projects, for Kind or, when Kind is empty, for any kind).
// From and To keep the records committed in [From, To); a zero bound leaves
// that side open. After and Before keep the records whose Seq is in
// (After, Before), both exclusive; zero leaves that side open. OldestFirst
// reverses the order.
type RecordQuery struct {
	Kind          string
	Match         map[string]string
	From, To      time.Time
	After, Before uint64
	OldestFirst   bool
}

// RecordReader reads back the records committed about an entity, newest
// first unless q asks for the oldest first, one page at a time, narrowed by
// q. cursor and next work as in Lister.ListPage; a cursor is only valid with
// the query that returned it.
type RecordReader interface {
	Records(ctx context.Context, subject Key, q RecordQuery, cursor string, limit int) (records []Recorded, next string, err error)
}

// Feeder reads every record committed after a sequence, of every subject,
// oldest first, at most limit of them (the adapter's page size when limit is
// 0). An empty page means nothing was committed after it. The event relay
// reads it to publish each alert event once its unit of work has committed.
type Feeder interface {
	Feed(ctx context.Context, after uint64, limit int) ([]Recorded, error)
}

// Store is what the reconciliation service needs from an adapter.
type Store interface {
	ControlState
	Lister
	RecordReader
	Feeder
	ClaimStore
}
