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
}

type outcome struct {
	versions controlstate.Versions
	records  map[controlstate.Key]uint64
	claim    uint64
	err      error
}

// Store is an in-memory controlstate.ControlState. The zero value is not
// usable: call New.
type Store struct {
	mu       sync.Mutex
	entities map[controlstate.Key]entity
	records  map[controlstate.Key][]controlstate.Recorded
	outcomes map[string]outcome // by content key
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
		if k.Kind == controlstate.KindCounts {
			snap[k] = controlstate.Entry{Key: k, Balances: s.counts(k)}
			continue
		}
		e := s.entities[k]
		snap[k] = controlstate.Entry{Key: k, Version: e.version, Fields: maps.Clone(e.fields), Balances: nonEmpty(e.balances)}
	}
	return snap, nil
}

// counts sums the units that the entities of a group hold. The caller holds
// the lock.
func (s *Store) counts(k controlstate.Key) map[string]int64 {
	sum := map[string]int64{}
	for entity, e := range s.entities {
		if controlstate.CountsOf(entity) == k {
			for asset, n := range e.balances {
				sum[asset] += n
			}
		}
	}
	return nonEmpty(sum)
}

// Commit implements controlstate.ControlState.
func (s *Store) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if err := ctx.Err(); err != nil {
		return controlstate.Receipt{}, err
	}
	if err := uow.Validate(); err != nil {
		return controlstate.Receipt{}, err
	}
	key := uow.ContentKey()

	s.mu.Lock()
	defer s.mu.Unlock()

	if prev, seen := s.outcomes[key]; seen {
		return controlstate.Receipt{Versions: maps.Clone(prev.versions), Records: maps.Clone(prev.records), Claim: prev.claim, Replayed: true}, prev.err
	}

	var versions controlstate.Versions
	var claim uint64
	records, err := s.apply(uow)
	if err == nil {
		versions = uow.Versions()
		if uow.Claim != nil {
			claim = s.claims[uow.Claim.Ref].Seq
		}
	}
	s.outcomes[key] = outcome{versions: versions, records: records, claim: claim, err: err}
	return controlstate.Receipt{Versions: maps.Clone(versions), Records: maps.Clone(records), Claim: claim}, err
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

// apply checks every write, then writes, and returns the position of each
// record. The caller holds s.mu.
func (s *Store) apply(uow controlstate.UnitOfWork) (map[controlstate.Key]uint64, error) {
	if uow.Claim != nil {
		if held, ok := s.claims[uow.Claim.Ref]; ok {
			return nil, &controlstate.ClaimedError{Ref: uow.Claim.Ref, Seq: held.Seq}
		}
	}
	// Check everything before writing anything.
	for _, w := range uow.Put {
		if got := s.entities[w.Key].version; got != w.Version {
			return nil, fmt.Errorf("%w: %s is at version %d, expected %d", controlstate.ErrConflict, w.Key, got, w.Version)
		}
		for asset, d := range w.Move {
			if got := s.entities[w.Key].balances[asset]; got+d < 0 {
				return nil, fmt.Errorf("%w: %s holds %d %s, cannot give back %d", controlstate.ErrConflict, w.Key, got, asset, -d)
			}
		}
	}
	// In the order of a ledger batch: the marker, then the writes by key.
	if c := uow.Claim; c != nil {
		s.seq++
		s.claims[c.Ref] = controlstate.Claimed{Ref: c.Ref, Seq: s.seq, Fields: maps.Clone(c.Fields)}
		s.bySeq[s.seq] = c.Ref
	}
	now := time.Now()
	records := map[controlstate.Key]uint64{}
	for _, w := range uow.Sorted() {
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
			fields:   merged(prev.fields, w.Changes()),
			balances: balances,
		}
		if w.Record != nil {
			s.seq++
			records[w.Key] = s.seq
			s.records[w.Key] = append(s.records[w.Key], controlstate.Recorded{
				Record: controlstate.Record{Kind: w.Record.Kind, Fields: merged(nil, w.Record.Fields)}, Subject: w.Key, Seq: s.seq, At: now,
			})
		}
	}
	return records, nil
}

// merged returns fields with changes applied, as a ledger merges metadata. An
// empty value removes its field.
func merged(fields, changes map[string]string) map[string]string {
	out := maps.Clone(fields)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, changes)
	maps.DeleteFunc(out, func(_, v string) bool { return v == "" })
	return out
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
			return nil, "", fmt.Errorf("%w: %q", controlstate.ErrInvalidCursor, cursor)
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
func (s *Store) Feed(ctx context.Context, kind string, after uint64, limit int) ([]controlstate.Recorded, error) {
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
			if r.Kind == kind && r.Seq > after {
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
func (s *Store) List(ctx context.Context, kind string, match controlstate.Match) ([]controlstate.Entry, error) {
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
			if !slices.Contains(v, e.fields[f]) {
				matches = false
				break
			}
		}
		if matches {
			out = append(out, controlstate.Entry{Key: k, Version: e.version, Fields: maps.Clone(e.fields), Balances: nonEmpty(e.balances)})
		}
	}
	return out, nil
}

// ListPage implements controlstate.Lister, in key order. The cursor is the
// last key returned.
func (s *Store) ListPage(ctx context.Context, kind string, match controlstate.Match, page controlstate.Page) ([]controlstate.Entry, string, error) {
	all, err := s.List(ctx, kind, match)
	if err != nil {
		return nil, "", err
	}
	limit := page.Limit
	if limit <= 0 {
		limit = DefaultPageSize
	}
	order := func(a, b string) int {
		if page.Descending {
			a, b = b, a
		}
		return cmp.Compare(a, b)
	}
	slices.SortFunc(all, func(a, b controlstate.Entry) int { return order(a.Key.String(), b.Key.String()) })
	if page.Cursor != "" {
		all = slices.DeleteFunc(all, func(e controlstate.Entry) bool { return order(e.Key.String(), page.Cursor) <= 0 })
	}
	if len(all) <= limit {
		return all, "", nil
	}
	return all[:limit], all[limit-1].Key.String(), nil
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
