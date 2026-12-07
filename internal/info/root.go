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

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
)

// Domain separates a root's digest from every other kista signature: a channel's serving key signs
// extensions' body hashes too, a hash over an extension's chunk digests, a different structure.
const Domain = "kista-index-v1\x00"

// An issuer's key is RSA of MinIssuerKeyBits to MaxIssuerKeyBits. The upper bound keeps a root from
// making each statement's verification as costly as it likes.
const (
	MinIssuerKeyBits = 2048
	MaxIssuerKeyBits = 4096
)

// Root is the root's payload: the channel's names in one view, each with the hash of its part, and
// the public keys of the statements that view's infos carry.
type Root struct {
	V           int64  `json:"v"`
	PackageType string `json:"package_type"`
	// IssuedAt is when the source last signed (RFC 3339; a writer's is UTC to the second). It orders
	// nothing: it is shown.
	IssuedAt string `json:"issued_at"`
	// Partial: the names are not all of the channel's (a suspended tenant).
	Partial bool         `json:"partial,omitempty"`
	Names   []RootName   `json:"names"`
	Issuers []RootIssuer `json:"issuers,omitempty"`

	// Skipped is what a reader left out of a root it read: Names, Issuers, Members.
	Skipped Skipped `json:"-"`
	// verified: VerifyRoot answered it.
	verified bool
}

// Complete reports whether a root a reader verified lists all of its channel's names: it is of the
// major this binary reads (not answered with ErrNewer), it does not say partial, no name of it was
// left out, and no member of it was taken as absent (partial might have been one). Only a complete
// root, read with an accepted credential or none, removes a name its reader discovered. A root
// that VerifyRoot did not answer is never complete.
func (r Root) Complete() bool {
	return r.verified && r.V == Major && !r.Partial && r.Skipped.Names == 0 && r.Skipped.Members == 0
}

// RootName is a name and the hash of its part's bytes, in the root's view. Both are frozen.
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
// a reader never takes a fingerprint from the file. The key is RSA of MinIssuerKeyBits to
// MaxIssuerKeyBits.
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
	if !ok || pub.N.BitLen() < MinIssuerKeyBits || pub.N.BitLen() > MaxIssuerKeyBits {
		return nil, "", fmt.Errorf("info: an issuer's key is RSA of %d to %d bits", MinIssuerKeyBits, MaxIssuerKeyBits)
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

func validIssuer(id string) bool { return id != "" && len(id) <= statement.MaxIssuer }

// Payload encodes a root as the bytes that are signed: RFC 8785 with integers only. A writer's root
// passes whole: v 1, a package type, issued_at in a statement's time format (UTC, to the second,
// so two replicas write one form), each name once with its part's hash, each issuer once with keys
// that parse.
func (r Root) Payload() ([]byte, error) {
	bad := func(format string, a ...any) ([]byte, error) { return nil, malformed(format, a...) }
	if r.V != Major {
		return bad("a root is written with v %d", Major)
	}
	if !typeRE.MatchString(r.PackageType) {
		return bad("package_type")
	}
	if t, err := time.Parse(time.RFC3339, r.IssuedAt); err != nil || statement.Timestamp(t) != r.IssuedAt {
		return bad("issued_at is UTC to the second (2026-12-03T10:00:00Z)")
	}
	names := make([]RootName, 0, len(r.Names)) // frozen: always there
	seen := map[string]bool{}
	for _, n := range r.Names {
		if !ValidName(n.Name) || !hashRE.MatchString(n.SHA256) || seen[n.Name] {
			return bad("names: %q, outside the grammar or twice", n.Name)
		}
		seen[n.Name] = true
		names = append(names, n)
	}
	r.Names = names
	issuers := make([]RootIssuer, 0, len(r.Issuers))
	seen = map[string]bool{}
	for _, is := range r.Issuers {
		if !validIssuer(is.Issuer) || seen[is.Issuer] {
			return bad("issuers: an issuer is 1 to %d bytes, once", statement.MaxIssuer)
		}
		seen[is.Issuer] = true
		keys := make([]IssuerKey, 0, len(is.Keys)) // required: [] for none, never null
		for _, k := range is.Keys {
			if _, _, err := k.Parse(); err != nil {
				return bad("issuers: %v", err)
			}
			keys = append(keys, k)
		}
		issuers = append(issuers, RootIssuer{Issuer: is.Issuer, Keys: keys})
	}
	if r.Issuers = issuers; len(issuers) == 0 {
		r.Issuers = nil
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

// RootFits reports whether the root file of a payload is within the format's size, before anything
// signs it: a signature is as long as a channel key (RSA-2048), whatever it signs.
func RootFits(payload []byte) bool {
	_, err := encode(rootFile{Payload: base64.StdEncoding.EncodeToString(payload), Key: "sha256:" + hex.EncodeToString(make([]byte, sha256.Size)),
		Signature: base64.StdEncoding.EncodeToString(make([]byte, extfile.SignatureSize))})
	return err == nil
}

// VerifyRoot checks a root file against the pinned keys (by fingerprint) and reads it, in spec
// 0046's order: the file's size; its wrapper (three strings; other members are ignored); the key it
// names is pinned (else an *UnpinnedError); the signature over the payload's received bytes; the
// wrapper's member names; the payload is its own canonical form. A failure there is ErrSignature
// (ErrSize for the size): nothing of the file is trusted, and nothing costly is done with it before
// the signature. Then the payload is read (the package's reading rule): ErrMalformed for an
// authentic root whose frozen members (v, names with name and sha256) cannot be read or that names
// a name twice, ErrNewer with the frozen members for one of a higher major.
func VerifyRoot(file []byte, pinned map[string]*rsa.PublicKey) (Root, error) {
	if len(file) == 0 || len(file) > MaxSize {
		return Root{}, fmt.Errorf("%w: %d bytes (at most %d)", ErrSize, len(file), MaxSize)
	}
	bad := func(why string) (Root, error) { return Root{}, fmt.Errorf("%w: %s", ErrSignature, why) }
	w, ok := asObject(file)
	if !ok {
		return bad("the file is not one JSON object")
	}
	// the members by their exact names: another spelling is another member
	wp, ok1 := decode[string](w["payload"])
	wk, ok2 := decode[string](w["key"])
	ws, ok3 := decode[string](w["signature"])
	if !ok1 || !ok2 || !ok3 {
		return bad("the file is {payload, key, signature}, three strings")
	}
	payload, err := unbase64(wp)
	if err != nil || len(payload) == 0 {
		return bad("the payload is standard base64")
	}
	sig, err := unbase64(ws)
	if err != nil {
		return bad("the signature is standard base64")
	}
	if !keyRE.MatchString(wk) {
		return bad("the key is a fingerprint (sha256:<64 lowercase hex>)")
	}
	pub := pinned[wk]
	if pub == nil || pub.N == nil { // a pin that holds no key pins nothing
		return Root{}, &UnpinnedError{Key: wk}
	}
	h := digest(payload)
	if len(sig) != pub.Size() || rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig) != nil {
		return bad("it does not verify")
	}
	// the wrapper is not signed: a member twice, or payload beside Payload, is no root
	if err := statement.MemberNames(file); err != nil {
		return bad("the file's member names")
	}
	if again, err := statement.Canonicalize(payload); err != nil || !bytes.Equal(again, payload) {
		return bad("the payload is not in its canonical form")
	}
	// authentic from here on
	o, v, err := parse(payload)
	if err != nil {
		return Root{}, err
	}
	r := Root{V: v, verified: true}
	rows, err := frozenList(o, "names")
	if err != nil {
		return Root{}, err
	}
	r.Names = make([]RootName, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, raw := range rows {
		row, ok := asObject(raw)
		if !ok {
			return Root{}, malformed("names")
		}
		var n RootName
		if n.Name, err = frozenString(row, "name"); err != nil {
			return Root{}, malformed("names: name")
		}
		if n.SHA256, err = frozenString(row, "sha256"); err != nil {
			return Root{}, malformed("names: sha256")
		}
		if !ValidName(n.Name) || !hashRE.MatchString(n.SHA256) {
			r.Skipped.Names++
			continue
		}
		if seen[n.Name] {
			// two hashes for one name have no right answer, and it is no one row's fault
			return Root{}, malformed("names: %s twice", n.Name)
		}
		seen[n.Name] = true
		r.Names = append(r.Names, n)
	}
	if v > Major {
		return r, fmt.Errorf("%w: a root of v %d", ErrNewer, v)
	}
	if r.PackageType = optional[string](o, "package_type", &r.Skipped); r.PackageType != "" && !typeRE.MatchString(r.PackageType) {
		r.PackageType = ""
		r.Skipped.Members++
	}
	if r.IssuedAt = optional[string](o, "issued_at", &r.Skipped); r.IssuedAt != "" {
		if _, err := time.Parse(time.RFC3339, r.IssuedAt); err != nil {
			r.IssuedAt = ""
			r.Skipped.Members++
		}
	}
	r.Partial = optional[bool](o, "partial", &r.Skipped)
	issuers := map[string]bool{}
	for _, raw := range optional[[]json.RawMessage](o, "issuers", &r.Skipped) {
		row, ok := asObject(raw)
		id, ok2 := decode[string](row["issuer"])
		keys, ok3 := decode[[]json.RawMessage](row["keys"])
		if !ok || !ok2 || !ok3 || !validIssuer(id) || issuers[id] {
			r.Skipped.Issuers++ // one issuer's row takes no other with it; the first of an identity stands
			continue
		}
		issuers[id] = true
		is := RootIssuer{Issuer: id, Keys: make([]IssuerKey, 0, len(keys))}
		for _, k := range keys {
			kr, _ := asObject(k)
			pk, _ := decode[string](kr["public_key"])
			is.Keys = append(is.Keys, IssuerKey{PublicKey: pk}) // one that does not read is unread when taken (PublicKeys)
		}
		r.Issuers = append(r.Issuers, is)
	}
	return r, nil
}
