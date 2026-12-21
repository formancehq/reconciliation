// Package ledgerstate is the Ledger v3 adapter of the controlstate port, on
// the account layout of RFC 0022 (9959818): one account per entity, reused for
// life, whose balance in the asset V is its version.
//
// A unit of work becomes one atomic ApplyBatch of Numscript transactions:
//
//   - A write posts [V 1] from the entity's gauge to the entity, under the
//     transaction reference <entity>:v<n+1>. A reference is unique for the life
//     of the ledger, so a writer that read an outdated version gets
//     AlreadyExists. The fields go to account metadata in the same transaction.
//   - A move posts one unit of a status asset between the gauge and the
//     entity. Giving back a unit the entity does not hold fails on
//     insufficient funds, so the move also proves the status it leaves.
//   - A precondition without a write proves that the V balance still equals
//     the version read: the script reads the balance v and saves v-n and
//     n-v from the entity. A negative amount fails the script, so any other
//     version rejects the batch, and nothing moves. A transaction needs a
//     posting, so the guard carries one unit of the record asset from the
//     gauge to itself.
//   - A bump posts to a counter (OCC) and sets live metadata, without V.
//   - A record is transaction metadata: on the transaction of its subject's
//     write when there is one, otherwise on a transaction of its own that
//     posts one unit from the gauge to itself.
//
// The gauge is the overdraft source of every posting. Its negative balances
// are counts: with the reconciliation layout, one gauge per rule gives the
// rule's open, acknowledged and accepted alerts and its occurrences.
package ledgerstate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	"github.com/formancehq/reconciliation/internal/ledgerschema"
)

const (
	assetVersion = controlstate.VersionAsset
	assetRecord  = controlstate.RecordAsset

	metaFields        = "cs_fields"
	metaKey           = "cs_key"
	metaSubject       = "cs_subject"
	metaRecordKind    = ledgerschema.RecordMetaKind
	metaRecordFields  = ledgerschema.RecordMetaFields
	liveMetaPrefix    = "live."
	idempotencyPrefix = "cs2:"
)

// Store is a controlstate.ControlState on one ledger.
type Store struct {
	client  *ledger.Client
	ledger  string
	layout  Layout
	limits  Limits // DefaultLimits until Discover reads the cluster's
	scripts ScriptMode
}

var _ controlstate.Store = (*Store)(nil)

// DefaultPageSize is the page size of ListPage and Records when the caller
// sets none.
const DefaultPageSize = 100

// New returns a store that keeps its state in ledgerName, on the given layout.
func New(client *ledger.Client, ledgerName string, layout Layout) *Store {
	return &Store{client: client, ledger: ledgerName, layout: layout, limits: DefaultLimits}
}

// Provision declares the account types the layout needs that the ledger does
// not have yet, and the indexes the store reads through. It is idempotent.
func (s *Store) Provision(ctx context.Context) error {
	info, err := s.client.GetLedgerInfo(ctx, s.ledger)
	if err != nil {
		return fmt.Errorf("read ledger %q: %w", s.ledger, err)
	}
	types := s.layout.AccountTypes()
	for _, name := range slices.Sorted(maps.Keys(types)) {
		if _, ok := info.GetAccountTypes()[name]; ok {
			continue
		}
		if err := s.client.AddAccountType(ctx, s.ledger, types[name]); err != nil {
			return fmt.Errorf("add account type %q: %w", name, err)
		}
	}
	// An index needs its field in the metadata schema first.
	declare := func(target commonpb.TargetType, have map[string]*commonpb.MetadataFieldSchema, keys []string) error {
		for _, k := range keys {
			if _, ok := have[k]; ok {
				continue
			}
			if err := s.client.SetMetadataFieldType(ctx, s.ledger, &commonpb.SetMetadataFieldTypeCommand{TargetType: target, Key: k, Type: commonpb.MetadataType_METADATA_TYPE_STRING}); err != nil {
				return fmt.Errorf("declare metadata field %q: %w", k, err)
			}
		}
		return nil
	}
	if err := declare(commonpb.TargetType_TARGET_TYPE_TRANSACTION, info.GetMetadataSchema().GetTransactionFields(), s.txIndexes()); err != nil {
		return err
	}
	if err := declare(commonpb.TargetType_TARGET_TYPE_ACCOUNT, info.GetMetadataSchema().GetAccountFields(), s.layout.AccountIndexes()); err != nil {
		return err
	}
	existing, err := s.client.ListIndexIDs(ctx, s.ledger)
	if err != nil {
		return fmt.Errorf("list indexes: %w", err)
	}
	// The reference index serves LookupClaim, the Idempotency-Key check
	// before a request runs (RFC 0022); the timestamp index serves the time
	// bounds of Records, a rule's timeline between two dates. An index
	// created later backfills.
	want := []*commonpb.IndexID{
		commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_REFERENCE),
		commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_TIMESTAMP),
	}
	for _, k := range s.txIndexes() {
		want = append(want, commonpb.TxMetadataIndexID(k))
	}
	for _, k := range s.layout.AccountIndexes() {
		want = append(want, commonpb.AccountMetadataIndexID(k))
	}
	for _, idx := range want {
		if slices.ContainsFunc(existing, idx.EqualVT) {
			continue
		}
		if err := s.client.CreateIndex(ctx, s.ledger, &servicepb.CreateIndexRequest{Id: idx}); err != nil {
			return fmt.Errorf("create index %v: %w", idx, err)
		}
	}
	if s.scripts == ScriptsStored {
		return s.saveScripts(ctx)
	}
	return nil
}

// txIndexes are the indexed transaction metadata: the record subject and
// kind, which Records reads through, and the layout's own.
func (s *Store) txIndexes() []string {
	out := []string{metaSubject, metaRecordKind}
	for _, k := range s.layout.TxIndexes() {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// Load implements controlstate.ControlState with one ListAccounts call on an
// or of exact addresses.
func (s *Store) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	snap := make(controlstate.Snapshot, len(keys))
	if len(keys) == 0 {
		return snap, nil
	}
	byAddr := make(map[string]controlstate.Key, len(keys))
	filters := make([]*commonpb.QueryFilter, 0, len(keys))
	for _, k := range keys {
		snap[k] = controlstate.Entry{Key: k}
		addr, err := s.layout.Address(k)
		if err != nil {
			return nil, err
		}
		if _, dup := byAddr[addr]; dup {
			continue
		}
		byAddr[addr] = k
		filters = append(filters, ledgerschema.FilterAddressExact(addr))
	}
	filter := filters[0]
	if len(filters) > 1 {
		filter = ledgerschema.FilterAny(filters...)
	}
	err := s.client.QueryAccountsFunc(ctx, s.ledger, filter, func(acct *commonpb.Account) error {
		k, ok := byAddr[acct.GetAddress()]
		if !ok {
			return nil
		}
		e, err := entryOf(k, acct)
		if err != nil {
			return err
		}
		snap[k] = e
		return nil
	})
	if err != nil {
		return nil, mapReadError(fmt.Errorf("load: %w", err))
	}
	return snap, nil
}

// List implements controlstate.Lister: the kind's address prefix and an
// exact match on each projected field, every page. It sees every commit that
// returned: Ledger v3 reads are linearizable by default, and a read through the
// metadata index waits until the index has caught up with the main store
// (query.AlignmentOwed, ledger main 547874fe3). No Barrier is needed: it would
// be one more Raft proposal (about 14.5 ms, the cost of a write) per read, and
// it needs the ledger:ReadOps scope.
func (s *Store) List(ctx context.Context, kind string, match map[string]string) ([]controlstate.Entry, error) {
	filter, err := s.listFilter(ctx, kind, match)
	if err != nil {
		return nil, err
	}
	var out []controlstate.Entry
	err = s.client.QueryAccountsFunc(ctx, s.ledger, filter, func(acct *commonpb.Account) error {
		e, ok, err := entryOfListed(kind, acct)
		if ok {
			out = append(out, e)
		}
		return err
	})
	if err != nil {
		return nil, mapReadError(fmt.Errorf("list %s: %w", kind, err))
	}
	return out, nil
}

// ListPage implements controlstate.Lister with one ListAccounts call, in
// address order. The cursor is the ledger's.
func (s *Store) ListPage(ctx context.Context, kind string, match map[string]string, cursor string, limit int) ([]controlstate.Entry, string, error) {
	filter, err := s.listFilter(ctx, kind, match)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		limit = DefaultPageSize
	}
	accounts, next, err := s.client.ListAccountsPage(ctx, s.ledger, filter, cursor, limit)
	if err != nil {
		return nil, "", mapCursorError(cursor, mapReadError(fmt.Errorf("list %s: %w", kind, err)))
	}
	out := make([]controlstate.Entry, 0, len(accounts))
	for _, acct := range accounts {
		e, ok, err := entryOfListed(kind, acct)
		if err != nil {
			return nil, "", fmt.Errorf("list %s: %w", kind, err)
		}
		if ok {
			out = append(out, e)
		}
	}
	return out, next, nil
}

// listFilter builds the filter of a list.
func (s *Store) listFilter(ctx context.Context, kind string, match map[string]string) (*commonpb.QueryFilter, error) {
	prefix, err := s.layout.Prefix(kind)
	if err != nil {
		return nil, err
	}
	filters := []*commonpb.QueryFilter{ledgerschema.FilterAddressPrefix(prefix)}
	projected := s.layout.Projected(kind)
	for _, f := range slices.Sorted(maps.Keys(match)) {
		if !slices.Contains(projected, f) {
			return nil, fmt.Errorf("%w: %s.%s is not projected, a list cannot filter on it", controlstate.ErrInvalid, kind, f)
		}
		filters = append(filters, ledgerschema.FilterMetadataString(f, match[f]))
	}
	return ledgerschema.FilterAll(filters...), nil
}

// entryOfListed reads a listed account; ok is false for an account that is
// not an entity of kind.
func entryOfListed(kind string, acct *commonpb.Account) (controlstate.Entry, bool, error) {
	k, ok := parseKey(commonpb.MetadataToMap(acct.GetMetadata())[metaKey])
	if !ok || k.Kind != kind {
		return controlstate.Entry{}, false, nil
	}
	e, err := entryOf(k, acct)
	return e, err == nil, err
}

// parseKey reads Key.String(): the kind never contains a slash, the ID may.
func parseKey(s string) (controlstate.Key, bool) {
	kind, id, ok := strings.Cut(s, "/")
	if !ok || kind == "" || id == "" {
		return controlstate.Key{}, false
	}
	return controlstate.Key{Kind: kind, ID: id}, true
}

func entryOf(k controlstate.Key, acct *commonpb.Account) (controlstate.Entry, error) {
	e := controlstate.Entry{Key: k}
	for _, v := range acct.GetVolumes() {
		if v.GetColor() != "" {
			continue
		}
		b, err := balanceOf(v.GetVolumes())
		if err != nil {
			return e, fmt.Errorf("load %s: balance of %s: %w", k, v.GetAsset(), err)
		}
		if !b.IsInt64() {
			return e, fmt.Errorf("load %s: balance of %s out of range: %s", k, v.GetAsset(), b)
		}
		switch {
		case v.GetAsset() == assetVersion:
			e.Version = controlstate.Version(b.Int64())
		case b.Sign() != 0:
			if e.Balances == nil {
				e.Balances = map[string]int64{}
			}
			e.Balances[v.GetAsset()] = b.Int64()
		}
	}
	md := commonpb.MetadataToMap(acct.GetMetadata())
	if e.Version != controlstate.Absent {
		if err := json.Unmarshal([]byte(cmp.Or(md[metaFields], "{}")), &e.Fields); err != nil {
			return e, fmt.Errorf("load %s: fields: %w", k, err)
		}
	}
	for mk, v := range md {
		if name, ok := strings.CutPrefix(mk, liveMetaPrefix); ok {
			if e.Live == nil {
				e.Live = map[string]string{}
			}
			e.Live[name] = v
		}
	}
	return e, nil
}

// Commit implements controlstate.ControlState.
func (s *Store) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	r, err := s.CommitReceipt(ctx, uow)
	return r.Versions, err
}

// CommitReceipt implements controlstate.ReceiptCommitter: the transaction IDs
// come from the Apply response, and Replayed from its ledger-apply-replayed
// trailer.
func (s *Store) CommitReceipt(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if err := uow.Validate(); err != nil {
		return controlstate.Receipt{}, err
	}
	// Ledger idempotency keys are global to the cluster, not per ledger
	// (docs/technical/architecture/subsystems/admission/idempotency.md, ledger
	// main 547874fe3): the control ledger's name goes into the hash, so two
	// control ledgers on one cluster never share a key.
	sum := sha256.Sum256([]byte(s.ledger + "\x00" + uow.IdempotencyKey))
	requests, recIdx, err := s.requests(uow, idempotencyPrefix+hex.EncodeToString(sum[:]))
	if err != nil {
		return controlstate.Receipt{}, err
	}
	if uow.Claim != nil {
		marker, err := s.claimRequest(uow.Claim)
		if err != nil {
			return controlstate.Receipt{}, err
		}
		requests = append([]*servicepb.Request{marker}, requests...)
		for i := range recIdx {
			recIdx[i]++
		}
	}
	if err := checkLimits(s.limits, requests); err != nil {
		return controlstate.Receipt{}, err
	}
	resp, replayed, err := s.client.ApplyIdempotentReplay(ctx, idempotencyPrefix+hex.EncodeToString(sum[:]), requests...)
	if err != nil {
		return controlstate.Receipt{}, mapError(err)
	}
	r := controlstate.Receipt{Versions: uow.Versions(), Replayed: replayed}
	// One log per request, in order (ledger main 547874fe3, ApplyResponse.logs).
	txID := func(log *commonpb.Log) uint64 {
		return log.GetPayload().GetApply().GetLog().GetData().GetCreatedTransaction().GetTransaction().GetId()
	}
	if logs := resp.GetLogs(); len(logs) == len(requests) {
		for _, j := range recIdx {
			r.Records = append(r.Records, txID(logs[j]))
		}
		if uow.Claim != nil {
			r.Claim = txID(logs[0])
		}
	}
	return r, nil
}

func byKey(a, b controlstate.Key) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
}

// requests builds the batch: one transaction per precondition, in key order,
// then one per bump, in key order, then one per record not merged into its
// subject's write, in the order given.
//
// Bumps and records carry a reference derived from the unit of work's key.
// A replay inside the ledger's idempotency window returns the first outcome;
// a replay after it hits the reference and fails with ErrConflict instead of
// adding the counter or the record twice.
//
// It also returns, for each record, the index of the request that carries it.
func (s *Store) requests(uow controlstate.UnitOfWork, uowRef string) ([]*servicepb.Request, []int, error) {
	extra := 0
	recIdx := make([]int, len(uow.Records))
	writes := make(map[controlstate.Key]controlstate.Write, len(uow.Put))
	for _, w := range uow.Put {
		writes[w.Key] = w
	}
	bumped := make(map[controlstate.Key]bool, len(uow.Bumps))
	for _, b := range uow.Bumps {
		bumped[b.Key] = true
	}
	// The first record about a written or bumped key rides on that key's
	// transaction: an occurrence's event lands with its bump, at no extra
	// transaction.
	merged := map[controlstate.Key]int{}
	for i, r := range uow.Records {
		_, written := writes[r.Subject]
		if written || bumped[r.Subject] {
			if _, done := merged[r.Subject]; !done {
				merged[r.Subject] = i
			}
		}
	}

	var out []*servicepb.Request
	for _, p := range slices.SortedFunc(slices.Values(uow.Expect), func(a, b controlstate.Precondition) int { return byKey(a.Key, b.Key) }) {
		addr, err := s.layout.Address(p.Key)
		if err != nil {
			return nil, nil, err
		}
		gauge, err := s.layout.Gauge(p.Key)
		if err != nil {
			return nil, nil, err
		}
		txMeta := s.txMeta(p.Key)
		w, written := writes[p.Key]
		if !written {
			payload := &servicepb.CreateTransactionPayload{Metadata: commonpb.MetadataFromMap(txMeta)}
			s.setScript(payload, "cs_guard", map[string]string{
				"entity": addr, "gauge": gauge, "n": fmt.Sprintf("%s %d", assetVersion, p.Version),
			}, guardScript(addr, gauge, uint64(p.Version)))
			out = append(out, s.apply(payload))
			continue
		}
		encoded, err := encode(w.Fields)
		if err != nil {
			return nil, nil, fmt.Errorf("write %s: %w", p.Key, err)
		}
		// The key goes with the fields, so a list can name the entities it finds.
		acctMeta := map[string]string{metaFields: encoded, metaKey: p.Key.String()}
		// Every projected key is written, empty when the field is absent, so a
		// list filter never matches a value the entity no longer has.
		for _, f := range s.layout.Projected(p.Key.Kind) {
			acctMeta[f] = w.Fields[f]
		}
		if i, ok := merged[p.Key]; ok {
			if err := s.addRecord(txMeta, uow.Records[i]); err != nil {
				return nil, nil, err
			}
			recIdx[i] = len(out)
		}
		payload := &servicepb.CreateTransactionPayload{
			Reference:       s.layout.Reference(p.Key, p.Version+1),
			Metadata:        commonpb.MetadataFromMap(txMeta),
			AccountMetadata: map[string]*commonpb.MetadataMap{addr: {Values: commonpb.MetadataFromMap(acctMeta)}},
		}
		vars, fits := writeVars(addr, gauge, w.Move)
		if !fits {
			vars = nil
		}
		s.setScript(payload, "cs_write", vars, writeScript(addr, gauge, w.Move))
		out = append(out, s.apply(payload))
	}

	for _, b := range slices.SortedFunc(slices.Values(uow.Bumps), func(a, b controlstate.Bump) int { return byKey(a.Key, b.Key) }) {
		addr, err := s.layout.Address(b.Key)
		if err != nil {
			return nil, nil, err
		}
		gauge, err := s.layout.Gauge(b.Key)
		if err != nil {
			return nil, nil, err
		}
		live := make(map[string]string, len(b.Live))
		for k, v := range b.Live {
			live[liveMetaPrefix+k] = v
		}
		script := bumpScript(addr, gauge, b.Add)
		program := "cs_bump"
		vars, fits := bumpVars(addr, gauge, b.Add)
		if b.Hold != "" {
			script = holdScript(addr, b.Hold) + script
			program = "cs_bump_hold"
			vars["held"] = b.Hold
		}
		if !fits {
			vars = nil
		}
		txMeta := s.txMeta(b.Key)
		if _, written := writes[b.Key]; !written {
			if i, ok := merged[b.Key]; ok {
				if err := s.addRecord(txMeta, uow.Records[i]); err != nil {
					return nil, nil, err
				}
				recIdx[i] = len(out)
			}
		}
		payload := &servicepb.CreateTransactionPayload{
			Reference: fmt.Sprintf("%s:%d", uowRef, extra),
			Metadata:  commonpb.MetadataFromMap(txMeta),
		}
		s.setScript(payload, program, vars, script)
		extra++
		if len(live) > 0 {
			payload.AccountMetadata = map[string]*commonpb.MetadataMap{addr: {Values: commonpb.MetadataFromMap(live)}}
		}
		out = append(out, s.apply(payload))
	}

	for i, r := range uow.Records {
		if j, ok := merged[r.Subject]; ok && j == i {
			continue
		}
		gauge, err := s.layout.Gauge(r.Subject)
		if err != nil {
			return nil, nil, err
		}
		txMeta := s.txMeta(r.Subject)
		if err := s.addRecord(txMeta, r); err != nil {
			return nil, nil, err
		}
		recIdx[i] = len(out)
		payload := &servicepb.CreateTransactionPayload{
			Reference: fmt.Sprintf("%s:%d", uowRef, extra),
			Metadata:  commonpb.MetadataFromMap(txMeta),
		}
		s.setScript(payload, "cs_record", map[string]string{"gauge": gauge}, send(assetRecord, 1, gauge+" allowing unbounded overdraft", gauge))
		out = append(out, s.apply(payload))
		extra++
	}
	return out, recIdx, nil
}

func (s *Store) txMeta(k controlstate.Key) map[string]string {
	return map[string]string{metaSubject: k.String()}
}

// addRecord puts a record on its transaction: its kind, its fields, and the
// fields the layout projects for its kind, each under a key of its own.
func (s *Store) addRecord(txMeta map[string]string, r controlstate.Record) error {
	encoded, err := encode(r.Fields)
	if err != nil {
		return fmt.Errorf("record on %s: %w", r.Subject, err)
	}
	txMeta[metaRecordKind] = r.Kind
	txMeta[metaRecordFields] = encoded
	for _, f := range s.layout.RecordProjected(r.Kind) {
		if v, ok := r.Fields[f]; ok {
			txMeta[f] = v
		}
	}
	return nil
}

func (s *Store) apply(tx *servicepb.CreateTransactionPayload) *servicepb.Request {
	return &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: s.ledger,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: tx}},
	}}}
}

func send(asset string, amount uint64, source, destination string) string {
	return fmt.Sprintf("send [%s %d] (\n\tsource = @%s\n\tdestination = @%s\n)\n", asset, amount, source, destination)
}

// writeScript gives back the units the write moves out, takes the next
// version, then takes the units it moves in. Assets are sorted so that a
// replay is byte-equal.
func writeScript(entity, gauge string, move map[string]int64) string {
	var b strings.Builder
	for _, a := range slices.Sorted(maps.Keys(move)) {
		if d := move[a]; d < 0 {
			b.WriteString(send(a, uint64(-d), entity, gauge))
		}
	}
	b.WriteString(send(assetVersion, 1, gauge+" allowing unbounded overdraft", entity))
	for _, a := range slices.Sorted(maps.Keys(move)) {
		if d := move[a]; d > 0 {
			b.WriteString(send(a, uint64(d), gauge+" allowing unbounded overdraft", entity))
		}
	}
	return b.String()
}

func bumpScript(entity, gauge string, add map[string]int64) string {
	var b strings.Builder
	for _, a := range slices.Sorted(maps.Keys(add)) {
		b.WriteString(send(a, uint64(add[a]), gauge+" allowing unbounded overdraft", entity))
	}
	return b.String()
}

// holdScript proves that the entity holds a unit of asset without moving it:
// it saves balance-1, a negative amount when the entity holds none, which
// fails the script. It needs a posting of its own to ride on: the bump's
// counters (controlstate.UnitOfWork.Validate refuses a held bump that adds
// nothing).
func holdScript(entity, asset string) string {
	return fmt.Sprintf("vars {\n\tmonetary $have = balance(@%s, %s)\n}\nsave $have - [%s 1] from @%s\n", entity, asset, asset, entity)
}

// guardScript proves that the entity's V balance is exactly n without
// changing it: it saves v-n and n-v, and a negative amount fails the
// script. The record unit from the gauge to itself is the posting a
// transaction needs.
func guardScript(entity, gauge string, n uint64) string {
	return fmt.Sprintf("vars {\n\tmonetary $v = balance(@%s, %s)\n}\n", entity, assetVersion) +
		send(assetRecord, 1, gauge+" allowing unbounded overdraft", gauge) +
		fmt.Sprintf("save $v - [%s %d] from @%s\nsave [%s %d] - $v from @%s\n", assetVersion, n, entity, assetVersion, n, entity)
}

// encode stores fields as one JSON value. encoding/json sorts map keys, so
// equal fields encode equally and a replay stays byte-equal.
func encode(fields map[string]string) (string, error) {
	b, err := json.Marshal(fields)
	return string(b), err
}

// conflictReasons are the Ledger refusals that mean "the state moved on":
// a version or create already taken, a status unit no longer held, or a
// guard that found a later version. Any other refusal, such as an address
// outside the chart, is returned as it is: retrying would not help.
// Ledger ErrorInfo reasons, by what they mean for a unit of work (ledger main
// 547874fe3, common.proto ErrorReason; Connectivity's classifier,
// internal/application/engine/classify.go, as a reference). A reason that is
// in no list is a rejection: it is deterministic until proven otherwise.
var (
	// conflictReasons: the state moved since it was loaded. Re-load and
	// re-plan under a new key.
	conflictReasons = map[string]bool{
		ledger.ReasonTransactionReferenceConflict: true, // a version taken by another writer
		"INSUFFICIENT_FUNDS":                      true, // a status unit no longer held
	}
	// unavailableReasons: transient. Retry the same unit with the same key.
	// The Ledger also sends every reason of its unavailable kind with the
	// code Unavailable (ledger main f75d690cf, internal/domain/reason.go:
	// 126-135, internal/adapter/grpcerr/errors.go:115-116), which mapError
	// reads as transient too, so a reason added later is retried as well.
	unavailableReasons = map[string]bool{
		"BALANCE_NOT_PRELOADED":     true, // a balance the preload missed, as after a node starts
		"MAINTENANCE_MODE":          true,
		"STALE_PROPOSAL":            true,
		"STALE_INPUTS_RESOLUTION":   true,
		"PRELOAD_UNAVAILABLE":       true,
		"CLUSTER_UNHEALTHY":         true,
		"WRITES_BLOCKED_DISK_FULL":  true,
		"WRITES_BLOCKED_CLOCK_SKEW": true,
		"INDEX_BUILDING":            true,
		"STALE_CLUSTER_POLICY":      true,
		"IDEMPOTENCY_CHECK_FAILED":  true,
		"STORAGE_OPERATION_FAILED":  true,
		"CHECKPOINT_NOT_READY":      true,
	}
)

// transientCodes are gRPC codes that, without a reason, say nothing about the
// unit of work itself.
var transientCodes = map[codes.Code]bool{
	codes.Unavailable: true, codes.DeadlineExceeded: true, codes.ResourceExhausted: true,
	codes.Aborted: true, codes.Canceled: true,
}

// mapError classifies a refused commit for the port.
func mapError(err error) error {
	st, ok := status.FromError(err) // unwraps to the gRPC status
	if !ok || err == nil {
		return err
	}
	if ce, ok := claimedError(st); ok {
		return ce
	}
	// Classified by reason only, never by message text (AGENTS.md, invariant
	// 3). Checked live on Ledger e5484eac3: a reused key carries
	// IDEMPOTENCY_KEY_CONFLICT, and a Numscript short of funds carries
	// INSUFFICIENT_FUNDS, inline and stored (ledger main f75d690cf,
	// internal/domain/processing/numscript/vm.go:181-187).
	reason := ledger.ErrorReason(err, ledger.ErrorDomain)
	switch {
	case reason == ledger.ReasonIdempotencyKeyConflict:
		return fmt.Errorf("%w: %s", controlstate.ErrKeyReused, st.Message())
	case conflictReasons[reason], guardFailed(err, reason):
		return fmt.Errorf("%w: %s", controlstate.ErrConflict, st.Message())
	case unavailableReasons[reason], st.Code() == codes.Unavailable, reason == "" && transientCodes[st.Code()]:
		return fmt.Errorf("%w (%s): %s", controlstate.ErrUnavailable, cmp.Or(reason, st.Code().String()), st.Message())
	case transportFailure(st, reason):
		// A batch cut by the transport may or may not have landed. Retrying
		// with the same key is what resolves it (a landed batch replays), so
		// it is unavailable, not a rejection.
		return fmt.Errorf("%w (%s): %s", controlstate.ErrUnavailable, st.Code(), st.Message())
	default:
		// Any other refusal, including one without a reason, is a rejection.
		// A conflict always carries its reason on protocol 40 (ledger main
		// e5484eac3, internal/domain/errors.go:745,872,1418), while refusals
		// such as the protocol gate (internal/adapter/grpc/
		// protocol_interceptor.go:32) carry none: re-planning them as a
		// conflict would answer 409 for an incompatible Ledger.
		return fmt.Errorf("%w (%s): %s", controlstate.ErrRejected, cmp.Or(reason, st.Code().String()), st.Message())
	}
}

// guardFailed reports a guard or a hold that found another balance: the
// Ledger refuses a negative save with NUMSCRIPT_EXECUTION_ERROR and the
// negative amount in the ErrorInfo metadata "amount" (checked live on Ledger
// main d26078811, internal/domain/processing/numscript/vm.go:209-210). Only
// cs_guard and the hold save a computed amount; every other amount the
// adapter sends is a positive constant, so a negative one is always a guard.
func guardFailed(err error, reason string) bool {
	return reason == ledger.ReasonNumscriptExecution && strings.HasPrefix(ledger.ErrorMetadata(err, ledger.ErrorDomain)["amount"], "-")
}

// transportFailure reports Internal or Unknown with no reason: a failure of the
// transport, such as a stream reset. The Ledger's own internal errors carry
// their ErrorInfo (ledger main f75d690cf, internal/adapter/grpcerr/errors.go:24),
// so a bare one never comes from its logic. A commit and a read classify it
// alike, as unavailable.
func transportFailure(st *status.Status, reason string) bool {
	return reason == "" && (st.Code() == codes.Internal || st.Code() == codes.Unknown)
}

// mapReadError marks a transient read failure as ErrUnavailable, a transport
// failure included; any other error is returned as it is.
func mapReadError(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err) // unwraps to the gRPC status
	reason := ledger.ErrorReason(err, ledger.ErrorDomain)
	if ok && (unavailableReasons[reason] || transientCodes[st.Code()] || transportFailure(st, reason)) {
		return fmt.Errorf("%w: %w", controlstate.ErrUnavailable, err)
	}
	return err
}

// mapCursorError reads a refused page read with a cursor as a bad cursor
// (ErrInvalid): the filters are the adapter's own, the cursor is the caller's.
func mapCursorError(cursor string, err error) error {
	if st, ok := status.FromError(err); ok && cursor != "" && st.Code() == codes.InvalidArgument {
		return fmt.Errorf("%w: cursor: %w", controlstate.ErrInvalid, err)
	}
	return err
}

// Records implements controlstate.RecordReader with one ListTransactions
// call on the indexed transaction metadata cs_subject (and cs_record_kind),
// newest first, or oldest first. Seq is the transaction ID, At its
// timestamp. A time bound reads the transaction timestamp index, which the
// ledger materializes for the whole window before it intersects the subject.
// A Seq bound ranges over the transaction IDs, which needs no index. Like
// List, it relies on the ledger's linearizable, index-aligned reads.
func (s *Store) Records(ctx context.Context, subject controlstate.Key, q controlstate.RecordQuery, cursor string, limit int) ([]controlstate.Recorded, string, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	filters := []*commonpb.QueryFilter{ledgerschema.FilterMetadataString(metaSubject, subject.String())}
	if q.Kind != "" {
		filters = append(filters, ledgerschema.FilterMetadataString(metaRecordKind, q.Kind))
	} else {
		filters = append(filters, ledgerschema.FilterMetadataExists(metaRecordKind, false))
	}
	projected := s.layout.RecordProjected(q.Kind)
	for _, f := range slices.Sorted(maps.Keys(q.Match)) {
		if !slices.Contains(projected, f) {
			return nil, "", fmt.Errorf("%w: %s.%s is not projected, records cannot filter on it", controlstate.ErrInvalid, cmp.Or(q.Kind, "any kind"), f)
		}
		filters = append(filters, ledgerschema.FilterMetadataString(f, q.Match[f]))
	}
	if !q.From.IsZero() || !q.To.IsZero() {
		filters = append(filters, ledgerschema.FilterTransactionTimestamp(q.From, q.To))
	}
	if f := ledgerschema.FilterTransactionIDBetween(q.After, q.Before); f != nil {
		filters = append(filters, f)
	}
	txs, next, err := s.client.ListTransactionsPageOrdered(ctx, s.ledger, ledgerschema.FilterAll(filters...), cursor, limit, q.OldestFirst)
	if err != nil {
		return nil, "", mapCursorError(cursor, mapReadError(err))
	}
	out := make([]controlstate.Recorded, 0, len(txs))
	for _, tx := range txs {
		md := commonpb.MetadataToMap(tx.GetMetadata())
		k, ok := md[metaRecordKind]
		if !ok {
			continue
		}
		at, err := txTime(tx)
		if err != nil {
			return nil, "", err
		}
		r := controlstate.Recorded{Record: controlstate.Record{Kind: k, Subject: subject}, Seq: tx.GetId(), At: at}
		if err := json.Unmarshal([]byte(md[metaRecordFields]), &r.Fields); err != nil {
			return nil, "", fmt.Errorf("record fields: %w", err)
		}
		out = append(out, r)
	}
	// Sort anyway, the port promises the order.
	slices.SortFunc(out, func(a, b controlstate.Recorded) int {
		if q.OldestFirst {
			return cmp.Compare(a.Seq, b.Seq)
		}
		return cmp.Compare(b.Seq, a.Seq)
	})
	return out, next, nil
}

// txTime reads a transaction's timestamp, microseconds since the epoch.
// txTime is the commit time of a record's transaction. The Ledger dates every
// transaction, so one without a date is an error, never year 1 (AGENTS.md,
// invariant 2).
func txTime(tx *commonpb.Transaction) (time.Time, error) {
	ts := tx.GetTimestamp()
	if ts == nil {
		return time.Time{}, fmt.Errorf("record in transaction %d: no timestamp", tx.GetId())
	}
	return time.UnixMicro(int64(ts.GetData())).UTC(), nil
}

// Feed implements controlstate.Feeder: the transactions that carry a record,
// after the given transaction ID, oldest first, with the subject each one
// names. A transaction ID range needs no index.
func (s *Store) Feed(ctx context.Context, after uint64, limit int) ([]controlstate.Recorded, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	filter := ledgerschema.FilterAll(
		ledgerschema.FilterMetadataExists(metaRecordKind, false),
		ledgerschema.FilterTransactionIDAbove(after),
	)
	txs, _, err := s.client.ListTransactionsPageOrdered(ctx, s.ledger, filter, "", limit, true)
	if err != nil {
		return nil, mapReadError(err)
	}
	out := make([]controlstate.Recorded, 0, len(txs))
	for _, tx := range txs {
		md := commonpb.MetadataToMap(tx.GetMetadata())
		k, ok := md[metaRecordKind]
		if !ok || tx.GetId() <= after {
			continue
		}
		kind, id, ok := strings.Cut(md[metaSubject], "/")
		if !ok {
			return nil, fmt.Errorf("record in transaction %d: subject %q is not kind/id", tx.GetId(), md[metaSubject])
		}
		at, err := txTime(tx)
		if err != nil {
			return nil, err
		}
		r := controlstate.Recorded{Record: controlstate.Record{Kind: k, Subject: controlstate.Key{Kind: kind, ID: id}}, Seq: tx.GetId(), At: at}
		if err := json.Unmarshal([]byte(md[metaRecordFields]), &r.Fields); err != nil {
			return nil, fmt.Errorf("record fields in transaction %d: %w", tx.GetId(), err)
		}
		out = append(out, r)
	}
	// The port promises the order whatever the ledger returns.
	slices.SortFunc(out, func(a, b controlstate.Recorded) int { return cmp.Compare(a.Seq, b.Seq) })
	return out, nil
}

// Gauges reads the gauges of the given entities in one ListAccounts call and
// returns, per entity, the count of each asset on its gauge: the gauge's
// balance, negated. With the reconciliation layout, the gauge of a rule counts
// its open (OPEN), acknowledged (ACK) and accepted (ACCEPTED) alerts. An
// entity whose gauge was never posted to is absent from the result.
func (s *Store) Gauges(ctx context.Context, keys ...controlstate.Key) (map[controlstate.Key]map[string]int64, error) {
	out := map[controlstate.Key]map[string]int64{}
	byGauge := map[string][]controlstate.Key{}
	var filters []*commonpb.QueryFilter
	for _, k := range keys {
		g, err := s.layout.Gauge(k)
		if err != nil {
			return nil, err
		}
		if _, seen := byGauge[g]; !seen {
			filters = append(filters, ledgerschema.FilterAddressExact(g))
		}
		byGauge[g] = append(byGauge[g], k)
	}
	if len(filters) == 0 {
		return out, nil
	}
	filter := filters[0]
	if len(filters) > 1 {
		filter = ledgerschema.FilterAny(filters...)
	}
	err := s.client.QueryAccountsFunc(ctx, s.ledger, filter, func(acct *commonpb.Account) error {
		counts, err := gaugeCounts(acct)
		if err != nil {
			return err
		}
		for _, k := range byGauge[acct.GetAddress()] {
			out[k] = counts
		}
		return nil
	})
	if err != nil {
		return nil, mapReadError(fmt.Errorf("gauges: %w", err))
	}
	return out, nil
}

// gaugeCounts reads a gauge account's counts by asset. A gauge only gives
// units away, so its balance is zero or negative. Anything else is a broken
// invariant and an error, never a zero: a wrong zero would skip an expiry or
// deletion sweep.
func gaugeCounts(acct *commonpb.Account) (map[string]int64, error) {
	counts := map[string]int64{}
	for _, v := range acct.GetVolumes() {
		if v.GetColor() != "" {
			continue
		}
		b, err := balanceOf(v.GetVolumes())
		if err != nil {
			return nil, err
		}
		n := new(big.Int).Neg(b)
		switch {
		case n.Sign() < 0:
			return nil, fmt.Errorf("gauge %s holds %s %s: a gauge never holds units", acct.GetAddress(), b, v.GetAsset())
		case !n.IsInt64():
			return nil, fmt.Errorf("gauge %s count of %s overflows int64: %s", acct.GetAddress(), v.GetAsset(), n)
		case n.Sign() > 0:
			counts[v.GetAsset()] = n.Int64()
		}
	}
	return counts, nil
}

// balanceOf reads the balance the Ledger returns, or input minus output.
func balanceOf(v *commonpb.VolumesWithBalance) (*big.Int, error) {
	if v == nil {
		return new(big.Int), nil
	}
	if v.GetBalance() != nil {
		return v.GetBalance().ToBigInt()
	}
	in, err := v.GetInput().ToBigInt()
	if err != nil {
		return nil, err
	}
	out, err := v.GetOutput().ToBigInt()
	if err != nil {
		return nil, err
	}
	return in.Sub(in, out), nil
}
