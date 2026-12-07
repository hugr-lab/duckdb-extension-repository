package info

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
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

// keys are two channel keys; key3072 is a larger key, which is no channel key.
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
	return Root{V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z",
		Names: []RootName{{Name: "acl", SHA256: hashA}, {Name: "tresor", SHA256: hashB}}}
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
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(pub)))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatal(err)
	}
	key := parsed.(*rsa.PublicKey)
	fp := print(key)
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
	want := `{"issued_at":"2026-12-03T10:00:00Z","names":[{"name":"acl","sha256":"` + hashA + `"},{"name":"tresor","sha256":"` + hashB +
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
		got.Names[1] != r.Names[1] || got.Skipped != (Skipped{}) || !got.Complete() {
		t.Fatalf("read: %+v", got)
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
		"no names":    {V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z"},
		"empty lists": {V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z", Names: []RootName{}},
	} {
		payload, err := r.Payload()
		check(what, payload, err)
		file, err := SignRoot(context.Background(), s, payload)
		check(what, file, err)
		got, err := VerifyRoot(file, pins(s))
		if err != nil || got.Skipped != (Skipped{}) || !got.Complete() {
			t.Fatalf("%s read back: %+v %v", what, got, err)
		}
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
	i := Info{V: 1, Name: "acl", Version: "1", Platform: "p", BodyHash: hashA}
	data, err := i.Encode()
	check("an info", data, err)
	if got, err := DecodeInfo(data, "acl", Build{Version: "1", Platform: "p", BodyHash: hashA, Info: Sum(data)}); err != nil || got != i {
		t.Fatalf("an info read back: %+v %v", got, err)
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
	} {
		r := testRoot(t)
		change(&r)
		if _, err := r.Payload(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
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
		// the scheme under another domain, or under none, is not a root
		"another domain":         {signed(t, s, "kista-statement-v1\x00", payload, nil), pins(s), ErrSignature},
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
	// list all of its names; the issuers an earlier writer listed are a member this reader ignores
	r, err = verify(head+`"issuers":[{"issuer":"https://e.example","keys":[{"public_key":"AAAA"}]}],`+
		`"names":[{"name":"../etc","sha256":"`+hashA+`"},{"name":"acl","sha256":"`+hashA+`"},{"name":"bad_hash","sha256":"00"}],`+
		`"package_type":"duckdb_extension","v":1}`, nil)
	if err != nil || len(r.Names) != 1 || r.Names[0].Name != "acl" || r.Skipped != (Skipped{Names: 2}) || r.Complete() {
		t.Fatalf("skipped names: %+v %v", r, err)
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
	if again, err := Canonicalize(data); err != nil || !bytes.Equal(again, data) {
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

func testInfo() Info {
	return Info{V: 1, Name: "acl", Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA}
}

func TestInfoRoundTrip(t *testing.T) {
	i := testInfo()
	data, err := i.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Canonicalize(data); err != nil || !bytes.Equal(again, data) {
		t.Fatalf("an info is written in canonical form: %v", err)
	}
	build := Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Info: Sum(data)}
	if got, err := DecodeInfo(data, "acl", build); err != nil || got != i {
		t.Fatalf("read: %+v %v", got, err)
	}
	// the hash and the build bind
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
	for name, change := range map[string]func(*Info){
		"v":         func(i *Info) { i.V = 0 },
		"name":      func(i *Info) { i.Name = "" },
		"version":   func(i *Info) { i.Version = "." },
		"platform":  func(i *Info) { i.Platform = "linux-amd64" },
		"body_hash": func(i *Info) { i.BodyHash = "0" },
	} {
		i := testInfo()
		change(&i)
		if _, err := i.Encode(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDecodeInfoMembers(t *testing.T) {
	build := Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA}
	decode := func(raw string) (Info, error) {
		b := build
		b.Info = Sum([]byte(raw))
		return DecodeInfo([]byte(raw), "acl", b)
	}
	head := `{"v":1,"name":"acl","version":"1.4.2","platform":"linux_amd64","body_hash":"` + hashA + `"`
	// unknown members are ignored, the artifacts an earlier writer listed among them
	for name, raw := range map[string]string{
		"bare":            head + `}`,
		"unknown members": head + `,"built":{"at":"2026","by":null}}`,
		"artifacts":       head + `,"artifacts":[{"kind":"withdrawal","statement":"e30=","signature":"AA=="},"report",null]}`,
	} {
		if i, err := decode(raw); err != nil || i != testInfo() {
			t.Errorf("%s: %+v %v", name, i, err)
		}
	}
	// a higher major answers the frozen members
	i, err := decode(strings.Replace(head, `"v":1`, `"v":2`, 1) + `,"artifacts":"elsewhere","more":null}`)
	if !errors.Is(err, ErrNewer) || i.V != 2 || i.Name != "acl" || i.BodyHash != hashA {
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
