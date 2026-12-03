// Package ledger wraps the Ledger v3 gRPC BucketService client with the
// convenience methods reconciliation needs to run its control-ledger (`_recon`).
//
// Adapted from ledger-connect's internal/infra/ledger/client.go. The generated
// proto lives in internal/ledgerpb (see `just generate-ledger-proto`) and is
// synced directly from Ledger's release/v3.0 branch.
package ledger

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/formancehq/reconciliation/internal/ledgerpb/auditpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/grpcprotocol"
	"github.com/formancehq/reconciliation/internal/ledgerpb/raftcmdpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/signaturepb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// nextCursorTrailerKey is the gRPC trailer the ledger sets with the opaque
// resume token when a streamed list has more pages (matches the ledger's
// NextCursorTrailerKey).
const nextCursorTrailerKey = "x-next-cursor"

// queryPageSize is the per-page size for streamed account queries; QueryAccounts
// follows the cursor across pages, so this only trades round-trips for memory.
const queryPageSize = 200

// GRPCRetryPolicy retries UNAVAILABLE for as long as one leader election
// lasts, and no longer. A call makes at most 5 attempts, with waits of 0.25,
// 0.5, 1 and 2 s between them (gRPC adds ±20 % jitter), so it gives up after
// 3 to 4.5 s of waiting. At the ledger's defaults an election takes 1 to 2 s
// (election timeout of 10 ticks of 100 ms, randomized up to twice that).
//
// 5 is also grpc-go's ceiling: it caps maxAttempts at 5 unless the dial sets
// grpc.WithMaxCallAttempts, so a larger value here would be silently capped
// (TestRetryPolicyAttemptsPerCall pins the effective count).
//
// UNAVAILABLE that lasts longer surfaces as an error, and the caller decides
// whether to retry. That includes an index build that outlasts the 5 attempts
// (INDEX_BUILDING arrives as UNAVAILABLE). The transport does not retry a
// stream that has already delivered a message, nor a request larger than
// 256 KiB (grpc-go's retry buffer).
const GRPCRetryPolicy = `{
	"methodConfig": [{
		"name": [{"service": "ledger.BucketService"}],
		"retryPolicy": {
			"maxAttempts": 5,
			"initialBackoff": "0.25s",
			"maxBackoff": "2s",
			"backoffMultiplier": 2,
			"retryableStatusCodes": ["UNAVAILABLE"]
		}
	}]
}`

// Client wraps the ledger v3 gRPC client with convenience methods.
type Client struct {
	conn    *grpc.ClientConn
	service servicepb.BucketServiceClient

	// signer, when set, makes every write commit as a SignedApplyBatch so the
	// ledger stores an Ed25519 signature over the batch bytes on each log entry
	// it produces — the native, externally-verifiable audit chain (EN-1930). Set
	// once at construction via UseSigningKey, before the client is shared, then
	// only read; nil preserves the original unsigned behaviour.
	signer *SigningKey

	// signingKeys caches the ledger's response-signing public keys by key ID,
	// as Discovery reports them, to verify read attestations (EN-1873).
	signingKeysMu sync.Mutex
	signingKeys   map[string]ed25519.PublicKey
}

// UseSigningKey activates content-signing for every subsequent write. It must be
// called at construction — before the client is shared across request goroutines
// — and paired with RegisterSigningKey so the ledger already knows the key when
// the first signed batch arrives. Passing nil leaves the client unsigned.
func (c *Client) UseSigningKey(key *SigningKey) { c.signer = key }

// Signs reports whether the client signs its writes.
func (c *Client) Signs() bool { return c.signer != nil && c.signer.CanSign() }

// ErrSignaturesRequired means the cluster rejects unsigned writes and the
// client has no signing key.
var ErrSignaturesRequired = errors.New("the Ledger cluster requires signed writes")

// CheckSigningPolicy reads the cluster's write-signing policy
// (GetSigningConfig, scope ledger:ReadOps) and fails when the cluster
// requires signatures the client cannot give. The flag is cluster-wide, off
// by default, and set by the Ledger operator.
func (c *Client) CheckSigningPolicy(ctx context.Context) error {
	resp, err := c.service.GetSigningConfig(ctx, &servicepb.GetSigningConfigRequest{})
	if err != nil {
		return fmt.Errorf("read the cluster's signing policy: %w", err)
	}
	return signingPolicy(resp.GetRequireSignatures(), c.Signs())
}

func signingPolicy(required, signs bool) error {
	if required && !signs {
		return fmt.Errorf("%w: configure a signing seed (AUDIT_SIGNING_KEY_SEED or --audit-signing-key-seed-file) and have the platform register its public key", ErrSignaturesRequired)
	}
	return nil
}

// NewClient creates a new ledger gRPC client. If creds is nil, insecure
// credentials are used. Extra dial options can carry Ed25519 request-signing
// per-RPC credentials, mTLS, etc.
func NewClient(address string, creds credentials.TransportCredentials, dialOpts ...grpc.DialOption) (*Client, error) {
	if creds == nil {
		creds = insecure.NewCredentials()
	}

	baseOpts := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		// Declare the service protocol revision on every RPC (EN-1851). A server
		// enforcing the gate rejects an undeclared or mismatched client with
		// FailedPrecondition before the handler runs — which is what keeps a
		// stale vendored contract from silently misdecoding on the server.
		grpcprotocol.ClientOption(),
		grpc.WithDefaultServiceConfig(GRPCRetryPolicy),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(64*1024*1024),
			grpc.MaxCallRecvMsgSize(64*1024*1024),
		),
	}

	conn, err := grpc.NewClient(address, append(baseOpts, dialOpts...)...)
	if err != nil {
		return nil, fmt.Errorf("connect to ledger at %s: %w", address, err)
	}

	return &Client{conn: conn, service: servicepb.NewBucketServiceClient(conn)}, nil
}

// Close closes the gRPC connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// Service returns the raw BucketServiceClient for calls not covered by a helper.
func (c *Client) Service() servicepb.BucketServiceClient {
	return c.service
}

// Apply sends a batch of requests to the ledger in a single atomic batch.
func (c *Client) Apply(ctx context.Context, requests ...*servicepb.Request) (*servicepb.ApplyResponse, error) {
	return c.applyIdempotent(ctx, "", requests)
}

// ApplyIdempotent sends requests as one atomic batch under an idempotency key:
// the ledger replays the first outcome for the same key and content, and
// rejects the same key with a different content (AlreadyExists).
func (c *Client) ApplyIdempotent(ctx context.Context, key string, requests ...*servicepb.Request) (*servicepb.ApplyResponse, error) {
	return c.applyIdempotent(ctx, key, requests)
}

// applyIdempotent sends an atomic batch under an idempotency key. A repeated
// batch with the same key is deduplicated by the ledger (it returns the cached
// outcome instead of applying twice) — the at-least-once safety net for
// crash-replays. An empty key disables dedup.
// ApplyIdempotentReplay is ApplyIdempotent that also reports whether the
// ledger replayed the outcome of an earlier commit under the same key (its
// ledger-apply-replayed trailer) instead of applying the batch.
func (c *Client) ApplyIdempotentReplay(ctx context.Context, key string, requests ...*servicepb.Request) (*servicepb.ApplyResponse, bool, error) {
	var trailer metadata.MD
	resp, err := c.applyIdempotent(ctx, key, requests, grpc.Trailer(&trailer))
	replayed := false
	if v := trailer.Get(applyReplayedTrailer); len(v) > 0 {
		replayed = v[0] == "true"
	}
	return resp, replayed, err
}

// applyReplayedTrailer is the trailer the ledger sets on every successful
// Apply: "true" when it replayed an earlier outcome (ledger main 547874fe3,
// internal/adapter/grpc/server_bucket.go).
const applyReplayedTrailer = "ledger-apply-replayed"

func (c *Client) applyIdempotent(ctx context.Context, key string, requests []*servicepb.Request, opts ...grpc.CallOption) (*servicepb.ApplyResponse, error) {
	batch := &servicepb.ApplyBatch{Requests: requests, IdempotencyKey: key}

	// When a signing key is configured, commit as a SignedApplyBatch: serialize
	// the batch once, Ed25519-sign those exact bytes, and ship them as the opaque
	// signed payload. The ledger verifies the signature against the registered
	// public key, unmarshals the same bytes (it never re-serializes), and records
	// the signature on every log entry the batch produces — so a third party can
	// later verify the entry from the public key alone (EN-1930, Phase 1).
	if c.signer != nil && c.signer.CanSign() {
		payload, err := batch.MarshalVT()
		if err != nil {
			return nil, fmt.Errorf("marshal apply batch for signing: %w", err)
		}

		signature, err := c.signer.Sign(payload)
		if err != nil {
			return nil, fmt.Errorf("sign apply batch: %w", err)
		}

		return c.service.Apply(ctx, &servicepb.ApplyRequest{
			Variant: &servicepb.ApplyRequest_Signed{
				Signed: &signaturepb.SignedApplyBatch{
					KeyId:     c.signer.ID,
					Signature: signature,
					Payload:   payload,
				},
			},
		}, opts...)
	}

	return c.service.Apply(ctx, &servicepb.ApplyRequest{
		Variant: &servicepb.ApplyRequest_Unsigned{Unsigned: batch},
	}, opts...)
}

// RegisterSigningKey registers the public half of an Ed25519 key with the ledger
// so it will accept — and store — batches signed by the matching private key.
//
// Sent UNSIGNED by construction, bypassing c.signer: the key being registered is
// not yet known to the ledger, so it cannot sign its own registration. Idempotent
// — a key already registered is swallowed as AlreadyExists, so re-registering the
// same key on every boot is a no-op.
func (c *Client) RegisterSigningKey(ctx context.Context, key *SigningKey) error {
	_, err := c.service.Apply(ctx, &servicepb.ApplyRequest{
		Variant: &servicepb.ApplyRequest_Unsigned{
			Unsigned: &servicepb.ApplyBatch{
				Requests: []*servicepb.Request{{
					Type: &servicepb.Request_RegisterSigningKey{
						RegisterSigningKey: &servicepb.RegisterSigningKeyRequest{
							KeyId:     key.ID,
							PublicKey: key.Public,
						},
					},
				}},
			},
		},
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}

	return err
}

// RegisterConfiguredSigningKey registers this client's own signing key (the one
// set via UseSigningKey) with the ledger, if one is configured. Call it once at
// startup, before the first signed write; a no-op when the client is unsigned.
//
// Idempotent across restarts, and it has to be by checking first: the ledger
// accepts an UNSIGNED RegisterSigningKey only while its keystore is still empty
// (the bootstrap window). Once our key is known, blindly re-registering it
// unsigned would be rejected as a missing signature — not swallowed as
// AlreadyExists — so we register only when the key is genuinely absent.
func (c *Client) RegisterConfiguredSigningKey(ctx context.Context) error {
	if c.signer == nil {
		return nil
	}

	registered, err := c.signingKeyRegistered(ctx, c.signer.ID)
	if err != nil {
		return err
	}
	if registered {
		return nil
	}

	return c.RegisterSigningKey(ctx, c.signer)
}

// SigningKeyInfo is a registered signing key as served to callers: the key id,
// the raw Ed25519 public key, and the parent key id (set on a rotated key that
// descends from an earlier one). The public key is what an external auditor uses
// to verify a `_recon` entry.
type SigningKeyInfo struct {
	KeyID       string
	PublicKey   []byte
	ParentKeyID string
}

// ListSigningKeys returns every signing key the ledger has registered. Few in
// practice (one, plus any rotation ancestors), but paginated for correctness.
func (c *Client) ListSigningKeys(ctx context.Context) ([]SigningKeyInfo, error) {
	var (
		keys   []SigningKeyInfo
		cursor string
	)

	for {
		stream, err := c.service.ListSigningKeys(ctx, &servicepb.ListSigningKeysRequest{
			Options: &commonpb.ListOptions{PageSize: queryPageSize, Cursor: cursor},
		})
		if err != nil {
			return nil, fmt.Errorf("list signing keys: %w", err)
		}

		for {
			key, rerr := stream.Recv()
			if errors.Is(rerr, io.EOF) {
				break
			}

			if rerr != nil {
				return nil, fmt.Errorf("recv signing key: %w", rerr)
			}

			keys = append(keys, SigningKeyInfo{
				KeyID:       key.GetKeyId(),
				PublicKey:   key.GetPublicKey(),
				ParentKeyID: key.GetParentKeyId(),
			})
		}

		cursor = nextCursorFromTrailer(stream.Trailer())
		if cursor == "" {
			return keys, nil
		}
	}
}

// AuditEntryInfo is one entry of the ledger's native audit trail, as served to
// an external auditor: the externally-verifiable {Payload, Signature} — over
// which ed25519.Verify(publicKey, Payload, Signature) is the whole check — plus
// the dense Sequence and the outcome. Payload is the exact serialized ApplyBatch
// the signature commits to. All of this is the ledger's own AuditEntry, read
// back verbatim; reconciliation stores no parallel audit log of its own.
type AuditEntryInfo struct {
	Sequence   uint64
	Timestamp  time.Time
	KeyID      string
	Signature  []byte
	Payload    []byte
	Signed     bool
	Outcome    string
	OrderCount uint32
	Ledgers    []string
	// IdempotencyKey is the batch's idempotency key, bound into the ledger's
	// audit hash chain (and, for a signed batch, inside the signed payload).
	// Empty for an unkeyed batch.
	IdempotencyKey string
	// Failure detail (outcome == "failure"): the ledger's own reason enum name
	// and human message — e.g. why a guarded write was rejected.
	FailureReason  string
	FailureMessage string
	// Actions is the decoded per-order business intent of the proposal: read from
	// the signed payload on both reads, or for an unsigned entry from its items,
	// which only the single-entry read (GetAuditEntry) carries.
	Actions []AuditAction
	// Activity is the reconciliation action the write records, read from the
	// signed payload. Nil for a provisioning write or an unsigned entry.
	Activity *AuditActivity
}

// AuditActivity is the reconciliation action a control-ledger write records,
// as signed: the record it carries (a capture or an activity).
type AuditActivity struct {
	// Kind is the activity kind, e.g. "rule.created" or "alert.acknowledged".
	Kind            string
	RuleID          string
	ContractVersion int
	OccurredAt      time.Time
	CorrelationID   string
	// Payload is the kind-specific JSON detail (an alert transition's envelope,
	// a rule snapshot, an evaluation's verdict).
	Payload json.RawMessage
}

// AuditAction is the human-readable intent of one order in an audit proposal,
// decoded from its business-intent bytes. Deliberately shallow: it names the
// kind of write (Apply batch, register numscript, register signing key, …) and,
// where the order carries them cheaply, a couple of identifying fields — it does
// not crack open an Apply batch's numscript/postings.
type AuditAction struct {
	// Kind is a short human label, e.g. "Apply batch" or "Register numscript".
	Kind string
	// Ledger is the target ledger for a ledger-scoped order; empty for
	// system-scoped orders (signing keys, sinks, cluster policy, …).
	Ledger string
	// Detail is an optional identifier the order carries cheaply, e.g. a
	// numscript "name v2.0.0" or a prepared-query name. Empty when there is none.
	Detail string
}

// AuditScope selects which of a control ledger's audit entries to list.
type AuditScope string

const (
	// AuditScopeActions lists the reconciliation actions: the ledger's
	// transactions, i.e. rule changes, evaluations and alert transitions.
	AuditScopeActions AuditScope = "actions"
	// AuditScopeSystem lists the provisioning writes: the ledger itself, its
	// chart of accounts, metadata schema, indexes and numscripts.
	AuditScopeSystem AuditScope = "system"
	// AuditScopeAll lists every entry that names the ledger.
	AuditScopeAll AuditScope = "all"
)

// ParseAuditScope reads a scope from untrusted input, such as a query parameter.
func ParseAuditScope(s string) (AuditScope, error) {
	switch scope := AuditScope(s); scope {
	case AuditScopeActions, AuditScopeSystem, AuditScopeAll:
		return scope, nil
	default:
		return "", fmt.Errorf("invalid scope %q: want actions, system or all", s)
	}
}

// ListAuditEntries returns the ledger's audit entries for one ledger (recon's
// control ledger) in the given scope, newest first, up to limit. Each entry carries the batch
// Ed25519 signature the ledger stored, so a third party can verify it from the
// public key with no ledger access. The audit sequence is bucket-wide, so a
// filtered subset is authentic per-entry but not necessarily gapless — see the
// P1.3 completeness note.
func (c *Client) ListAuditEntries(ctx context.Context, ledgerName string, scope AuditScope, limit int) ([]AuditEntryInfo, error) {
	if limit <= 0 {
		limit = 50
	}

	filter, err := auditScopeFilter(ledgerName, scope)
	if err != nil {
		return nil, err
	}

	var (
		entries []AuditEntryInfo
		cursor  string
	)

	for len(entries) < limit {
		pageSize := limit - len(entries)
		if pageSize > queryPageSize {
			pageSize = queryPageSize
		}

		stream, err := c.service.ListAuditEntries(ctx, &servicepb.ListAuditEntriesRequest{
			Options: &commonpb.ListOptions{
				PageSize: uint32(pageSize),
				Cursor:   cursor,
				Reverse:  true, // newest first
				Filter:   filter,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("list audit entries: %w", err)
		}

		for len(entries) < limit {
			entry, rerr := stream.Recv()
			if errors.Is(rerr, io.EOF) {
				break
			}

			if rerr != nil {
				return nil, fmt.Errorf("recv audit entry: %w", rerr)
			}

			entries = append(entries, auditEntryInfoFrom(entry))
		}

		cursor = nextCursorFromTrailer(stream.Trailer())
		if cursor == "" {
			break
		}
	}

	return entries, nil
}

// GetAuditEntry returns one audit entry by sequence, with the detail the stream
// omits — notably the failure reason and message on a rejected write (the ledger
// populates those, like the per-order items, only on the single-entry read).
func (c *Client) GetAuditEntry(ctx context.Context, sequence uint64) (AuditEntryInfo, error) {
	entry, err := c.service.GetAuditEntry(ctx, &servicepb.GetAuditEntryRequest{Sequence: sequence})
	if err != nil {
		return AuditEntryInfo{}, fmt.Errorf("get audit entry %d: %w", sequence, err)
	}

	return auditEntryInfoFrom(entry), nil
}

// ErrAuditEntryMismatch reports a resolved audit entry whose signed payload does
// not carry the transaction it was resolved for. Serving it would prove a
// different write, so the resolver refuses it.
var ErrAuditEntryMismatch = errors.New("audit entry: signed payload does not carry the transaction")

// ResolveAuditEntryByTransaction finds the signed audit entry for a control-ledger
// write, given the transaction id an alert event carries. It bridges an event to
// its entry in the signed audit chain — whose own `sequence` is a different,
// bucket-wide number. Returns ok=false when nothing matches.
func (c *Client) ResolveAuditEntryByTransaction(ctx context.Context, ledgerName string, transactionID uint64) (AuditEntryInfo, bool, error) {
	// A transaction id is not a log id: the ledger keeps separate counters, and
	// every ledger-scoped write (account types, metadata types, indexes,
	// metadata) takes a log id but no transaction id. No log filter maps a
	// transaction to its log, so this resolves through time instead. A
	// proposal's effective date is the transaction's inserted_at, the date of
	// every log it writes and its audit entry's timestamp, and the ledger's HLC
	// gives each proposal its own instant. So:
	//   1. GetTransaction → inserted_at;
	//   2. the audit entries at exactly that timestamp (the index is bucket-wide,
	//      so an entry is kept only when it names this ledger);
	//   3. GetLog on each item's bucket-wide log sequence, to confirm the log
	//      created this transaction on this ledger. The answer never rests on the
	//      timestamp alone.
	// A signed entry must then carry the transaction in the bytes recon signed,
	// or the in-browser signature check would vouch for a different write.
	resp, err := c.service.GetTransaction(ctx, &servicepb.GetTransactionRequest{Ledger: ledgerName, TransactionId: transactionID})
	if status.Code(err) == codes.NotFound {
		return AuditEntryInfo{}, false, nil
	}
	if err != nil {
		return AuditEntryInfo{}, false, fmt.Errorf("get transaction %d: %w", transactionID, err)
	}
	at := resp.GetTransaction().GetInsertedAt().GetData()

	stream, err := c.service.ListAuditEntries(ctx, &servicepb.ListAuditEntriesRequest{
		Options: &commonpb.ListOptions{PageSize: 10, Filter: &commonpb.QueryFilter{
			Filter: &commonpb.QueryFilter_Audit{Audit: &commonpb.AuditCondition{
				Field:     commonpb.AuditField_AUDIT_FIELD_TIMESTAMP,
				Condition: &commonpb.AuditCondition_UintCond{UintCond: &commonpb.UintCondition{Min: &at, Max: &at}},
			}},
		}},
	})
	if err != nil {
		return AuditEntryInfo{}, false, fmt.Errorf("list audit entries at %d: %w", at, err)
	}

	var candidates []uint64
	for {
		entry, rerr := stream.Recv()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return AuditEntryInfo{}, false, fmt.Errorf("recv audit entry at %d: %w", at, rerr)
		}
		if entry.GetFailure() == nil && slices.Contains(entry.GetLedgers(), ledgerName) {
			candidates = append(candidates, entry.GetSequence())
		}
	}

	for _, sequence := range candidates {
		// The filtered stream omits per-order items; the single read carries them.
		entry, err := c.service.GetAuditEntry(ctx, &servicepb.GetAuditEntryRequest{Sequence: sequence})
		if err != nil {
			return AuditEntryInfo{}, false, fmt.Errorf("get audit entry %d: %w", sequence, err)
		}

		for _, item := range entry.GetItems() {
			created, err := c.logCreatesTransaction(ctx, item.GetLogSequence(), ledgerName, transactionID)
			if err != nil {
				return AuditEntryInfo{}, false, err
			}
			if !created {
				continue
			}

			if payload := entry.GetSignature().GetPayload(); len(payload) > 0 && !batchCreatesTransaction(payload, ledgerName, resp.GetTransaction()) {
				return AuditEntryInfo{}, false, fmt.Errorf("%w: entry %d, transaction %d", ErrAuditEntryMismatch, sequence, transactionID)
			}

			return auditEntryInfoFrom(entry), true, nil
		}
	}

	return AuditEntryInfo{}, false, nil
}

// logCreatesTransaction reports whether the bucket-wide log at sequence created
// transaction transactionID on ledgerName. A sequence with no log (NotFound) is
// not a match.
func (c *Client) logCreatesTransaction(ctx context.Context, sequence uint64, ledgerName string, transactionID uint64) (bool, error) {
	logEntry, err := c.service.GetLog(ctx, &servicepb.GetLogRequest{Sequence: sequence})
	if status.Code(err) == codes.NotFound {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get log %d: %w", sequence, err)
	}

	apply := logEntry.GetPayload().GetApply()
	if apply.GetLedgerName() != ledgerName {
		return false, nil
	}

	created := apply.GetLog().GetData().GetCreatedTransaction()

	return created != nil && created.GetTransaction().GetId() == transactionID, nil
}

// batchCreatesTransaction reports whether a signed payload (the exact ApplyBatch
// bytes recon signed) creates tx on ledgerName: it holds a CreateTransaction
// whose metadata is non-empty and stored on tx value for value. Recon's control
// writes all carry an activity envelope, so empty metadata binds nothing.
func batchCreatesTransaction(payload []byte, ledgerName string, tx *commonpb.Transaction) bool {
	batch := &servicepb.ApplyBatch{}
	if err := batch.UnmarshalVT(payload); err != nil {
		return false
	}

	for _, req := range batch.GetRequests() {
		if req.GetApply().GetLedger() != ledgerName {
			continue
		}

		signed := req.GetApply().GetAction().GetCreateTransaction().GetMetadata()
		if len(signed) > 0 && metadataStored(signed, tx.GetMetadata()) {
			return true
		}
	}

	return false
}

// metadataStored reports whether every signed key is stored with the same value.
func metadataStored(signed, stored map[string]*commonpb.MetadataValue) bool {
	for k, v := range signed {
		if !v.EqualVT(stored[k]) {
			return false
		}
	}

	return true
}

// actionOrderType and systemOrderTypes are the ledger's audit order-type tokens
// (ledger internal/domain/audit_order_type.go, extended additively, never
// renamed) for recon's two kinds of control-ledger writes: every action is a
// transaction, and provisioning writes the ledger, its chart, indexes and
// numscripts.
const actionOrderType = "create_transaction"

var systemOrderTypes = []string{"create_ledger", "add_account_type", "set_metadata_field_type", "create_index", "save_numscript"}

// auditScopeFilter is the QueryFilter selecting one ledger's audit entries in a
// scope. The ledger matches an order type against any order of a proposal, so a
// rejected write counts in its scope too.
func auditScopeFilter(ledgerName string, scope AuditScope) (*commonpb.QueryFilter, error) {
	onLedger := auditStringFilter(commonpb.AuditField_AUDIT_FIELD_LEDGER, ledgerName)

	switch scope {
	case AuditScopeAll:
		return onLedger, nil
	case AuditScopeActions:
		return auditAnd(onLedger, auditStringFilter(commonpb.AuditField_AUDIT_FIELD_ORDER_TYPE, actionOrderType)), nil
	case AuditScopeSystem:
		anyOf := make([]*commonpb.QueryFilter, 0, len(systemOrderTypes))
		for _, orderType := range systemOrderTypes {
			anyOf = append(anyOf, auditStringFilter(commonpb.AuditField_AUDIT_FIELD_ORDER_TYPE, orderType))
		}

		return auditAnd(onLedger, &commonpb.QueryFilter{Filter: &commonpb.QueryFilter_Or{Or: &commonpb.OrFilter{Filters: anyOf}}}), nil
	default:
		// Unreachable for a scope from ParseAuditScope.
		return nil, fmt.Errorf("unknown audit scope %q", scope)
	}
}

func auditStringFilter(field commonpb.AuditField, value string) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{Filter: &commonpb.QueryFilter_Audit{Audit: &commonpb.AuditCondition{
		Field: field,
		Condition: &commonpb.AuditCondition_StringCond{StringCond: &commonpb.StringCondition{
			Value: &commonpb.StringCondition_Hardcoded{Hardcoded: value},
		}},
	}}}
}

func auditAnd(filters ...*commonpb.QueryFilter) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{Filter: &commonpb.QueryFilter_And{And: &commonpb.AndFilter{Filters: filters}}}
}

// auditEntryInfoFrom maps a ledger AuditEntry to the caller-facing shape. Shared
// by the stream (ListAuditEntries) and the single-entry read (GetAuditEntry);
// the failure reason/message are empty on the streamed form and populated on the
// single read.
func auditEntryInfoFrom(entry *auditpb.AuditEntry) AuditEntryInfo {
	info := AuditEntryInfo{
		Sequence:       entry.GetSequence(),
		OrderCount:     entry.GetOrderCount(),
		Ledgers:        entry.GetLedgers(),
		IdempotencyKey: entry.GetIdempotency().GetKey(),
		Outcome:        "success",
	}
	if failure := entry.GetFailure(); failure != nil {
		info.Outcome = "failure"
		info.FailureReason = strings.TrimPrefix(fmt.Sprintf("%T", failure.GetDetails().GetKind()), "*commonpb.FailureDetails_")
		info.FailureMessage = failure.GetDetails().String()
	}
	if ts := entry.GetTimestamp(); ts != nil {
		info.Timestamp = time.UnixMicro(int64(ts.GetData())).UTC()
	}
	if sig := entry.GetSignature(); sig != nil {
		info.KeyID = sig.GetKeyId()
		info.Signature = sig.GetSignature()
		info.Payload = sig.GetPayload()
		info.Signed = len(sig.GetSignature()) > 0
	}
	// A signed entry carries the batch recon signed, on the list as well: read
	// what it requested from there.
	if len(info.Payload) > 0 {
		if actions, activity, ok := decodeSignedBatch(info.Payload); ok {
			info.Actions, info.Activity = actions, activity
			return info
		}
	}
	// Items are populated only on the single-entry read; decode each order's
	// business intent for the audit-tab detail. Best-effort — an order we can't
	// decode is skipped rather than failing the whole entry.
	for _, item := range entry.GetItems() {
		if action, ok := decodeAuditAction(item.GetSerializedOrder()); ok {
			info.Actions = append(info.Actions, action)
		}
	}

	return info
}

// decodeSignedBatch reads a signed payload (the exact ApplyBatch recon signed)
// into the actions it requested and, for a control transaction, the activity
// it records. ok=false when the bytes do not decode.
func decodeSignedBatch(payload []byte) ([]AuditAction, *AuditActivity, bool) {
	batch := &servicepb.ApplyBatch{}
	if err := batch.UnmarshalVT(payload); err != nil {
		return nil, nil, false
	}

	var (
		actions  []AuditAction
		activity *AuditActivity
	)
	for _, req := range batch.GetRequests() {
		actions = append(actions, requestAction(req))
		// A unit of work is labelled by its capture when it has one: an
		// evaluation, whatever the transitions it also writes. Otherwise by
		// its first record.
		md := req.GetApply().GetAction().GetCreateTransaction().GetMetadata()
		if rec := recordActivity(md); rec != nil && (activity == nil || rec.Kind == captureActivityKind && activity.Kind != captureActivityKind) {
			activity = rec
		}
		if activity == nil && md[recordMetaSubject].GetStringValue() == relaySubject {
			activity = &AuditActivity{Kind: relayActivityKind}
		}
	}

	return actions, activity, true
}

// requestAction names one request of a signed batch, with the identifier it
// carries when there is one (a numscript, an index, a metadata key).
func requestAction(req *servicepb.Request) AuditAction {
	switch t := req.GetType().(type) {
	case *servicepb.Request_Apply:
		action := AuditAction{Kind: "Ledger write", Ledger: t.Apply.GetLedger()}
		switch data := t.Apply.GetAction().GetData().(type) {
		case *servicepb.LedgerAction_CreateTransaction:
			action.Kind = "Create transaction"
			if ref := data.CreateTransaction.GetScriptReference(); ref.GetName() != "" {
				action.Detail = nameVersion(ref.GetName(), ref.GetVersion())
			}
		case *servicepb.LedgerAction_AddMetadata:
			action.Kind = "Save metadata"
		case *servicepb.LedgerAction_DeleteMetadata:
			action.Kind = "Delete metadata"
		}

		return action
	case *servicepb.Request_CreateLedger:
		return AuditAction{Kind: "Create ledger", Ledger: t.CreateLedger.GetName()}
	case *servicepb.Request_AddAccountType:
		return AuditAction{Kind: "Add account type", Ledger: t.AddAccountType.GetLedger(), Detail: t.AddAccountType.GetAccountType().GetName()}
	case *servicepb.Request_SetMetadataFieldType:
		return AuditAction{Kind: "Declare metadata field", Ledger: t.SetMetadataFieldType.GetLedger(), Detail: t.SetMetadataFieldType.GetKey()}
	case *servicepb.Request_CreateIndex:
		return AuditAction{Kind: "Create index", Ledger: t.CreateIndex.GetLedger(), Detail: indexLabel(t.CreateIndex.GetId())}
	case *servicepb.Request_SaveNumscript:
		return AuditAction{Kind: "Register numscript", Ledger: t.SaveNumscript.GetLedger(), Detail: nameVersion(t.SaveNumscript.GetName(), t.SaveNumscript.GetVersion())}
	case *servicepb.Request_RegisterSigningKey:
		return AuditAction{Kind: "Register signing key", Detail: t.RegisterSigningKey.GetKeyId()}
	default:
		return AuditAction{Kind: "Ledger request"}
	}
}

// captureActivityKind labels a capture, as the rule timeline does.
const captureActivityKind = "evaluation.completed"

// The event relay's cursor carries no record: its move is labelled as the
// publication of the alert events before it.
const (
	recordMetaSubject = "cs_subject"
	relaySubject      = "relay/events"
	relayActivityKind = "events.published"
)

// recordActivity reads the record a control-ledger-layout transaction carries
// (RFC 0022): a capture labels as evaluation.completed, an activity by its
// action. Its fields are the payload. Nil when the transaction carries none.
func recordActivity(md map[string]*commonpb.MetadataValue) *AuditActivity {
	kind := md[schema.RecordMetaKind].GetStringValue()
	if kind == "" {
		return nil
	}
	raw := md[schema.RecordMetaFields].GetStringValue()
	fields := map[string]string{}
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return nil
	}

	activity := &AuditActivity{
		Kind:            fields["action"],
		RuleID:          md[schema.RecordMetaRule].GetStringValue(),
		ContractVersion: 2,
		CorrelationID:   fields["evaluation"],
		Payload:         json.RawMessage(raw),
	}
	if kind == "capture" {
		activity.Kind = captureActivityKind
	}
	if activity.Kind == "" {
		activity.Kind = kind
	}
	if v, err := strconv.Atoi(fields["contractVersion"]); err == nil && v > 0 {
		activity.ContractVersion = v
	}
	if at, err := time.Parse(time.RFC3339Nano, fields["at"]); err == nil {
		activity.OccurredAt = at.UTC()
	}

	return activity
}

// indexLabel names an index by what it indexes, e.g. "transaction address" or
// "account metadata status".
func indexLabel(id *commonpb.IndexID) string {
	words := func(name, prefix string) string {
		return strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(name, prefix), "_", " "))
	}

	switch kind := id.GetKind().(type) {
	case *commonpb.IndexID_TxBuiltin:
		return "transaction " + words(kind.TxBuiltin.String(), "TX_BUILTIN_INDEX_")
	case *commonpb.IndexID_AccountBuiltin:
		return "account " + words(kind.AccountBuiltin.String(), "ACCT_BUILTIN_INDEX_")
	case *commonpb.IndexID_LogBuiltin:
		return "log " + words(kind.LogBuiltin.String(), "LOG_BUILTIN_INDEX_")
	case *commonpb.IndexID_Metadata:
		return words(kind.Metadata.GetTarget().String(), "TARGET_TYPE_") + " metadata " + kind.Metadata.GetKey()
	default:
		return ""
	}
}

// nameVersion renders a numscript reference as "name vVersion", or the name
// alone when it has no version.
func nameVersion(name, version string) string {
	if version == "" {
		return name
	}

	return name + " v" + version
}

// decodeAuditAction turns one order's business-intent bytes into a shallow,
// human-readable AuditAction. It names the kind of write (and, where cheap, an
// identifier) but deliberately does NOT decode an Apply batch's numscript or
// postings — that intent lives in the batch and cracking it open would couple the
// audit view to the transaction model. Returns ok=false when the bytes don't
// decode, so the caller skips the order rather than surfacing a bogus label.
func decodeAuditAction(serialized []byte) (AuditAction, bool) {
	if len(serialized) == 0 {
		return AuditAction{}, false
	}
	order := &raftcmdpb.Order{}
	if err := order.UnmarshalVT(serialized); err != nil {
		return AuditAction{}, false
	}

	switch scoped := order.GetType().(type) {
	case *raftcmdpb.Order_LedgerScoped:
		ls := scoped.LedgerScoped
		action := AuditAction{Ledger: ls.GetLedger()}
		switch payload := ls.GetPayload().(type) {
		case *raftcmdpb.LedgerScopedOrder_Apply:
			action.Kind = "Apply batch"
		case *raftcmdpb.LedgerScopedOrder_SaveNumscript:
			action.Kind = "Register numscript"
			if n := payload.SaveNumscript.GetName(); n != "" {
				action.Detail = nameVersion(n, payload.SaveNumscript.GetVersion())
			}
		case *raftcmdpb.LedgerScopedOrder_CreatePreparedQuery:
			action.Kind = "Create prepared query"
		case *raftcmdpb.LedgerScopedOrder_UpdatePreparedQuery:
			action.Kind = "Update prepared query"
		default:
			action.Kind = "Ledger write"
		}
		return action, true
	case *raftcmdpb.Order_SystemScoped:
		switch scoped.SystemScoped.GetPayload().(type) {
		case *raftcmdpb.SystemScopedOrder_RegisterSigningKey:
			return AuditAction{Kind: "Register signing key"}, true
		default:
			return AuditAction{Kind: "System write"}, true
		}
	default:
		return AuditAction{}, false
	}
}

// signingKeyRegistered reports whether a key with the given id is already known
// to the ledger's keystore. See RegisterConfiguredSigningKey for why the check
// is load-bearing rather than a mere optimisation.
func (c *Client) signingKeyRegistered(ctx context.Context, keyID string) (bool, error) {
	keys, err := c.ListSigningKeys(ctx)
	if err != nil {
		return false, err
	}

	for _, k := range keys {
		if k.KeyID == keyID {
			return true, nil
		}
	}

	return false, nil
}

// CreateLedger creates a ledger with an initial metadata schema, account types,
// and default chart-enforcement mode. Ignores AlreadyExists so bootstrap is
// idempotent. Note: the zero value of ChartEnforcementMode is STRICT — pass
// AUDIT explicitly for a gradual rollout.
func (c *Client) CreateLedger(ctx context.Context, name string, schema []*commonpb.SetMetadataFieldTypeCommand, accountTypes map[string]*commonpb.AccountType, enforcement commonpb.ChartEnforcementMode) error {
	return c.CreateLedgerWithMetadata(ctx, name, schema, accountTypes, enforcement, nil)
}

// CreateLedgerWithMetadata is CreateLedger with ledger metadata written
// atomically with the creation. An existing ledger is left as it is: its
// metadata is not changed, so the caller reads it back to know who made it.
func (c *Client) CreateLedgerWithMetadata(ctx context.Context, name string, schema []*commonpb.SetMetadataFieldTypeCommand, accountTypes map[string]*commonpb.AccountType, enforcement commonpb.ChartEnforcementMode, metadata map[string]*commonpb.MetadataValue) error {
	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_CreateLedger{
			CreateLedger: &servicepb.CreateLedgerRequest{
				Name:                   name,
				InitialSchema:          schema,
				AccountTypes:           accountTypes,
				DefaultEnforcementMode: enforcement,
				Metadata:               metadata,
			},
		},
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}

	return err
}

// AddAccountType adds a single account type to an existing ledger's chart.
// Ignores AlreadyExists so a re-provision is idempotent — this is the reconcile
// path that brings a previously-created control ledger up to the current chart
// (F8), so an *additive* chart change (a new account type) no longer requires
// recreating the ledger. A conflicting redefinition (same name, different
// pattern/persistence — or a type that already holds accounts) still surfaces
// its error: changing an existing type is not an additive evolution.
func (c *Client) AddAccountType(ctx context.Context, ledger string, accountType *commonpb.AccountType) error {
	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_AddAccountType{
			AddAccountType: &servicepb.AddAccountTypeLedgerRequest{Ledger: ledger, AccountType: accountType},
		},
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}

	return err
}

// SetMetadataFieldType declares (or re-affirms) the type of a single metadata
// key on an existing ledger. Naturally idempotent: re-declaring the same type is
// a no-op, declaring a new key adds it, and a changed type updates the
// declaration (triggering a forward-index rewrite). The reconcile path for
// metadata-schema evolution (F8).
func (c *Client) SetMetadataFieldType(ctx context.Context, ledger string, cmd *commonpb.SetMetadataFieldTypeCommand) error {
	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_SetMetadataFieldType{
			SetMetadataFieldType: &servicepb.SetMetadataFieldTypeRequest{
				Ledger:     ledger,
				TargetType: cmd.GetTargetType(),
				Key:        cmd.GetKey(),
				Type:       cmd.GetType(),
			},
		},
	})

	return err
}

// GetLedgerInfo returns a ledger's current config (account types, typed metadata
// schema, ...), or (nil, nil) when it does not exist. Provision uses it to
// reconcile only the delta: a redundant SetMetadataFieldType on an indexed field
// re-triggers a forward-index rewrite (the FSM bumps forward_encoding_version
// unconditionally), so skipping already-correct fields keeps boot cheap.
func (c *Client) GetLedgerInfo(ctx context.Context, name string) (*commonpb.LedgerInfo, error) {
	info, err := c.service.GetLedger(ctx, &servicepb.GetLedgerRequest{Ledger: name})
	if status.Code(err) == codes.NotFound {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return info, nil
}

// ListLedgers streams every ledger in the cluster and collects the names of the
// live ones — soft-deleted ledgers (DeletedAt set) are skipped — paging
// internally via the stream's x-next-cursor trailer (ListLedgers is
// server-streaming, like ListAccounts). Backs the standalone UI's rule-builder
// ledger picker, sourced through this module's ledger gRPC connection (UI
// federation) rather than a browser→ledger connection.
func (c *Client) ListLedgers(ctx context.Context) ([]string, error) {
	var (
		names  []string
		cursor string
	)

	for {
		stream, err := c.service.ListLedgers(ctx, &servicepb.ListLedgersRequest{
			Options: &commonpb.ListOptions{
				PageSize: queryPageSize,
				Cursor:   cursor,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("list ledgers: %w", err)
		}

		for {
			info, rerr := stream.Recv()
			if errors.Is(rerr, io.EOF) {
				break
			}

			if rerr != nil {
				return nil, fmt.Errorf("recv ledger: %w", rerr)
			}

			// Soft-deleted ledgers keep their row (an unaudited ledger still
			// streams here) — skip them so the picker only offers live ledgers.
			if info.GetDeletedAt() != nil {
				continue
			}

			if name := info.GetName(); name != "" {
				names = append(names, name)
			}
		}

		cursor = nextCursorFromTrailer(stream.Trailer())
		if cursor == "" {
			return names, nil
		}
	}
}

// DeleteLedger removes a ledger. Ignores NotFound so cleanup is idempotent.
// Primarily a test-hygiene helper — the reconciliation control ledger is never
// deleted at runtime.
func (c *Client) DeleteLedger(ctx context.Context, name string) error {
	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_DeleteLedger{
			DeleteLedger: &servicepb.DeleteLedgerRequest{Name: name},
		},
	})
	if status.Code(err) == codes.NotFound {
		return nil
	}

	return err
}

// CreateIndex creates an index on a ledger. Ignores AlreadyExists.
func (c *Client) CreateIndex(ctx context.Context, ledger string, index *servicepb.CreateIndexRequest) error {
	index.Ledger = ledger

	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_CreateIndex{CreateIndex: index},
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}

	return err
}

// ListIndexIDs returns the ids of the indexes declared on a ledger.
func (c *Client) ListIndexIDs(ctx context.Context, ledger string) ([]*commonpb.IndexID, error) {
	stream, err := c.service.ListIndexes(ctx, &servicepb.ListIndexesRequest{
		Scope:  servicepb.ListIndexesRequest_SCOPE_LEDGER,
		Ledger: ledger,
	})
	if err != nil {
		return nil, fmt.Errorf("list indexes of %s: %w", ledger, err)
	}

	var ids []*commonpb.IndexID
	for {
		index, rerr := stream.Recv()
		if errors.Is(rerr, io.EOF) {
			return ids, nil
		}
		if rerr != nil {
			return nil, fmt.Errorf("recv index of %s: %w", ledger, rerr)
		}

		ids = append(ids, index.GetId())
	}
}

// SaveNumscript registers a numscript in the ledger's library so transactions
// can reference it by name+version instead of sending the source inline. Ignores
// AlreadyExists. The control ledger's programs are stored this way.
func (c *Client) SaveNumscript(ctx context.Context, ledger, name, content, version string) error {
	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_SaveNumscript{
			SaveNumscript: &servicepb.SaveNumscriptRequest{
				Ledger:  ledger,
				Name:    name,
				Content: content,
				Version: version,
			},
		},
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}

	return err
}

// CreateTransactionInput is the payload for CreateTransaction: a library
// Numscript transaction plus atomic account-metadata reconciliation (set some
// keys, delete others), all committed as one idempotent batch. Reconciliation
// uses it for the alert-lifecycle transitions, where a marker move (the guarded
// source-of-truth) and the descriptive/status metadata mirror must land
// together or not at all.
type CreateTransactionInput struct {
	Ledger string
	// The transaction runs a library numscript referenced by name+version (see
	// SaveNumscript). ScriptVersion "" resolves the latest pointer.
	ScriptName    string
	ScriptVersion string
	Vars          map[string]string // account addresses passed to the script
	// TxMetadata is transaction-level metadata (COMMITTED_TRANSACTION payload).
	TxMetadata map[string]*commonpb.MetadataValue
	// AccountMetadata sets typed metadata per account, atomically with the tx
	// (address → typed key/value map).
	AccountMetadata map[string]*commonpb.MetadataMap
	// DeleteMetadata removes metadata keys per account, atomically with the tx
	// (address → keys). The ledger rejects deleting an absent key, so callers
	// must only list keys they know are present.
	DeleteMetadata map[string][]string
	IdempotencyKey string
}

// CreateTransaction runs a library Numscript transaction, reconciling account
// metadata in the same atomic, idempotent batch. Balance guards in the script (a
// bare source that must hold the funds) act as compare-and-swap on the marker
// accounts: an illegal transition fails the whole batch.
func (c *Client) CreateTransaction(ctx context.Context, in CreateTransactionInput) error {
	reqs := make([]*servicepb.Request, 0, 1+len(in.DeleteMetadata))
	reqs = append(reqs, &servicepb.Request{
		Type: &servicepb.Request_Apply{
			Apply: &servicepb.LedgerApplyRequest{
				Ledger: in.Ledger,
				Action: &servicepb.LedgerAction{
					Data: &servicepb.LedgerAction_CreateTransaction{
						CreateTransaction: &servicepb.CreateTransactionPayload{
							ScriptReference: &servicepb.ScriptReference{
								Name:    in.ScriptName,
								Version: in.ScriptVersion,
								Vars:    in.Vars,
							},
							Metadata:        in.TxMetadata,
							AccountMetadata: in.AccountMetadata,
						},
					},
				},
			},
		},
	})

	// Sort addresses so the batch composition is deterministic (dedup keys off
	// the explicit idempotency key, but a stable batch keeps replays byte-equal).
	for _, addr := range slices.Sorted(maps.Keys(in.DeleteMetadata)) {
		for _, k := range in.DeleteMetadata[addr] {
			reqs = append(reqs, deleteMetadataRequest(in.Ledger, addr, k))
		}
	}

	_, err := c.applyIdempotent(ctx, in.IdempotencyKey, reqs)

	return err
}

// SaveAccountMetadataValues saves typed metadata on an account (no transaction).
// Setting metadata on a fresh address creates the account.
func (c *Client) SaveAccountMetadataValues(ctx context.Context, ledgerName, address string, metadata map[string]*commonpb.MetadataValue) error {
	_, err := c.Apply(ctx, addMetadataRequest(ledgerName, address, metadata))

	return err
}

// addMetadataRequest builds a single AddMetadata action for an account.
func addMetadataRequest(ledgerName, address string, metadata map[string]*commonpb.MetadataValue) *servicepb.Request {
	return &servicepb.Request{
		Type: &servicepb.Request_Apply{
			Apply: &servicepb.LedgerApplyRequest{
				Ledger: ledgerName,
				Action: &servicepb.LedgerAction{
					Data: &servicepb.LedgerAction_AddMetadata{
						AddMetadata: &commonpb.SaveMetadataCommand{
							Target: &commonpb.Target{
								Target: &commonpb.Target_Account{
									Account: &commonpb.TargetAccount{Addr: address},
								},
							},
							Metadata: metadata,
						},
					},
				},
			},
		},
	}
}

// deleteMetadataRequest builds a single DeleteMetadata action for one account
// key.
func deleteMetadataRequest(ledgerName, address, key string) *servicepb.Request {
	return &servicepb.Request{
		Type: &servicepb.Request_Apply{
			Apply: &servicepb.LedgerApplyRequest{
				Ledger: ledgerName,
				Action: &servicepb.LedgerAction{
					Data: &servicepb.LedgerAction_DeleteMetadata{
						DeleteMetadata: &commonpb.DeleteMetadataCommand{
							Target: &commonpb.Target{
								Target: &commonpb.Target_Account{
									Account: &commonpb.TargetAccount{Addr: address},
								},
							},
							Key: key,
						},
					},
				},
			},
		},
	}
}

// QueryAccountsFunc streams every account matching filter and invokes fn for
// each, following the ledger's x-next-cursor across pages (one ListAccounts call
// returns a single page). Reads live state.
// fn returning a non-nil error aborts the stream and surfaces that error verbatim
// — the seam a bounded reader uses to enforce an accounts budget without
// collecting the whole set into memory first. A metadata-filtered query returns
// codes.Unavailable while the field's index is still building; the client's
// retry policy absorbs only the first few seconds of that (GRPCRetryPolicy).
func (c *Client) QueryAccountsFunc(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter, fn func(*commonpb.Account) error) error {
	var cursor string

	for {
		stream, err := c.service.ListAccounts(ctx, &servicepb.ListAccountsRequest{
			Ledger: ledgerName,
			Options: &commonpb.ListOptions{
				Filter:   filter,
				PageSize: queryPageSize,
				Cursor:   cursor,
			},
		})
		if err != nil {
			return fmt.Errorf("list accounts on %s: %w", ledgerName, err)
		}

		for {
			acct, rerr := stream.Recv()
			if errors.Is(rerr, io.EOF) {
				break
			}

			if rerr != nil {
				return fmt.Errorf("recv account on %s: %w", ledgerName, rerr)
			}

			if ferr := fn(acct); ferr != nil {
				return ferr
			}
		}

		cursor = nextCursorFromTrailer(stream.Trailer())
		if cursor == "" {
			return nil
		}
	}
}

// ListTransactionsFunc streams every transaction matching filter (address order)
// and invokes fn for each, paging internally via the stream's next-cursor
// trailer — the transaction-side mirror of QueryAccountsFunc. Used to read a
// rule's capture history from the `_recon` control ledger: captures are
// first-class transactions, so they are queryable live (no event sink needed).
func (c *Client) ListTransactionsFunc(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter, fn func(*commonpb.Transaction) error) error {
	var cursor string

	for {
		stream, err := c.service.ListTransactions(ctx, &servicepb.ListTransactionsRequest{
			Ledger: ledgerName,
			Options: &commonpb.ListOptions{
				Filter:   filter,
				PageSize: queryPageSize,
				Cursor:   cursor,
			},
		})
		if err != nil {
			return fmt.Errorf("list transactions on %s: %w", ledgerName, err)
		}

		for {
			tx, rerr := stream.Recv()
			if errors.Is(rerr, io.EOF) {
				break
			}

			if rerr != nil {
				return fmt.Errorf("recv transaction on %s: %w", ledgerName, rerr)
			}

			if ferr := fn(tx); ferr != nil {
				return ferr
			}
		}

		cursor = nextCursorFromTrailer(stream.Trailer())
		if cursor == "" {
			return nil
		}
	}
}

// nextCursorFromTrailer reads the opaque next-page token from a streamed list's
// trailer (empty when the last page has been drained).
func nextCursorFromTrailer(trailer metadata.MD) string {
	if vals := trailer.Get(nextCursorTrailerKey); len(vals) > 0 {
		return vals[0]
	}

	return ""
}

// AggregateVolumes returns the per-asset aggregate balance (input − output) of
// the accounts matching filter, read from live state (the server computes it
// against one consistent Pebble snapshot, so a single call is internally
// consistent). Reconciliation reads its account universes live and records the
// observed state in an immutable _recon capture (ADR-003).
func (c *Client) AggregateVolumes(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter) (map[string]*big.Int, error) {
	resp, err := c.service.AggregateVolumes(ctx, &servicepb.AggregateVolumesRequest{
		Ledger:         ledgerName,
		Filter:         filter,
		CollapseColors: true,
	})
	if err != nil {
		return nil, fmt.Errorf("aggregate volumes on %s: %w", ledgerName, err)
	}

	out, err := aggregateBalances(resp)
	if err != nil {
		return nil, fmt.Errorf("aggregate volumes on %s: %w", ledgerName, err)
	}

	return out, nil
}

// ErrBatchAggregateUnsupported reports a ledger that does not serve
// BatchAggregateVolumes (a server older than EN-1480 answers Unimplemented).
// Callers fall back to one AggregateVolumes call per source.
var ErrBatchAggregateUnsupported = errors.New("ledger does not support BatchAggregateVolumes")

// AggregateItem is one aggregate of a batched read.
type AggregateItem struct {
	Ledger string
	Filter *commonpb.QueryFilter
}

// BatchAggregate is one batched read: the balances in item order and the cut
// they reflect.
type BatchAggregate struct {
	Balances      []map[string]*big.Int
	LogSequence   uint64
	AuditSequence uint64
	AuditHash     []byte
	// Attestation is the ledger's verified signature over the read (EN-1873),
	// or nil when the ledger has no response-signing key.
	Attestation *signaturepb.SignedReadAttestation
}

// BatchAggregateVolumes reads every item against one server-side snapshot
// (Ledger EN-1480): all balances reflect the same log sequence. When the
// ledger signs reads (EN-1873), the attestation is verified against the
// ledger's Discovery key and checked against this request and response before
// it is returned; a failed check is an error, never an unsigned result.
func (c *Client) BatchAggregateVolumes(ctx context.Context, items []AggregateItem) (BatchAggregate, error) {
	req := &servicepb.BatchAggregateVolumesRequest{Items: make([]*servicepb.AggregateVolumesItem, 0, len(items))}
	for _, item := range items {
		req.Items = append(req.Items, &servicepb.AggregateVolumesItem{
			Ledger:         item.Ledger,
			Filter:         item.Filter,
			CollapseColors: true,
		})
	}

	resp, err := c.service.BatchAggregateVolumes(ctx, req)
	if err != nil {
		if status.Code(err) == codes.Unimplemented {
			return BatchAggregate{}, ErrBatchAggregateUnsupported
		}

		return BatchAggregate{}, fmt.Errorf("batch aggregate volumes: %w", err)
	}
	if len(resp.GetResults()) != len(items) {
		return BatchAggregate{}, fmt.Errorf("batch aggregate volumes: %d results for %d items", len(resp.GetResults()), len(items))
	}
	if resp.GetAttestation() != nil {
		key, err := c.responseSigningKey(ctx, resp.GetAttestation().GetKeyId())
		if err != nil {
			return BatchAggregate{}, err
		}
		if err := verifyReadAttestation(key, req, resp); err != nil {
			return BatchAggregate{}, err
		}
	}

	out := BatchAggregate{
		Balances:      make([]map[string]*big.Int, len(items)),
		LogSequence:   resp.GetLogSequence(),
		AuditSequence: resp.GetAuditSequence(),
		AuditHash:     resp.GetAuditHash(),
		Attestation:   resp.GetAttestation(),
	}
	for i, result := range resp.GetResults() {
		balances, err := aggregateBalances(result)
		if err != nil {
			return BatchAggregate{}, fmt.Errorf("batch aggregate volumes: item %d on %s: %w", i, items[i].Ledger, err)
		}
		out.Balances[i] = balances
	}

	return out, nil
}

// readAttestationContext is the prefix Ledger signs a read attestation under
// (signing.ReadAttestationContext in Ledger, EN-1873). It keeps these
// signatures apart from the response-log signatures made with the same key.
const readAttestationContext = "formance.ledger.read-attestation.v1\x00"

// ErrReadAttestationInvalid reports a ledger read attestation that does not
// verify, or that does not describe the read it came with.
var ErrReadAttestationInvalid = errors.New("ledger read attestation is invalid")

// verifyReadAttestation checks the signature over readAttestationContext and
// the payload, then that the signed payload is this request and this
// response: same items, same results, same cut.
func verifyReadAttestation(key ed25519.PublicKey, req *servicepb.BatchAggregateVolumesRequest, resp *servicepb.BatchAggregateVolumesResponse) error {
	envelope := resp.GetAttestation()
	if len(envelope.GetSignature()) != ed25519.SignatureSize {
		return fmt.Errorf("%w: signature of %d bytes", ErrReadAttestationInvalid, len(envelope.GetSignature()))
	}
	signed := append([]byte(readAttestationContext), envelope.GetPayload()...)
	if !ed25519.Verify(key, signed, envelope.GetSignature()) {
		return fmt.Errorf("%w: signature does not verify with key %s", ErrReadAttestationInvalid, envelope.GetKeyId())
	}

	var attestation servicepb.ReadAttestation
	if err := attestation.UnmarshalVT(envelope.GetPayload()); err != nil {
		return fmt.Errorf("%w: decoding payload: %w", ErrReadAttestationInvalid, err)
	}
	if len(attestation.GetItems()) != len(req.GetItems()) || len(attestation.GetResults()) != len(resp.GetResults()) {
		return fmt.Errorf("%w: signs %d items and %d results, the read has %d and %d", ErrReadAttestationInvalid,
			len(attestation.GetItems()), len(attestation.GetResults()), len(req.GetItems()), len(resp.GetResults()))
	}
	for i, item := range req.GetItems() {
		if !attestation.GetItems()[i].EqualVT(item) {
			return fmt.Errorf("%w: item %d differs from the request", ErrReadAttestationInvalid, i)
		}
	}
	for i, result := range resp.GetResults() {
		if !attestation.GetResults()[i].EqualVT(result) {
			return fmt.Errorf("%w: result %d differs from the response", ErrReadAttestationInvalid, i)
		}
	}
	if attestation.GetCheckpointId() != req.GetCheckpointId() ||
		attestation.GetLogSequence() != resp.GetLogSequence() ||
		attestation.GetAuditSequence() != resp.GetAuditSequence() ||
		!bytes.Equal(attestation.GetAuditHash(), resp.GetAuditHash()) {
		return fmt.Errorf("%w: signed cut differs from the response", ErrReadAttestationInvalid)
	}

	return nil
}

// responseSigningKey returns the ledger's response-signing public key for
// keyID, from Discovery. Each ledger node may sign with its own key, so a key
// the cache does not hold triggers one Discovery call; a key Discovery does
// not report is an error, never a skipped check.
func (c *Client) responseSigningKey(ctx context.Context, keyID string) (ed25519.PublicKey, error) {
	c.signingKeysMu.Lock()
	defer c.signingKeysMu.Unlock()
	if key, ok := c.signingKeys[keyID]; ok {
		return key, nil
	}

	resp, err := c.service.Discovery(ctx, &servicepb.DiscoveryRequest{})
	if err != nil {
		return nil, fmt.Errorf("discovery for read attestation key %s: %w", keyID, err)
	}
	info := resp.GetResponseSigning()
	if info == nil {
		return nil, fmt.Errorf("%w: signed with key %s, but Discovery reports no response-signing key", ErrReadAttestationInvalid, keyID)
	}
	if info.GetKeyId() != keyID {
		return nil, fmt.Errorf("%w: signed with key %s, Discovery reports key %s", ErrReadAttestationInvalid, keyID, info.GetKeyId())
	}
	if len(info.GetPublicKey()) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("discovery: response-signing public key of %d bytes", len(info.GetPublicKey()))
	}
	if c.signingKeys == nil {
		c.signingKeys = make(map[string]ed25519.PublicKey)
	}
	key := ed25519.PublicKey(info.GetPublicKey())
	c.signingKeys[keyID] = key

	return key, nil
}

// aggregateBalances folds an aggregate result into per-asset balances
// (input − output).
func aggregateBalances(result *commonpb.AggregateResult) (map[string]*big.Int, error) {
	out := make(map[string]*big.Int, len(result.GetVolumes()))
	for _, v := range result.GetVolumes() {
		if v == nil {
			continue
		}

		balance, err := volumeBalance(v)
		if err != nil {
			return nil, err
		}
		if out[v.GetAsset()] == nil {
			out[v.GetAsset()] = new(big.Int)
		}
		out[v.GetAsset()].Add(out[v.GetAsset()], balance)
	}

	return out, nil
}

// GetAccount retrieves an account (volumes + metadata) by address, from live state.
func (c *Client) GetAccount(ctx context.Context, ledgerName, address string) (*commonpb.Account, error) {
	acct, err := c.service.GetAccount(ctx, &servicepb.GetAccountRequest{
		Ledger:         ledgerName,
		Address:        address,
		CollapseColors: true,
	})
	if err != nil {
		return nil, fmt.Errorf("get account %s@%s: %w", address, ledgerName, err)
	}

	return acct, nil
}

// volumeBalance is the exact balance (input − output) of one aggregated
// volume. An absent input or output is zero, as the Ledger encodes it. A
// malformed one, or a volume without an asset, is an error: read as zero, it
// would silently change a reconciliation verdict.
func volumeBalance(v *commonpb.AggregatedVolume) (*big.Int, error) {
	if v.GetAsset() == "" {
		return nil, errors.New("aggregated volume without an asset")
	}
	in, err := v.GetInput().ToBigInt()
	if err != nil {
		return nil, fmt.Errorf("input of %s: %w", v.GetAsset(), err)
	}
	out, err := v.GetOutput().ToBigInt()
	if err != nil {
		return nil, fmt.Errorf("output of %s: %w", v.GetAsset(), err)
	}
	return new(big.Int).Sub(in, out), nil
}
