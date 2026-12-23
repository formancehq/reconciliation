package ledger

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
)

// GenerateSigningKey creates a fresh key pair.
func GenerateSigningKey() (SigningKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	return SigningKey{ID: SigningKeyID(pub), Public: pub, Private: priv}, err
}

// SigningKeyFromPublic builds a verify-only key — what an auditor holds.
func SigningKeyFromPublic(pub ed25519.PublicKey) SigningKey {
	return SigningKey{ID: SigningKeyID(pub), Public: pub}
}

// Verify checks a signature over serialized ApplyBatch bytes. This is exactly
// the check an external auditor performs against the public key.
func (k SigningKey) Verify(payload, signature []byte) bool {
	if len(k.Public) != ed25519.PublicKeySize {
		return false
	}
	return ed25519.Verify(k.Public, payload, signature)
}

// SeedBase64 renders the private seed so a generated key can be exported once
// and thereafter supplied by configuration. Empty for a verify-only key.
func (k SigningKey) SeedBase64() string {
	if !k.CanSign() {
		return ""
	}
	return base64.StdEncoding.EncodeToString(k.Private.Seed())
}
