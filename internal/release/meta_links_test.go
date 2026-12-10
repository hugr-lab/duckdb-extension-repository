package release_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0050: a link is an absolute https URL without credentials, written in ASCII.
func TestCheckURL(t *testing.T) {
	// the table the console's linkProblem is tested against too
	raw, err := os.ReadFile("testdata/links.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []struct {
			URL string `json:"url"`
			OK  bool   `json:"ok"`
			Why string `json:"why"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Cases) < 80 {
		t.Fatalf("the table: %d cases, %v", len(table.Cases), err)
	}
	for _, c := range table.Cases {
		got, err := release.CheckURL("docs", c.URL, 400)
		if c.OK && (err != nil || got != c.URL) {
			t.Errorf("%q refused: %q %v", c.URL, got, err)
		}
		if !c.OK && (!errors.Is(err, store.ErrInvalid) || got != "" || !strings.Contains(err.Error(), "docs is an absolute https URL")) {
			t.Errorf("%s (%q) accepted: %q %v", c.Why, c.URL, got, err)
		}
	}
	// none, trimmed, the bound, bytes that are not text
	for in, want := range map[string]string{"": "", "   ": "", " https://docs.example/acl ": "https://docs.example/acl",
		"https://example.com/" + strings.Repeat("p", 380): "https://example.com/" + strings.Repeat("p", 380)} {
		if got, err := release.CheckURL("docs", in, 400); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for name, in := range map[string]string{"invalid UTF-8": "https://docs.example/\xff", "401 bytes": "https://example.com/" + strings.Repeat("p", 381),
		"a NUL": "https://docs.example/\x00"} {
		if got, err := release.CheckURL("docs", in, 400); !errors.Is(err, store.ErrInvalid) || got != "" {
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
		v, err := rel.SetEntryMeta(ctx, tenantAdmin, "acme", "", "tenant:acme", "acl", w)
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
		again, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", w)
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
			if _, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", w); err != nil || len(events()) != before+1 {
				t.Fatalf("%s changed: %v (%d events, %d before)", name, err, len(events()), before)
			}
		}
		got, err := rel.EntryMeta(ctx, tenantAdmin, "acme", "", "tenant:acme", "acl")
		if err != nil || got.Docs != "https://docs.example/acl/v2" || got.Homepage != "" || got.Repository != "https://github.com/acme/duckdb-acl" ||
			got.License != "MIT" || got.IconSHA256 != v.IconSHA256 {
			t.Fatalf("read back: %+v %v", got, err)
		}
		es, err := rel.Catalogue(ctx, admin, "acme", pkgtype.Default, []string{"tenant:acme"}, "acl")
		if err != nil || len(es) != 1 || es[0].Meta.Docs != got.Docs || es[0].Meta.License != "MIT" || es[0].Meta.Repository != got.Repository {
			t.Fatalf("the catalogue: %+v %v", es, err)
		}
		// at the widest settings the event keeps who wrote and what: a link is cut in it (the entry
		// holds it whole), and the members that identify the write come before the text
		limits := rel.Meta
		rel.Meta.SummaryMax, rel.Meta.LicenseMax, rel.Meta.URLMax = 1000, 1000, 2000
		amp := func(n int) string { return strings.Repeat("&", n) } // six bytes each in the event's JSON
		wide := release.MetaWrite{Summary: str(amp(1000)), License: str(amp(1000)), Icon: keep, Docs: str("https://d.example/" + amp(1982)),
			Homepage: str("https://h.example/" + amp(1982)), Repository: str("https://r.example/" + amp(1982)),
			SignedAt: time.Now().UTC().Add(time.Minute).Truncate(time.Second), BodySHA256: strings.Repeat("c", 64), KeyID: store.NewID(),
			KeyFingerprint: "SHA256:" + strings.Repeat("f", 43)}
		if v, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", wide); err != nil || len(v.Docs) != 2000 {
			t.Fatalf("the widest metadata: %d %v", len(v.Docs), err)
		}
		var last store.Event // the one event over its size
		for _, e := range events() {
			if strings.Contains(e.Data, `"truncated":true`) {
				last = e
			}
		}
		f = nil
		if err := json.Unmarshal([]byte(last.Data), &f); err != nil || f["key"] != wide.KeyID || f["fingerprint"] != wide.KeyFingerprint || f["name"] != "acl" || f["source"] != "tenant:acme" ||
			f["icon"] == nil {
			t.Fatalf("the widest event lost who wrote it: %d bytes, %v %v", len(last.Data), f, err)
		}
		if d, ok := f["docs"].(string); ok && len(d) > 400+len("…") {
			t.Fatalf("a link whole in the event: %d bytes", len(d))
		}
		rel.Meta = limits
		// a write that names none of them clears them: the request carries the whole metadata
		v, err = rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", release.MetaWrite{Summary: str("Access control"), Icon: keep})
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
			if _, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", w); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if got, _ := rel.EntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl"); got.Summary != "Access control" || got.IconSHA256 == "" ||
			got.Docs != "" || got.Homepage != "" || got.Repository != "" || got.License != "" {
			t.Fatalf("a refused write wrote: %+v", got)
		}
		// the rights are the route's: a key the tenant's own entries, never another source's
		if v, err := rel.SetEntryMeta(ctx, p.pub, "acme", "", "tenant:acme", "tile", release.MetaWrite{License: str("MIT"),
			Repository: str("https://github.com/acme/tile")}); err != nil || v.License != "MIT" || v.Repository != "https://github.com/acme/tile" {
			t.Fatalf("a key's own entry: %+v %v", v, err)
		}
		if _, err := rel.SetEntryMeta(ctx, p.pub, "acme", "", "upstream:theirs", "json", release.MetaWrite{License: str("MIT")}); err == nil {
			t.Fatal("a key wrote an upstream's entry")
		}
	})
}
