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

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
)

// The server's client key (spec 0049, simplified by spec 0053 phase 5b-4): the one key that signs
// the private_key_jwt assertion every credential row sends to its token endpoint. It is a setting,
// upstreams.client_key, a signer reference in the same key sources as channel keys, opened for its
// own purpose (a key source with metadata requires the marker client-assertion). No row of it is
// stored: kista opens and checks it at start (OpenClientKey), and each assertion opens it again and
// checks it is the key opened at start. One key, one role: it is never a channel key.

// ErrNoClientKey is a server without upstreams.client_key: no credential row can sign.
var ErrNoClientKey = errors.New("keys: no client key: upstreams.client_key names the key that signs the credential rows' assertions")

// ClientKey is the server's client key as opened at start.
type ClientKey struct {
	Ref         string // the signer reference (upstreams.client_key); "": none
	Fingerprint string
	PublicKey   []byte // SPKI DER
}

// Configured reports whether the server has a client key.
func (k ClientKey) Configured() bool { return k.Ref != "" }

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

// OpenClientKey opens the server's client key named by ref (upstreams.client_key), at start: for its
// purpose, checked (RSA-2048, e = 65537) and probed with a signature as a channel key is. A channel
// key is refused (one key, one role; a channel key's add refuses this one). The caller puts the
// answer in Client.
func (s *Service) OpenClientKey(ctx context.Context, ref string) (ClientKey, error) {
	sg, err := s.openClient(ctx, ref)
	if err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	pub := sg.Public()
	if err := extfile.CheckKey(pub); err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	if err := Probe(ctx, sg); err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	k := ClientKey{Ref: ref, Fingerprint: extfile.Fingerprint(pub), PublicKey: der}
	channel, err := s.Store.IsChannelKey(ctx, k.Fingerprint)
	if err != nil {
		return ClientKey{}, err
	}
	if channel {
		return ClientKey{}, fmt.Errorf("%w: %s is a channel key; the client key signs assertions only", ErrSigner, k.Fingerprint)
	}
	return k, nil
}

// AssertionLife is how long a client assertion is valid.
const AssertionLife = time.Minute

// SignAssertion makes the private_key_jwt assertion a credential row sends to its token endpoint
// (RFC 7523), signed with the server's client key: RS256, iss and sub the client id, aud the token
// endpoint and nothing else, AssertionLife from now, a fresh jti, kid the 64 hex digits of the key's
// fingerprint. The claims are built, hashed and signed here, beside the open: no caller holds the
// client key's signer, and none has it sign bytes of its own choosing. ErrNoClientKey without one;
// a signer that cannot be opened or sign is a *SignerError; a key not the one opened at start
// (changed in its source) ErrMismatch.
func (s *Service) SignAssertion(ctx context.Context, clientID, tokenURL string, now time.Time) (string, error) {
	if !s.Client.Configured() {
		return "", ErrNoClientKey
	}
	sg, err := s.openClient(ctx, s.Client.Ref)
	if err != nil {
		return "", &SignerError{Cause: err}
	}
	// the fingerprint is a function of the public key, so this comparison covers it
	der, err := x509.MarshalPKIXPublicKey(sg.Public())
	if err != nil || !bytes.Equal(der, s.Client.PublicKey) {
		return "", ErrMismatch
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	kid := strings.TrimPrefix(s.Client.Fingerprint, "sha256:")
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
