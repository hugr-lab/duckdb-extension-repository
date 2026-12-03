package release_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0050: a link is an absolute https URL without credentials, written in ASCII.
func TestCheckURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "",
		"   ":                        "",
		" https://docs.example/acl ": "https://docs.example/acl",
		"https://duckdb.org/community_extensions/extensions/acl": "https://duckdb.org/community_extensions/extensions/acl",
		"https://github.com/hugr-lab/duckdb-acl":                 "https://github.com/hugr-lab/duckdb-acl",
		"https://example.com":                                    "https://example.com",
		"https://example.com:8443/a/b?x=1&y=%20#top":             "https://example.com:8443/a/b?x=1&y=%20#top",
		"https://xn--bcher-kva.example/":                         "https://xn--bcher-kva.example/", // an internationalised host, in ASCII
		"https://192.0.2.1/docs":                                 "https://192.0.2.1/docs",
		"https://Example.COM/Docs":                               "https://Example.COM/Docs", // kept as written
		"https://example.com/@scope/pkg":                         "https://example.com/@scope/pkg",
		"https://example.com/" + strings.Repeat("p", 380):        "https://example.com/" + strings.Repeat("p", 380), // 400 bytes
	} {
		if got, err := release.CheckURL("docs", in, 400); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for name, in := range map[string]string{
		"http":                    "http://docs.example/acl",
		"no scheme":               "docs.example/acl",
		"a relative path":         "/docs/acl",
		"scheme-relative":         "//docs.example/acl",
		"another scheme":          "ftp://docs.example/acl",
		"javascript":              "javascript:alert(1)",
		"data":                    "data:text/html,<script>alert(1)</script>",
		"HTTPS in capitals":       "HTTPS://docs.example/acl",
		"https without slashes":   "https:docs.example/acl",
		"no host":                 "https:///docs",
		"a user":                  "https://user@docs.example/acl",
		"a user and a password":   "https://user:secret@docs.example/acl",
		"an empty user":           "https://@docs.example/acl",
		"a host that is a user":   "https://docs.example@evil.example/",
		"a bad port":              "https://docs.example:port/",
		"an IPv6 literal":         "https://[2001:db8::1]/docs",
		"a host with underscore":  "https://docs_site.example/",
		"a host that ends on dot": "https://docs.example./",
		"a host of a hyphen":      "https://-.example/",
		"a non-ASCII host":        "https://b\u00FCcher.example/",
		"a homograph host":        "https://ex\u0430mple.com/", // a Cyrillic a
		"a non-ASCII path":        "https://docs.example/\u00FCber",
		"a space":                 "https://docs.example/a b",
		"a tab":                   "https://docs.example/a\tb",
		"a newline":               "https://docs.example/a\nb",
		"a control":               "https://docs.example/\x1b[0m",
		"a backslash":             `https://docs.example\@evil.example/`,
		"a quote":                 `https://docs.example/"onmouseover="x`,
		"an angle bracket":        "https://docs.example/<script>",
		"a bad escape":            "https://docs.example/%zz",
		"a right-to-left mark":    "https://docs.example/\u200Fgpj.exe",
		"invalid UTF-8":           "https://docs.example/\xff",
		"401 bytes":               "https://example.com/" + strings.Repeat("p", 381),
	} {
		if got, err := release.CheckURL("docs", in, 400); !errors.Is(err, store.ErrInvalid) || got != "" || !strings.Contains(err.Error(), "docs is an absolute https URL") {
			t.Errorf("%s accepted: %q %v", name, got, err)
		}
	}
	// the length is the setting's (metadata.url_max), in bytes
	if _, err := release.CheckURL("homepage", "https://example.com/"+strings.Repeat("p", 381), 401); err != nil {
		t.Errorf("401 bytes of 401: %v", err)
	}
	if _, err := release.CheckURL("homepage", "https://example.com/", 16); !errors.Is(err, store.ErrInvalid) ||
		!strings.Contains(err.Error(), "homepage") || !strings.Contains(err.Error(), "at most 16 bytes (this one has 20)") {
		t.Errorf("20 bytes of 16: %v", err)
	}
}

// Spec 0050: the licence text is plain text under the summary's character rules, with a length of
// its own; it is not read as an SPDX identifier.
func TestCheckLicense(t *testing.T) {
	for in, want := range map[string]string{
		"":                                "",
		"  ":                              "",
		" Apache-2.0 ":                    "Apache-2.0",
		"MIT OR Apache-2.0":               "MIT OR Apache-2.0",
		"Proprietary (see the vendor)":    "Proprietary (see the vendor)",
		"Licence g\u00E9n\u00E9rale":      "Licence g\u00E9n\u00E9rale",
		"Cafe\u0301":                      "Caf\u00E9", // NFC
		strings.Repeat("\U0001F4DC", 100): strings.Repeat("\U0001F4DC", 100),
	} {
		if got, err := release.CheckLicense(in, 100); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for name, in := range map[string]string{
		"101 characters":   strings.Repeat("x", 101),
		"a newline":        "MIT\nApache-2.0",
		"a tab":            "MIT\tApache-2.0",
		"RLO (bidi)":       "MIT\u202Etxt",
		"zero width space": "M\u200BIT",
		"a filler":         "M\u3164IT",
		"no-break space":   "MIT\u00A0License",
		"five marks":       "q\u0301\u0302\u0303\u0304\u0305",
		"invalid UTF-8":    "MIT\xff",
	} {
		if _, err := release.CheckLicense(in, 100); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "the license") {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

// Spec 0050: the links and the licence text are written with the summary and the icon, under spec
// 0036's rules: a write replaces the whole metadata, the same write again changes nothing and makes
// no event, a member left out is cleared, the event names the new values, and the catalogue
// answers them.
func TestEntryMetaLinks(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, _, _ := metaEnv(t, en)
		rel := en.rel
		tn, _ := en.st.GetTenant(ctx, "acme")
		events := func() []store.Event {
			evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "catalogue.meta", Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			return evs
		}
		ic := newIcon(t, 64)
		w := release.MetaWrite{Summary: str("Access control"), Icon: ic, Docs: str(" https://docs.example/acl "),
			Homepage: str("https://acl.example"), Repository: str("https://github.com/acme/acl"), License: str(" Apache-2.0 ")}
		v, err := rel.SetEntryMeta(ctx, tenantAdmin, "acme", "", "tenant", "acl", w)
		if err != nil || v.Docs != "https://docs.example/acl" || v.Homepage != "https://acl.example" ||
			v.Repository != "https://github.com/acme/acl" || v.License != "Apache-2.0" || v.Summary != "Access control" || v.IconSHA256 == "" {
			t.Fatalf("the first write: %+v %v", v, err)
		}
		evs := events()
		if len(evs) != 1 {
			t.Fatalf("events: %d", len(evs))
		}
		var f map[string]any
		if err := json.Unmarshal([]byte(evs[0].Data), &f); err != nil {
			t.Fatal(err)
		}
		if f["docs"] != "https://docs.example/acl" || f["homepage"] != "https://acl.example" || f["repository"] != "https://github.com/acme/acl" ||
			f["license"] != "Apache-2.0" {
			t.Fatalf("the event: %v", f)
		}
		// the same again: nothing changes, no event
		keep := &release.IconInput{Keep: v.IconSHA256}
		w.Icon = keep
		again, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "acl", w)
		if err != nil || again.SetBy != v.SetBy || !again.SetAt.Equal(v.SetAt) || len(events()) != 1 {
			t.Fatalf("the same write: %+v %v (%d events)", again, err, len(events()))
		}
		// one member changed is a change; each of the four is compared
		for name, change := range map[string]func(*release.MetaWrite){
			"docs":       func(w *release.MetaWrite) { w.Docs = str("https://docs.example/acl/v2") },
			"homepage":   func(w *release.MetaWrite) { w.Homepage = nil },
			"repository": func(w *release.MetaWrite) { w.Repository = str("https://github.com/acme/duckdb-acl") },
			"license":    func(w *release.MetaWrite) { w.License = str("MIT") },
		} {
			before := len(events())
			change(&w)
			if _, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "acl", w); err != nil || len(events()) != before+1 {
				t.Fatalf("%s changed: %v (%d events, %d before)", name, err, len(events()), before)
			}
		}
		got, err := rel.EntryMeta(ctx, tenantAdmin, "acme", "", "tenant", "acl")
		if err != nil || got.Docs != "https://docs.example/acl/v2" || got.Homepage != "" || got.Repository != "https://github.com/acme/duckdb-acl" ||
			got.License != "MIT" || got.IconSHA256 != v.IconSHA256 {
			t.Fatalf("read back: %+v %v", got, err)
		}
		es, err := rel.Catalogue(ctx, admin, "acme", pkgtype.Default, "tenant", "acl")
		if err != nil || len(es) != 1 || es[0].Meta.Docs != got.Docs || es[0].Meta.License != "MIT" || es[0].Meta.Repository != got.Repository {
			t.Fatalf("the catalogue: %+v %v", es, err)
		}
		// a write that names none of them clears them: the request carries the whole metadata
		v, err = rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "acl", release.MetaWrite{Summary: str("Access control"), Icon: keep})
		if err != nil || v.Docs != "" || v.Homepage != "" || v.Repository != "" || v.License != "" || v.Summary != "Access control" || v.IconSHA256 == "" {
			t.Fatalf("cleared: %+v %v", v, err)
		}
		// each is checked, and a refused write writes nothing
		for name, w := range map[string]release.MetaWrite{
			"docs":       {Docs: str("http://docs.example")},
			"homepage":   {Homepage: str("https://user:pw@acl.example")},
			"repository": {Repository: str("github.com/acme/acl")},
			"license":    {License: str(strings.Repeat("x", 101))},
			"a long url": {Docs: str("https://docs.example/" + strings.Repeat("p", 400))},
		} {
			if _, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "acl", w); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if got, _ := rel.EntryMeta(ctx, admin, "acme", "", "tenant", "acl"); got.Summary != "Access control" || got.IconSHA256 == "" {
			t.Fatalf("a refused write wrote: %+v", got)
		}
		// the rights are the route's: a publisher its own entry, never another source's
		if v, err := rel.SetEntryMeta(ctx, p.pub, "acme", "", "publisher:ci", "tile", release.MetaWrite{License: str("MIT"),
			Repository: str("https://github.com/acme/tile")}); err != nil || v.License != "MIT" || v.Repository != "https://github.com/acme/tile" {
			t.Fatalf("a publisher's own entry: %+v %v", v, err)
		}
		if _, err := rel.SetEntryMeta(ctx, p.pub, "acme", "", "tenant", "acl", release.MetaWrite{License: str("MIT")}); err == nil {
			t.Fatal("a publisher wrote the tenant's entry")
		}
	})
}
