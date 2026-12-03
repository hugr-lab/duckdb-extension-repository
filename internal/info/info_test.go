package info

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
)

// testSigner is a key in memory.
type testSigner struct{ key *rsa.PrivateKey }

func (s testSigner) Sign(_ context.Context, h extfile.BodyHash) ([]byte, error) {
	return rsa.SignPKCS1v15(nil, s.key, crypto.SHA256, h[:])
}
func (s testSigner) Public() *rsa.PublicKey { return &s.key.PublicKey }
func (s testSigner) ID() string             { return "test" }

func newKey(bits int) testSigner {
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		panic(err)
	}
	return testSigner{k}
}

// keys are two channel keys; key3072 is an issuer's larger one.
var (
	keys    = sync.OnceValue(func() [2]testSigner { return [2]testSigner{newKey(2048), newKey(2048)} })
	key3072 = sync.OnceValue(func() testSigner { return newKey(3072) })
)

// print is a key's fingerprint as a reader computes it, for a key of any size.
func print(pub *rsa.PublicKey) string {
	der, _ := x509.MarshalPKIXPublicKey(pub)
	sum := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func pins(s ...testSigner) map[string]*rsa.PublicKey {
	m := map[string]*rsa.PublicKey{}
	for _, k := range s {
		m[print(k.Public())] = k.Public()
	}
	return m
}

var hashA, hashB = strings.Repeat("a", 64), strings.Repeat("b", 64)

func testRoot(t *testing.T) Root {
	t.Helper()
	k, err := IssuerKeyOf(keys()[1].Public())
	if err != nil {
		t.Fatal(err)
	}
	return Root{V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z",
		Names:   []RootName{{Name: "acl", SHA256: hashA}, {Name: "tresor", SHA256: hashB}},
		Issuers: []RootIssuer{{Issuer: "https://kista.example/api/v1/tenants/acme", Keys: []IssuerKey{k}}}}
}

// signed wraps a payload as a root file signed over it with a domain.
func signed(t *testing.T, s testSigner, domain string, payload []byte, extra map[string]any) []byte {
	t.Helper()
	h := sha256.Sum256(append([]byte(domain), payload...))
	sig, err := s.Sign(context.Background(), extfile.BodyHash(h))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"payload": base64.StdEncoding.EncodeToString(payload), "key": print(s.Public()),
		"signature": base64.StdEncoding.EncodeToString(sig)}
	for k, v := range extra {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The domain and the scheme are frozen: a root written once, by a key whose public half is beside
// it, verifies for ever, and its digest is the one computed outside this package
// (printf 'kista-index-v1\0<payload>' | shasum -a 256).
func TestRootKnownAnswer(t *testing.T) {
	if Domain != "kista-index-v1\x00" || len(Domain) != 15 {
		t.Fatalf("the domain: %q", Domain)
	}
	const payload = `{"issued_at":"2026-12-03T10:00:00Z","names":[{"name":"acl","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}],"package_type":"duckdb_extension","v":1}`
	if d := digest([]byte(payload)); hex.EncodeToString(d[:]) != "630a2ca534a04e75d72f1f73f97599607d7d0aac7a63231133cc96cd64ee9a71" {
		t.Fatalf("the digest: %x", d)
	}
	file, err := os.ReadFile("testdata/root-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile("testdata/root-v1.pub")
	if err != nil {
		t.Fatal(err)
	}
	key, fp, err := IssuerKey{PublicKey: strings.TrimSpace(string(pub))}.Parse()
	if err != nil {
		t.Fatal(err)
	}
	r, err := VerifyRoot(file, map[string]*rsa.PublicKey{fp: key})
	if err != nil || len(r.Names) != 1 || r.Names[0] != (RootName{"acl", hashA}) || !r.Complete() {
		t.Fatalf("the fixture: %+v %v", r, err)
	}
	// the file is the wrapper in canonical form: the three members, sorted
	var w rootFile
	if err := json.Unmarshal(file, &w); err != nil || w.Key != fp || w.Payload != base64.StdEncoding.EncodeToString([]byte(payload)) ||
		!strings.HasPrefix(string(file), `{"key":"sha256:`) {
		t.Fatalf("the wrapper: %+v %v", w, err)
	}
}

func TestRootRoundTrip(t *testing.T) {
	s := keys()[0]
	r := testRoot(t)
	payload, err := r.Payload()
	if err != nil {
		t.Fatal(err)
	}
	// the payload is RFC 8785: members sorted, no whitespace, and its own canonical form
	want := `{"issued_at":"2026-12-03T10:00:00Z","issuers":[{"issuer":"https://kista.example/api/v1/tenants/acme","keys":[{"public_key":"` +
		r.Issuers[0].Keys[0].PublicKey + `"}]}],"names":[{"name":"acl","sha256":"` + hashA + `"},{"name":"tresor","sha256":"` + hashB +
		`"}],"package_type":"duckdb_extension","v":1}`
	if string(payload) != want {
		t.Fatalf("payload:\n%s\nwant\n%s", payload, want)
	}
	file, err := SignRoot(context.Background(), s, payload)
	if err != nil {
		t.Fatal(err)
	}
	again, err := SignRoot(context.Background(), s, payload)
	if err != nil || !bytes.Equal(again, file) {
		t.Fatalf("two replicas sign the same root file: %v", err)
	}
	got, err := VerifyRoot(file, pins(s))
	if err != nil {
		t.Fatal(err)
	}
	if got.V != 1 || got.PackageType != r.PackageType || got.IssuedAt != r.IssuedAt || got.Partial || len(got.Names) != 2 ||
		got.Names[1] != r.Names[1] || len(got.Issuers) != 1 || got.Skipped != (Skipped{}) || !got.Complete() {
		t.Fatalf("read: %+v", got)
	}
	ks, unread := got.Issuers[0].PublicKeys()
	if unread != 0 || len(ks) != 1 || ks[print(keys()[1].Public())] == nil {
		t.Fatalf("the reader computes the issuer's key's fingerprint itself: %v %d", ks, unread)
	}
	// an empty channel's root, and a partial one
	empty := Root{V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z", Partial: true}
	if payload, err = empty.Payload(); err != nil || string(payload) !=
		`{"issued_at":"2026-12-03T10:00:00Z","names":[],"package_type":"duckdb_extension","partial":true,"v":1}` {
		t.Fatalf("empty: %s %v", payload, err)
	}
	file, _ = SignRoot(context.Background(), s, payload)
	if got, err = VerifyRoot(file, pins(s)); err != nil || !got.Partial || got.Names == nil || len(got.Names) != 0 || got.Complete() {
		t.Fatalf("empty: %+v %v", got, err)
	}
	// a signing key that is no channel key writes no root
	if _, err := SignRoot(context.Background(), key3072(), payload); err == nil {
		t.Fatal("a root signed by a key that is not a channel key")
	}
}

// A writer never writes null, and every value it writes a reader reads back whole: the zero values
// of every list and optional member.
func TestWriterWritesNoNull(t *testing.T) {
	s := keys()[0]
	check := func(what string, b []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if bytes.Contains(b, []byte("null")) {
			t.Fatalf("%s: a null is written: %s", what, b)
		}
		return b
	}
	for what, r := range map[string]Root{
		"no names, no issuers": {V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z"},
		"empty lists":          {V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z", Names: []RootName{}, Issuers: []RootIssuer{}},
		// an issuer with no key (rotated out, a race): keys is [], never null
		"an issuer without keys": {V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z",
			Issuers: []RootIssuer{{Issuer: "https://x.example"}, {Issuer: "https://y.example", Keys: []IssuerKey{}}}},
	} {
		payload, err := r.Payload()
		check(what, payload, err)
		file, err := SignRoot(context.Background(), s, payload)
		check(what, file, err)
		got, err := VerifyRoot(file, pins(s))
		if err != nil || got.Skipped != (Skipped{}) || len(got.Issuers) != len(r.Issuers) || !got.Complete() {
			t.Fatalf("%s read back: %+v %v", what, got, err)
		}
	}
	if b, _ := (Root{V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z", Issuers: []RootIssuer{{Issuer: "i"}}}).Payload(); !bytes.Contains(b, []byte(`"keys":[]`)) {
		t.Fatalf("keys: %s", b)
	}
	for what, p := range map[string]Part{
		"bare":        {V: 1, Name: "acl"},
		"empty lists": {V: 1, Name: "acl", Revoked: []Revoked{}, Builds: []Build{}, Meta: &Meta{}},
		"a row without a reason": {V: 1, Name: "acl", Revoked: []Revoked{{Version: "1", Platform: "p", BodyHash: hashA, State: "yanked"}},
			Builds: []Build{{Version: "1", Platform: "p", BodyHash: hashB}}},
	} {
		data, err := p.Encode()
		check(what, data, err)
		got, err := DecodePart(data, RootName{Name: "acl", SHA256: Sum(data)})
		if err != nil || got.Skipped != (Skipped{}) || got.Revoked == nil || len(got.Revoked) != len(p.Revoked) || len(got.Builds) != len(p.Builds) || got.Meta != nil {
			t.Fatalf("%s read back: %+v %v", what, got, err)
		}
	}
	for what, i := range map[string]Info{
		"bare":        {V: 1, Name: "acl", Version: "1", Platform: "p", BodyHash: hashA},
		"empty lists": {V: 1, Name: "acl", Version: "1", Platform: "p", BodyHash: hashA, Artifacts: []Artifact{}},
	} {
		data, err := i.Encode()
		check(what, data, err)
		got, err := DecodeInfo(data, "acl", Build{Version: "1", Platform: "p", BodyHash: hashA, Info: Sum(data)})
		if err != nil || got.Skipped != (Skipped{}) || len(got.Artifacts) != 0 {
			t.Fatalf("%s read back: %+v %v", what, got, err)
		}
	}
}

func TestRootPayloadRefuses(t *testing.T) {
	for name, change := range map[string]func(*Root){
		"v 0":                 func(r *Root) { r.V = 0 },
		"v 2":                 func(r *Root) { r.V = 2 },
		"package type":        func(r *Root) { r.PackageType = "DuckDB" },
		"no package type":     func(r *Root) { r.PackageType = "" },
		"issued_at":           func(r *Root) { r.IssuedAt = "yesterday" },
		"issued_at fraction":  func(r *Root) { r.IssuedAt = "2026-12-03T10:00:00.5Z" },
		"issued_at an offset": func(r *Root) { r.IssuedAt = "2026-12-03T11:00:00+01:00" },
		"name grammar":        func(r *Root) { r.Names[0].Name = "../acl" },
		"hash":                func(r *Root) { r.Names[0].SHA256 = strings.Repeat("A", 64) },
		"name twice":          func(r *Root) { r.Names[1].Name = "acl" },
		"issuer empty":        func(r *Root) { r.Issuers[0].Issuer = "" },
		"issuer long":         func(r *Root) { r.Issuers[0].Issuer = strings.Repeat("x", statement.MaxIssuer+1) },
		"issuer twice":        func(r *Root) { r.Issuers = append(r.Issuers, r.Issuers[0]) },
		"issuer key":          func(r *Root) { r.Issuers[0].Keys[0].PublicKey = "AAAA" },
		"issuer key base64":   func(r *Root) { r.Issuers[0].Keys[0].PublicKey = "not base64" },
		"issuer key padding":  func(r *Root) { r.Issuers[0].Keys[0].PublicKey += "\n" },
	} {
		r := testRoot(t)
		change(&r)
		if _, err := r.Payload(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r := testRoot(t)
	r.Issuers[0].Issuer = strings.Repeat("x", statement.MaxIssuer)
	if _, err := r.Payload(); err != nil {
		t.Errorf("an issuer of the statement's bound: %v", err)
	}
}

func TestVerifyRootRefuses(t *testing.T) {
	s, other := keys()[0], keys()[1]
	r := testRoot(t)
	payload, err := r.Payload()
	if err != nil {
		t.Fatal(err)
	}
	good := signed(t, s, Domain, payload, nil)
	if _, err := VerifyRoot(good, pins(s)); err != nil {
		t.Fatal(err)
	}
	wrap := func(change func(m map[string]any)) []byte {
		var m map[string]any
		_ = json.Unmarshal(good, &m)
		change(m)
		b, _ := json.Marshal(m)
		return b
	}
	b64 := func(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
	tampered := bytes.Replace(payload, []byte(`"acl"`), []byte(`"acm"`), 1)
	spaced := append([]byte(" "), payload...) // the same JSON, not its canonical form
	fraction := []byte(`{"issued_at":"2026-12-03T10:00:00Z","names":[],"package_type":"duckdb_extension","v":1,"x":1.5}`)
	sigOf := func(m map[string]any) string { return m["signature"].(string) }
	for name, c := range map[string]struct {
		file []byte
		pins map[string]*rsa.PublicKey
		want error
	}{
		"empty":              {nil, pins(s), ErrSize},
		"over the size":      {append(bytes.Repeat([]byte(" "), MaxSize), good...), pins(s), ErrSize},
		"not JSON":           {[]byte("payload"), pins(s), ErrSignature},
		"an array":           {[]byte(`[]`), pins(s), ErrSignature},
		"bytes after it":     {append(append([]byte{}, good...), "x"...), pins(s), ErrSignature},
		"a second object":    {append(append([]byte{}, good...), good...), pins(s), ErrSignature},
		"no payload":         {wrap(func(m map[string]any) { delete(m, "payload") }), pins(s), ErrSignature},
		"no key":             {wrap(func(m map[string]any) { delete(m, "key") }), pins(s), ErrSignature},
		"no signature":       {wrap(func(m map[string]any) { delete(m, "signature") }), pins(s), ErrSignature},
		"payload a number":   {wrap(func(m map[string]any) { m["payload"] = 1 }), pins(s), ErrSignature},
		"payload null":       {wrap(func(m map[string]any) { m["payload"] = nil }), pins(s), ErrSignature},
		"payload not base64": {wrap(func(m map[string]any) { m["payload"] = "{}" }), pins(s), ErrSignature},
		"payload empty":      {wrap(func(m map[string]any) { m["payload"] = "" }), pins(s), ErrSignature},
		"url-safe base64": {wrap(func(m map[string]any) {
			m["signature"] = strings.NewReplacer("+", "-", "/", "_").Replace(sigOf(m)) + "-"
		}), pins(s), ErrSignature},
		// strict base64: the same bytes spelt another way are not the same file
		"signature without padding": {wrap(func(m map[string]any) { m["signature"] = strings.TrimRight(sigOf(m), "=") }), pins(s), ErrSignature},
		"signature on two lines":    {wrap(func(m map[string]any) { m["signature"] = sigOf(m)[:8] + "\n" + sigOf(m)[8:] }), pins(s), ErrSignature},
		"payload with loose bits":   {wrap(func(m map[string]any) { m["payload"] = "AB==" }), pins(s), ErrSignature},
		"key not a print":           {wrap(func(m map[string]any) { m["key"] = "the channel's key" }), pins(s), ErrSignature},
		"key in capitals":           {wrap(func(m map[string]any) { m["key"] = strings.ToUpper(m["key"].(string)) }), pins(s), ErrSignature},
		"Payload beside it":         {wrap(func(m map[string]any) { m["Payload"] = b64(tampered) }), pins(s), ErrSignature},
		"tampered payload":          {wrap(func(m map[string]any) { m["payload"] = b64(tampered) }), pins(s), ErrSignature},
		"tampered signature":        {wrap(func(m map[string]any) { m["signature"] = b64(bytes.Repeat([]byte{1}, 256)) }), pins(s), ErrSignature},
		"short signature":           {wrap(func(m map[string]any) { m["signature"] = b64([]byte{1, 2, 3}) }), pins(s), ErrSignature},
		"another key's name":        {wrap(func(m map[string]any) { m["key"] = print(other.Public()) }), pins(s, other), ErrSignature},
		"not pinned":                {good, pins(other), ErrSignature},
		"no pins":                   {good, nil, ErrSignature},
		"a nil pin":                 {good, map[string]*rsa.PublicKey{print(s.Public()): nil}, ErrSignature},
		"an empty pin":              {good, map[string]*rsa.PublicKey{print(s.Public()): {}}, ErrSignature},
		// the statement's scheme under the statement's domain, or under none, is not a root
		"the statement's domain": {signed(t, s, statement.Domain, payload, nil), pins(s), ErrSignature},
		"no domain":              {signed(t, s, "", payload, nil), pins(s), ErrSignature},
		"the domain without NUL": {signed(t, s, "kista-index-v1", payload, nil), pins(s), ErrSignature},
		"not canonical":          {signed(t, s, Domain, spaced, nil), pins(s), ErrSignature},
		"a fraction":             {signed(t, s, Domain, fraction, nil), pins(s), ErrSignature},
	} {
		got, err := VerifyRoot(c.file, c.pins)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if got.V != 0 || got.Names != nil || got.Complete() {
			t.Errorf("%s: nothing of an unverified root is answered: %+v", name, got)
		}
	}
	// a duplicate member in the wrapper: the last would win silently
	dup := append([]byte(`{"payload":"`+b64(tampered)+`",`), good[1:]...)
	if _, err := VerifyRoot(dup, pins(s)); !errors.Is(err, ErrSignature) {
		t.Errorf("a wrapper member twice: %v", err)
	}
	// a key that is not pinned is named, so its upstream can show it; one that is no fingerprint
	// never is (it would reach the upstream's page as the file wrote it)
	var unpinned *UnpinnedError
	if _, err := VerifyRoot(good, pins(other)); !errors.As(err, &unpinned) || unpinned.Key != print(s.Public()) {
		t.Fatalf("unpinned: %v", err)
	}
	for _, key := range []string{"the channel's key", "sha256:" + strings.Repeat("A", 64), "sha256:" + strings.Repeat("a", 6400), ""} {
		if _, err := VerifyRoot(wrap(func(m map[string]any) { m["key"] = key }), pins(other)); errors.As(err, &unpinned) || !errors.Is(err, ErrSignature) {
			t.Fatalf("a key that is no fingerprint (%.20q) is not named: %v", key, err)
		}
	}
	// a signature that fails under a pinned key is not "unpinned"
	if _, err := VerifyRoot(signed(t, s, "", payload, nil), pins(s)); errors.As(err, &unpinned) {
		t.Fatalf("a bad signature is not an unpinned key: %v", err)
	}
}

func TestVerifyRootMembers(t *testing.T) {
	s := keys()[0]
	verify := func(payload string, extra map[string]any) (Root, error) {
		return VerifyRoot(signed(t, s, Domain, []byte(payload), extra), pins(s))
	}
	const head = `{"issued_at":"2026-12-03T10:00:00Z",`
	// unknown members are ignored: in the wrapper, in the payload and in a name's row (spec 0046),
	// a null in one too
	r, err := verify(head+`"later":{"a":[1,"x",true,null]},"names":[{"name":"acl","popularity":7,"sha256":"`+hashA+
		`"}],"package_type":"duckdb_extension","v":1}`, map[string]any{"note": "added later", "more": []int{1}})
	if err != nil || len(r.Names) != 1 || r.Names[0].Name != "acl" || r.Skipped != (Skipped{}) || !r.Complete() {
		t.Fatalf("unknown members: %+v %v", r, err)
	}
	// one name outside the grammar is left out and counted, the rest is read, and the root does not
	// list all of its names; an unreadable issuer's key leaves the issuer's others
	k, _ := IssuerKeyOf(keys()[1].Public())
	r, err = verify(head+`"issuers":[{"issuer":"https://e.example","keys":[{"public_key":"AAAA"},{"public_key":7},"k",{"public_key":"`+k.PublicKey+
		`"}]}],"names":[{"name":"../etc","sha256":"`+hashA+`"},{"name":"acl","sha256":"`+hashA+`"},{"name":"bad_hash","sha256":"00"}],`+
		`"package_type":"duckdb_extension","v":1}`, nil)
	if err != nil || len(r.Names) != 1 || r.Names[0].Name != "acl" || r.Skipped != (Skipped{Names: 2}) || r.Complete() {
		t.Fatalf("skipped names: %+v %v", r, err)
	}
	if ks, unread := r.Issuers[0].PublicKeys(); len(ks) != 1 || unread != 3 {
		t.Fatalf("issuer keys: %d %d", len(ks), unread)
	}
	// one issuer's row that does not read, is out of bound or repeats an identity is left out and
	// counted apart: the names and the other issuers stand, and the root still lists all its names
	r, err = verify(head+`"issuers":[{"issuer":"`+strings.Repeat("x", 401)+`","keys":[]},{"issuer":"","keys":[]},"an issuer",`+
		`{"issuer":"no keys"},{"issuer":7,"keys":[]},{"issuer":"a","keys":{}},{"issuer":"a","keys":[]},{"issuer":"a","keys":[{"public_key":"second"}]}],`+
		`"names":[{"name":"acl","sha256":"`+hashA+`"}],"package_type":"duckdb_extension","v":1}`, nil)
	if err != nil || len(r.Names) != 1 || len(r.Issuers) != 1 || r.Issuers[0].Issuer != "a" || len(r.Issuers[0].Keys) != 0 ||
		r.Skipped != (Skipped{Issuers: 7}) || !r.Complete() {
		t.Fatalf("skipped issuers: %+v %v", r, err)
	}
	// a non-frozen member of the wrong type is taken as absent and counted; the names stand. The
	// root is then not known to list all its names: partial may have been the one
	for name, c := range map[string]struct {
		payload string
		members int
	}{
		"package type a number": {head + `"names":[{"name":"acl","sha256":"` + hashA + `"}],"package_type":7,"v":1}`, 1},
		"package type grammar":  {head + `"names":[{"name":"acl","sha256":"` + hashA + `"}],"package_type":"Duck DB","v":1}`, 1},
		"issued_at":             {`{"issued_at":"3 December","names":[{"name":"acl","sha256":"` + hashA + `"}],"package_type":"duckdb_extension","v":1}`, 1},
		"partial a string":      {head + `"names":[{"name":"acl","sha256":"` + hashA + `"}],"package_type":"duckdb_extension","partial":"yes","v":1}`, 1},
		"partial null":          {head + `"names":[{"name":"acl","sha256":"` + hashA + `"}],"package_type":"duckdb_extension","partial":null,"v":1}`, 1},
		"issuers an object":     {head + `"issuers":{},"names":[{"name":"acl","sha256":"` + hashA + `"}],"package_type":"duckdb_extension","v":1}`, 1},
		"two of them":           {`{"issued_at":7,"names":[{"name":"acl","sha256":"` + hashA + `"}],"package_type":[],"v":1}`, 2},
	} {
		r, err := verify(c.payload, nil)
		if err != nil || len(r.Names) != 1 || r.Skipped != (Skipped{Members: c.members}) || r.Complete() || r.Partial {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
	// a root without the members that are not frozen is read; what it does not say is empty
	if r, err = verify(`{"names":[],"v":1}`, nil); err != nil || r.PackageType != "" || r.IssuedAt != "" || r.Skipped != (Skipped{}) {
		t.Fatalf("frozen members alone: %+v %v", r, err)
	}
	// a root of a higher major answers its frozen members only, and is never complete
	r, err = verify(`{"names":[{"name":"acl","sha256":"`+hashA+`"},{"name":"UPPER","sha256":"`+hashA+
		`"}],"package_type":7,"shape":"new","unknown":null,"v":2}`, nil)
	if !errors.Is(err, ErrNewer) || r.V != 2 || len(r.Names) != 1 || r.Names[0].Name != "acl" || r.Skipped != (Skipped{Names: 1}) || r.PackageType != "" || r.Complete() {
		t.Fatalf("v 2: %+v %v", r, err)
	}
	if r, err = verify(`{"names":[{"name":"acl","sha256":"`+hashA+`"}],"v":2}`, nil); !errors.Is(err, ErrNewer) || r.Complete() {
		t.Fatalf("v 2 is never complete: %+v %v", r, err)
	}
	// refused whole: what is not one object under the member-name rule, and a frozen member that is
	// missing or of the wrong type; a name twice has no right answer
	for name, payload := range map[string]string{
		"not an object":        `[1]`,
		"no v":                 head + `"names":[],"package_type":"duckdb_extension"}`,
		"v 0":                  head + `"names":[],"package_type":"duckdb_extension","v":0}`,
		"v a string":           head + `"names":[],"package_type":"duckdb_extension","v":"1"}`,
		"v null":               head + `"names":[],"package_type":"duckdb_extension","v":null}`,
		"no names":             head + `"package_type":"duckdb_extension","v":1}`,
		"names null":           head + `"names":null,"package_type":"duckdb_extension","v":1}`,
		"names an object":      head + `"names":{},"package_type":"duckdb_extension","v":1}`,
		"a name a number":      head + `"names":[{"name":1,"sha256":"` + hashA + `"}],"package_type":"duckdb_extension","v":1}`,
		"a hash null":          head + `"names":[{"name":"acl","sha256":null}],"package_type":"duckdb_extension","v":1}`,
		"a row without a hash": head + `"names":[{"name":"acl"}],"package_type":"duckdb_extension","v":1}`,
		"a row a string":       head + `"names":["acl"],"package_type":"duckdb_extension","v":1}`,
		"a name twice":         head + `"names":[{"name":"acl","sha256":"` + hashA + `"},{"name":"acl","sha256":"` + hashB + `"}],"package_type":"duckdb_extension","v":1}`,
		"a member in capitals": `{"Names":[],"issued_at":"2026-12-03T10:00:00Z","names":[],"package_type":"duckdb_extension","v":1}`,
		"v 2 without names":    `{"v":2}`,
		"v 2, a name twice":    `{"names":[{"name":"acl","sha256":"` + hashA + `"},{"name":"acl","sha256":"` + hashA + `"}],"v":2}`,
		"v 2, names a string":  `{"names":"all","v":2}`,
		"v 2, a data key":      `{"labels":{"1.4.2":1},"names":[],"v":2}`,
	} {
		if got, err := verify(payload, nil); !errors.Is(err, ErrMalformed) || got.V != 0 || got.Complete() {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	// only a root VerifyRoot answered is complete
	if (Root{V: 1}).Complete() || (Root{}).Complete() {
		t.Fatal("a root nobody verified is complete")
	}
}

func TestIssuerKey(t *testing.T) {
	// RSA of 2,048 to 4,096 bits; nothing else
	small := newKey(1024)
	if k, err := IssuerKeyOf(small.Public()); err != nil {
		t.Fatal(err)
	} else if _, _, err := k.Parse(); err == nil {
		t.Fatal("a 1024-bit key is refused")
	}
	// a modulus beyond the bound: verifying under it would cost what its writer likes
	huge := &rsa.PublicKey{N: new(big.Int).SetBit(big.NewInt(1), MaxIssuerKeyBits, 1), E: 65537}
	if k, err := IssuerKeyOf(huge); err != nil {
		t.Fatal(err)
	} else if _, _, err := k.Parse(); err == nil {
		t.Fatal("a 4097-bit key is refused")
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&ec.PublicKey)
	if _, _, err := (IssuerKey{PublicKey: base64.StdEncoding.EncodeToString(der)}).Parse(); err == nil {
		t.Fatal("a key that is not RSA is refused")
	}
	for _, s := range []testSigner{keys()[0], key3072()} {
		pub := s.Public()
		k, _ := IssuerKeyOf(pub)
		got, fp, err := k.Parse()
		if err != nil || !got.Equal(pub) || fp != print(pub) {
			t.Fatalf("parse %d bits: %v %s", pub.N.BitLen(), err, fp)
		}
		// strict standard base64, and nothing else
		for _, spelt := range []string{strings.TrimRight(k.PublicKey, "="), k.PublicKey + "\n", " " + k.PublicKey,
			strings.NewReplacer("+", "-", "/", "_").Replace(k.PublicKey) + "-", k.PublicKey + k.PublicKey} {
			if _, _, err := (IssuerKey{PublicKey: spelt}).Parse(); err == nil && spelt != k.PublicKey {
				t.Fatalf("a key spelt another way is read: %.30q", spelt)
			}
		}
	}
	if fp := print(keys()[0].Public()); fp != extfile.Fingerprint(keys()[0].Public()) {
		t.Fatalf("a 2048-bit key's fingerprint is the channel key's: %s", fp)
	}
}

func TestBase64IsStrict(t *testing.T) {
	for _, s := range []string{"AB==", "AA=", "AA", "AA==AA==", "AA==\n", "A A=", "AA\r\n==", "-_8="} {
		if b, err := unbase64(s); err == nil {
			t.Errorf("%q decodes to %x", s, b)
		}
	}
	if b, err := unbase64("AA=="); err != nil || !bytes.Equal(b, []byte{0}) {
		t.Fatalf("AA==: %x %v", b, err)
	}
}

func TestSignRootSize(t *testing.T) {
	// a payload that fits by itself, but not base64 in its wrapper, is never served
	big := []byte(`{"pad":"` + strings.Repeat("x", MaxSize-100) + `"}`)
	if _, err := SignRoot(context.Background(), keys()[0], big); !errors.Is(err, ErrSize) {
		t.Fatalf("a root file over the size: %v", err)
	}
	if _, err := encode(map[string]string{"pad": strings.Repeat("x", MaxSize)}); !errors.Is(err, ErrSize) {
		t.Fatalf("a file over the size: %v", err)
	}
}

func testPart() Part {
	return Part{V: 1, Name: "acl",
		Revoked: []Revoked{{Version: "1.4.1", Platform: "linux_amd64", BodyHash: hashB, State: "withdrawn", Reason: "a bad build"}},
		Meta:    &Meta{Summary: "Access control", Docs: "https://docs.example/acl", License: "Apache-2.0"},
		Icon:    &Ref{Href: "-/artifacts/acl/" + hashA, SHA256: hashA, Size: 4096},
		Builds: []Build{
			{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Info: hashB, Href: "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json"},
			{Version: "1.4.2", Platform: "osx_arm64", BodyHash: hashB}}}
}

func TestPartRoundTrip(t *testing.T) {
	p := testPart()
	data, err := p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := statement.Canonicalize(data); err != nil || !bytes.Equal(again, data) {
		t.Fatalf("a part is written in canonical form: %v", err)
	}
	if !strings.HasPrefix(string(data), `{"builds":[{"body_hash":"`) || strings.Contains(string(data), "Skipped") {
		t.Fatalf("part: %s", data)
	}
	got, err := DecodePart(data, RootName{Name: "acl", SHA256: Sum(data)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "acl" || len(got.Revoked) != 1 || got.Revoked[0] != p.Revoked[0] || *got.Meta != *p.Meta || *got.Icon != *p.Icon ||
		len(got.Builds) != 2 || got.Builds[0] != p.Builds[0] || got.Builds[1] != p.Builds[1] || got.Skipped != (Skipped{}) {
		t.Fatalf("read: %+v", got)
	}
	// a part with nothing still names its frozen members
	data, err = Part{V: 1, Name: "acl"}.Encode()
	if err != nil || string(data) != `{"name":"acl","revoked":[],"v":1}` {
		t.Fatalf("bare: %s %v", data, err)
	}
	// the hash binds: other bytes, another name's part, a hash that is no hash
	if _, err := DecodePart(append(data, ' '), RootName{Name: "acl", SHA256: Sum(data)}); !errors.Is(err, ErrHash) {
		t.Fatalf("other bytes: %v", err)
	}
	if _, err := DecodePart(data, RootName{Name: "acl"}); !errors.Is(err, ErrHash) {
		t.Fatalf("no hash: %v", err)
	}
	if _, err := DecodePart(data, RootName{Name: "tresor", SHA256: Sum(data)}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("another name's part: %v", err)
	}
	big := bytes.Repeat([]byte(" "), MaxSize+1)
	if _, err := DecodePart(big, RootName{Name: "acl", SHA256: Sum(big)}); !errors.Is(err, ErrSize) {
		t.Fatalf("over the size: %v", err)
	}
	if _, err := DecodePart(nil, RootName{Name: "acl", SHA256: Sum(nil)}); !errors.Is(err, ErrSize) {
		t.Fatalf("empty: %v", err)
	}
}

func TestPartEncodeRefuses(t *testing.T) {
	for name, change := range map[string]func(*Part){
		"v":                   func(p *Part) { p.V = 2 },
		"name":                func(p *Part) { p.Name = "ACL" },
		"revoked version":     func(p *Part) { p.Revoked[0].Version = ".." },
		"revoked platform":    func(p *Part) { p.Revoked[0].Platform = "linux/amd64" },
		"revoked hash":        func(p *Part) { p.Revoked[0].BodyHash = "abc" },
		"no state":            func(p *Part) { p.Revoked[0].State = "" },
		"a state of words":    func(p *Part) { p.Revoked[0].State = "Taken Back" },
		"icon href":           func(p *Part) { p.Icon.Href = "acl/icon.png" },
		"icon absolute":       func(p *Part) { p.Icon.Href = "https://cdn.example/-/artifacts/acl/" + hashA },
		"icon hash":           func(p *Part) { p.Icon.SHA256 = "" },
		"icon size":           func(p *Part) { p.Icon.Size = 0 },
		"build version":       func(p *Part) { p.Builds[1].Version = "1/2" },
		"build hash":          func(p *Part) { p.Builds[1].BodyHash = strings.Repeat("g", 64) },
		"info without href":   func(p *Part) { p.Builds[0].Href = "" },
		"href without info":   func(p *Part) { p.Builds[0].Info = "" },
		"info of another":     func(p *Part) { p.Builds[0].Href = "acl/1.4.2/v2.0.0/linux_amd64/tresor.info.json" },
		"info href traversal": func(p *Part) { p.Builds[0].Href = "acl/../../acl.info.json" },
		"info in the index":   func(p *Part) { p.Builds[0].Href = "-/index/acl.info.json" },
	} {
		p := testPart()
		change(&p)
		if _, err := p.Encode(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a part that cannot fit is not written: its writer cuts builds, never revoked rows
	p := Part{V: 1, Name: "acl"}
	for i := 0; i < 2200; i++ {
		p.Revoked = append(p.Revoked, Revoked{Version: "1.0.0", Platform: "linux_amd64", BodyHash: hashA, State: "yanked",
			Reason: strings.Repeat("r", 2000)})
	}
	if _, err := p.Encode(); !errors.Is(err, ErrSize) {
		t.Fatalf("over the size: %v", err)
	}
}

func decodePart(raw string) (Part, error) {
	return DecodePart([]byte(raw), RootName{Name: "acl", SHA256: Sum([]byte(raw))})
}

func TestDecodePartMembers(t *testing.T) {
	row := func(state string) string {
		return `{"version":"1.0.0","platform":"linux_amd64","body_hash":"` + hashA + `","state":"` + state + `"}`
	}
	// plain JSON, not canonical: whitespace and any member order; unknown members ignored at every
	// depth (a null in one too); a state this reader does not know is answered as written
	p, err := decodePart(` { "v": 1, "name": "acl", "downloads": {"week": 12, "day": null},
		"revoked": [ {"version": "1.0.0", "platform": "linux_amd64", "body_hash": "` + hashA + `", "state": "recalled", "reason": "r", "since": "2026"} ],
		"meta": {"summary": "s", "keywords": ["a"]},
		"builds": [ {"version": "1.0.1", "platform": "linux_amd64", "body_hash": "` + hashB + `", "size": 10} ] }`)
	if err != nil || len(p.Revoked) != 1 || p.Revoked[0].State != "recalled" || p.Revoked[0].Reason != "r" || p.Meta.Summary != "s" ||
		len(p.Builds) != 1 || p.Skipped != (Skipped{}) {
		t.Fatalf("tolerant: %+v %v", p, err)
	}
	// one item out of its grammar is left out and counted by what it was; the rest is read
	p, err = decodePart(`{"v":1,"name":"acl","revoked":[
		{"version":"../x","platform":"linux_amd64","body_hash":"` + hashA + `","state":"yanked"},
		` + row("blocked") + `],
		"icon":{"href":"https://evil.example/icon","sha256":"` + hashA + `","size":10},
		"builds":[
		{"version":"1.0.1","platform":"WASM","body_hash":"` + hashB + `"},
		{"version":"1.0.1","platform":"linux_amd64","body_hash":"` + hashB + `","info":"` + hashA + `","href":"//evil.example/acl.info.json"},
		{"version":"1.0.1","platform":"osx_arm64","body_hash":"` + hashB + `","info":"` + hashA + `","href":"acl/1.0.1/v2.0.0/osx_arm64/acl.info.json"}]}`)
	if err != nil || p.Skipped != (Skipped{Revoked: 1, Icons: 1, Builds: 1, Infos: 1}) || p.Skipped.Total() != 4 || len(p.Revoked) != 1 ||
		p.Revoked[0].State != "blocked" || p.Icon != nil || len(p.Builds) != 2 || p.Builds[0].Info != "" || p.Builds[0].Href != "" || p.Builds[1].Info != hashA {
		t.Fatalf("skipped: %+v %v", p, err)
	}
	// a revocation is never lost to an unrelated defect in the same part: a member that is not
	// frozen and does not read is taken as absent, an item that does not read is left out
	for name, c := range map[string]struct {
		rest string
		want Skipped
	}{
		"a build's info a number":  {`"builds":[{"version":"1","platform":"p","body_hash":"` + hashB + `","info":7}]`, Skipped{Infos: 1}},
		"a build's href alone":     {`"builds":[{"version":"1","platform":"p","body_hash":"` + hashB + `","href":"x/acl.info.json"}]`, Skipped{Infos: 1}},
		"a build a string":         {`"builds":["1.0.0"]`, Skipped{Builds: 1}},
		"a build's version a list": {`"builds":[{"version":[1],"platform":"p","body_hash":"` + hashB + `"}]`, Skipped{Builds: 1}},
		"builds an object":         {`"builds":{}`, Skipped{Members: 1}},
		"builds null":              {`"builds":null`, Skipped{Members: 1}},
		"meta a string":            {`"meta":"text"`, Skipped{Members: 1}},
		"meta null":                {`"meta":null`, Skipped{Members: 1}},
		"a summary a number":       {`"meta":{"summary":1,"license":"MIT"}`, Skipped{Members: 1}},
		"icon size a string":       {`"icon":{"href":"-/artifacts/acl/x","sha256":"` + hashA + `","size":"10"}`, Skipped{Icons: 1}},
		"icon size a fraction":     {`"icon":{"href":"-/artifacts/acl/x","sha256":"` + hashA + `","size":1.5}`, Skipped{Icons: 1}},
		"icon size an exponent":    {`"icon":{"href":"-/artifacts/acl/x","sha256":"` + hashA + `","size":1e3}`, Skipped{Icons: 1}},
		"icon a list":              {`"icon":[]`, Skipped{Icons: 1}},
		"a row a string":           {`"revoked_too":1,"builds":[]`, Skipped{}},
	} {
		p, err := decodePart(`{"v":1,"name":"acl","revoked":[` + row("blocked") + `],` + c.rest + `}`)
		if err != nil || len(p.Revoked) != 1 || p.Revoked[0].State != "blocked" || p.Skipped != c.want {
			t.Errorf("%s: %+v %v", name, p, err)
		}
		if name == "a summary a number" && (p.Meta == nil || p.Meta.License != "MIT" || p.Meta.Summary != "") {
			t.Errorf("%s: the rest of the metadata stands: %+v", name, p.Meta)
		}
	}
	// a revoked row is read by its own frozen members (version, platform, body_hash, state): one
	// that does not read is left out, the others stand; a reason that does not read is empty. The
	// same in every major
	for _, v := range []string{"1", "2"} {
		p, err := decodePart(`{"v":` + v + `,"name":"acl","meta":"moved","builds":{"shape":"new"},"unknown":null,"revoked":[
			{"version":"1.0.0","platform":"linux_amd64","body_hash":"` + hashA + `","state":"blocked","reason":{"text":"r"}},
			{"version":"1.0.1","platform":"linux_amd64","body_hash":"` + hashA + `","state":"yanked","reason":null,"until":null},
			"1.0.2",
			{"version":"1.0.3","platform":"linux_amd64","body_hash":"` + hashA + `","state":3},
			{"version":"1.0.4","platform":"linux_amd64","body_hash":"` + hashA + `"},
			{"version":"1.0.5","platform":"linux_amd64","body_hash":null,"state":"yanked"},
			{"version":"1.0.6","platform":"linux_amd64","body_hash":"` + hashA + `","state":""}]}`)
		if (v == "1") != (err == nil) || v == "2" && !errors.Is(err, ErrNewer) {
			t.Fatalf("v %s: %v", v, err)
		}
		if p.Name != "acl" || len(p.Revoked) != 3 || p.Revoked[0].State != "blocked" || p.Revoked[0].Reason != "" ||
			p.Revoked[1].Version != "1.0.1" || p.Revoked[2].Version != "1.0.6" || p.Revoked[2].State != "" || p.Skipped.Revoked != 4 {
			t.Fatalf("v %s: %+v", v, p)
		}
		// a higher major answers its frozen members only
		if v == "2" && (p.V != 2 || p.Meta != nil || p.Builds != nil || p.Skipped != (Skipped{Revoked: 4})) {
			t.Fatalf("v 2: %+v", p)
		}
	}
	// refused whole: what is not one object under the member-name rule, in every major, and a
	// frozen member (v, name, revoked) that is missing, of the wrong type or another part's
	for name, raw := range map[string]string{
		"not JSON":             `v1`,
		"an array":             `[]`,
		"two objects":          `{"v":1,"name":"acl","revoked":[]} {"v":1}`,
		"not UTF-8":            "{\"v\":1,\"name\":\"acl\",\"revoked\":[],\"x\":\"\xff\"}",
		"no v":                 `{"name":"acl","revoked":[]}`,
		"v a fraction":         `{"v":1.5,"name":"acl","revoked":[]}`,
		"v an exponent":        `{"v":1e0,"name":"acl","revoked":[]}`,
		"v negative":           `{"v":-1,"name":"acl","revoked":[]}`,
		"v beyond int64":       `{"v":99999999999999999999,"name":"acl","revoked":[]}`,
		"no name":              `{"v":1,"revoked":[]}`,
		"name null":            `{"v":1,"name":null,"revoked":[]}`,
		"no revoked":           `{"v":1,"name":"acl"}`,
		"revoked null":         `{"v":1,"name":"acl","revoked":null}`,
		"revoked an object":    `{"v":1,"name":"acl","revoked":{}}`,
		"a member twice":       `{"v":1,"name":"acl","name":"acl","revoked":[]}`,
		"a member in capitals": `{"v":1,"name":"acl","Name":"tresor","revoked":[]}`,
		"a long member name":   `{"v":1,"name":"acl","revoked":[],"` + strings.Repeat("m", 65) + `":1}`,
		"v 2 without revoked":  `{"v":2,"name":"acl"}`,
		"v 2, name a number":   `{"v":2,"name":7,"revoked":[]}`,
		"v 2, a data key":      `{"v":2,"name":"acl","revoked":[],"labels":{"1.4.2":1}}`,
		"v 2, another's part":  `{"v":2,"name":"tresor","revoked":[]}`,
	} {
		if got, err := decodePart(raw); !errors.Is(err, ErrMalformed) || got.V != 0 {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

// signedStatement is a statement's bytes and signature in base64, as an info carries them.
func signedStatement(t *testing.T, s testSigner, st statement.Statement) (string, string) {
	t.Helper()
	st.Key = print(s.Public())
	b, err := st.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	sig, err := statement.Sign(context.Background(), s, b)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b), base64.StdEncoding.EncodeToString(sig)
}

func testStatements() (doc, withdrawal statement.Statement) {
	doc = statement.Statement{Issuer: "https://kista.example/api/v1/tenants/acme", IssuerID: "d1", Seq: 2, BodyHash: hashA,
		Kind: "report", MediaType: "application/vnd.kista.report+json", ContentHash: hashB, Size: 81234, Title: "Report", Origin: "tenant",
		IssuedAt: "2026-12-03T10:00:00Z", Audience: "readers"}
	withdrawal = statement.Statement{Issuer: doc.Issuer, IssuerID: "d0", Seq: 3, BodyHash: hashA,
		IssuedAt: "2026-12-03T10:00:00Z", Withdrawn: true}
	return doc, withdrawal
}

func testInfo(t *testing.T, s testSigner) Info {
	doc, wd := testStatements()
	ds, dsig := signedStatement(t, s, doc)
	ws, wsig := signedStatement(t, s, wd)
	return Info{V: 1, Name: "acl", Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Artifacts: []Artifact{
		{Kind: KindWithdrawal, Statement: ws, Signature: wsig},
		{Kind: "report", MediaType: doc.MediaType, Href: ArtifactPath("acl", hashB), SHA256: hashB, Size: 81234, Statement: ds, Signature: dsig}}}
}

// verified reads an artifact's statement as a reader does: decoded, verified, then bound.
func verified(t *testing.T, a Artifact, i Info, s testSigner) (statement.Statement, bool, error) {
	t.Helper()
	stmt, sig, err := a.Signed()
	if err != nil {
		t.Fatal(err)
	}
	st, err := statement.Verify(stmt, sig, pins(s))
	if err != nil {
		t.Fatalf("the statement: %v", err)
	}
	withdrawal, err := a.Bind(i, st)
	return st, withdrawal, err
}

// An info's statements verify by their issuer's key, unchanged, for a key of 2,048 bits and for a
// larger one: listed in a root, parsed, and through Signed, statement.Verify and Bind.
func TestInfoRoundTrip(t *testing.T) {
	for _, s := range []testSigner{keys()[1], key3072()} {
		bits := s.Public().N.BitLen()
		ik, _ := IssuerKeyOf(s.Public())
		if _, fp, err := ik.Parse(); err != nil || fp != print(s.Public()) {
			t.Fatalf("%d bits: the root lists the key: %v", bits, err)
		}
		i := testInfo(t, s)
		build := Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Href: "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json"}
		data, err := i.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if again, err := statement.Canonicalize(data); err != nil || !bytes.Equal(again, data) {
			t.Fatalf("an info is written in canonical form: %v", err)
		}
		build.Info = Sum(data)
		got, err := DecodeInfo(data, "acl", build)
		if err != nil || len(got.Artifacts) != 2 || got.Artifacts[0] != i.Artifacts[0] || got.Artifacts[1] != i.Artifacts[1] || got.Skipped != (Skipped{}) {
			t.Fatalf("%d bits: read: %+v %v", bits, got, err)
		}
		for n, a := range got.Artifacts {
			st, withdrawal, err := verified(t, a, got, s)
			if err != nil || withdrawal != (n == 0) || st.Withdrawn != (n == 0) {
				t.Fatalf("%d bits: artifact %d: %v %v", bits, n, withdrawal, err)
			}
			other := got
			other.BodyHash = hashB
			if _, err := a.Bind(other, st); err == nil {
				t.Fatalf("artifact %d: a statement about another build", n)
			}
		}
	}
	s := keys()[1]
	i := testInfo(t, s)
	doc, wd := testStatements()
	a := i.Artifacts[1]
	// a document is the one its statement names: the row cannot relabel it
	for name, change := range map[string]func(*Artifact){
		"hash":       func(a *Artifact) { a.SHA256 = hashA },
		"size":       func(a *Artifact) { a.Size++ },
		"kind":       func(a *Artifact) { a.Kind = "sbom" },
		"no kind":    func(a *Artifact) { a.Kind = "" },
		"media type": func(a *Artifact) { a.MediaType = "text/html" },
		"no content": func(a *Artifact) { a.MediaType, a.Href, a.SHA256, a.Size = "", "", "", 0 },
	} {
		x := a
		change(&x)
		if _, err := x.Bind(i, doc); err == nil {
			t.Errorf("%s: a document that is not its statement's is bound", name)
		}
	}
	// a statement that withdraws is a withdrawal whatever the row says; a row of the kind
	// withdrawal whose statement does not withdraw is refused
	for name, row := range map[string]Artifact{"a document's row": a, "no kind": {}, "another kind": {Kind: "sbom"}, "a withdrawal's": i.Artifacts[0]} {
		if w, err := row.Bind(i, wd); err != nil || !w {
			t.Errorf("a withdrawal under %s: %v %v", name, w, err)
		}
	}
	if _, err := i.Artifacts[0].Bind(i, doc); err == nil {
		t.Error("a row of the kind withdrawal with a statement that does not withdraw")
	}
	// a statement of a higher major answers its frozen members only: bound by its build
	if w, err := a.Bind(i, statement.Statement{V: 2, BodyHash: hashA}); err != nil || w {
		t.Fatalf("a v 2 statement: %v", err)
	}
	if w, err := a.Bind(i, statement.Statement{V: 2, BodyHash: hashA, Withdrawn: true}); err != nil || !w {
		t.Fatalf("a v 2 withdrawal: %v", err)
	}
	// the hash and the build bind
	data, _ := i.Encode()
	build := Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Info: Sum(data)}
	if _, err := DecodeInfo(data, "acl", Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Info: hashA}); !errors.Is(err, ErrHash) {
		t.Fatalf("another hash: %v", err)
	}
	if _, err := DecodeInfo(data, "acl", Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA}); !errors.Is(err, ErrHash) {
		t.Fatalf("a build without an info: %v", err)
	}
	for name, want := range map[string]struct {
		name string
		b    Build
	}{
		"name":     {"tresor", build},
		"version":  {"acl", Build{Version: "1.4.3", Platform: "linux_amd64", BodyHash: hashA, Info: build.Info}},
		"platform": {"acl", Build{Version: "1.4.2", Platform: "osx_arm64", BodyHash: hashA, Info: build.Info}},
		"body":     {"acl", Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashB, Info: build.Info}},
	} {
		if _, err := DecodeInfo(data, want.name, want.b); !errors.Is(err, ErrMalformed) {
			t.Errorf("another %s: %v", name, err)
		}
	}
	big := bytes.Repeat([]byte(" "), MaxSize+1)
	if _, err := DecodeInfo(big, "acl", Build{Info: Sum(big)}); !errors.Is(err, ErrSize) {
		t.Fatalf("over the size: %v", err)
	}
}

func TestInfoEncodeRefuses(t *testing.T) {
	s := keys()[1]
	long := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), MaxStatement+1))
	for name, change := range map[string]func(*Info){
		"v":                     func(i *Info) { i.V = 0 },
		"name":                  func(i *Info) { i.Name = "" },
		"version":               func(i *Info) { i.Version = "." },
		"platform":              func(i *Info) { i.Platform = "linux-amd64" },
		"body_hash":             func(i *Info) { i.BodyHash = "0" },
		"kind":                  func(i *Info) { i.Artifacts[1].Kind = "Report" },
		"media type":            func(i *Info) { i.Artifacts[1].MediaType = "" },
		"media type long":       func(i *Info) { i.Artifacts[1].MediaType = strings.Repeat("m", statement.MaxMediaType+1) },
		"href":                  func(i *Info) { i.Artifacts[1].Href = "acl/report.json" },
		"href with a query":     func(i *Info) { i.Artifacts[1].Href += "?x=1" },
		"hash":                  func(i *Info) { i.Artifacts[1].SHA256 = "" },
		"size":                  func(i *Info) { i.Artifacts[1].Size = -1 },
		"statement":             func(i *Info) { i.Artifacts[1].Statement = "{}" },
		"no statement":          func(i *Info) { i.Artifacts[0].Statement = "" },
		"statement over 16 KiB": func(i *Info) { i.Artifacts[1].Statement = long },
		"signature":             func(i *Info) { i.Artifacts[1].Signature = "" },
		"signature on two lines": func(i *Info) {
			i.Artifacts[1].Signature = i.Artifacts[1].Signature[:8] + "\n" + i.Artifacts[1].Signature[8:]
		},
		"signature without padding": func(i *Info) { i.Artifacts[1].Signature = strings.TrimRight(i.Artifacts[1].Signature, "=") + "A" },
		"a withdrawal's href":       func(i *Info) { i.Artifacts[0].Href = ArtifactPath("acl", hashB) },
		"a withdrawal's size":       func(i *Info) { i.Artifacts[0].Size = 1 },
		"a withdrawal's media type": func(i *Info) { i.Artifacts[0].MediaType = "application/json" },
		"a withdrawal's hash":       func(i *Info) { i.Artifacts[0].SHA256 = hashB },
	} {
		i := testInfo(t, s)
		change(&i)
		if _, err := i.Encode(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a statement of exactly the format's size is carried; a media type of the statement's bound
	i := testInfo(t, s)
	i.Artifacts[1].Statement = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), MaxStatement))
	i.Artifacts[1].MediaType = strings.Repeat("m", statement.MaxMediaType)
	if _, err := i.Encode(); err != nil {
		t.Fatalf("a 16 KiB statement: %v", err)
	}
	// an info that cannot fit is not written: its writer cuts documents, never withdrawals
	i = testInfo(t, s)
	for len(i.Artifacts) < 200 {
		i.Artifacts = append(i.Artifacts, i.Artifacts[0])
		i.Artifacts[len(i.Artifacts)-1].Statement = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), MaxStatement))
	}
	if _, err := i.Encode(); !errors.Is(err, ErrSize) {
		t.Fatalf("over the size: %v", err)
	}
}

func TestDecodeInfoMembers(t *testing.T) {
	s := keys()[1]
	build := Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA}
	decode := func(raw string) (Info, error) {
		b := build
		b.Info = Sum([]byte(raw))
		return DecodeInfo([]byte(raw), "acl", b)
	}
	head := `{"v":1,"name":"acl","version":"1.4.2","platform":"linux_amd64","body_hash":"` + hashA + `"`
	doc, wd := testStatements()
	ds, dsig := signedStatement(t, s, doc)
	ws, wsig := signedStatement(t, s, wd)
	signedBy := func(stmt, sig string) string { return `"statement":"` + stmt + `","signature":"` + sig + `"` }
	content := `"media_type":"` + doc.MediaType + `","href":"-/artifacts/acl/x","sha256":"` + hashB + `","size":81234`
	// no artifacts; unknown members
	i, err := decode(head + `,"built":{"at":"2026","by":null}}`)
	if err != nil || i.Artifacts != nil || i.Skipped != (Skipped{}) {
		t.Fatalf("bare: %+v %v", i, err)
	}
	// an artifact of a kind this reader does not know is answered (its reader passes it over)
	i, err = decode(head + `,"artifacts":[{"kind":"scorecard",` + content + `,` + signedBy(ds, dsig) + `,"rank":1}]}`)
	if err != nil || len(i.Artifacts) != 1 || i.Artifacts[0].Kind != "scorecard" || i.Artifacts[0].Size != 81234 || i.Skipped != (Skipped{}) {
		t.Fatalf("an unknown kind: %+v %v", i, err)
	}
	// an authentic withdrawal is never lost to its unsigned wrapper: whatever sits beside it,
	// whatever kind names it, the row is answered and its statement binds as a withdrawal
	for name, row := range map[string]string{
		"as written":                  `{"kind":"withdrawal",` + signedBy(ws, wsig) + `}`,
		"with a document's members":   `{"kind":"withdrawal",` + content + `,` + signedBy(ws, wsig) + `}`,
		"with members that are wrong": `{"kind":"withdrawal","href":"https://evil.example/x","size":"1","sha256":7,"media_type":null,` + signedBy(ws, wsig) + `}`,
		"listed as a report":          `{"kind":"report",` + content + `,` + signedBy(ws, wsig) + `}`,
		"listed as a report, no href": `{"kind":"report","media_type":"application/json",` + signedBy(ws, wsig) + `}`,
		"no kind":                     `{` + signedBy(ws, wsig) + `}`,
		"a kind that is no kind":      `{"kind":["Withdrawal"],` + signedBy(ws, wsig) + `}`,
	} {
		i, err := decode(head + `,"artifacts":[` + row + `]}`)
		if err != nil || len(i.Artifacts) != 1 {
			t.Errorf("a withdrawal %s: %+v %v", name, i, err)
			continue
		}
		if _, w, err := verified(t, i.Artifacts[0], i, s); err != nil || !w {
			t.Errorf("a withdrawal %s: %v %v", name, w, err)
		}
		if a := i.Artifacts[0]; a.Kind == KindWithdrawal && (a.Href != "" || a.Size != 0 || a.SHA256 != "" || a.MediaType != "" || i.Skipped != (Skipped{})) {
			t.Errorf("a withdrawal %s answers a document: %+v %+v", name, a, i.Skipped)
		}
	}
	// a document whose content is outside the grammar is kept as its statement and counted: it does
	// not bind, and nothing is fetched for it
	for name, row := range map[string]string{
		"href outside":  `{"kind":"report","media_type":"application/json","href":"../../secret","sha256":"` + hashB + `","size":5,` + signedBy(ds, dsig) + `}`,
		"size a string": `{"kind":"report","media_type":"application/json","href":"-/artifacts/acl/x","sha256":"` + hashB + `","size":"5",` + signedBy(ds, dsig) + `}`,
		"no content":    `{"kind":"report",` + signedBy(ds, dsig) + `}`,
		"a withdrawal's kind, a document's statement": `{"kind":"withdrawal",` + content + `,` + signedBy(ds, dsig) + `}`,
	} {
		i, err := decode(head + `,"artifacts":[` + row + `]}`)
		if err != nil || len(i.Artifacts) != 1 || i.Artifacts[0].Href != "" || i.Artifacts[0].Size != 0 {
			t.Errorf("%s: %+v %v", name, i, err)
			continue
		}
		if want := (Skipped{Artifacts: 1}); name != "a withdrawal's kind, a document's statement" && i.Skipped != want {
			t.Errorf("%s: %+v", name, i.Skipped)
		}
		if _, _, err := verified(t, i.Artifacts[0], i, s); err == nil {
			t.Errorf("%s: binds", name)
		}
	}
	// a row whose statement or signature does not decode is left out and counted; the rest stands
	i, err = decode(head + `,"artifacts":[
		{"kind":"report",` + content + `,"statement":"e30","signature":"AA=="},
		{"kind":"report",` + content + `,"statement":"e30=","signature":7},
		{"kind":"report",` + content + `,"signature":"AA=="},
		"report", null,
		{"kind":"withdrawal",` + signedBy(ws, wsig) + `}]}`)
	if err != nil || len(i.Artifacts) != 1 || i.Artifacts[0].Kind != KindWithdrawal || i.Skipped != (Skipped{Artifacts: 5}) {
		t.Fatalf("artifacts: %+v %v", i, err)
	}
	for name, raw := range map[string]string{"an object": `{}`, "null": `null`, "a string": `"none"`} {
		if i, err = decode(head + `,"artifacts":` + raw + `}`); err != nil || i.Artifacts != nil || i.Skipped != (Skipped{Members: 1}) {
			t.Errorf("artifacts %s: %+v %v", name, i, err)
		}
	}
	// a higher major answers the frozen members
	i, err = decode(strings.Replace(head, `"v":1`, `"v":2`, 1) + `,"artifacts":"elsewhere","more":null}`)
	if !errors.Is(err, ErrNewer) || i.V != 2 || i.Name != "acl" || i.BodyHash != hashA || i.Artifacts != nil || i.Skipped != (Skipped{}) {
		t.Fatalf("v 2: %+v %v", i, err)
	}
	// refused whole: a frozen member that is missing, of the wrong type or another build's
	for name, raw := range map[string]string{
		"no v":               `{"name":"acl","version":"1.4.2","platform":"linux_amd64","body_hash":"` + hashA + `"}`,
		"no body_hash":       `{"v":1,"name":"acl","version":"1.4.2","platform":"linux_amd64"}`,
		"a version a number": `{"v":1,"name":"acl","version":1,"platform":"linux_amd64","body_hash":"` + hashA + `"}`,
		"a platform null":    `{"v":1,"name":"acl","version":"1.4.2","platform":null,"body_hash":"` + hashA + `"}`,
		"a member twice":     head + `,"name":"acl"}`,
		"v 2, platform bad":  `{"v":2,"name":"acl","version":"1.4.2","platform":"Linux","body_hash":"` + hashA + `"}`,
		"v 2, no name":       `{"v":2,"version":"1.4.2","platform":"linux_amd64","body_hash":"` + hashA + `"}`,
	} {
		if got, err := decode(raw); !errors.Is(err, ErrMalformed) || got.V != 0 {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestPaths(t *testing.T) {
	if RootPath != "-/index.info.json" || PartPath("acl") != "-/index/acl.info.json" ||
		ArtifactPath("acl", hashA) != "-/artifacts/acl/"+hashA {
		t.Fatal("the files' places are the format's")
	}
	if err := CheckArtifactHref(ArtifactPath("acl", hashA)); err != nil {
		t.Fatal(err)
	}
	if err := CheckHref(PartPath("acl")); err != nil {
		t.Fatal(err)
	}
}

// The bounds an info shares with a statement are the statement's.
func TestStatementBounds(t *testing.T) {
	if statement.MaxSize != 16<<10 || statement.MaxIssuer != 400 || statement.MaxMediaType != 200 {
		t.Fatal("the statement's bounds moved")
	}
}
