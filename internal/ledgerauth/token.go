// Package ledgerauth provides the secure gRPC transport for the ledger client:
// Ed25519 JWT request signing (PerRPCCredentials) and TLS credentials, plus the
// assembly that refuses an insecure transport unless explicitly opted in (F2).
//
// Adapted from ledger-connect's internal/auth (the reference implementation);
// named ledgerauth here to avoid colliding with go-libs/auth (the HTTP
// server-side authenticator).
package ledgerauth

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Ledger v3 granular scopes, as the ledger names them (ledger main e5484eac3,
// internal/adapter/auth/scopes.go). Each RPC, and each request inside an
// Apply, requires one (internal/adapter/auth/request_scope.go). Since
// cb000799a (#2680) index RPCs need the index scopes: WriteLedger no longer
// covers CreateIndex. A ledger older than that ignores the index scopes,
// which it does not know, so claiming them is safe on both.
const (
	ScopeReadLedger       = "ledger:ReadLedger"       // GetLedger, ListLedgers, ListLogs
	ScopeWriteLedger      = "ledger:WriteLedger"      // CreateLedger, SaveNumscript (and CreateIndex before cb000799a)
	ScopeReadTransaction  = "ledger:ReadTransaction"  // GetTransaction, ListTransactions
	ScopeWriteTransaction = "ledger:WriteTransaction" // create_transaction, with its account metadata
	ScopeReadAccount      = "ledger:ReadAccount"      // GetAccount, ListAccounts, AggregateVolumes
	ScopeWriteMetadata    = "ledger:WriteMetadata"    // SetMetadataFieldType, AddAccountType
	ScopeReadAudit        = "ledger:ReadAudit"        // ListAuditEntries, GetAuditEntry
	ScopeReadOps          = "ledger:ReadOps"          // GetLog, ListSigningKeys
	ScopeWriteOps         = "ledger:WriteOps"         // RegisterSigningKey
	ScopeReadIndexes      = "ledger:ReadIndexes"      // ListIndexes
	ScopeWriteIndexes     = "ledger:WriteIndexes"     // CreateIndex, DropIndex
)

// RuntimeScopes are what the service needs once provisioned: it writes the
// control ledger only through create_transaction and reads it and the
// monitored ledgers. It reads no audit entry: the audit API leaves v3.0.0 and
// comes back with signing (P1, P6), with ReadAudit.
var RuntimeScopes = []string{ScopeReadLedger, ScopeReadTransaction, ScopeWriteTransaction, ScopeReadAccount, ScopeReadOps}

// ProvisioningScopes are what startup adds: the control ledger, its chart,
// metadata schema and indexes, and the signing key.
var ProvisioningScopes = []string{ScopeWriteLedger, ScopeWriteMetadata, ScopeReadIndexes, ScopeWriteIndexes, ScopeWriteOps}

// DefaultScopes is the least privilege of a service that provisions itself.
var DefaultScopes = append(append([]string{}, RuntimeScopes...), ProvisioningScopes...)

// TokenProvider generates JWT bearer tokens signed with an Ed25519 private key.
// The tokens are passed via gRPC metadata to authenticate with the ledger.
//
// A token claims granular scopes (DefaultScopes unless WithScopes), which the
// ledger checks against what its key may claim. Superuser mode, which skips
// every check, is an explicit opt-in (WithSuperuser). The former god=true
// claim is gone: Ledger v3 ignores it, so a scope-checking ledger refused
// every call (PermissionDenied).
type TokenProvider struct {
	signer    jose.Signer
	subject   string
	ttl       time.Duration
	scopes    []string
	superuser bool
}

// TokenOption customises a TokenProvider.
type TokenOption func(*TokenProvider)

// WithScopes sets the scopes every token claims.
func WithScopes(scopes []string) TokenOption {
	return func(tp *TokenProvider) { tp.scopes = slices.Clone(scopes) }
}

// WithSuperuser makes every token claim superuser mode. The ledger accepts it
// only from a key declared superuser.
func WithSuperuser() TokenOption { return func(tp *TokenProvider) { tp.superuser = true } }

// NewTokenProvider creates a token provider from a key ID, Ed25519 private key, and subject.
func NewTokenProvider(keyID string, privateKey ed25519.PrivateKey, subject string, opts ...TokenOption) (*TokenProvider, error) {
	sig, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.EdDSA, Key: privateKey},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", keyID),
	)
	if err != nil {
		return nil, fmt.Errorf("create JWT signer: %w", err)
	}

	tp := &TokenProvider{
		signer:  sig,
		subject: subject,
		ttl:     5 * time.Minute,
		scopes:  slices.Clone(DefaultScopes),
	}
	for _, opt := range opts {
		opt(tp)
	}
	return tp, nil
}

// NewTokenProviderFromFile loads an Ed25519 private key from a seed file.
// Accepts either a raw 32-byte seed or a 64-character hex-encoded seed.
func NewTokenProviderFromFile(keyID, path, subject string, opts ...TokenOption) (*TokenProvider, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read key file: %w", err)
	}

	seed, err := parseSeed(data)
	if err != nil {
		return nil, err
	}

	return NewTokenProvider(keyID, ed25519.NewKeyFromSeed(seed), subject, opts...)
}

// scopeClaims are the ledger's claims: scope, space-separated (OAuth 2.0), and
// superuser when opted in.
type scopeClaims struct {
	Scope     string `json:"scope,omitempty"`
	Superuser bool   `json:"superuser,omitempty"`
}

// Token generates a fresh JWT signed with EdDSA (Ed25519), claiming the
// provider's scopes.
func (tp *TokenProvider) Token() (string, error) {
	now := time.Now()

	std := jwt.Claims{
		Subject:  tp.subject,
		IssuedAt: jwt.NewNumericDate(now),
		Expiry:   jwt.NewNumericDate(now.Add(tp.ttl)),
	}

	return jwt.Signed(tp.signer).Claims(std).Claims(scopeClaims{Scope: strings.Join(tp.scopes, " "), Superuser: tp.superuser}).Serialize()
}

// GetRequestMetadata implements grpc.PerRPCCredentials.
// It generates a fresh JWT for each RPC call.
func (tp *TokenProvider) GetRequestMetadata(_ context.Context, _ ...string) (map[string]string, error) {
	token, err := tp.Token()
	if err != nil {
		return nil, err
	}

	return map[string]string{
		"authorization": "Bearer " + token,
	}, nil
}

// RequireTransportSecurity implements grpc.PerRPCCredentials.
// Returns false to allow use with insecure connections (development).
func (tp *TokenProvider) RequireTransportSecurity() bool {
	return false
}

// parseSeed interprets file data as either raw 32-byte seed or hex-encoded seed.
func parseSeed(data []byte) ([]byte, error) {
	if len(data) == ed25519.SeedSize {
		return data, nil
	}

	// Try hex-encoded (64 hex chars, possibly with trailing newline).
	trimmed := strings.TrimSpace(string(data))
	if len(trimmed) == ed25519.SeedSize*2 {
		seed, err := hex.DecodeString(trimmed)
		if err == nil && len(seed) == ed25519.SeedSize {
			return seed, nil
		}
	}

	return nil, fmt.Errorf("key file must be %d raw bytes or %d hex characters, got %d bytes",
		ed25519.SeedSize, ed25519.SeedSize*2, len(data))
}
