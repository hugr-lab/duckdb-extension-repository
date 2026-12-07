package keys

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Client keys (spec 0049): a tenant's keys for signing the private_key_jwt assertion its
// credentials send to a token endpoint. They live in the same key sources as channel keys, opened
// for their own purpose (a key source with metadata requires the marker client-assertion), with
// registry rows of their own: one key holds one role. A server
// administrator registers one, as for every key; a tenant's administrator retires it. A key is live
// or retired: there is no trusted and active, a credential names the key it signs with.

// ErrSource is a key source that failed while a client key was opened or probed: not the
// reference's fault and not the key's, so worth another try (the API's 503).
var ErrSource = errors.New("keys: the key source failed")

// PurposeOpener opens a signer for a role (keysource.Registry); an Opener without it (the file
// resolver, in tests) opens every key alike.
type PurposeOpener interface {
	OpenPurpose(ctx context.Context, ref, purpose string) (signer.Signer, error)
}

// ErrPurpose is an opener that cannot open a key for a purpose. A client key is never opened
// without its purpose: a purpose-less open is a channel key's.
var ErrPurpose = errors.New("keys: the signers cannot open a key for a purpose")

// SignerError is a client key's signer that could not be opened for use. Its text is fixed and it
// is an ErrSigner; the backend's own words (they may name the backend's key) are in Cause, for the
// server's log only.
type SignerError struct{ Cause error }

func (e *SignerError) Error() string        { return ErrSigner.Error() }
func (e *SignerError) Is(target error) bool { return target == ErrSigner }

func (s *Service) openClient(ctx context.Context, ref string) (signer.Signer, error) {
	po, ok := s.Signers.(PurposeOpener)
	if !ok {
		return nil, ErrPurpose
	}
	return po.OpenPurpose(ctx, ref, keysource.PurposeClientAssertion)
}

// clientAddErr sorts a failure of a client key's open or probe: the reference's or the key's
// (ErrSigner: a reference not allowed, a key the source refuses, and any failure of a file key,
// which has no backend to be down), or the key source's (ErrSource).
func clientAddErr(ref string, err error) error {
	scheme, _, _ := strings.Cut(ref, ":")
	if scheme == "file" || errors.Is(err, keysource.ErrReference) || errors.Is(err, keysource.ErrKey) ||
		errors.Is(err, signer.ErrReference) || errors.Is(err, ErrPurpose) {
		return fmt.Errorf("%w: %w", ErrSigner, err)
	}
	return fmt.Errorf("%w: %w", ErrSource, err)
}

func clientSubject(k store.ClientKey) string { return "client-key:" + k.ID }

// AddClient registers a tenant's client key (server-wide, like a channel key's signer reference):
// opened for its purpose, checked and probed as a channel key is, its public key stored. The
// tenant's live client keys are a set under the signing-keys ceiling.
func (s *Service) AddClient(ctx context.Context, a authz.Actor, tenant, ref string) (store.ClientKey, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.ClientKey{}, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return store.ClientKey{}, err
	}
	sg, err := s.openClient(ctx, ref)
	if err != nil {
		return store.ClientKey{}, clientAddErr(ref, err)
	}
	pub := sg.Public()
	if err := extfile.CheckKey(pub); err != nil {
		return store.ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	if err := Probe(ctx, sg); err != nil {
		return store.ClientKey{}, clientAddErr(ref, err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return store.ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	k := store.ClientKey{TenantID: t.ID, Fingerprint: extfile.Fingerprint(pub), SignerRef: ref, PublicKey: der}
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		existing, err := tx.ClientKeys(ctx, t.ID)
		if err != nil {
			return err
		}
		live := 1
		for _, e := range existing {
			if !e.Retired() {
				live++
			}
		}
		if live > store.MaxSigningKeys {
			// as every other ceiling answers (the API's 400)
			return fmt.Errorf("%w: a tenant holds at most %d live client keys", store.ErrInvalid, store.MaxSigningKeys)
		}
		if err := tx.InsertClientKey(ctx, &k, a.String()); err != nil {
			return err
		}
		scheme, _, _ := strings.Cut(k.SignerRef, ":") // the source's scheme, never the reference
		data := map[string]any{"key": k.ID, "fingerprint": k.Fingerprint, "scheme": scheme}
		if p := Protection(s.Signers, k.SignerRef); p != "" {
			data["protection"] = p
		}
		return tx.Event(ctx, t.ID, a.String(), "client_key.add", clientSubject(k), data)
	})
	return k, err
}

// RetireClient retires a tenant's live client key, named by id or fingerprint (a non-zero expected
// version must be the key's: store.ErrConflict otherwise). A retired key signs nothing and stays
// listed; its fingerprint is never registered again. A key a credential names is not retired
// (ErrState, naming the credentials).
func (s *Service) RetireClient(ctx context.Context, a authz.Actor, tenant, keyRef string, expected int64) (store.ClientKey, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.ClientKey{}, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return store.ClientKey{}, err
	}
	var out store.ClientKey
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		ks, err := tx.ClientKeys(ctx, t.ID)
		if err != nil {
			return err
		}
		var target *store.ClientKey
		for i := range ks {
			if ks[i].ID == keyRef || ks[i].Fingerprint == keyRef {
				target = &ks[i]
			}
		}
		if target == nil {
			return fmt.Errorf("%w: client key %s of this tenant", store.ErrNotFound, keyRef)
		}
		if expected != 0 && target.Version != expected {
			return store.ErrConflict
		}
		if target.Retired() {
			return fmt.Errorf("%w: the key is retired already", ErrState)
		}
		// read under the lock a credential's write takes: no credential comes to name the key between
		// this read and the retire
		named, err := tx.CredentialsNaming(ctx, t.ID)
		if err != nil {
			return err
		}
		if by := named[target.ID]; len(by) > 0 {
			return fmt.Errorf("%w: the key signs for the credentials %s: move each to another key or remove it first", ErrState,
				strings.Join(by, ", "))
		}
		if err := tx.RetireClientKey(ctx, target, a.String()); err != nil {
			return err
		}
		out = *target
		return tx.Event(ctx, t.ID, a.String(), "client_key.retire", clientSubject(*target),
			map[string]any{"key": target.ID, "fingerprint": target.Fingerprint})
	})
	return out, err
}

// ListClient lists a tenant's client keys, oldest first, the retired ones too (its administrators
// and auditors).
func (s *Service) ListClient(ctx context.Context, a authz.Actor, tenant string) ([]store.ClientKey, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAudit, authz.Resource{Tenant: tenant}); err != nil {
		return nil, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	return s.Store.ClientKeys(ctx, t.ID)
}

// openClientSigner opens the signer of a tenant's live client key and checks it is the registered
// key: at every open the source's public key must be the stored one. It reads the row itself, so
// the tenant binding and "retired" are the service's: another tenant's key is store.ErrNotFound, a
// retired key signs nothing (ErrState). A signer that cannot be opened is a *SignerError, whose
// text never carries the backend's words.
func (s *Service) openClientSigner(ctx context.Context, tenantID, keyID string) (signer.Signer, error) {
	ks, err := s.Store.ClientKeys(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var k *store.ClientKey
	for i := range ks {
		if ks[i].ID == keyID {
			k = &ks[i]
		}
	}
	if k == nil {
		return nil, fmt.Errorf("%w: client key %s of this tenant", store.ErrNotFound, keyID)
	}
	if k.Retired() {
		return nil, fmt.Errorf("%w: the client key is retired", ErrState)
	}
	sg, err := s.openClient(ctx, k.SignerRef)
	if err != nil {
		return nil, &SignerError{Cause: err}
	}
	// the fingerprint is a function of the public key, so this comparison covers it
	der, err := x509.MarshalPKIXPublicKey(sg.Public())
	if err != nil || len(k.PublicKey) == 0 || !bytes.Equal(der, k.PublicKey) {
		return nil, ErrMismatch
	}
	return sg, nil
}

// AssertionLife is how long a client assertion is valid.
const AssertionLife = time.Minute

// SignAssertion makes the private_key_jwt assertion a tenant's credential sends to its token
// endpoint (RFC 7523), signed with the tenant's live client key keyID: RS256, iss and sub the
// client id, aud the token endpoint and nothing else, AssertionLife from now, a fresh jti, kid the
// 64 hex digits of the key's fingerprint. The claims are built, hashed and signed here, beside the
// open: no caller holds a client key's signer, and none has it sign bytes of its own choosing. The
// errors are openClientSigner's; a signature the source refuses is a *SignerError too.
func (s *Service) SignAssertion(ctx context.Context, tenantID, keyID, clientID, tokenURL string, now time.Time) (string, error) {
	sg, err := s.openClientSigner(ctx, tenantID, keyID)
	if err != nil {
		return "", err
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	kid := strings.TrimPrefix(extfile.Fingerprint(sg.Public()), "sha256:")
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	cl, _ := json.Marshal(map[string]any{"iss": clientID, "sub": clientID, "aud": tokenURL, "iat": now.Unix(),
		"exp": now.Add(AssertionLife).Unix(), "jti": hex.EncodeToString(jti)})
	in := enc.EncodeToString(h) + "." + enc.EncodeToString(cl)
	sig, err := sg.Sign(ctx, extfile.BodyHash(sha256.Sum256([]byte(in))))
	if err != nil {
		return "", &SignerError{Cause: err}
	}
	return in + "." + enc.EncodeToString(sig), nil
}
