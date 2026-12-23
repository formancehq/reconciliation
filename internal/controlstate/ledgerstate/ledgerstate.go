// Package ledgerstate is the Ledger v3 adapter of the controlstate port, on
// the account layout of RFC 0022 (9959818): one account per entity, reused for
// life, whose balance in the asset V is its version.
//
// A unit of work becomes one atomic ApplyBatch of Numscript transactions:
//
//   - A write posts [V 1] from the entity's gauge to the entity, under the
//     transaction reference <entity>:v<n+1>. A reference is unique for the life
//     of the ledger, so a writer that read an outdated version gets
//     AlreadyExists. The fields the write changes go to account metadata in the
//     same transaction, one key each; an empty value is a removed field.
//   - A move posts units of a status asset (OPEN) between
//     the gauge and the entity. Giving back a unit the entity does not hold fails on
//     insufficient funds, so the move also proves the status it leaves.
//   - A record is the metadata of the transaction of the write it describes:
//     its kind, and one key per field. The transaction's destination is the
//     entity, so the ledger's destination index finds an entity's records. A
//     claim marker has a transaction of its own, which posts
//     one unit from a gauge to itself.
//
// The gauge is the overdraft source of every posting. Its negative balances
// are counts: with the reconciliation layout, one gauge per rule gives the
// rule's open, acknowledged and accepted alerts.
package ledgerstate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	"github.com/formancehq/reconciliation/internal/ledgerschema"
)

const (
	assetVersion = controlstate.VersionAsset
	assetRecord  = controlstate.RecordAsset

	metaRecordKind    = "cs_record_kind" // names a record's kind on its transaction
	idempotencyPrefix = "cs2:"
)

// Store is a controlstate.ControlState on one ledger.
type Store struct {
	client *ledger.Client
	ledger string
	layout Layout
}

var _ controlstate.Store = (*Store)(nil)

// DefaultPageSize is the page size of ListPage and Records when the caller
// sets none.
const DefaultPageSize = 100

// New returns a store that keeps its state in ledgerName, on the given layout.
func New(client *ledger.Client, ledgerName string, layout Layout) *Store {
	return &Store{client: client, ledger: ledgerName, layout: layout}
}

// Provision declares the account types the layout needs that the ledger does
// not have yet, creates the indexes the store reads through, and saves the
// programs its transactions run. It is idempotent.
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
	if err := declare(commonpb.TargetType_TARGET_TYPE_ACCOUNT, info.GetMetadataSchema().GetAccountFields(), indexed(s.layout.Indexed())); err != nil {
		return err
	}
	existing, err := s.client.ListIndexIDs(ctx, s.ledger)
	if err != nil {
		return fmt.Errorf("list indexes: %w", err)
	}
	// The reference index serves LookupClaim, the Idempotency-Key check
	// before a request runs (RFC 0022); the timestamp index serves the time
	// bounds of Records, a rule's timeline between two dates; the destination
	// index serves Records, which reads an entity's transactions through its
	// address. An index created later backfills.
	want := []*commonpb.IndexID{
		commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_REFERENCE),
		commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_TIMESTAMP),
		commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_DESTINATION_ADDRESS),
	}
	for _, k := range s.txIndexes() {
		want = append(want, commonpb.TxMetadataIndexID(k))
	}
	for _, k := range indexed(s.layout.Indexed()) {
		want = append(want, commonpb.AccountMetadataIndexID(k))
	}
	for _, idx := range want {
		if slices.ContainsFunc(existing, func(have *commonpb.IndexID) bool { return proto.Equal(have, idx) }) {
			continue
		}
		if err := s.client.CreateIndex(ctx, s.ledger, &servicepb.CreateIndexRequest{Id: idx}); err != nil {
			return fmt.Errorf("create index %v: %w", idx, err)
		}
	}
	return s.saveScripts(ctx)
}

// txIndexes are the indexed transaction metadata: the record kind, which
// Records and Feed read through, and the layout's own.
func (s *Store) txIndexes() []string {
	return append([]string{metaRecordKind}, indexed(s.layout.RecordIndexed())...)
}

// indexed lists the fields of every kind once.
func indexed(byKind map[string][]string) []string {
	all := slices.Concat(slices.Collect(maps.Values(byKind))...)
	slices.Sort(all)
	return slices.Compact(all)
}

// loadBatch bounds the addresses of one ListAccounts call of Load to a page.
// The ledger evaluates the whole or for every page, so a longer one costs its
// square.
const loadBatch = 1000

// Load implements controlstate.ControlState with one ListAccounts call on an
// or of exact addresses, per loadBatch keys.
func (s *Store) Load(ctx context.Context, keys ...controlstate.Key) (controlstate.Snapshot, error) {
	snap := make(controlstate.Snapshot, len(keys))
	if len(keys) == 0 {
		return snap, nil
	}
	byAddr := make(map[string]controlstate.Key, len(keys))
	filters := make([]*commonpb.QueryFilter, 0, len(keys))
	for _, k := range keys {
		snap[k] = controlstate.Entry{Key: k}
		address := s.layout.Address
		if k.Kind == controlstate.KindCounts {
			address = s.layout.Gauge
		}
		addr, err := address(k)
		if err != nil {
			return nil, err
		}
		if _, dup := byAddr[addr]; dup {
			continue
		}
		byAddr[addr] = k
		filters = append(filters, ledgerschema.FilterAddressExact(addr))
	}
	for batch := range slices.Chunk(filters, loadBatch) {
		err := s.client.QueryAccountsFunc(ctx, s.ledger, anyOf(batch), func(acct *commonpb.Account) error {
			k, ok := byAddr[acct.GetAddress()]
			if !ok {
				return nil
			}
			read := entryOf
			if k.Kind == controlstate.KindCounts {
				read = countsOf
			}
			e, err := read(k, acct)
			if err != nil {
				return err
			}
			snap[k] = e
			return nil
		})
		if err != nil {
			return nil, mapReadError(fmt.Errorf("load: %w", err))
		}
	}
	return snap, nil
}

// anyOf is the or of filters, or the only one.
func anyOf(filters []*commonpb.QueryFilter) *commonpb.QueryFilter {
	if len(filters) == 1 {
		return filters[0]
	}
	return ledgerschema.FilterAny(filters...)
}

// List implements controlstate.Lister: the kind's address prefix and an
// exact match on each indexed field, every page. It sees every commit that
// returned: Ledger v3 reads are linearizable by default, and a read through the
// metadata index waits until the index has caught up with the main store
// (query.AlignmentOwed, ledger main 547874fe3). No Barrier is needed: it would
// be one more Raft proposal (about 14.5 ms, the cost of a write) per read, and
// it needs the ledger:ReadOps scope.
func (s *Store) List(ctx context.Context, kind string, match controlstate.Match) ([]controlstate.Entry, error) {
	filter, err := s.listFilter(ctx, kind, match)
	if err != nil {
		return nil, err
	}
	var out []controlstate.Entry
	err = s.client.QueryAccountsFunc(ctx, s.ledger, filter, func(acct *commonpb.Account) error {
		e, err := s.entryOfListed(acct)
		out = append(out, e)
		return err
	})
	if err != nil {
		return nil, mapReadError(fmt.Errorf("list %s: %w", kind, err))
	}
	return out, nil
}

// ListPage implements controlstate.Lister with one ListAccounts call, in
// address order. The cursor is the ledger's.
func (s *Store) ListPage(ctx context.Context, kind string, match controlstate.Match, page controlstate.Page) ([]controlstate.Entry, string, error) {
	filter, err := s.listFilter(ctx, kind, match)
	if err != nil {
		return nil, "", err
	}
	if page.Limit <= 0 {
		page.Limit = DefaultPageSize
	}
	accounts, next, err := s.client.ListAccountsPage(ctx, s.ledger, filter, page.Cursor, page.Limit, page.Descending)
	if err != nil {
		return nil, "", mapCursorError(page.Cursor, mapReadError(fmt.Errorf("list %s: %w", kind, err)))
	}
	out := make([]controlstate.Entry, 0, len(accounts))
	for _, acct := range accounts {
		e, err := s.entryOfListed(acct)
		if err != nil {
			return nil, "", fmt.Errorf("list %s: %w", kind, err)
		}
		out = append(out, e)
	}
	return out, next, nil
}

// listFilter builds the filter of a list.
func (s *Store) listFilter(ctx context.Context, kind string, match controlstate.Match) (*commonpb.QueryFilter, error) {
	prefix, err := s.layout.Prefix(kind)
	if err != nil {
		return nil, err
	}
	filters := []*commonpb.QueryFilter{ledgerschema.FilterAddressPrefix(prefix)}
	for _, f := range slices.Sorted(maps.Keys(match)) {
		if !slices.Contains(s.layout.Indexed()[kind], f) {
			return nil, fmt.Errorf("%w: %s.%s is not indexed, a list cannot filter on it", controlstate.ErrInvalid, kind, f)
		}
		values := make([]*commonpb.QueryFilter, 0, len(match[f]))
		for _, v := range match[f] {
			values = append(values, ledgerschema.FilterMetadataString(f, v))
		}
		filters = append(filters, anyOf(values))
	}
	return ledgerschema.FilterAll(filters...), nil
}

// entryOfListed reads a listed account: its address names the entity.
func (s *Store) entryOfListed(acct *commonpb.Account) (controlstate.Entry, error) {
	k, ok := s.layout.KeyOf(acct.GetAddress())
	if !ok {
		return controlstate.Entry{}, fmt.Errorf("account %s is no entity of the layout", acct.GetAddress())
	}
	return entryOf(k, acct)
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
	if e.Exists() {
		e.Fields = fieldsOf(acct.GetMetadata())
	}
	return e, nil
}

// fieldsOf reads an entity's or a record's fields, one per metadata key. The
// ledger merges metadata, so a removed field stays as an empty value.
func fieldsOf(md map[string]*commonpb.MetadataValue) map[string]string {
	fields := commonpb.MetadataToMap(md)
	maps.DeleteFunc(fields, func(k, v string) bool { return v == "" || k == metaRecordKind })
	return fields
}

// Commit implements controlstate.ControlState: the transaction IDs come from
// the Apply response, and Replayed from its ledger-apply-replayed trailer.
func (s *Store) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	if err := uow.Validate(); err != nil {
		return controlstate.Receipt{}, err
	}
	// Ledger idempotency keys are global to the cluster, not per ledger
	// (docs/technical/architecture/subsystems/admission/idempotency.md, ledger
	// main 547874fe3): the control ledger's name goes into the hash, so two
	// control ledgers on one cluster never share a key.
	sum := sha256.Sum256([]byte(s.ledger + "\x00" + uow.ContentKey()))
	requests, err := s.requests(uow)
	if err != nil {
		return controlstate.Receipt{}, err
	}
	if uow.Claim != nil {
		marker, err := s.claimRequest(uow)
		if err != nil {
			return controlstate.Receipt{}, err
		}
		requests = append([]*servicepb.Request{marker}, requests...)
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
		if uow.Claim != nil {
			logs = logs[1:]
		}
		r.Records = map[controlstate.Key]uint64{}
		for i, w := range uow.Sorted() {
			if w.Record != nil {
				r.Records[w.Key] = txID(logs[i])
			}
		}
	}
	return r, nil
}

// requests builds the batch: one transaction per write, in key order, with the
// write's record on it.
func (s *Store) requests(uow controlstate.UnitOfWork) ([]*servicepb.Request, error) {
	out := make([]*servicepb.Request, 0, len(uow.Put))
	for _, w := range uow.Sorted() {
		addr, err := s.layout.Address(w.Key)
		if err != nil {
			return nil, err
		}
		gauge, err := s.layout.Gauge(w.Key)
		if err != nil {
			return nil, err
		}
		tx := &servicepb.CreateTransactionPayload{
			Reference:       s.layout.Reference(w.Key, w.Version+1),
			ScriptReference: writeScript(addr, gauge, w.Move),
		}
		if changes := w.Changes(); len(changes) > 0 {
			tx.AccountMetadata = map[string]*commonpb.MetadataMap{addr: {Values: commonpb.MetadataFromMap(changes)}}
		}
		if w.Record != nil {
			tx.Metadata = commonpb.MetadataFromMap(w.Record.Fields)
			if tx.Metadata == nil {
				tx.Metadata = map[string]*commonpb.MetadataValue{}
			}
			tx.Metadata[metaRecordKind] = stringValue(w.Record.Kind)
		}
		out = append(out, s.apply(tx))
	}
	return out, nil
}

func (s *Store) apply(tx *servicepb.CreateTransactionPayload) *servicepb.Request {
	return &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: s.ledger,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: tx}},
	}}}
}

// conflictReasons are the refusals that mean "the state moved since it was
// loaded": load and plan again.
var conflictReasons = map[string]bool{
	ledger.ReasonTransactionReferenceConflict: true, // a version taken by another writer
	"INSUFFICIENT_FUNDS":                      true, // a status unit no longer held
	// The key hashes the unit of work, so another content under it is the
	// same unit written by a version of the adapter that encodes it
	// differently, inside the key's 24 hours.
	ledger.ReasonIdempotencyKeyConflict: true,
}

// transientReasons are the refusals that a retry may pass although their code
// does not say so.
var transientReasons = map[string]bool{
	"STALE_CLUSTER_POLICY":     true, // the policy changed while the ledger admitted the batch
	"IDEMPOTENCY_CHECK_FAILED": true,
	"STORAGE_OPERATION_FAILED": true,
}

// transient tells whether a failure says nothing about the request itself: the
// ledger or the transport failed, and the same request may pass later. A batch
// cut by the transport may have landed; the same key replays it.
func transient(st *status.Status, reason string) bool {
	switch st.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted, codes.Canceled:
		return true
	case codes.Internal, codes.Unknown:
		if reason == "" { // the transport: the ledger's own errors carry a reason
			return true
		}
	}
	return transientReasons[reason]
}

// mapError classifies a refused commit for the port.
func mapError(err error) error {
	st, ok := status.FromError(err) // unwraps to the gRPC status
	if !ok || err == nil {
		return err
	}
	if claimHeld(st) {
		return fmt.Errorf("%w: %s", controlstate.ErrClaimed, st.Message())
	}
	// Classified by reason only, never by message text (AGENTS.md, invariant
	// 3). Checked live on Ledger e5484eac3: a reused key carries
	// IDEMPOTENCY_KEY_CONFLICT, and a Numscript short of funds carries
	// INSUFFICIENT_FUNDS, inline and stored (ledger main f75d690cf,
	// internal/domain/processing/numscript/vm.go:181-187).
	reason := ledger.ErrorReason(err, ledger.ErrorDomain)
	kind := controlstate.ErrRejected // also a refusal without a reason, such as the protocol gate's
	switch {
	case conflictReasons[reason]:
		kind = controlstate.ErrConflict
	case transient(st, reason):
		kind = controlstate.ErrUnavailable
	case reason == "METADATA_LIMIT_EXCEEDED":
		kind = controlstate.ErrInvalid
	}
	return fmt.Errorf("%w (%s): %s", kind, cmp.Or(reason, st.Code().String()), st.Message())
}

// mapReadError marks a transient read failure as ErrUnavailable; any other error
// is returned as it is.
func mapReadError(err error) error {
	if st, ok := status.FromError(err); ok && err != nil && transient(st, ledger.ErrorReason(err, ledger.ErrorDomain)) {
		return fmt.Errorf("%w: %w", controlstate.ErrUnavailable, err)
	}
	return err
}

// mapCursorError reads a refused page read with a cursor as a bad cursor
// (ErrInvalidCursor): the filters are the adapter's own, the cursor is the caller's.
func mapCursorError(cursor string, err error) error {
	if st, ok := status.FromError(err); ok && cursor != "" && st.Code() == codes.InvalidArgument {
		return fmt.Errorf("%w: %w", controlstate.ErrInvalidCursor, err)
	}
	return err
}

// Records implements controlstate.RecordReader with one ListTransactions
// call on the transactions into the entity's account that carry a record,
// newest first, or oldest first. Seq is the transaction ID, At its
// timestamp. A time bound reads the transaction timestamp index, which the
// ledger materializes for the whole window before it intersects the subject.
// A Seq bound ranges over the transaction IDs, which needs no index. Like
// List, it relies on the ledger's linearizable, index-aligned reads.
func (s *Store) Records(ctx context.Context, subject controlstate.Key, q controlstate.RecordQuery, cursor string, limit int) ([]controlstate.Recorded, string, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	addr, err := s.layout.Address(subject)
	if err != nil {
		return nil, "", err
	}
	filters := []*commonpb.QueryFilter{ledgerschema.FilterDestination(addr)}
	if q.Kind != "" {
		filters = append(filters, ledgerschema.FilterMetadataString(metaRecordKind, q.Kind))
	} else {
		filters = append(filters, ledgerschema.FilterMetadataExists(metaRecordKind, false))
	}
	fields := s.layout.RecordIndexed()
	for _, f := range slices.Sorted(maps.Keys(q.Match)) {
		if !slices.Contains(fields[""], f) && !slices.Contains(fields[q.Kind], f) {
			return nil, "", fmt.Errorf("%w: %s.%s is not indexed, records cannot filter on it", controlstate.ErrInvalid, cmp.Or(q.Kind, "any kind"), f)
		}
		filters = append(filters, ledgerschema.FilterMetadataString(f, q.Match[f]))
	}
	if !q.From.IsZero() || !q.To.IsZero() {
		filters = append(filters, ledgerschema.FilterTransactionTimestamp(q.From, q.To))
	}
	if q.After != 0 {
		filters = append(filters, ledgerschema.FilterTransactionIDAbove(q.After))
	}
	txs, next, err := s.client.ListTransactionsPageOrdered(ctx, s.ledger, ledgerschema.FilterAll(filters...), cursor, limit, q.OldestFirst)
	if err != nil {
		return nil, "", mapCursorError(cursor, mapReadError(err))
	}
	out := make([]controlstate.Recorded, 0, len(txs))
	for _, tx := range txs {
		r, err := recordOf(subject, tx)
		if err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	return out, next, nil
}

// recordOf reads the record a transaction carries about subject.
func recordOf(subject controlstate.Key, tx *commonpb.Transaction) (controlstate.Recorded, error) {
	at, err := txTime(tx)
	if err != nil {
		return controlstate.Recorded{}, err
	}
	return controlstate.Recorded{
		Record:  controlstate.Record{Kind: tx.GetMetadata()[metaRecordKind].GetStringValue(), Fields: fieldsOf(tx.GetMetadata())},
		Subject: subject, Seq: tx.GetId(), At: at,
	}, nil
}

// subjectOf names the entity a transaction writes: the one it posts a version to.
func (s *Store) subjectOf(tx *commonpb.Transaction) (controlstate.Key, error) {
	for _, p := range tx.GetPostings() {
		if p.GetAsset() != assetVersion {
			continue
		}
		if k, ok := s.layout.KeyOf(p.GetDestination()); ok {
			return k, nil
		}
	}
	return controlstate.Key{}, fmt.Errorf("record in transaction %d: no entity takes a version", tx.GetId())
}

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

// Feed implements controlstate.Feeder: the transactions that carry a record of
// the kind, after the given transaction ID, oldest first, with the entity each
// one writes. The kind is indexed; a transaction ID range needs no index.
func (s *Store) Feed(ctx context.Context, kind string, after uint64, limit int) ([]controlstate.Recorded, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	filter := ledgerschema.FilterAll(
		ledgerschema.FilterMetadataString(metaRecordKind, kind),
		ledgerschema.FilterTransactionIDAbove(after),
	)
	txs, _, err := s.client.ListTransactionsPageOrdered(ctx, s.ledger, filter, "", limit, true)
	if err != nil {
		return nil, mapReadError(err)
	}
	out := make([]controlstate.Recorded, 0, len(txs))
	for _, tx := range txs {
		subject, err := s.subjectOf(tx)
		if err != nil {
			return nil, err
		}
		r, err := recordOf(subject, tx)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// countsOf reads a gauge as the counts of its group (controlstate.CountsOf).
// A gauge only gives units away, so its balance is zero or negative. Anything
// else is a broken invariant and an error, never a zero: a wrong zero would
// hide alerts from an evaluation and from the startup recovery.
func countsOf(k controlstate.Key, acct *commonpb.Account) (controlstate.Entry, error) {
	e := controlstate.Entry{Key: k}
	for _, v := range acct.GetVolumes() {
		if v.GetColor() != "" || v.GetAsset() == assetVersion {
			continue
		}
		b, err := balanceOf(v.GetVolumes())
		if err != nil {
			return e, err
		}
		n := new(big.Int).Neg(b)
		switch {
		case n.Sign() < 0:
			return e, fmt.Errorf("gauge %s holds %s %s: a gauge never holds units", acct.GetAddress(), b, v.GetAsset())
		case !n.IsInt64():
			return e, fmt.Errorf("gauge %s count of %s overflows int64: %s", acct.GetAddress(), v.GetAsset(), n)
		case n.Sign() > 0:
			if e.Balances == nil {
				e.Balances = map[string]int64{}
			}
			e.Balances[v.GetAsset()] = n.Int64()
		}
	}
	return e, nil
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
