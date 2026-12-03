package ledger

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"google.golang.org/grpc"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/signaturepb"
	"github.com/stretchr/testify/require"
)

// attestingLedger serves Discovery and a signed BatchAggregateVolumes the way
// a Ledger node with a response-signing key does (EN-1873).
type attestingLedger struct {
	servicepb.BucketServiceClient
	key            ed25519.PrivateKey
	keyID          string
	discoveryCalls int
	// tamper, when set, edits the response after it was signed.
	tamper func(*servicepb.BatchAggregateVolumesResponse)
}

func newAttestingLedger(t *testing.T) *attestingLedger {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sum := sha256.Sum256(key.Public().(ed25519.PublicKey))

	return &attestingLedger{key: key, keyID: hex.EncodeToString(sum[:8])}
}

func (l *attestingLedger) Discovery(context.Context, *servicepb.DiscoveryRequest, ...grpc.CallOption) (*servicepb.DiscoveryResponse, error) {
	l.discoveryCalls++

	return &servicepb.DiscoveryResponse{ResponseSigning: &servicepb.ResponseSigningInfo{
		PublicKey: l.key.Public().(ed25519.PublicKey),
		KeyId:     l.keyID,
	}}, nil
}

func (l *attestingLedger) BatchAggregateVolumes(_ context.Context, req *servicepb.BatchAggregateVolumesRequest, _ ...grpc.CallOption) (*servicepb.BatchAggregateVolumesResponse, error) {
	resp := &servicepb.BatchAggregateVolumesResponse{LogSequence: 42, AuditSequence: 7, AuditHash: []byte{0xab}}
	for range req.GetItems() {
		resp.Results = append(resp.Results, &commonpb.AggregateResult{})
	}
	payload, err := (&servicepb.ReadAttestation{
		ClusterId: "test", Items: req.GetItems(), Results: resp.GetResults(),
		LogSequence: resp.GetLogSequence(), AuditSequence: resp.GetAuditSequence(), AuditHash: resp.GetAuditHash(),
	}).MarshalVT()
	if err != nil {
		return nil, err
	}
	resp.Attestation = &signaturepb.SignedReadAttestation{
		KeyId:     l.keyID,
		Signature: ed25519.Sign(l.key, append([]byte(readAttestationContext), payload...)),
		Payload:   payload,
	}
	if l.tamper != nil {
		l.tamper(resp)
	}

	return resp, nil
}

var twoItems = []AggregateItem{
	{Ledger: "psp", Filter: &commonpb.QueryFilter{}},
	{Ledger: "product", Filter: &commonpb.QueryFilter{}},
}

func TestBatchAggregateVolumes_VerifiesAndReturnsTheAttestation(t *testing.T) {
	t.Parallel()
	ledger := newAttestingLedger(t)
	client := &Client{service: ledger}

	for range 2 {
		batch, err := client.BatchAggregateVolumes(context.Background(), twoItems)
		require.NoError(t, err)
		require.NotNil(t, batch.Attestation)
		require.Equal(t, ledger.keyID, batch.Attestation.GetKeyId())
		require.Equal(t, uint64(42), batch.LogSequence)
		require.Equal(t, uint64(7), batch.AuditSequence)
	}
	require.Equal(t, 1, ledger.discoveryCalls, "the Discovery key is cached by key ID")
}

func TestBatchAggregateVolumes_RejectsAnAttestationThatDoesNotMatchTheRead(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*servicepb.BatchAggregateVolumesResponse){
		"result changed after signing": func(r *servicepb.BatchAggregateVolumesResponse) {
			r.Results[1] = &commonpb.AggregateResult{Volumes: []*commonpb.AggregatedVolume{{Asset: "USD/2"}}}
		},
		"log sequence changed after signing": func(r *servicepb.BatchAggregateVolumesResponse) { r.LogSequence++ },
		"payload altered":                    func(r *servicepb.BatchAggregateVolumesResponse) { r.Attestation.Payload[0] ^= 0xff },
		"signature truncated": func(r *servicepb.BatchAggregateVolumesResponse) {
			r.Attestation.Signature = r.Attestation.Signature[:10]
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ledger := newAttestingLedger(t)
			ledger.tamper = tamper

			_, err := (&Client{service: ledger}).BatchAggregateVolumes(context.Background(), twoItems)
			require.ErrorIs(t, err, ErrReadAttestationInvalid)
		})
	}
}

// A signature over the bare payload, as a response Log is signed, must not
// pass for a read attestation.
func TestBatchAggregateVolumes_RejectsASignatureWithoutTheContextPrefix(t *testing.T) {
	t.Parallel()
	ledger := newAttestingLedger(t)
	ledger.tamper = func(r *servicepb.BatchAggregateVolumesResponse) {
		r.Attestation.Signature = ed25519.Sign(ledger.key, r.Attestation.GetPayload())
	}

	_, err := (&Client{service: ledger}).BatchAggregateVolumes(context.Background(), twoItems)
	require.ErrorIs(t, err, ErrReadAttestationInvalid)
}

func TestBatchAggregateVolumes_RejectsAKeyDiscoveryDoesNotReport(t *testing.T) {
	t.Parallel()
	ledger := newAttestingLedger(t)
	signer := newAttestingLedger(t) // another node's key
	ledger.tamper = func(r *servicepb.BatchAggregateVolumesResponse) {
		r.Attestation.KeyId = signer.keyID
		r.Attestation.Signature = ed25519.Sign(signer.key, append([]byte(readAttestationContext), r.Attestation.GetPayload()...))
	}

	_, err := (&Client{service: ledger}).BatchAggregateVolumes(context.Background(), twoItems)
	require.True(t, errors.Is(err, ErrReadAttestationInvalid), "got %v", err)
	require.ErrorContains(t, err, "Discovery reports key")
}
