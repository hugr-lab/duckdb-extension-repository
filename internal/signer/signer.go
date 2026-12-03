// Package signer signs SHA-256 digests with RSA keys: DuckDB extension body hashes, a statement's
// digest (spec 0011), and the digest of a client assertion's signing input (spec 0049).
//
// A Signer takes an extfile.BodyHash, a 32-byte digest, and signs it as it is. The argument's type
// does not keep a key to one use: keys are kept apart by the purpose they are opened for and by the
// fingerprint registry, which never lets one key be a channel key, an attestation key and a client
// key at once. Every implementation checks each signature it produces against its own public key
// before returning it.
package signer

import (
	"context"
	"crypto"
	"crypto/rsa"
	"fmt"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
)

// Signer signs a digest: RSA-2048, PKCS#1 v1.5, SHA-256 DigestInfo, with the given hash as the
// precomputed digest (never hashed again). Over the digest of a JWT's signing input that is RS256.
type Signer interface {
	Sign(ctx context.Context, h extfile.BodyHash) ([]byte, error)
	Public() *rsa.PublicKey
	// ID is a stable reference for config and audit, never key material.
	ID() string
}

// checkSignature is the self-check every implementation runs on its result.
func checkSignature(pub *rsa.PublicKey, h extfile.BodyHash, sig []byte) error {
	if len(sig) != extfile.SignatureSize {
		return fmt.Errorf("signer: signature is %d bytes, want %d", len(sig), extfile.SignatureSize)
	}
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig); err != nil {
		return fmt.Errorf("signer: produced a signature that does not verify: %w", err)
	}
	return nil
}
