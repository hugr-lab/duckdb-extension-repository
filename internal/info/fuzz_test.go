package info

import (
	"crypto/rsa"
	"errors"
	"net/url"
	"path"
	"strings"
	"testing"
)

// An accepted href is a clean relative path of plain segments: joined to a prefix it stays under
// it, on the prefix's host.
func FuzzCheckHref(f *testing.F) {
	for _, s := range []string{"acl/1.4.2/v2.0.0/linux_amd64/acl.info.json", "-/artifacts/acl/" + hashA, "../x", "a//b", "https://e.example/x",
		"a/%2e%2e/b", `a\b`, "a?b", "a#b", "a:b", "", ".", "...", "a/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, h string) {
		if CheckHref(h) != nil {
			return
		}
		if len(h) > MaxHref || path.Clean(h) != h || path.IsAbs(h) || strings.ContainsAny(h, `%\:?#@ `) || strings.HasPrefix(h, "../") {
			t.Fatalf("accepted: %q", h)
		}
		const prefix = "https://repo.example/tenant/channel/"
		u, err := url.Parse(prefix + h)
		if err != nil || u.Host != "repo.example" || u.Path != "/tenant/channel/"+h || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			t.Fatalf("accepted %q leaves the prefix: %v %v", h, u, err)
		}
	})
}

// A reader never panics on a file, answers nothing of one it refuses, and what it answers of a
// part or an info without leaving anything out is a value a writer would write.
func FuzzVerifyRoot(f *testing.F) {
	f.Add([]byte(`{"payload":"e30=","key":"sha256:` + hashA + `","signature":"AA=="}`))
	f.Add([]byte(`{"payload":7}`))
	f.Fuzz(func(t *testing.T, file []byte) {
		r, err := VerifyRoot(file, map[string]*rsa.PublicKey{"sha256:" + hashA: {}})
		if err == nil || r.V != 0 || r.Names != nil || r.Complete() {
			t.Fatalf("a root nobody signed: %+v %v", r, err)
		}
	})
}

func FuzzDecodePart(f *testing.F) {
	p, _ := testPart().Encode()
	f.Add(p)
	f.Add([]byte(`{"v":2,"name":"acl","revoked":[{"version":"1","platform":"p","body_hash":"` + hashA + `","state":"x","reason":{}}]}`))
	f.Add([]byte(`{"v":1,"name":"acl","revoked":[],"builds":[{"info":7}],"icon":null,"meta":[]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := DecodePart(data, RootName{Name: "acl", SHA256: Sum(data)})
		if err != nil && !errors.Is(err, ErrNewer) {
			if p.V != 0 || p.Revoked != nil {
				t.Fatalf("a refused part answers: %+v", p)
			}
			return
		}
		if p.Name != "acl" {
			t.Fatalf("another name's part: %+v", p)
		}
		for i := range p.Revoked {
			if !stateRE.MatchString(p.Revoked[i].State) {
				p.Revoked[i].State = "yanked" // a reader takes any state; a writer words its own
			}
		}
		if p.V = Major; err == nil {
			if _, err := p.Encode(); err != nil && !errors.Is(err, ErrSize) {
				t.Fatalf("what a reader answers a writer would not write: %v\n%s", err, data)
			}
		}
	})
}

func FuzzDecodeInfo(f *testing.F) {
	f.Add([]byte(`{"v":1,"name":"acl","version":"1","platform":"p","body_hash":"` + hashA + `","artifacts":[{"kind":"withdrawal","statement":"e30=","signature":"AA=="}]}`))
	f.Add([]byte(`{"v":1,"name":"acl","version":"1","platform":"p","body_hash":"` + hashA + `","artifacts":[{"kind":"report","href":"../x","size":"1","statement":"e30=","signature":"AA=="},7]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		i, err := DecodeInfo(data, "acl", Build{Version: "1", Platform: "p", BodyHash: hashA, Info: Sum(data)})
		if err != nil {
			if !errors.Is(err, ErrNewer) && i.V != 0 {
				t.Fatalf("a refused info answers: %+v", i)
			}
			return
		}
		for _, a := range i.Artifacts {
			if _, _, err := a.Signed(); err != nil {
				t.Fatalf("an artifact whose statement does not decode: %+v", a)
			}
			if a.Href != "" && a.document() != nil {
				t.Fatalf("a document outside the grammar: %+v", a)
			}
		}
	})
}
