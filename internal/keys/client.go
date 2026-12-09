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
	"log/slog"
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
// client key's (store.ClaimClientKey): one key, one role, so a key registered to another (a channel
// key, current or former) is refused, and a claimed one never becomes a channel key. Each assertion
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

// FailFor is how long a failure is given back before it is tried again: a definitive failure of the
// client key's open (so a use does not probe the key source each time), and the credential rows' token
// pacing.
const FailFor = 30 * time.Second

// ServerClientKey is upstreams.client_key's reference and, once opened, the key. One per process:
// the keys service's copies share it.
type ServerClientKey struct {
	ref string
	// Log says a late open (one after a failed one, at the key's first use); nil: slog.Default().
	Log *slog.Logger
	// Now is the clock a failure is given back by; nil: time.Now.
	Now func() time.Time

	sem chan struct{} // one open at a time, waited for with the caller's context

	mu       sync.Mutex // guards what follows
	key      ClientKey
	open     bool
	tried    bool      // an open failed before
	failed   error     // the last open's definitive failure, given back until failedTo
	failedTo time.Time // zero: none
}

// NewServerClientKey is the server's client key named by ref, not opened yet; "" is none (nil).
func NewServerClientKey(ref string) *ServerClientKey {
	if ref == "" {
		return nil
	}
	return &ServerClientKey{ref: ref, sem: make(chan struct{}, 1)}
}

func (k *ServerClientKey) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

// state answers the key when it is open, or the definitive failure still given back.
func (k *ServerClientKey) state(now time.Time) (ClientKey, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.open {
		return k.key, true, nil
	}
	if k.failed != nil && now.Before(k.failedTo) {
		return ClientKey{}, false, k.failed
	}
	return ClientKey{}, false, nil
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
// fingerprint claimed as the client key's (one registered to another key is refused). ErrNoClientKey
// without one; ErrSigner for what another try does not change (a bad reference, a key its source
// does not have, the wrong purpose, a failed check, another key's fingerprint), given back for
// FailFor before the key source is asked again; ErrSource for a key source that failed, and any
// other error (the database) as itself: both are tried again at the next use. A caller waits for
// another's open with its own context. An open after a failed one (the start's) logs the
// fingerprint.
func (s *Service) OpenClientKey(ctx context.Context) (ClientKey, error) {
	c := s.Client
	if c == nil {
		return ClientKey{}, ErrNoClientKey
	}
	if k, ok, err := c.state(c.now()); ok || err != nil {
		return k, err
	}
	select { // one open at a time; a caller that goes away stops waiting
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return ClientKey{}, ctx.Err()
	}
	defer func() { <-c.sem }()
	if k, ok, err := c.state(c.now()); ok || err != nil { // another caller's open meanwhile
		return k, err
	}
	k, err := s.openClientKey(ctx, c.ref)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err == nil:
		if c.tried { // the start did not open it: said once, here
			log := c.Log
			if log == nil {
				log = slog.Default()
			}
			log.Info("keys: the client key (upstreams.client_key) opened at its first use", "fingerprint", k.Fingerprint)
		}
		c.key, c.open, c.failed = k, true, nil
	case errors.Is(err, ErrSigner): // given back a while: a use does not probe the key source each time
		c.tried, c.failed, c.failedTo = true, err, c.now().Add(FailFor)
	default:
		c.tried = true
	}
	return k, err
}

// openClientKey opens, checks, probes and claims the key ref names.
func (s *Service) openClientKey(ctx context.Context, ref string) (ClientKey, error) {
	sg, err := s.openClient(ctx, ref)
	if err != nil {
		return ClientKey{}, openErr(ref, err)
	}
	pub := sg.Public()
	if err := extfile.CheckKey(pub); err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	if err := Probe(ctx, sg); err != nil {
		return ClientKey{}, openErr(ref, err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	k := ClientKey{Ref: ref, Fingerprint: extfile.Fingerprint(pub), PublicKey: der}
	if err := s.Store.ClaimClientKey(ctx, k.Fingerprint); errors.Is(err, store.ErrKeyTaken) {
		return ClientKey{}, fmt.Errorf("%w: %s is registered to another key; the client key signs assertions only", ErrSigner,
			k.Fingerprint)
	} else if err != nil {
		return ClientKey{}, err
	}
	return k, nil
}

// AssertionLife is how long a client assertion is valid.
const AssertionLife = time.Minute

// SignAssertion makes the private_key_jwt assertion a credential row sends to its token endpoint
// (RFC 7523), signed with the server's client key: RS256, iss and sub the client id, aud the token
// endpoint and nothing else, AssertionLife from now, a fresh jti, kid the 64 hex digits of the key's
// fingerprint. The claims are built, hashed and signed here, beside the open: no caller holds the
// client key's signer, and none has it sign bytes of its own choosing. ErrNoClientKey without one; a
// key not opened yet is opened first (OpenClientKey: a key source's failure and the key's own, a key
// its source does not have say, are a *SignerError, the rows' key/missing; any other error, the
// database's, is itself); a signer that cannot be opened or sign is a *SignerError; a key not the one
// opened first (changed in its source) ErrMismatch.
func (s *Service) SignAssertion(ctx context.Context, clientID, tokenURL string, now time.Time) (string, error) {
	k, err := s.OpenClientKey(ctx)
	if errors.Is(err, ErrSource) || errors.Is(err, ErrSigner) { // a late open's failure: the key's, never a failed read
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
