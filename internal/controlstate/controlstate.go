// Package controlstate is the storage port for reconciliation's mutable
// control state: rule definitions, alert state and evaluation tokens.
//
// The service builds a UnitOfWork and an adapter commits it in one atomic
// call. The Ledger v3 adapter maps it to one ApplyBatch. The draft Ledger
// key-value store (ledger PR #2487) has no compare-and-swap and no listing,
// so a key-value adapter keeps versions and moves on ledger accounts and
// only moves Fields to Put, in the same Apply.
// That adapter must store the version inside each value, so that a Load
// which reads accounts and values separately can detect a torn read. The
// switch replaces an adapter and leaves the service untouched (RFC 0022,
// docs/drafts/rfc-kv-store-control-state.md).
//
// Every adapter must pass the contract suite in package controlstatetest.
package controlstate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Errors returned by Commit. Adapters wrap them, so callers use errors.Is.
var (
	// ErrConflict means the state moved: an entity was not at the version
	// read, or existed when a write creates it. Nothing was
	// written. The caller re-loads, re-plans and commits again.
	ErrConflict = errors.New("controlstate: version conflict")
	// ErrInvalid means the unit of work is malformed. It is detected before
	// the commit reaches the store.
	ErrInvalid = errors.New("controlstate: invalid unit of work")
	// ErrInvalidCursor means a page read was given a cursor the store cannot
	// read. The cursor is the caller's: nothing is wrong with the store.
	ErrInvalidCursor = errors.New("controlstate: invalid cursor")
	// ErrUnavailable means the store could not take the unit of work or
	// answer the read for a transient cause: maintenance, an unhealthy
	// cluster, a stale proposal, a lost connection. A commit's outcome may be
	// unknown. Retry the same unit of work: the store
	// replays it if it landed, and commits it otherwise.
	ErrUnavailable = errors.New("controlstate: store unavailable")
	// ErrRejected means the store refused the unit of work for a reason that
	// another attempt will not change, such as a chart or metadata limit the
	// unit breaks. It points at a bug in the caller or a
	// store set up for another layout: never retry it.
	ErrRejected = errors.New("controlstate: unit of work rejected")
)

// Key names one mutable entity.
type Key struct {
	Kind string // for example "rule", "alert", "token"
	ID   string
}

func (k Key) String() string { return k.Kind + "/" + k.ID }

// Compare orders keys by kind, then ID.
func (k Key) Compare(o Key) int {
	return cmp.Or(cmp.Compare(k.Kind, o.Kind), cmp.Compare(k.ID, o.ID))
}

// Version is the version of an entity. Version 0 means the entity does not
// exist. The first write creates version 1, and every later write adds one.
type Version uint64

// Absent is the version of an entity that does not exist.
const Absent Version = 0

// Entry is the current state of one entity.
type Entry struct {
	Key     Key
	Version Version
	// Fields is nil when the entity is absent. A field without a value is an
	// absent field: a store never returns an empty one.
	Fields map[string]string
	// Balances holds the entity's units per asset, other than its version:
	// the unit of an alert's status (OPEN, ACK, ACCEPTED). Nil when empty.
	Balances map[string]int64
}

// KindCounts is the kind of the counts of a group of entities (CountsOf). The
// store keeps them: a unit of work cannot write one.
const KindCounts = "counts"

// CountsOf is the key of the counts of k's group, the entities whose ID starts
// like k's up to the first colon: a rule and its alerts. The entry it loads
// has no version. Its Balances hold the units the group's entities hold, per
// asset: for a rule, its open, acknowledged and accepted alerts in every
// period, the meta-alerts included.
func CountsOf(k Key) Key {
	group, _, _ := strings.Cut(k.ID, ":")
	return Key{Kind: KindCounts, ID: group}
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

// Write replaces the fields of an entity that is still at the version read, and
// takes the next version. The unit of work fails with ErrConflict when the
// entity moved, so every write proves the state it replaces.
//
// Move changes the entity's balance of each asset in the same write: +1 takes
// a unit, -1 gives one back. A unit the entity does not hold cannot be given
// back: the unit of work then fails with ErrConflict. A status transition is
// a move, so it also proves the status it leaves. A write gives back at most
// one asset and takes at most one.
type Write struct {
	Key Key
	// Version is the version read. Absent creates the entity: the write fails
	// when it exists.
	Version Version
	// Old holds the fields of the version read, empty when it had none. A
	// store writes only what differs from them (Changes).
	Old    map[string]string `json:"-"` // the version names them
	Fields map[string]string
	Move   map[string]int64
	// Record, when set, is kept with the write: what happened to the entity.
	Record *Record
}

// Write replaces the entry's fields, as long as it is still as it was read.
// fields is a map of its own: a store writes what differs from e.Fields, so a
// change made to e.Fields in place would be lost.
func (e Entry) Write(fields map[string]string) Write {
	w := Write{Key: e.Key, Version: e.Version, Old: e.Fields, Fields: fields}
	if w.Old == nil && e.Exists() {
		w.Old = map[string]string{}
	}
	return w
}

// Changes returns what the write changes: each field with a new value, and
// each field it removes with an empty value.
func (w Write) Changes() map[string]string {
	out := map[string]string{}
	for k, v := range w.Fields {
		if v != w.Old[k] {
			out[k] = v
		}
	}
	for k, v := range w.Old {
		if _, kept := w.Fields[k]; !kept && v != "" {
			out[k] = ""
		}
	}
	return out
}

// Record is an immutable fact about the entity its write changes, such as a
// capture or an activity entry. Records are appended, never replaced.
type Record struct {
	Kind   string // for example "capture", "activity"
	Fields map[string]string
}

// Versions holds the version of every entity a unit of work wrote, as it
// stands right after that unit of work. The API exposes it as an ETag.
type Versions map[Key]Version

// UnitOfWork is committed atomically: every write lands, or nothing does.
//
// Its content is its identity (ContentKey). Committing the same content again
// returns the first outcome, accepted or refused, without writing again, for
// at least the adapter's retention window (24 hours on Ledger v3). That is how
// a lost answer is resolved. Two intents that must not be taken for one another
// carry something of their own, such as an event or evaluation ID.
type UnitOfWork struct {
	Put []Write
	// Claim, when set, commits an idempotency marker with the unit of work:
	// the unit lands with its marker, or neither does. A marker whose Ref
	// another commit holds refuses the whole unit with a *ClaimedError. A
	// unit of work may hold a claim and nothing else.
	Claim *Claim
	// Partial says that the request writes more after this unit of work: the
	// claim of the request waits for the one that completes it (Claiming).
	Partial bool `json:"-"` // no part of the content
}

// Validate checks the rules every adapter enforces before it accepts a unit
// of work. It returns an error wrapping ErrInvalid.
func (u UnitOfWork) Validate() error {
	if len(u.Put) == 0 && u.Claim == nil {
		return fmt.Errorf("%w: nothing to commit", ErrInvalid)
	}
	if u.Claim != nil {
		if err := u.Claim.validate(); err != nil {
			return err
		}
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
		if w.Key.Kind == KindCounts {
			return fmt.Errorf("%w: %s: the store keeps the counts", ErrInvalid, w.Key)
		}
		if w.Version != Absent && w.Old == nil {
			return fmt.Errorf("%w: write to %s without the fields it replaces: use Entry.Write", ErrInvalid, w.Key)
		}
		if w.Record != nil && w.Record.Kind == "" {
			return fmt.Errorf("%w: record on %s without a kind", ErrInvalid, w.Key)
		}
		var in, out int
		for asset, d := range w.Move {
			if d > 0 {
				in++
			} else {
				out++
			}
			if err := validAsset(asset); err != nil {
				return err
			}
			if d == 0 {
				return fmt.Errorf("%w: zero move of %s on %s", ErrInvalid, asset, w.Key)
			}
		}
		if in > 1 || out > 1 {
			return fmt.Errorf("%w: write to %s moves more than one asset one way", ErrInvalid, w.Key)
		}
	}
	return nil
}

// ContentKey hashes everything u commits: its writes, with the versions they
// replace and their records, and its claim. An adapter derives its idempotency
// key from it. Writes are a set, so their order does not count.
func (u UnitOfWork) ContentKey() string {
	u.Put = u.Sorted()
	// encoding/json sorts map keys, so equal fields encode equally. Strings,
	// integers and maps of them always encode.
	b, _ := json.Marshal(u)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Sorted returns the writes in key order, the order an adapter commits them in.
func (u UnitOfWork) Sorted() []Write {
	return slices.SortedFunc(slices.Values(u.Put), func(a, b Write) int { return a.Key.Compare(b.Key) })
}

// Versions returns the versions the writes of u produce: each written key
// moves from the version read to the next one. Every adapter returns
// this from Commit, including on a replay.
func (u UnitOfWork) Versions() Versions {
	out := make(Versions, len(u.Put))
	for _, w := range u.Put {
		out[w.Key] = w.Version + 1
	}
	return out
}

// VersionAsset is the asset a Ledger adapter counts versions in, and
// RecordAsset the one its claim markers post. Neither can be moved directly.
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

// ControlState commits every write of a unit of work atomically, or none.
type ControlState interface {
	// Load returns the current entries of the given keys. A missing entity
	// is returned with version Absent. The returned fields are copies.
	// A key of CountsOf reads the counts of a group with the entities.
	Load(ctx context.Context, keys ...Key) (Snapshot, error)
	// Commit returns the receipt of the unit of work when it landed, now or
	// when the same content was committed before. Otherwise it returns one of
	// the errors above.
	Commit(ctx context.Context, uow UnitOfWork) (Receipt, error)
}

// Receipt is what a store reports about a committed unit of work, read from
// the commit's own response: no re-read is needed.
type Receipt struct {
	// Versions holds the new version of each written entity.
	Versions Versions
	// Records holds the position (Recorded.Seq) of the record of each written
	// entity that has one; on a ledger, its transaction ID.
	Records map[Key]uint64
	// Replayed is true when the store returned the outcome of an earlier
	// commit of the same content instead of applying the unit of work again.
	Replayed bool
	// Claim is the position of the unit of work's claim marker, zero when it
	// has none; on a ledger, its transaction ID.
	Claim uint64
}

// Match selects entities by field: each field must equal one of its values,
// at least one per field.
type Match map[string][]string

// Lister lists the entities of one kind that match, so that an API can leave deleted rules or closed alerts out of a result
// without loading every entity. An adapter answers only from the fields it
// indexes (on Ledger v3, the account metadata its layout indexes); a match on
// another field fails with ErrInvalid. The result
// reflects every commit that returned before the call, in no given order.
type Lister interface {
	List(ctx context.Context, kind string, match Match) ([]Entry, error)
	// ListPage reads one page of the same list, in key order. next is empty on
	// the last page. A sweep reads page by page instead of loading every match
	// at once.
	ListPage(ctx context.Context, kind string, match Match, page Page) (entries []Entry, next string, err error)
}

// Page is one page of a list. Cursor is the next value the page before it
// returned, empty for the first one, and reads only a list in the same order.
// Limit bounds the page; 0 means the adapter's default. Descending lists the
// greatest key first: the newest first, for a kind whose IDs grow with time.
type Page struct {
	Cursor     string
	Limit      int
	Descending bool
}

// Recorded is a record as read back, with its position: Seq grows with every
// record committed (the transaction ID on a ledger), so it orders records and
// names the write that carried one. At is when its unit of work committed
// (the transaction timestamp on a ledger, to the microsecond).
type Recorded struct {
	Record
	Subject Key // the entity the record is about
	Seq     uint64
	At      time.Time
}

// RecordQuery narrows Records. Kind keeps one kind of record; empty keeps
// all. Match keeps the records whose fields equal its values; an adapter may
// refuse with ErrInvalid a field it does not index (a ledger filters only the
// fields its layout indexes, for Kind or, when Kind is empty, for any kind).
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

// Feeder reads every record of a kind committed after a sequence, of every
// subject, oldest first, at most limit of them (the adapter's page size when
// limit is 0). An empty page means none was committed after it. The event
// relay reads the activities to publish each alert event once its unit of work
// has committed; the kind keeps the captures of routine evaluations out.
type Feeder interface {
	Feed(ctx context.Context, kind string, after uint64, limit int) ([]Recorded, error)
}

// Store is what the reconciliation service needs from an adapter.
type Store interface {
	ControlState
	Lister
	RecordReader
	Feeder
	ClaimStore
}
