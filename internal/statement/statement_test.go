package statement_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
)

type key struct{ k *rsa.PrivateKey }

func (s key) Sign(_ context.Context, h extfile.BodyHash) ([]byte, error) {
	return rsa.SignPKCS1v15(nil, s.k, crypto.SHA256, h[:])
}
func (s key) Public() *rsa.PublicKey { return &s.k.PublicKey }
func (s key) ID() string             { return "test" }

// The format's own tests are the attachment package's, which names it by aliases (it lived there
// before spec 0050). Here: a statement's signature is as long as its key, not DuckDB's 256 bytes,
// so an issuer's key of more than 2,048 bits verifies (spec 0050).
func TestVerifyByKeySize(t *testing.T) {
	if statement.Domain != "kista-statement-v1\x00" {
		t.Fatalf("the domain: %q", statement.Domain)
	}
	for _, bits := range []int{2048, 3072} {
		k, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			t.Fatal(err)
		}
		der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
		sum := sha256.Sum256(der)
		fp := "sha256:" + hex.EncodeToString(sum[:])
		st := statement.Statement{Issuer: "https://kista.example/api/v1/tenants/acme", Key: fp, IssuerID: "d1", Seq: 1,
			BodyHash: strings.Repeat("a", 64), IssuedAt: "2026-12-03T10:00:00Z", Withdrawn: true}
		b, err := st.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		sig, err := statement.Sign(context.Background(), key{k}, b)
		if err != nil || len(sig) != bits/8 {
			t.Fatalf("%d bits: a signature of %d bytes: %v", bits, len(sig), err)
		}
		pinned := map[string]*rsa.PublicKey{fp: &k.PublicKey}
		if got, err := statement.Verify(b, sig, pinned); err != nil || !got.Withdrawn || got.Seq != 1 {
			t.Fatalf("%d bits: %+v %v", bits, got, err)
		}
		// a signature of another length, a tampered one, and a pin that holds no key
		for name, bad := range map[string][]byte{"shorter": sig[1:], "longer": append([]byte{0}, sig...), "256 bytes of another": make([]byte, 256),
			"tampered": append(append([]byte{}, sig[:len(sig)-1]...), sig[len(sig)-1]^1)} {
			if _, err := statement.Verify(b, bad, pinned); !errors.Is(err, statement.ErrStatement) {
				t.Errorf("%d bits, %s: %v", bits, name, err)
			}
		}
		for _, pin := range []*rsa.PublicKey{nil, {}} {
			if _, err := statement.Verify(b, sig, map[string]*rsa.PublicKey{fp: pin}); !errors.Is(err, statement.ErrStatement) {
				t.Errorf("%d bits, a pin that holds no key: %v", bits, err)
			}
		}
	}
}
