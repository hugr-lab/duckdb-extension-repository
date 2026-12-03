package info

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
)

// Domain separates a root's digest from every other kista signature: a channel's serving key signs
// extensions' body hashes too, a hash over an extension's chunk digests, a different structure.
const Domain = "kista-index-v1\x00"

// MinIssuerKeyBits is the least RSA key a root's issuer may list.
const MinIssuerKeyBits = 2048

// maxIssuer is an issuer's identity's longest form: a statement's bound for it.
const maxIssuer = 400

// Root is the root's payload: the channel's names in one view, each with the hash of its part, and
// the public keys of the statements that view's infos carry.
type Root struct {
	V           int64  `json:"v"`
	PackageType string `json:"package_type"`
	// IssuedAt is when the source last signed (RFC 3339). It orders nothing: it is shown.
	IssuedAt string `json:"issued_at"`
	// Partial: the names are not all of the channel's (a suspended tenant).
	Partial bool         `json:"partial,omitempty"`
	Names   []RootName   `json:"names"`
	Issuers []RootIssuer `json:"issuers,omitempty"`

	// Skipped counts what a reader left out of a root it read: a name outside the grammar. Such a
	// root does not list all of its names. Never written.
	Skipped int `json:"-"`
}

// RootName is a name and the hash of its part's bytes, in the root's view.
type RootName struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// RootIssuer is an issuer of statements and its public keys, on the root's signer's word.
type RootIssuer struct {
	Issuer string      `json:"issuer"`
	Keys   []IssuerKey `json:"keys"`
}

// IssuerKey is an issuer's public key: the base64 of its SPKI DER.
type IssuerKey struct {
	PublicKey string `json:"public_key"`
}

// Parse reads the key and computes its fingerprint (sha256: and the hex SHA-256 of its SPKI DER):
// a reader never takes a fingerprint from the file. The key is RSA of at least MinIssuerKeyBits.
func (k IssuerKey) Parse() (*rsa.PublicKey, string, error) {
	der, err := unbase64(k.PublicKey)
	if err != nil {
		return nil, "", errors.New("info: an issuer's key is the standard base64 of its SPKI DER")
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, "", errors.New("info: an issuer's key is not SPKI DER")
	}
	pub, ok := parsed.(*rsa.PublicKey)
	if !ok || pub.N.BitLen() < MinIssuerKeyBits {
		return nil, "", fmt.Errorf("info: an issuer's key is RSA of at least %d bits", MinIssuerKeyBits)
	}
	// the fingerprint is of the key's one encoding, whatever bytes the file carried
	if der, err = x509.MarshalPKIXPublicKey(pub); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(der)
	return pub, "sha256:" + hex.EncodeToString(sum[:]), nil
}

// IssuerKeyOf is a public key as a root lists it.
func IssuerKeyOf(pub *rsa.PublicKey) (IssuerKey, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return IssuerKey{}, err
	}
	return IssuerKey{PublicKey: base64.StdEncoding.EncodeToString(der)}, nil
}

// PublicKeys are the issuer's keys a reader takes, by the fingerprints it computed, and how many it
// could not read (one unreadable key leaves the others).
func (i RootIssuer) PublicKeys() (keys map[string]*rsa.PublicKey, unread int) {
	keys = map[string]*rsa.PublicKey{}
	for _, k := range i.Keys {
		pub, fp, err := k.Parse()
		if err != nil {
			unread++
			continue
		}
		keys[fp] = pub
	}
	return keys, unread
}

// check bounds a root's members. A writer's root passes whole (strict); a reader leaves out a name
// outside the grammar and counts it.
func (r *Root) check(strict bool) error {
	if !typeRE.MatchString(r.PackageType) {
		return errors.New("package_type")
	}
	if _, err := time.Parse(time.RFC3339, r.IssuedAt); err != nil {
		return errors.New("issued_at")
	}
	names, err := checkNames(r.Names, strict, &r.Skipped)
	if err != nil {
		return err
	}
	r.Names = names
	seen := map[string]bool{}
	for _, is := range r.Issuers {
		if is.Issuer == "" || len(is.Issuer) > maxIssuer || seen[is.Issuer] {
			return errors.New("issuers: an issuer is 1 to 400 bytes, once")
		}
		seen[is.Issuer] = true
		if !strict {
			continue // a key is read when it is taken (PublicKeys): one unreadable key leaves the others
		}
		for _, k := range is.Keys {
			if _, _, err := k.Parse(); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkNames checks a root's names, each once with the hash of its part. A reader leaves out one
// whose name or hash is outside the grammar; a name twice is no one item's fault, and refuses all.
func checkNames(in []RootName, strict bool, skipped *int) ([]RootName, error) {
	out := make([]RootName, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, n := range in {
		if !nameRE.MatchString(n.Name) || !hashRE.MatchString(n.SHA256) {
			if strict {
				return nil, fmt.Errorf("names: %q", n.Name)
			}
			*skipped++
			continue
		}
		if seen[n.Name] {
			return nil, fmt.Errorf("names: %s twice", n.Name)
		}
		seen[n.Name] = true
		out = append(out, n)
	}
	return out, nil
}

// Payload encodes a root as the bytes that are signed: RFC 8785 with integers only.
func (r Root) Payload() ([]byte, error) {
	if r.V != Major {
		return nil, fmt.Errorf("%w: a root is written with v %d", ErrMalformed, Major)
	}
	if r.Names == nil {
		r.Names = []RootName{} // frozen: always there
	}
	if err := r.check(true); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMalformed, err)
	}
	return encode(r)
}

// rootFile is the one signed file: the payload's exact bytes and the signature over them, as a feed
// sent a statement. Its three members are frozen in every major.
type rootFile struct {
	Payload   string `json:"payload"`
	Key       string `json:"key"`
	Signature string `json:"signature"`
}

// digest is what a root's signature signs.
func digest(payload []byte) [sha256.Size]byte {
	return sha256.Sum256(append([]byte(Domain), payload...))
}

// SignRoot signs a root's payload (Root.Payload) with the channel's serving key and returns the
// root file: RSA PKCS#1 v1.5 over SHA-256 of Domain followed by the payload, the statement's scheme
// with its own domain. A file over the format's size is ErrSize: it is never served.
func SignRoot(ctx context.Context, sg signer.Signer, payload []byte) ([]byte, error) {
	key := extfile.Fingerprint(sg.Public())
	if key == "" {
		return nil, errors.New("info: the signing key is not a channel key (RSA-2048)")
	}
	sig, err := sg.Sign(ctx, extfile.BodyHash(digest(payload)))
	if err != nil {
		return nil, err
	}
	return encode(rootFile{Payload: base64.StdEncoding.EncodeToString(payload), Key: key,
		Signature: base64.StdEncoding.EncodeToString(sig)})
}

// VerifyRoot checks a root file against the pinned keys (by fingerprint) and reads it, in spec
// 0046's order: the file's size; its wrapper (three strings; other members are ignored); the key it
// names is pinned (else an *UnpinnedError); the signature over the payload's received bytes; the
// payload is its own canonical form. A failure there is ErrSignature (ErrSize for the size):
// nothing of the file is trusted. Then the payload is read: ErrMalformed for an authentic root that
// cannot be, ErrNewer with the frozen members (v, names) for one of a higher major.
func VerifyRoot(file []byte, pinned map[string]*rsa.PublicKey) (Root, error) {
	if len(file) == 0 || len(file) > MaxSize {
		return Root{}, fmt.Errorf("%w: %d bytes (at most %d)", ErrSize, len(file), MaxSize)
	}
	bad := func(why string) (Root, error) { return Root{}, fmt.Errorf("%w: %s", ErrSignature, why) }
	if err := attachment.MemberNames(file); err != nil {
		return bad("the file does not parse")
	}
	var w struct {
		Payload   *string `json:"payload"`
		Key       *string `json:"key"`
		Signature *string `json:"signature"`
	}
	if err := json.Unmarshal(file, &w); err != nil || w.Payload == nil || w.Key == nil || w.Signature == nil {
		return bad("the file is {payload, key, signature}, three strings")
	}
	payload, err := unbase64(*w.Payload)
	if err != nil || len(payload) == 0 {
		return bad("the payload is standard base64")
	}
	sig, err := unbase64(*w.Signature)
	if err != nil {
		return bad("the signature is standard base64")
	}
	if !keyRE.MatchString(*w.Key) {
		return bad("the key is a fingerprint (sha256:<64 lowercase hex>)")
	}
	pub, ok := pinned[*w.Key]
	if !ok || pub == nil {
		return Root{}, &UnpinnedError{Key: *w.Key}
	}
	h := digest(payload)
	if len(sig) != extfile.SignatureSize || rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig) != nil {
		return bad("it does not verify")
	}
	if again, err := attachment.Canonicalize(payload); err != nil || !bytes.Equal(again, payload) {
		return bad("the payload is not in its canonical form")
	}
	// authentic from here on
	var r Root
	var frozen struct {
		V     int64      `json:"v"`
		Names []RootName `json:"names"`
	}
	v, err := parse(payload, &r, &frozen)
	if err != nil {
		return Root{}, err
	}
	if v > Major {
		if frozen.Names == nil {
			return Root{}, malformed("names")
		}
		newer := Root{V: frozen.V}
		if newer.Names, err = checkNames(frozen.Names, false, &newer.Skipped); err != nil {
			return Root{}, malformed("%v", err)
		}
		return newer, fmt.Errorf("%w: a root of v %d", ErrNewer, v)
	}
	if r.Names == nil {
		return Root{}, malformed("names") // frozen: always there
	}
	if err := r.check(false); err != nil {
		return Root{}, malformed("%v", err)
	}
	return r, nil
}
