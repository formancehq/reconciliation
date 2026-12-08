// Package memstate is the in-memory reference adapter of the controlstate
// port. It defines the expected behavior for the contract suite and serves
// as the storage double in service tests.
//
// It keeps idempotency outcomes forever. Real adapters keep them for a
// retention window (24 hours on Ledger v3).
package memstate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
)

type entity struct {
	version  controlstate.Version
	fields   map[string]string
	balances map[string]int64
	live     map[string]string
}

type outcome struct {
	fingerprint [sha256.Size]byte
	versions    controlstate.Versions
	records     []uint64
	claim       uint64
	err         error
}

// Store is an in-memory controlstate.ControlState. The zero value is not
// usable: call New.
type Store struct {
	mu       sync.Mutex
	entities map[controlstate.Key]entity
	records  map[controlstate.Key][]controlstate.Recorded
	outcomes map[string]outcome
	claims   map[string]controlstate.Claimed
	bySeq    map[uint64]string // claim marker position to its Ref
	seq      uint64
}

var (
	_ controlstate.ControlState = (*Store)(nil)
	_ controlstate.Store        = (*Store)(nil)
)

// New returns an empty store.
func New() *Store {
	return &Store{
		entities: map[controlstate.Key]entity{},
		records:  map[controlstate.Key][]controlstate.Recorded{},
		outcomes: map[string]outcome{},
		claims:   map[string]controlstate.Claimed{},
		bySeq:    map[uint64]string{},
	}
}

// Load implements controlstate.ControlState.
func (s *Store) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := make(controlstate.Snapshot, len(keys))
	for _, k := range keys {
		e := s.entities[k]
		snap[k] = controlstate.Entry{Key: k, Version: e.version, Fields: maps.Clone(e.fields), Balances: nonEmpty(e.balances), Live: maps.Clone(e.live)}
	}
	return snap, nil
}

// Commit implements controlstate.ControlState.
func (s *Store) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	r, err := s.CommitReceipt(ctx, uow)
	return r.Versions, err
}

// CommitReceipt implements controlstate.ReceiptCommitter.
func (s *Store) CommitReceipt(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if err := ctx.Err(); err != nil {
		return controlstate.Receipt{}, err
	}
	if err := uow.Validate(); err != nil {
		return controlstate.Receipt{}, err
	}
	fp, err := fingerprint(uow)
	if err != nil {
		return controlstate.Receipt{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if prev, seen := s.outcomes[uow.IdempotencyKey]; seen {
		if prev.fingerprint != fp {
			return controlstate.Receipt{}, fmt.Errorf("%w: %s", controlstate.ErrKeyReused, uow.IdempotencyKey)
		}
		return controlstate.Receipt{Versions: maps.Clone(prev.versions), Records: slices.Clone(prev.records), Claim: prev.claim, Replayed: true}, prev.err
	}

	var versions controlstate.Versions
	var claim uint64
	// The marker comes first, as in a ledger batch: its position precedes
	// the records' (apply takes it).
	first := s.seq
	err = s.apply(uow)
	var records []uint64
	if err == nil {
		versions = uow.Versions()
		if uow.Claim != nil {
			first++
			claim = first
			s.claims[uow.Claim.Ref] = controlstate.Claimed{Ref: uow.Claim.Ref, Seq: claim, Fields: maps.Clone(uow.Claim.Fields)}
			s.bySeq[claim] = uow.Claim.Ref
		}
		for i := range uow.Records {
			records = append(records, first+uint64(i)+1)
		}
	}
	s.outcomes[uow.IdempotencyKey] = outcome{fingerprint: fp, versions: versions, records: records, claim: claim, err: err}
	return controlstate.Receipt{Versions: maps.Clone(versions), Records: slices.Clone(records), Claim: claim}, err
}

// LookupClaim implements controlstate.ClaimStore.
func (s *Store) LookupClaim(ctx context.Context, ref string) (controlstate.Claimed, bool, error) {
	if err := ctx.Err(); err != nil {
		return controlstate.Claimed{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.claims[ref]
	c.Fields = maps.Clone(c.Fields)
	return c, ok, nil
}

// ReadClaim implements controlstate.ClaimStore.
func (s *Store) ReadClaim(ctx context.Context, seq uint64) (controlstate.Claimed, error) {
	if err := ctx.Err(); err != nil {
		return controlstate.Claimed{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ref, ok := s.bySeq[seq]
	if !ok {
		return controlstate.Claimed{}, fmt.Errorf("%w: no claim marker %d", controlstate.ErrInvalid, seq)
	}
	c := s.claims[ref]
	c.Fields = maps.Clone(c.Fields)
	return c, nil
}

// apply checks every precondition, then writes. The caller holds s.mu.
func (s *Store) apply(uow controlstate.UnitOfWork) error {
	if uow.Claim != nil {
		if held, ok := s.claims[uow.Claim.Ref]; ok {
			return &controlstate.ClaimedError{Ref: uow.Claim.Ref, Seq: held.Seq}
		}
	}
	for _, p := range uow.Expect {
		if got := s.entities[p.Key].version; got != p.Version {
			return fmt.Errorf("%w: %s is at version %d, expected %d", controlstate.ErrConflict, p.Key, got, p.Version)
		}
	}
	// A bump's hold is checked against the state before this unit of work.
	for _, b := range uow.Bumps {
		if b.Hold != "" && s.entities[b.Key].balances[b.Hold] < 1 {
			return fmt.Errorf("%w: %s holds no %s", controlstate.ErrConflict, b.Key, b.Hold)
		}
	}
	// Check every move before writing anything: a unit given back must be held.
	for _, w := range uow.Put {
		for asset, d := range w.Move {
			if got := s.entities[w.Key].balances[asset]; got+d < 0 {
				return fmt.Errorf("%w: %s holds %d %s, cannot give back %d", controlstate.ErrConflict, w.Key, got, asset, -d)
			}
		}
	}
	for _, w := range uow.Put {
		prev := s.entities[w.Key]
		balances := maps.Clone(prev.balances)
		for asset, d := range w.Move {
			if balances == nil {
				balances = map[string]int64{}
			}
			balances[asset] += d
		}
		s.entities[w.Key] = entity{
			version:  prev.version + 1,
			fields:   maps.Clone(w.Fields),
			balances: balances,
			live:     prev.live,
		}
	}
	for _, b := range uow.Bumps {
		e := s.entities[b.Key]
		e.balances = maps.Clone(e.balances)
		if e.balances == nil {
			e.balances = map[string]int64{}
		}
		for asset, d := range b.Add {
			e.balances[asset] += d
		}
		e.live = maps.Clone(e.live)
		for k, v := range b.Live {
			if e.live == nil {
				e.live = map[string]string{}
			}
			e.live[k] = v
		}
		s.entities[b.Key] = e
	}
	if uow.Claim != nil {
		s.seq++ // the marker's position
	}
	now := time.Now()
	for _, r := range uow.Records {
		r.Fields = maps.Clone(r.Fields)
		s.seq++
		s.records[r.Subject] = append(s.records[r.Subject], controlstate.Recorded{Record: r, Seq: s.seq, At: now})
	}
	return nil
}

// DefaultPageSize is the page size of ListPage and Records when the caller
// sets none.
const DefaultPageSize = 100

// Records implements controlstate.RecordReader: newest first, or oldest
// first, the cursor is the Seq of the last record returned. Every field can
// be matched, with or without a kind.
func (s *Store) Records(ctx context.Context, subject controlstate.Key, q controlstate.RecordQuery, cursor string, limit int) ([]controlstate.Recorded, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	last := uint64(0)
	if cursor != "" {
		if _, err := fmt.Sscan(cursor, &last); err != nil {
			return nil, "", fmt.Errorf("%w: cursor %q", controlstate.ErrInvalid, cursor)
		}
	}
	if limit <= 0 {
		limit = DefaultPageSize
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all := slices.Clone(s.records[subject])
	if !q.OldestFirst {
		slices.Reverse(all)
	}
	var out []controlstate.Recorded
	for _, r := range all {
		passed := last != 0 && (q.OldestFirst && r.Seq <= last || !q.OldestFirst && r.Seq >= last)
		if passed || (q.Kind != "" && r.Kind != q.Kind) || !matches(r.Fields, q.Match) ||
			(!q.From.IsZero() && r.At.Before(q.From)) || (!q.To.IsZero() && !r.At.Before(q.To)) ||
			r.Seq <= q.After || (q.Before != 0 && r.Seq >= q.Before) {
			continue
		}
		if len(out) == limit {
			return out, fmt.Sprint(out[len(out)-1].Seq), nil
		}
		r.Fields = maps.Clone(r.Fields)
		out = append(out, r)
	}
	return out, "", nil
}

// matches tells whether fields hold every value of match.
func matches(fields, match map[string]string) bool {
	for k, v := range match {
		if fields[k] != v {
			return false
		}
	}
	return true
}

// Feed implements controlstate.Feeder.
func (s *Store) Feed(ctx context.Context, after uint64, limit int) ([]controlstate.Recorded, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultPageSize
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []controlstate.Recorded
	for _, rs := range s.records {
		for _, r := range rs {
			if r.Seq > after {
				r.Fields = maps.Clone(r.Fields)
				out = append(out, r)
			}
		}
	}
	slices.SortFunc(out, func(a, b controlstate.Recorded) int { return cmp.Compare(a.Seq, b.Seq) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// List implements controlstate.Lister. Every field can be matched: the
// reference adapter indexes everything.
func (s *Store) List(ctx context.Context, kind string, match map[string]string) ([]controlstate.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []controlstate.Entry
	for k, e := range s.entities {
		if k.Kind != kind || e.version == controlstate.Absent {
			continue
		}
		matches := true
		for f, v := range match {
			if e.fields[f] != v {
				matches = false
				break
			}
		}
		if matches {
			out = append(out, controlstate.Entry{Key: k, Version: e.version, Fields: maps.Clone(e.fields), Balances: nonEmpty(e.balances), Live: maps.Clone(e.live)})
		}
	}
	return out, nil
}

// ListPage implements controlstate.Lister, in key order. The cursor is the
// last key returned.
func (s *Store) ListPage(ctx context.Context, kind string, match map[string]string, cursor string, limit int) ([]controlstate.Entry, string, error) {
	all, err := s.List(ctx, kind, match)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = DefaultPageSize
	}
	slices.SortFunc(all, func(a, b controlstate.Entry) int { return cmp.Compare(a.Key.String(), b.Key.String()) })
	if cursor != "" {
		all = slices.DeleteFunc(all, func(e controlstate.Entry) bool { return e.Key.String() <= cursor })
	}
	if len(all) <= limit {
		return all, "", nil
	}
	return all[:limit], all[limit-1].Key.String(), nil
}

// fingerprint hashes the content of a unit of work, without its key.
// Preconditions and writes are sets, so their order does not count. Records
// keep their order, which is the order they are appended in.
func fingerprint(uow controlstate.UnitOfWork) ([sha256.Size]byte, error) {
	byKey := func(a, b controlstate.Key) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	}
	expect := slices.SortedFunc(slices.Values(uow.Expect), func(a, b controlstate.Precondition) int { return byKey(a.Key, b.Key) })
	put := slices.SortedFunc(slices.Values(uow.Put), func(a, b controlstate.Write) int { return byKey(a.Key, b.Key) })
	bumps := slices.SortedFunc(slices.Values(uow.Bumps), func(a, b controlstate.Bump) int { return byKey(a.Key, b.Key) })
	// encoding/json sorts map keys, so equal fields encode equally.
	b, err := json.Marshal(struct {
		Expect  []controlstate.Precondition
		Put     []controlstate.Write
		Bumps   []controlstate.Bump
		Records []controlstate.Record
		Claim   *controlstate.Claim
	}{expect, put, bumps, uow.Records, uow.Claim})
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("fingerprint: %w", err)
	}
	return sha256.Sum256(b), nil
}

// nonEmpty returns a copy of the positive balances, or nil when there is none.
func nonEmpty(m map[string]int64) map[string]int64 {
	var out map[string]int64
	for k, v := range m {
		if v == 0 {
			continue
		}
		if out == nil {
			out = map[string]int64{}
		}
		out[k] = v
	}
	return out
}
