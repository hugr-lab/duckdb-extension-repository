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
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
)

// testSigner is a channel key in memory.
type testSigner struct{ key *rsa.PrivateKey }

func (s testSigner) Sign(_ context.Context, h extfile.BodyHash) ([]byte, error) {
	return rsa.SignPKCS1v15(nil, s.key, crypto.SHA256, h[:])
}
func (s testSigner) Public() *rsa.PublicKey { return &s.key.PublicKey }
func (s testSigner) ID() string             { return "test" }

var keys = sync.OnceValue(func() [2]testSigner {
	var out [2]testSigner
	for i := range out {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		out[i] = testSigner{k}
	}
	return out
})

func pins(s ...testSigner) map[string]*rsa.PublicKey {
	m := map[string]*rsa.PublicKey{}
	for _, k := range s {
		m[extfile.Fingerprint(k.Public())] = k.Public()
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
	m := map[string]any{"payload": base64.StdEncoding.EncodeToString(payload), "key": extfile.Fingerprint(s.Public()),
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
	// the wrapper is the three members, and the same bytes every time (PKCS#1 v1.5 is deterministic)
	var w map[string]string
	if err := json.Unmarshal(file, &w); err != nil || len(w) != 3 || w["key"] != extfile.Fingerprint(s.Public()) {
		t.Fatalf("wrapper: %v %v", w, err)
	}
	if got, _ := base64.StdEncoding.DecodeString(w["payload"]); !bytes.Equal(got, payload) {
		t.Fatal("the wrapper carries the payload's exact bytes")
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
		got.Names[1] != r.Names[1] || len(got.Issuers) != 1 || got.Skipped != 0 {
		t.Fatalf("read: %+v", got)
	}
	ks, unread := got.Issuers[0].PublicKeys()
	if unread != 0 || len(ks) != 1 || ks[extfile.Fingerprint(keys()[1].Public())] == nil {
		t.Fatalf("the reader computes the issuer's key's fingerprint itself: %v %d", ks, unread)
	}
	// an empty channel's root, and a partial one
	empty := Root{V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z", Partial: true}
	if payload, err = empty.Payload(); err != nil || string(payload) !=
		`{"issued_at":"2026-12-03T10:00:00Z","names":[],"package_type":"duckdb_extension","partial":true,"v":1}` {
		t.Fatalf("empty: %s %v", payload, err)
	}
	file, _ = SignRoot(context.Background(), s, payload)
	if got, err = VerifyRoot(file, pins(s)); err != nil || !got.Partial || got.Names == nil || len(got.Names) != 0 {
		t.Fatalf("empty: %+v %v", got, err)
	}
}

func TestRootPayloadRefuses(t *testing.T) {
	for name, change := range map[string]func(*Root){
		"v 0":                func(r *Root) { r.V = 0 },
		"v 2":                func(r *Root) { r.V = 2 },
		"package type":       func(r *Root) { r.PackageType = "DuckDB" },
		"no package type":    func(r *Root) { r.PackageType = "" },
		"issued_at":          func(r *Root) { r.IssuedAt = "yesterday" },
		"name grammar":       func(r *Root) { r.Names[0].Name = "../acl" },
		"hash":               func(r *Root) { r.Names[0].SHA256 = strings.Repeat("A", 64) },
		"name twice":         func(r *Root) { r.Names[1].Name = "acl" },
		"issuer empty":       func(r *Root) { r.Issuers[0].Issuer = "" },
		"issuer long":        func(r *Root) { r.Issuers[0].Issuer = strings.Repeat("x", 401) },
		"issuer twice":       func(r *Root) { r.Issuers = append(r.Issuers, r.Issuers[0]) },
		"issuer key":         func(r *Root) { r.Issuers[0].Keys[0].PublicKey = "AAAA" },
		"issuer key base64":  func(r *Root) { r.Issuers[0].Keys[0].PublicKey = "not base64" },
		"issuer key padding": func(r *Root) { r.Issuers[0].Keys[0].PublicKey += "\n" },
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
	for name, c := range map[string]struct {
		file []byte
		pins map[string]*rsa.PublicKey
		want error
	}{
		"empty":              {nil, pins(s), ErrSize},
		"over the size":      {append(bytes.Repeat([]byte(" "), MaxSize), good...), pins(s), ErrSize},
		"not JSON":           {[]byte("payload"), pins(s), ErrSignature},
		"an array":           {[]byte(`[]`), pins(s), ErrSignature},
		"no payload":         {wrap(func(m map[string]any) { delete(m, "payload") }), pins(s), ErrSignature},
		"no key":             {wrap(func(m map[string]any) { delete(m, "key") }), pins(s), ErrSignature},
		"no signature":       {wrap(func(m map[string]any) { delete(m, "signature") }), pins(s), ErrSignature},
		"payload a number":   {wrap(func(m map[string]any) { m["payload"] = 1 }), pins(s), ErrSignature},
		"payload null":       {wrap(func(m map[string]any) { m["payload"] = nil }), pins(s), ErrSignature},
		"payload not base64": {wrap(func(m map[string]any) { m["payload"] = "{}" }), pins(s), ErrSignature},
		"payload empty":      {wrap(func(m map[string]any) { m["payload"] = "" }), pins(s), ErrSignature},
		"url-safe base64": {wrap(func(m map[string]any) {
			m["signature"] = strings.NewReplacer("+", "-", "/", "_").Replace(m["signature"].(string)) + "-"
		}), pins(s), ErrSignature},
		"key not a print":    {wrap(func(m map[string]any) { m["key"] = "the channel's key" }), pins(s), ErrSignature},
		"Payload beside it":  {wrap(func(m map[string]any) { m["Payload"] = b64(tampered) }), pins(s), ErrSignature},
		"tampered payload":   {wrap(func(m map[string]any) { m["payload"] = b64(tampered) }), pins(s), ErrSignature},
		"tampered signature": {wrap(func(m map[string]any) { m["signature"] = b64(bytes.Repeat([]byte{1}, 256)) }), pins(s), ErrSignature},
		"short signature":    {wrap(func(m map[string]any) { m["signature"] = b64([]byte{1, 2, 3}) }), pins(s), ErrSignature},
		"another key's name": {wrap(func(m map[string]any) { m["key"] = extfile.Fingerprint(other.Public()) }), pins(s, other), ErrSignature},
		"not pinned":         {good, pins(other), ErrSignature},
		"no pins":            {good, nil, ErrSignature},
		// the statement's scheme under the statement's domain, or under none, is not a root
		"the statement's domain": {signed(t, s, attachment.StatementDomain, payload, nil), pins(s), ErrSignature},
		"no domain":              {signed(t, s, "", payload, nil), pins(s), ErrSignature},
		"not canonical":          {signed(t, s, Domain, spaced, nil), pins(s), ErrSignature},
		"a fraction":             {signed(t, s, Domain, fraction, nil), pins(s), ErrSignature},
	} {
		got, err := VerifyRoot(c.file, c.pins)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if got.V != 0 || got.Names != nil {
			t.Errorf("%s: nothing of an unverified root is answered: %+v", name, got)
		}
	}
	// a key that is not pinned is named, so its upstream can show it
	var unpinned *UnpinnedError
	if _, err := VerifyRoot(good, pins(other)); !errors.As(err, &unpinned) || unpinned.Key != extfile.Fingerprint(s.Public()) {
		t.Fatalf("unpinned: %v", err)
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
	// unknown members are ignored: in the wrapper, in the payload and in a name's row (spec 0046)
	r, err := verify(head+`"later":{"a":[1,"x",true]},"names":[{"name":"acl","popularity":7,"sha256":"`+hashA+
		`"}],"package_type":"duckdb_extension","v":1}`, map[string]any{"note": "added later", "more": []int{1}})
	if err != nil || len(r.Names) != 1 || r.Names[0].Name != "acl" {
		t.Fatalf("unknown members: %+v %v", r, err)
	}
	// one name outside the grammar is left out and counted, the rest is read; an unreadable issuer's
	// key leaves the issuer's others
	k, _ := IssuerKeyOf(keys()[1].Public())
	r, err = verify(head+`"issuers":[{"issuer":"https://e.example","keys":[{"public_key":"AAAA"},{"public_key":"`+k.PublicKey+
		`"}]}],"names":[{"name":"../etc","sha256":"`+hashA+`"},{"name":"acl","sha256":"`+hashA+`"},{"name":"bad_hash","sha256":"00"}],`+
		`"package_type":"duckdb_extension","v":1}`, nil)
	if err != nil || len(r.Names) != 1 || r.Names[0].Name != "acl" || r.Skipped != 2 {
		t.Fatalf("skipped names: %+v %v", r, err)
	}
	if ks, unread := r.Issuers[0].PublicKeys(); len(ks) != 1 || unread != 1 {
		t.Fatalf("issuer keys: %d %d", len(ks), unread)
	}
	// a root of a higher major answers its frozen members only
	r, err = verify(`{"names":[{"name":"acl","sha256":"`+hashA+`"},{"name":"UPPER","sha256":"`+hashA+
		`"}],"package_type":7,"shape":"new","v":2}`, nil)
	if !errors.Is(err, ErrNewer) || r.V != 2 || len(r.Names) != 1 || r.Names[0].Name != "acl" || r.Skipped != 1 || r.PackageType != "" {
		t.Fatalf("v 2: %+v %v", r, err)
	}
	for name, payload := range map[string]string{
		"not an object":        `[1]`,
		"no v":                 head + `"names":[],"package_type":"duckdb_extension"}`,
		"v 0":                  head + `"names":[],"package_type":"duckdb_extension","v":0}`,
		"v a string":           head + `"names":[],"package_type":"duckdb_extension","v":"1"}`,
		"no names":             head + `"package_type":"duckdb_extension","v":1}`,
		"names an object":      head + `"names":{},"package_type":"duckdb_extension","v":1}`,
		"a name a number":      head + `"names":[{"name":1,"sha256":"` + hashA + `"}],"package_type":"duckdb_extension","v":1}`,
		"a row a string":       head + `"names":["acl"],"package_type":"duckdb_extension","v":1}`,
		"a name twice":         head + `"names":[{"name":"acl","sha256":"` + hashA + `"},{"name":"acl","sha256":"` + hashB + `"}],"package_type":"duckdb_extension","v":1}`,
		"a null":               head + `"names":[],"package_type":"duckdb_extension","partial":null,"v":1}`,
		"a null, unknown":      head + `"later":[{"x":null}],"names":[],"package_type":"duckdb_extension","v":1}`,
		"a member in capitals": `{"Names":[],"issued_at":"2026-12-03T10:00:00Z","names":[],"package_type":"duckdb_extension","v":1}`,
		"no package type":      head + `"names":[],"v":1}`,
		"package type":         head + `"names":[],"package_type":"Duck DB","v":1}`,
		"issued_at":            `{"issued_at":"3 December","names":[],"package_type":"duckdb_extension","v":1}`,
		"partial a string":     head + `"names":[],"package_type":"duckdb_extension","partial":"yes","v":1}`,
		"issuers an object":    head + `"issuers":{},"names":[],"package_type":"duckdb_extension","v":1}`,
		"an issuer empty":      head + `"issuers":[{"issuer":"","keys":[]}],"names":[],"package_type":"duckdb_extension","v":1}`,
		"an issuer twice":      head + `"issuers":[{"issuer":"a","keys":[]},{"issuer":"a","keys":[]}],"names":[],"package_type":"duckdb_extension","v":1}`,
		"v 2 without names":    `{"v":2}`,
		"v 2, a name twice":    `{"names":[{"name":"acl","sha256":"` + hashA + `"},{"name":"acl","sha256":"` + hashA + `"}],"v":2}`,
		"v 2, names a string":  `{"names":"all","v":2}`,
	} {
		if got, err := verify(payload, nil); !errors.Is(err, ErrMalformed) || got.V != 0 {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestIssuerKey(t *testing.T) {
	// RSA of at least 2,048 bits; nothing else
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	if k, err := IssuerKeyOf(&small.PublicKey); err != nil {
		t.Fatal(err)
	} else if _, _, err := k.Parse(); err == nil {
		t.Fatal("a 1024-bit key is refused")
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&ec.PublicKey)
	if _, _, err := (IssuerKey{PublicKey: base64.StdEncoding.EncodeToString(der)}).Parse(); err == nil {
		t.Fatal("a key that is not RSA is refused")
	}
	pub := keys()[0].Public()
	k, _ := IssuerKeyOf(pub)
	got, fp, err := k.Parse()
	if err != nil || !got.Equal(pub) || fp != extfile.Fingerprint(pub) {
		t.Fatalf("parse: %v %s", err, fp)
	}
}

func TestSignRootSize(t *testing.T) {
	// a payload that fits by itself, but not base64 in its wrapper, is never served
	big := []byte(`{"pad":"` + strings.Repeat("x", MaxSize-100) + `"}`)
	if _, err := SignRoot(context.Background(), keys()[0], big); !errors.Is(err, ErrSize) {
		t.Fatalf("a root file over the size: %v", err)
	}
	r := Root{V: 1, PackageType: "duckdb_extension", IssuedAt: "2026-12-03T10:00:00Z"}
	for i := 0; len(r.Names) < 70000; i++ {
		r.Names = append(r.Names, RootName{Name: "n" + strings.Repeat("0", 5) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) +
			string(rune('a'+i/676%26)) + string(rune('a'+i/17576%26)), SHA256: hashA})
	}
	if _, err := r.Payload(); !errors.Is(err, ErrSize) {
		t.Fatalf("a payload over the size: %v", err)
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
	if again, err := attachment.Canonicalize(data); err != nil || !bytes.Equal(again, data) {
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
		len(got.Builds) != 2 || got.Builds[0] != p.Builds[0] || got.Builds[1] != p.Builds[1] || got.Skipped != 0 {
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
	} {
		p := testPart()
		change(&p)
		if _, err := p.Encode(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a part that cannot fit is not written: its writer cuts builds, never revoked rows
	p := Part{V: 1, Name: "acl"}
	for i := 0; i < 30000; i++ {
		p.Revoked = append(p.Revoked, Revoked{Version: "1.0.0", Platform: "linux_amd64", BodyHash: hashA, State: "yanked",
			Reason: strings.Repeat("r", 100)})
	}
	if _, err := p.Encode(); !errors.Is(err, ErrSize) {
		t.Fatalf("over the size: %v", err)
	}
}

func decodePart(raw string) (Part, error) {
	return DecodePart([]byte(raw), RootName{Name: "acl", SHA256: Sum([]byte(raw))})
}

func TestDecodePartMembers(t *testing.T) {
	// plain JSON, not canonical: whitespace and any member order; unknown members ignored at every
	// depth; a state this reader does not know is answered as written
	p, err := decodePart(` { "v": 1, "name": "acl", "downloads": {"week": 12},
		"revoked": [ {"version": "1.0.0", "platform": "linux_amd64", "body_hash": "` + hashA + `", "state": "recalled", "reason": "r", "since": "2026"} ],
		"meta": {"summary": "s", "keywords": ["a"]},
		"builds": [ {"version": "1.0.1", "platform": "linux_amd64", "body_hash": "` + hashB + `", "size": 10} ] }`)
	if err != nil || len(p.Revoked) != 1 || p.Revoked[0].State != "recalled" || p.Meta.Summary != "s" || len(p.Builds) != 1 || p.Skipped != 0 {
		t.Fatalf("tolerant: %+v %v", p, err)
	}
	// one item out of its grammar is left out and counted; the rest is read
	p, err = decodePart(`{"v":1,"name":"acl","revoked":[
		{"version":"../x","platform":"linux_amd64","body_hash":"` + hashA + `","state":"yanked"},
		{"version":"1.0.0","platform":"linux_amd64","body_hash":"` + hashA + `","state":"blocked"}],
		"icon":{"href":"https://evil.example/icon","sha256":"` + hashA + `","size":10},
		"builds":[
		{"version":"1.0.1","platform":"WASM","body_hash":"` + hashB + `"},
		{"version":"1.0.1","platform":"linux_amd64","body_hash":"` + hashB + `","info":"` + hashA + `","href":"//evil.example/acl.info.json"},
		{"version":"1.0.1","platform":"osx_arm64","body_hash":"` + hashB + `","info":"` + hashA + `","href":"acl/1.0.1/v2.0.0/osx_arm64/acl.info.json"}]}`)
	if err != nil || p.Skipped != 4 || len(p.Revoked) != 1 || p.Revoked[0].State != "blocked" || p.Icon != nil || len(p.Builds) != 2 ||
		p.Builds[0].Info != "" || p.Builds[0].Href != "" || p.Builds[1].Info != hashA {
		t.Fatalf("skipped: %+v %v", p, err)
	}
	// a higher major answers the frozen members: its revocations still read
	p, err = decodePart(`{"v":2,"name":"acl","revoked":[{"version":"1.0.0","platform":"linux_amd64","body_hash":"` + hashA +
		`","state":"blocked","reason":"r"}],"meta":"moved","builds":{"shape":"new"}}`)
	if !errors.Is(err, ErrNewer) || p.V != 2 || p.Name != "acl" || len(p.Revoked) != 1 || p.Meta != nil || p.Builds != nil {
		t.Fatalf("v 2: %+v %v", p, err)
	}
	for name, raw := range map[string]string{
		"not JSON":             `v1`,
		"an array":             `[]`,
		"two objects":          `{"v":1,"name":"acl","revoked":[]} {"v":1}`,
		"not UTF-8":            "{\"v\":1,\"name\":\"acl\",\"revoked\":[],\"x\":\"\xff\"}",
		"no v":                 `{"name":"acl","revoked":[]}`,
		"v a fraction":         `{"v":1.5,"name":"acl","revoked":[]}`,
		"v negative":           `{"v":-1,"name":"acl","revoked":[]}`,
		"no name":              `{"v":1,"revoked":[]}`,
		"no revoked":           `{"v":1,"name":"acl"}`,
		"revoked null":         `{"v":1,"name":"acl","revoked":null}`,
		"revoked an object":    `{"v":1,"name":"acl","revoked":{}}`,
		"a row a string":       `{"v":1,"name":"acl","revoked":["1.0.0"]}`,
		"a state a number":     `{"v":1,"name":"acl","revoked":[{"version":"1","platform":"p","body_hash":"` + hashA + `","state":3}]}`,
		"meta a string":        `{"v":1,"name":"acl","revoked":[],"meta":"text"}`,
		"a summary a number":   `{"v":1,"name":"acl","revoked":[],"meta":{"summary":1}}`,
		"icon size a string":   `{"v":1,"name":"acl","revoked":[],"icon":{"href":"-/artifacts/acl/x","sha256":"` + hashA + `","size":"10"}}`,
		"icon size a float":    `{"v":1,"name":"acl","revoked":[],"icon":{"href":"-/artifacts/acl/x","sha256":"` + hashA + `","size":1.5}}`,
		"builds an object":     `{"v":1,"name":"acl","revoked":[],"builds":{}}`,
		"a member twice":       `{"v":1,"name":"acl","name":"acl","revoked":[]}`,
		"a member in capitals": `{"v":1,"name":"acl","Name":"tresor","revoked":[]}`,
		"a long member name":   `{"v":1,"name":"acl","revoked":[],"` + strings.Repeat("m", 65) + `":1}`,
		"v 2 without revoked":  `{"v":2,"name":"acl"}`,
		"v 2, name a number":   `{"v":2,"name":7,"revoked":[]}`,
	} {
		if got, err := decodePart(raw); !errors.Is(err, ErrMalformed) || got.V != 0 {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

// statement is a statement's bytes and signature in base64, as an info carries them.
func statement(t *testing.T, st attachment.Statement) (string, string) {
	t.Helper()
	b, err := st.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	sig, err := attachment.Sign(context.Background(), keys()[1], b)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b), base64.StdEncoding.EncodeToString(sig)
}

func testStatements() (doc, withdrawal attachment.Statement) {
	fp := extfile.Fingerprint(keys()[1].Public())
	doc = attachment.Statement{Issuer: "https://kista.example/api/v1/tenants/acme", Key: fp, IssuerID: "d1", Seq: 2, BodyHash: hashA,
		Kind: "report", MediaType: "application/vnd.kista.report+json", ContentHash: hashB, Size: 81234, Title: "Report", Origin: "tenant",
		IssuedAt: "2026-12-03T10:00:00Z", Audience: "readers"}
	withdrawal = attachment.Statement{Issuer: doc.Issuer, Key: fp, IssuerID: "d0", Seq: 3, BodyHash: hashA,
		IssuedAt: "2026-12-03T10:00:00Z", Withdrawn: true}
	return doc, withdrawal
}

func testInfo(t *testing.T) Info {
	doc, wd := testStatements()
	ds, dsig := statement(t, doc)
	ws, wsig := statement(t, wd)
	return Info{V: 1, Name: "acl", Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Artifacts: []Artifact{
		{Kind: KindWithdrawal, Statement: ws, Signature: wsig},
		{Kind: "report", MediaType: doc.MediaType, Href: ArtifactPath("acl", hashB), SHA256: hashB, Size: 81234, Statement: ds, Signature: dsig}}}
}

func TestInfoRoundTrip(t *testing.T) {
	i := testInfo(t)
	build := Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA, Href: "acl/1.4.2/v2.0.0/linux_amd64/acl.info.json"}
	data, err := i.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := attachment.Canonicalize(data); err != nil || !bytes.Equal(again, data) {
		t.Fatalf("an info is written in canonical form: %v", err)
	}
	build.Info = Sum(data)
	got, err := DecodeInfo(data, "acl", build)
	if err != nil || len(got.Artifacts) != 2 || got.Artifacts[0] != i.Artifacts[0] || got.Artifacts[1] != i.Artifacts[1] || got.Skipped != 0 {
		t.Fatalf("read: %+v %v", got, err)
	}
	// each statement verifies by the issuer's key, unchanged, and is the artifact's and the info's
	doc, _ := testStatements()
	for n, a := range got.Artifacts {
		stmt, sig, err := a.Signed()
		if err != nil {
			t.Fatal(err)
		}
		st, err := attachment.Verify(stmt, sig, pins(keys()[1]))
		if err != nil {
			t.Fatalf("artifact %d: %v", n, err)
		}
		if err := a.Bind(got, st); err != nil {
			t.Fatalf("artifact %d: %v", n, err)
		}
		if a.Withdrawal() != (n == 0) {
			t.Fatalf("artifact %d: withdrawal %v", n, a.Withdrawal())
		}
		// the binding: another build's info, a withdrawal listed as a document and the reverse, a
		// document that is not the statement's
		other := got
		other.BodyHash = hashB
		if a.Bind(other, st) == nil {
			t.Fatalf("artifact %d: a statement about another build", n)
		}
		flipped := a
		if flipped.Kind = "report"; a.Kind == "report" {
			flipped.Kind = KindWithdrawal
		}
		if flipped.Bind(got, st) == nil {
			t.Fatalf("artifact %d: a withdrawal is a withdrawal", n)
		}
	}
	a := got.Artifacts[1]
	for name, change := range map[string]func(*Artifact){
		"hash":       func(a *Artifact) { a.SHA256 = hashA },
		"size":       func(a *Artifact) { a.Size++ },
		"kind":       func(a *Artifact) { a.Kind = "sbom" },
		"media type": func(a *Artifact) { a.MediaType = "text/html" },
	} {
		x := a
		change(&x)
		if x.Bind(got, doc) == nil {
			t.Errorf("%s: a document that is not its statement's is bound", name)
		}
	}
	// a statement of a higher major answers its frozen members only: bound by its build
	if err := a.Bind(got, attachment.Statement{V: 2, BodyHash: hashA}); err != nil {
		t.Fatalf("a v 2 statement: %v", err)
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
	long := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), MaxStatement+1))
	for name, change := range map[string]func(*Info){
		"v":                     func(i *Info) { i.V = 0 },
		"name":                  func(i *Info) { i.Name = "" },
		"version":               func(i *Info) { i.Version = "." },
		"platform":              func(i *Info) { i.Platform = "linux-amd64" },
		"body_hash":             func(i *Info) { i.BodyHash = "0" },
		"kind":                  func(i *Info) { i.Artifacts[1].Kind = "Report" },
		"media type":            func(i *Info) { i.Artifacts[1].MediaType = "" },
		"media type long":       func(i *Info) { i.Artifacts[1].MediaType = strings.Repeat("m", 201) },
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
		"a withdrawal's document": func(i *Info) { i.Artifacts[0].Href = ArtifactPath("acl", hashB) },
		"a withdrawal's size":     func(i *Info) { i.Artifacts[0].Size = 1 },
	} {
		i := testInfo(t)
		change(&i)
		if _, err := i.Encode(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a statement of exactly the format's size is carried
	i := testInfo(t)
	i.Artifacts[1].Statement = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), MaxStatement))
	if _, err := i.Encode(); err != nil {
		t.Fatalf("a 16 KiB statement: %v", err)
	}
	// an info that cannot fit is not written: its writer cuts documents, never withdrawals
	i = testInfo(t)
	for len(i.Artifacts) < 400 {
		i.Artifacts = append(i.Artifacts, i.Artifacts[0])
		i.Artifacts[len(i.Artifacts)-1].Statement = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), MaxStatement))
	}
	if _, err := i.Encode(); !errors.Is(err, ErrSize) {
		t.Fatalf("over the size: %v", err)
	}
}

func TestDecodeInfoMembers(t *testing.T) {
	build := Build{Version: "1.4.2", Platform: "linux_amd64", BodyHash: hashA}
	decode := func(raw string) (Info, error) {
		b := build
		b.Info = Sum([]byte(raw))
		return DecodeInfo([]byte(raw), "acl", b)
	}
	const head = `{"v":1,"name":"acl","version":"1.4.2","platform":"linux_amd64","body_hash":"` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `"`
	// no artifacts; unknown members; an artifact of a kind this reader does not know is answered (its
	// reader skips and counts it); one outside the grammar is left out and counted
	i, err := decode(head + `}`)
	if err != nil || i.Artifacts != nil {
		t.Fatalf("bare: %+v %v", i, err)
	}
	i, err = decode(head + `,"built":{"at":"2026"},"artifacts":[
		{"kind":"scorecard","media_type":"application/json","href":"-/artifacts/acl/x","sha256":"` + hashB + `","size":5,"statement":"e30=","signature":"AA==","rank":1},
		{"kind":"report","media_type":"application/json","href":"../../secret","sha256":"` + hashB + `","size":5,"statement":"e30=","signature":"AA=="},
		{"kind":"report","media_type":"application/json","href":"-/artifacts/acl/x","sha256":"` + hashB + `","size":5,"statement":"e30","signature":"AA=="},
		{"kind":"withdrawal","statement":"e30=","signature":"AA=="}]}`)
	if err != nil || len(i.Artifacts) != 2 || i.Artifacts[0].Kind != "scorecard" || !i.Artifacts[1].Withdrawal() || i.Skipped != 2 {
		t.Fatalf("artifacts: %+v %v", i, err)
	}
	// a higher major answers the frozen members
	i, err = decode(head[:5] + `2` + head[6:] + `,"artifacts":"elsewhere"}`)
	if !errors.Is(err, ErrNewer) || i.V != 2 || i.Name != "acl" || i.BodyHash != hashA || i.Artifacts != nil {
		t.Fatalf("v 2: %+v %v", i, err)
	}
	for name, raw := range map[string]string{
		"no v":                 `{"name":"acl","version":"1.4.2","platform":"linux_amd64","body_hash":"` + hashA + `"}`,
		"no body_hash":         `{"v":1,"name":"acl","version":"1.4.2","platform":"linux_amd64"}`,
		"a version a number":   `{"v":1,"name":"acl","version":1,"platform":"linux_amd64","body_hash":"` + hashA + `"}`,
		"artifacts an object":  head + `,"artifacts":{}}`,
		"an artifact a string": head + `,"artifacts":["report"]}`,
		"a size a string":      head + `,"artifacts":[{"kind":"report","size":"5","statement":"e30=","signature":"AA=="}]}`,
		"a null":               head + `,"artifacts":[{"kind":"withdrawal","statement":"e30=","signature":"AA==","href":null}]}`,
		"v 2, platform bad":    `{"v":2,"name":"acl","version":"1.4.2","platform":"Linux","body_hash":"` + hashA + `"}`,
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
