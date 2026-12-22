package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// Reader reads data-ledger account universes live: it is the templates'
// engine.LedgerResolver (ADR-003). A single aggregate is computed against one
// server-side snapshot, so it is internally consistent; the observed state is
// recorded in an immutable control-ledger capture.
type Reader struct {
	client *Client
}

var _ engine.LedgerResolver = (*Reader)(nil)

// NewReader builds a reader over the given ledger client.
func NewReader(client *Client) *Reader {
	return &Reader{client: client}
}

// AggregateBalance returns the per-asset aggregate balance of the accounts in
// ledgerName matching query, read live. A single aggregate is internally
// consistent (one server-side snapshot); cross-ledger reads are per-source and
// their skew is absorbed by the template's tolerance (ADR-003).
func (r *Reader) AggregateBalance(ctx context.Context, ledgerName string, query json.RawMessage) (map[string]*big.Int, error) {
	filter, err := schema.TranslateSumQuery(query, dataLedgerLeaf)
	if err != nil {
		return nil, fmt.Errorf("translate query for %s: %w", ledgerName, err)
	}

	return r.client.AggregateVolumes(ctx, ledgerName, filter)
}

// ListAccounts returns the accounts in ledgerName matching query, read live:
// their address and metadata, no balance. Used by sources read per account
// (account_metadata). It aborts with an error —
// never silently truncates — once more than limit accounts have been seen,
// enforcing the evaluation's accounts budget mid-stream (no fetch-all).
func (r *Reader) ListAccounts(ctx context.Context, ledgerName string, query json.RawMessage, limit int) ([]engine.Account, error) {
	filter, err := schema.TranslateSumQuery(query, dataLedgerLeaf)
	if err != nil {
		return nil, fmt.Errorf("translate query for %s: %w", ledgerName, err)
	}

	out := make([]engine.Account, 0, 256)
	if err := r.client.QueryAccountsFunc(ctx, ledgerName, filter, func(acct *commonpb.Account) error {
		out = append(out, accountFromProto(ledgerName, acct))
		if len(out) > limit {
			return fmt.Errorf("listAccounts: matched more than %d accounts on %q (accounts budget)", limit, ledgerName)
		}

		return nil
	}); err != nil {
		return nil, err
	}

	return out, nil
}

// Query-validation sentinels. ValidateQuery returns these so the API layer can
// turn a bad data-ledger query into a 400 VALIDATION at rule create instead of
// letting the rule ERROR (and open the evaluation.failed meta-alert) at evaluation.
var (
	// ErrQueryUnsupported is a query the resolver cannot translate — an unknown
	// key, an unsupported operator, or a value of the wrong shape.
	ErrQueryUnsupported = errors.New("data-ledger query: unsupported")

	// ErrQueryIndex is a query the ledger refuses to plan: a metadata[k] filter
	// on a key with no ready, type-compatible accounts index, or a holdings
	// read on a ledger with no account-asset index.
	ErrQueryIndex = errors.New("data-ledger query: index not ready")

	// ErrLedgerNotFound is a query on a data ledger that does not exist.
	ErrLedgerNotFound = errors.New("data ledger not found")

	// ErrLedgerUnavailable is a query the Ledger could not answer, through
	// the client's retries: the caller can try again later.
	ErrLedgerUnavailable = errors.New("data ledger unavailable")
)

// errProbeStop aborts the validation probe once the ledger has accepted the query
// plan and streamed its first account — the plan is what we validate, not the
// contents, so one row is enough. Swallowed by ValidateQuery, never surfaced.
var errProbeStop = errors.New("probe: stop")

// ValidateQuery reports whether query is translatable and the target ledger can
// actually plan it — the create-time guard against a rule that would only ERROR
// at evaluation (POST /rules). It translates the query (→ ErrQueryUnsupported on a
// bad operator/key/value, or a query that would check nothing) then issues a
// bounded probe read.
// The probe's refusal is classified by its ErrorInfo reason, never by its gRPC
// code alone (AGENTS.md, invariant 3; Ledger main f75d690cf,
// internal/domain/errors.go):
//   - INDEX_NOT_FOUND (a metadata key with no type-compatible accounts index,
//     internal/query/compile.go:448-481) and FILTER_COMPILATION_ERROR (a
//     condition the target refuses) are ErrQueryIndex, wrapping the Ledger's
//     message, which names the key;
//   - LEDGER_NOT_FOUND and LEDGER_DELETED are ErrLedgerNotFound, and so is a
//     bare NotFound, with no ErrorInfo: an account read on a ledger that does
//     not exist answers one (internal/application/ctrl/controller_default.go:235,
//     internal/adapter/grpc/server.go:696-698), and the Ledger's own client
//     reads a bare NotFound as not found (internal/adapter/grpcerr/errors.go:28-31);
//   - a Ledger that stays Unavailable or past its deadline through the
//     retries, an index still building included, is ErrLedgerUnavailable.
//
// Any other refusal, one without a reason included (the protocol gate sends
// none), is returned as it is: it is not the caller's mistake. Zero matches is
// success. An address-only query needs no index and always passes.
func (r *Reader) ValidateQuery(ctx context.Context, ledgerName string, query json.RawMessage) error {
	filter, err := schema.TranslateSumQuery(query, dataLedgerLeaf)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrQueryUnsupported, err)
	}

	return r.validateFilter(ctx, ledgerName, filter)
}

// ValidateHoldingsQuery is ValidateQuery for a source read by ListHoldings:
// the probe carries the `has asset` condition, so a ledger without the
// account-asset index is refused at create time too.
func (r *Reader) ValidateHoldingsQuery(ctx context.Context, ledgerName string, query json.RawMessage, asset string) error {
	filter, err := holdingsFilter(query, asset)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrQueryUnsupported, err)
	}

	return r.validateFilter(ctx, ledgerName, filter)
}

func (r *Reader) validateFilter(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter) error {
	err := r.client.QueryAccountsFunc(ctx, ledgerName, filter, func(*commonpb.Account) error {
		return errProbeStop
	})
	switch reason := ErrorReason(err, ErrorDomain); {
	case err == nil, errors.Is(err, errProbeStop):
		return nil
	case reason == ReasonIndexNotFound, reason == ReasonFilterCompilation:
		return fmt.Errorf("%w on ledger %q: %v", ErrQueryIndex, ledgerName, err)
	case reason == ReasonLedgerNotFound, reason == ReasonLedgerDeleted,
		reason == "" && status.Code(err) == codes.NotFound:
		return fmt.Errorf("%w: %q", ErrLedgerNotFound, ledgerName)
	case status.Code(err) == codes.Unavailable, status.Code(err) == codes.DeadlineExceeded:
		return fmt.Errorf("%w: %q: %w", ErrLedgerUnavailable, ledgerName, err)
	default:
		return err
	}
}

// accountFromProto projects a ledger account onto the templates' view of it:
// address and string-flattened metadata.
func accountFromProto(ledgerName string, acct *commonpb.Account) engine.Account {
	return engine.Account{
		Address:  acct.GetAddress(),
		Ledger:   ledgerName,
		Metadata: commonpb.MetadataToMap(acct.GetMetadata()),
	}
}

// dataLedgerLeaf maps a data-ledger source predicate (the query DSL a template
// emits) to a ledger filter. The operator set mirrors what the ledger's account
// filter supports, subject to the metadata key's declared type + accounts index
// (a rule referencing an unindexed/incompatible key is rejected at create time by
// ValidateQuery, not left to ERROR at evaluation):
//
//   - address:     `$match` only — trailing-`*` prefix, else exact. An
//     address no account can have is refused.
//   - metadata[k]: `$match` (string / bool / integer equality), `$gt`/`$gte`/
//     `$lt`/`$lte` (integer or datetime-micros comparison), `$exists` (bool).
//
// Combines with `$and`/`$or`/`$not`, handled by the shared tree-walker
// (schema.TranslateQuery). `$like`/`$in` are intentionally not supported.
func dataLedgerLeaf(op, key string, value any) (*commonpb.QueryFilter, error) {
	switch {
	case key == "address":
		return addressLeaf(op, value)
	case strings.HasPrefix(key, "metadata[") && strings.HasSuffix(key, "]"):
		return metadataLeaf(op, strings.TrimSuffix(strings.TrimPrefix(key, "metadata["), "]"), value)
	default:
		return nil, fmt.Errorf("data-ledger query: unsupported key %q", key)
	}
}

// The Ledger's account grammar: segments of letters, digits, _ and -, joined
// by colons, 256 bytes at most (Ledger main 33b01bc66,
// internal/domain/validation.go:511, invariants v0.11.0 account.go:29).
var (
	addressPattern       = regexp.MustCompile(`^[a-zA-Z0-9_-]+(:[a-zA-Z0-9_-]+)*$`)
	addressPrefixPattern = regexp.MustCompile(`^([a-zA-Z0-9_-]+:)*[a-zA-Z0-9_-]*$`)
)

const maxAddressBytes = 256

// addressLeaf handles the address selector: `$match` only, with a trailing-`*`
// meaning a prefix match and a plain string an exact address. An address no
// account can have is refused: it matches nothing, so a rule on it would pass
// without checking anything. Ledger v2 read "treasury:" as a prefix; here it is
// such an address.
func addressLeaf(op string, value any) (*commonpb.QueryFilter, error) {
	if op != "$match" {
		return nil, fmt.Errorf("data-ledger query: address supports only $match, got %s", op)
	}

	s, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("data-ledger query: address expects a string value, got %T", value)
	}

	const grammar = `an address is made of letters, digits, "_" and "-", in segments joined by ":", with "*" at the end only`
	if prefix, isPrefix := strings.CutSuffix(s, "*"); isPrefix {
		if !addressPrefixPattern.MatchString(prefix) || len(prefix) > maxAddressBytes {
			return nil, fmt.Errorf("data-ledger query: %q cannot start an account: %s", s, grammar)
		}
		return schema.FilterAddressPrefix(prefix), nil
	}

	if !addressPattern.MatchString(s) || len(s) > maxAddressBytes {
		if trimmed, isParent := strings.CutSuffix(s, ":"); isParent && addressPattern.MatchString(trimmed) {
			return nil, fmt.Errorf("data-ledger query: %q cannot be an account: write %q for the accounts under it", s, s+"*")
		}
		return nil, fmt.Errorf("data-ledger query: %q cannot be an account: %s", s, grammar)
	}

	return schema.FilterAddressExact(s), nil
}

// metadataLeaf maps an operator on metadata[key] to a typed field condition. The
// value's JSON type picks the condition for `$match` (string/bool/int); the
// comparison operators require a numeric value; `$exists` a bool. Whether the key
// is actually queryable (declared type + index) is enforced by the ledger and
// checked up-front by ValidateQuery.
func metadataLeaf(op, key string, value any) (*commonpb.QueryFilter, error) {
	switch op {
	case "$match":
		switch v := value.(type) {
		case string:
			return schema.FilterMetadataString(key, v), nil
		case bool:
			return schema.FilterMetadataBool(key, v), nil
		default:
			n, err := asInt64(key, value)
			if err != nil {
				return nil, err
			}

			return schema.FilterMetadataInt64Range(key, &n, &n, false, false), nil
		}

	case "$gt", "$gte", "$lt", "$lte":
		n, err := asInt64(key, value)
		if err != nil {
			return nil, err
		}

		switch op {
		case "$gt":
			return schema.FilterMetadataInt64Range(key, &n, nil, true, false), nil
		case "$gte":
			return schema.FilterMetadataInt64Range(key, &n, nil, false, false), nil
		case "$lt":
			return schema.FilterMetadataInt64Range(key, nil, &n, false, true), nil
		default: // $lte
			return schema.FilterMetadataInt64Range(key, nil, &n, false, false), nil
		}

	case "$exists":
		b, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("data-ledger query: $exists on metadata[%s] expects a bool value, got %T", key, value)
		}

		exists := schema.FilterMetadataExists(key, false)
		if !b {
			return schema.FilterNot(exists), nil
		}

		return exists, nil

	default:
		return nil, fmt.Errorf("data-ledger query: unsupported operator %q on metadata[%s]", op, key)
	}
}

// asInt64 reads a query value as an int64 for numeric and datetime-micros
// comparisons. The query decodes its numbers as json.Number, so every int64
// the Ledger indexes passes exactly. A fraction, an exponent or a value past
// int64 is refused, never rounded (AGENTS.md, invariant 1).
func asInt64(key string, value any) (int64, error) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, fmt.Errorf("data-ledger query: metadata[%s] expects a numeric value, got %T", key, value)
	}

	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("data-ledger query: metadata[%s] expects an integer within int64, got %s", key, n)
	}

	return i, nil
}
