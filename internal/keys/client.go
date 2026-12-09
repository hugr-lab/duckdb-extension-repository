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
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// The server's client key (spec 0049, simplified by spec 0053 phase 5b-4): the one key that signs
// the private_key_jwt assertion every credential row sends to its token endpoint. It is a setting,
// upstreams.client_key, a signer reference in the same key sources as channel keys, opened for its
// own purpose (a key source with metadata requires the marker client-assertion). kista opens it at
// start; a key source that fails there (unreachable, a timeout) leaves it to the first use, which
// opens it with the same checks. Opened, its fingerprint is claimed in key_fingerprints as the
// client key's (store.ClaimClientKey): one key, one role, so a channel or attestation key's,
// current or former, is refused, and a claimed one never becomes a channel key. Each assertion
// opens it again and checks it is the key opened first.

// ErrNoClientKey is a server without upstreams.client_key: no credential row can sign.
var ErrNoClientKey = errors.New("keys: no client key: upstreams.client_key names the key that signs the credential rows' assertions")

// ErrSource is a key source that failed while the client key was opened or probed: not the
// reference's fault and not the key's, so worth another try (at first use; the API's 503).
var ErrSource = errors.New("keys: the key source failed")

// ClientKey is the server's client key as opened.
type ClientKey struct {
	Ref         string // the signer reference (upstreams.client_key)
	Fingerprint string
	PublicKey   []byte // SPKI DER
}

// ServerClientKey is upstreams.client_key's reference and, once opened, the key. One per process:
// the keys service's copies share it.
type ServerClientKey struct {
	ref string

	mu   sync.Mutex
	key  ClientKey
	open bool
}

// NewServerClientKey is the server's client key named by ref, not opened yet; "" is none (nil).
func NewServerClientKey(ref string) *ServerClientKey {
	if ref == "" {
		return nil
	}
	return &ServerClientKey{ref: ref}
}

// ClientKeyConfigured reports whether the server has a client key (opened or not yet).
func (s *Service) ClientKeyConfigured() bool { return s.Client != nil }

// Opened answers the client key when it was opened, for the start's record (server.start).
func (k *ServerClientKey) Opened() (ClientKey, bool) {
	if k == nil {
		return ClientKey{}, false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.key, k.open
}

// PurposeOpener opens a signer for a role (keysource.Registry); an Opener without it (the file
// resolver, in tests) opens every key alike.
type PurposeOpener interface {
	OpenPurpose(ctx context.Context, ref, purpose string) (signer.Signer, error)
}

// ErrPurpose is an opener that cannot open a key for a purpose. A client key is never opened
// without its purpose: a purpose-less open is a channel key's.
var ErrPurpose = errors.New("keys: the signers cannot open a key for a purpose")

// SignerError is the client key's signer that could not be opened, or could not sign, at use. Its
// text is fixed and it is an ErrSigner; the backend's own words (they may name the backend's key)
// are in Cause, for the server's log only.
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

// openErr sorts a failure of the client key's open or probe: the reference's or the key's, which
// another try does not change (ErrSigner: a reference not allowed, the wrong purpose, a key the
// source refuses, and any failure of a file key, which has no backend to be down), or the key
// source's (ErrSource: unreachable, throttled, a timeout).
func openErr(ref string, err error) error {
	scheme, _, _ := strings.Cut(ref, ":")
	if scheme == "file" || errors.Is(err, keysource.ErrReference) || errors.Is(err, keysource.ErrKey) ||
		errors.Is(err, signer.ErrReference) || errors.Is(err, ErrPurpose) {
		return fmt.Errorf("%w: %w", ErrSigner, err)
	}
	return fmt.Errorf("%w: %w", ErrSource, err)
}

// OpenClientKey opens the server's client key when it is not open yet, and answers it: for its
// purpose, checked (RSA-2048, e = 65537), probed with a signature as a channel key is, and its
// fingerprint claimed as the client key's (a channel or attestation key's, current or former, is
// refused). ErrNoClientKey without one; ErrSigner for what another try does not change (a bad
// reference, the wrong purpose, a failed check, another key's fingerprint); ErrSource for a key
// source that failed, and any other error (the database) as itself: both are tried again at the
// next use.
func (s *Service) OpenClientKey(ctx context.Context) (ClientKey, error) {
	c := s.Client
	if c == nil {
		return ClientKey{}, ErrNoClientKey
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open {
		return c.key, nil
	}
	sg, err := s.openClient(ctx, c.ref)
	if err != nil {
		return ClientKey{}, openErr(c.ref, err)
	}
	pub := sg.Public()
	if err := extfile.CheckKey(pub); err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	if err := Probe(ctx, sg); err != nil {
		return ClientKey{}, openErr(c.ref, err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	k := ClientKey{Ref: c.ref, Fingerprint: extfile.Fingerprint(pub), PublicKey: der}
	if err := s.Store.ClaimClientKey(ctx, k.Fingerprint); errors.Is(err, store.ErrKeyTaken) {
		return ClientKey{}, fmt.Errorf("%w: %s is registered as a channel or attestation key; the client key signs assertions only", ErrSigner,
			k.Fingerprint)
	} else if err != nil {
		return ClientKey{}, err
	}
	c.key, c.open = k, true
	return k, nil
}

// AssertionLife is how long a client assertion is valid.
const AssertionLife = time.Minute

// SignAssertion makes the private_key_jwt assertion a credential row sends to its token endpoint
// (RFC 7523), signed with the server's client key: RS256, iss and sub the client id, aud the token
// endpoint and nothing else, AssertionLife from now, a fresh jti, kid the 64 hex digits of the key's
// fingerprint. The claims are built, hashed and signed here, beside the open: no caller holds the
// client key's signer, and none has it sign bytes of its own choosing. ErrNoClientKey without one; a
// key not opened yet is opened first (OpenClientKey: its errors, a key source's failure a
// *SignerError); a signer that cannot be opened or sign is a *SignerError; a key not the one opened
// first (changed in its source) ErrMismatch.
func (s *Service) SignAssertion(ctx context.Context, clientID, tokenURL string, now time.Time) (string, error) {
	k, err := s.OpenClientKey(ctx)
	if errors.Is(err, ErrSource) {
		return "", &SignerError{Cause: err}
	}
	if err != nil {
		return "", err
	}
	sg, err := s.openClient(ctx, k.Ref)
	if err != nil {
		return "", &SignerError{Cause: err}
	}
	// the fingerprint is a function of the public key, so this comparison covers it
	der, err := x509.MarshalPKIXPublicKey(sg.Public())
	if err != nil || !bytes.Equal(der, k.PublicKey) {
		return "", ErrMismatch
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	kid := strings.TrimPrefix(k.Fingerprint, "sha256:")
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
