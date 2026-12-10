package release_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// metaRoles allows a tenant's administrator (acme/admin) admin, a publisher key publish, and the OS
// everything.
type metaRoles struct{}

func (metaRoles) Allow(ctx context.Context, a authz.Actor, v authz.Verb, r authz.Resource) error {
	switch {
	case a.Kind == authz.ActorPrincipal && a.ID == "acme/admin" && v == authz.VerbAdmin && r.Tenant == "acme",
		a.Kind == authz.ActorPublisher && v == authz.VerbPublish:
		return nil
	}
	return authz.ServerAdmin{}.Allow(ctx, a, v, r)
}

var tenantAdmin = authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/admin", Tenant: "acme", Principals: auth.Principals{}}

func pngOf(t *testing.T, side int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func str(s string) *string { return &s }

func newIcon(t *testing.T, side int) *release.IconInput {
	return &release.IconInput{ContentType: "image/png", Data: pngOf(t, side)}
}

// metaEnv is a tenant with entries from two sources: the tenant's own (acl, an administrator's add;
// tile and geo, its key's publications; spec 0053 phase 5a-3: one source) and an upstream, theirs
// (json). It answers the placing, the upstream and the key's actor.
func metaEnv(t *testing.T, en *env) (placing, store.Upstream, authz.Actor) {
	t.Helper()
	p, land := publisherPlacing(t, en)
	en.rel.Authz = metaRoles{}
	must(t, func() error { return land("geo", "1.0", "linux_amd64") })
	if _, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(built(t, cpp("1.0"), "acl_duckdb_cpp_init")),
		release.AddOptions{Name: "acl"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, cpp("1.0"), "tile_duckdb_cpp_init")),
		publish("tile", "1.0", "linux_amd64")); err != nil {
		t.Fatal(err)
	}
	u := upstreamOf(t, en, "theirs")
	landUpstream(t, en, u, "json", "1.0", "v2.0.0")
	return p, u, p.pub
}

func TestCheckSummary(t *testing.T) {
	for in, want := range map[string]string{
		"":                                "",
		"   ":                             "",
		" Geometry tools ":                "Geometry tools",
		"Cafe\u0301":                      "Caf\u00E9", // NFC
		"\u00DCn\u00EFcode \U0001F30D ok": "\u00DCn\u00EFcode \U0001F30D ok",
		"q\u0301\u0302\u0303\u0304":       "q\u0301\u0302\u0303\u0304", // four marks (q has no precomposed form)
	} {
		if got, err := release.CheckSummary(in, 160); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for name, in := range map[string]string{
		"161 characters":   strings.Repeat("x", 161),
		"a newline":        "two\nlines",
		"a tab":            "a\ttab",
		"U+2028":           "line\u2028separator",
		"U+2029":           "para\u2029separator",
		"RLO (bidi)":       "evil\u202Etxt.exe",
		"LRM":              "a\u200Eb",
		"zero width space": "a\u200Bb",
		"a tag character":  "a\U000E0041b",
		"U+115F":           "a\u115Fb",
		"U+1160":           "a\u1160b",
		"U+3164":           "a\u3164b",
		"U+FFA0":           "a\uFFA0b",
		"U+2800":           "a\u2800b",
		"no-break space":   "a\u00A0b",
		"five marks":       "q\u0301\u0302\u0303\u0304\u0305",
		"invalid UTF-8":    "a\xffb",
	} {
		if _, err := release.CheckSummary(in, 160); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	if got, err := release.CheckSummary(strings.Repeat("\U0001F30D", 160), 160); err != nil || len([]rune(got)) != 160 {
		t.Errorf("160 code points: %v", err)
	}
	// the length is the setting's (metadata.summary_max), and the refusal names it
	if _, err := release.CheckSummary(strings.Repeat("x", 161), 300); err != nil {
		t.Errorf("161 characters of 300: %v", err)
	}
	if _, err := release.CheckSummary("four", 3); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 3 characters (this one has 4)") {
		t.Errorf("4 characters of 3: %v", err)
	}
}

// Spec 0036: a write replaces the whole metadata; the same write again changes nothing and makes no
// event; null and "" clear; an icon is kept by its hash, and a hash that changed is a conflict; a
// new icon is checked; the icon is read back checked; the catalogue answers the metadata; a
// re-publication after a purge finds it again.
func TestEntryMetaWrites(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, _, _ := metaEnv(t, en)
		rel := en.rel
		events := func() int {
			tn, _ := en.st.GetTenant(ctx, "acme")
			evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "catalogue.meta", Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			return len(evs)
		}
		ic := newIcon(t, 128)
		v, err := rel.SetEntryMeta(ctx, tenantAdmin, "acme", "", "tenant:acme", "acl", release.MetaWrite{Summary: str(" Access control "), Icon: ic})
		if err != nil || v.Summary != "Access control" || v.IconWidth != 128 || v.IconBytes != int64(len(ic.Data)) || v.SetBy != tenantAdmin.String() {
			t.Fatalf("the first write: %+v %v", v, err)
		}
		if events() != 1 {
			t.Fatalf("events: %d", events())
		}
		got, err := rel.EntryIcon(ctx, tenantAdmin, "acme", "", "tenant:acme", "acl")
		if err != nil || !bytes.Equal(got, ic.Data) {
			t.Fatalf("the icon read back: %v", err)
		}
		// the same again: nothing changes, no event (a token's write still moves the mark)
		again, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl",
			release.MetaWrite{Summary: str("Access control"), Icon: &release.IconInput{Keep: v.IconSHA256}})
		if err != nil || again.SetBy != v.SetBy || !again.SetAt.Equal(v.SetAt) || events() != 1 {
			t.Fatalf("the same write: %+v %v (%d events)", again, err, events())
		}
		// the summary alone, the icon kept by its hash
		v2, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl",
			release.MetaWrite{Summary: str("ACLs"), Icon: &release.IconInput{Keep: v.IconSHA256}})
		if err != nil || v2.IconSHA256 != v.IconSHA256 || v2.Summary != "ACLs" || events() != 2 {
			t.Fatalf("the summary alone: %+v %v", v2, err)
		}
		if _, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl",
			release.MetaWrite{Icon: &release.IconInput{Keep: strings.Repeat("0", 64)}}); !errors.Is(err, release.ErrIconChanged) {
			t.Fatalf("a kept icon that changed: %v", err)
		}
		// the catalogue answers it
		es, err := rel.Catalogue(ctx, admin, "acme", pkgtype.Default, []string{"tenant:acme"}, "acl")
		if err != nil || len(es) != 1 || es[0].Meta.Summary != "ACLs" || es[0].Meta.IconSHA256 != v.IconSHA256 {
			t.Fatalf("the catalogue: %+v %v", es, err)
		}
		// cleared: null and ""
		v3, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", release.MetaWrite{Summary: str("  ")})
		if err != nil || v3.Summary != "" || v3.IconSHA256 != "" || events() != 3 {
			t.Fatalf("cleared: %+v %v", v3, err)
		}
		if _, err := rel.EntryIcon(ctx, admin, "acme", "", "tenant:acme", "acl"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("no icon: %v", err)
		}
		// refused icons
		for name, in := range map[string]*release.IconInput{
			"a JPEG type":  {ContentType: "image/jpeg", Data: ic.Data},
			"too small":    newIcon(t, 32),
			"not a PNG":    {ContentType: "image/png", Data: []byte("<svg/>")},
			"new and kept": {ContentType: "image/png", Data: ic.Data, Keep: v.IconSHA256},
		} {
			if _, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", release.MetaWrite{Icon: in}); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		// the row outlives the builds: a re-publication after a purge finds it
		_, err = rel.SetEntryMeta(ctx, p.pub, "acme", "", "tenant:acme", "tile", release.MetaWrite{Summary: str("Tiles"),
			SignedAt: time.Now().UTC().Truncate(time.Second), BodySHA256: strings.Repeat("a", 64)})
		if err != nil {
			t.Fatal(err)
		}
		bs, err := en.st.SourceBuilds(ctx, "duckdb_extension", p.own, "tile")
		if err != nil || len(bs) != 1 {
			t.Fatalf("tile's builds: %v %v", bs, err)
		}
		if _, err := rel.PurgeEntry(ctx, admin, "acme", bs[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := rel.EntryMeta(ctx, admin, "acme", "", "tenant:acme", "tile"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an entry without builds: %v", err)
		}
		if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, cpp("1.1"), "tile_duckdb_cpp_init")),
			publish("tile", "1.1", "linux_amd64")); err != nil {
			t.Fatal(err)
		}
		if m, err := rel.EntryMeta(ctx, admin, "acme", "", "tenant:acme", "tile"); err != nil || m.Summary != "Tiles" {
			t.Fatalf("after a re-publication: %+v %v", m, err)
		}
	})
}

// Spec 0036: who reaches an entry's metadata. A tenant's administrators and a server administrator
// read every source's (spec 0053: no entry is a distributor's) and write, on the tenant's routes, its
// own source's; an upstream's is the server's to write, on the server's route (phase 5b-6: tenant
// "") and, for a server administrator, on a tenant's route too (a tenant's own principal
// authz.ErrServerOnly); a publisher key the tenant's own source only, by its name
// (spec 0053 phase 5a-3: tenant:<the tenant's name>; no id form); an entry must exist. Every other
// refusal is a not-found.
func TestEntryMetaAccess(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, _, key := metaEnv(t, en)
		rel := en.rel
		w := release.MetaWrite{Summary: str("x")}
		// an authorization's refusal is ErrDenied (which the routes answer 404); a source or entry
		// that does not exist is ErrNotFound (the coordinator's review of 5b-6: each asserted as itself)
		denied := func(name string, err error) {
			t.Helper()
			if !errors.Is(err, authz.ErrDenied) {
				t.Errorf("%s: %v, want authz.ErrDenied", name, err)
			}
		}
		missing := func(name string, err error) {
			t.Helper()
			if !errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s: %v, want store.ErrNotFound", name, err)
			}
		}
		allowed := func(name string, err error) {
			t.Helper()
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		write := func(a authz.Actor, source, name string) error {
			_, err := rel.SetEntryMeta(ctx, a, "acme", "", source, name, w)
			return err
		}
		read := func(a authz.Actor, source, name string) error {
			_, err := rel.EntryMeta(ctx, a, "acme", "", source, name)
			return err
		}
		allowed("a tenant administrator, the tenant's", write(tenantAdmin, "tenant:acme", "acl"))
		allowed("a tenant administrator, a key's", write(tenantAdmin, "tenant:acme", "tile"))
		serverOnly := func(name string, err error) {
			t.Helper()
			if !errors.Is(err, authz.ErrServerOnly) {
				t.Errorf("%s: %v", name, err)
			}
		}
		serverOnly("a tenant administrator, an upstream's", write(tenantAdmin, "upstream:theirs", "json"))
		allowed("a tenant administrator reads it", read(tenantAdmin, "upstream:theirs", "json"))
		denied("another principal", write(authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/dev", Tenant: "acme"}, "tenant:acme", "acl"))
		allowed("a server administrator, an upstream's, on the tenant's route", write(admin, "upstream:theirs", "json"))
		serverWrite := func(a authz.Actor, source, name string) error {
			_, err := rel.SetEntryMeta(ctx, a, "", "", source, name, w)
			return err
		}
		allowed("a server administrator, an upstream's, on the server's route", serverWrite(admin, "upstream:theirs", "json"))
		serverRead := func(a authz.Actor, source, name string) error {
			_, err := rel.EntryMeta(ctx, a, "", "", source, name)
			return err
		}
		allowed("a server administrator reads an upstream's on the server's route", serverRead(admin, "upstream:theirs", "json"))
		denied("a tenant administrator reads on the server's route", serverRead(tenantAdmin, "upstream:theirs", "json"))
		denied("a key reads on the server's route", serverRead(key, "tenant:acme", "geo"))
		allowed("a server administrator, a tenant's, on the server's route", serverWrite(admin, "tenant:acme", "acl"))
		denied("a tenant administrator, on the server's route", serverWrite(tenantAdmin, "upstream:theirs", "json"))
		denied("a key, on the server's route", serverWrite(key, "tenant:acme", "geo"))
		allowed("a server administrator, the tenant's", write(admin, "tenant:acme", "tile"))
		missing("a server administrator, by id", write(admin, "tenant-id:"+p.tenantID, "geo"))
		allowed("a key, the tenant's own", write(key, "tenant:acme", "geo"))
		allowed("a key, an administrator's add (the same source)", write(key, "tenant:acme", "acl"))
		denied("a key, by id", write(key, "tenant-id:"+p.tenantID, "geo"))
		denied("a key, another source", write(key, "upstream:theirs", "json"))
		denied("a key, a bare tenant", write(key, "tenant", "acl"))
		denied("a key, a publisher's (spec 0053 phase 5a-3: none)", write(key, "publisher:ci", "geo"))
		denied("another tenant's key", func() error {
			a := key
			a.ID, a.Tenant = "other", "other"
			_, err := rel.SetEntryMeta(ctx, a, "acme", "", "tenant:acme", "tile", w)
			return err
		}())
		missing("no entry", write(admin, "tenant:acme", "nope"))
		missing("no entry of the type", func() error {
			defer pkgtype.RegisterForTest("test_package")()
			_, err := rel.SetEntryMeta(ctx, admin, "acme", "test_package", "tenant:acme", "acl", w)
			return err
		}())
		missing("no source", write(admin, "upstream:nope", "acl"))
		if _, err := rel.Catalogue(ctx, key, "acme", pkgtype.Default, nil, ""); !errors.Is(err, authz.ErrDenied) {
			t.Errorf("a key reads the catalogue (spec 0053: no signed reads): %v", err)
		}
		// spec 0052: an entry under a name DuckDB has is an entry like any other: the key writes and reads
		// its metadata, and the list carries it
		if _, _, err := rel.AddToCatalogue(ctx, key, "acme", bytes.NewReader(built(t, cpp("1.0"), "httpfs_duckdb_cpp_init")),
			publish("httpfs", "1.0", "linux_amd64")); err != nil {
			t.Fatalf("the key's httpfs: %v", err)
		}
		allowed("a key, httpfs", write(key, "tenant:acme", "httpfs"))
		allowed("a key reads httpfs", read(key, "tenant:acme", "httpfs"))
		if es, err := rel.Catalogue(ctx, admin, "acme", pkgtype.Default, []string{"tenant:acme"}, ""); err != nil || len(es) != 4 {
			t.Errorf("the tenant's entries with httpfs: %+v %v", es, err)
		} else {
			for _, e := range es {
				if e.Meta.Summary != "x" {
					t.Errorf("an entry's summary: %+v", e)
				}
			}
		}
	})
}

// Spec 0036: replay. A signed write older than the entry's last, or of its second with another
// body, is stale; the same request again changes nothing; every accepted signed write advances the
// mark, and a token's write moves it to the server's clock. A revoked key's write writes nothing.
func TestEntryMetaStale(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		_, _, key := metaEnv(t, en)
		rel := en.rel
		t0 := time.Now().UTC().Truncate(time.Second)
		body := func(c string) string { return strings.Repeat(c, 64) }
		tn, _ := en.st.GetTenant(ctx, "acme")
		k := store.PublisherKey{TenantID: tn.ID, Type: "ssh-ed25519", PublicKey: "ssh-ed25519 AAAA",
			Fingerprint: "SHA256:" + strings.Repeat("k", 43), CreatedBy: "os:1:t"}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &k) })
		})
		keyID := k.ID
		signed := func(at time.Time, b, summary string) error {
			_, err := rel.SetEntryMeta(ctx, key, "acme", "", "tenant:acme", "geo",
				release.MetaWrite{Summary: str(summary), SignedAt: at, BodySHA256: b, KeyID: keyID, KeyFingerprint: "SHA256:k"})
			return err
		}
		must(t, func() error { return signed(t0, body("a"), "one") })
		if err := signed(t0.Add(-time.Second), body("b"), "older"); !errors.Is(err, release.ErrStale) {
			t.Fatalf("an older request: %v", err)
		}
		if err := signed(t0, body("b"), "same second"); !errors.Is(err, release.ErrStale) {
			t.Fatalf("another body of the same second: %v", err)
		}
		must(t, func() error { return signed(t0, body("a"), "one") })                  // the same request again
		must(t, func() error { return signed(t0.Add(time.Second), body("c"), "one") }) // a no-op advances the mark
		if err := signed(t0, body("a"), "one"); !errors.Is(err, release.ErrStale) {
			t.Fatalf("the first request after a no-op: %v", err)
		}
		m, err := rel.EntryMeta(ctx, admin, "acme", "", "tenant:acme", "geo")
		if err != nil || !m.SignedAt.Equal(t0.Add(time.Second)) || m.SignedBody != body("c") || m.Summary != "one" {
			t.Fatalf("the mark: %+v %v", m, err)
		}
		// a token's write: the mark is the server's clock, so no request signed before it undoes it
		en.st.Now = func() time.Time { return t0.Add(time.Minute) }
		if _, err := rel.SetEntryMeta(ctx, tenantAdmin, "acme", "", "tenant:acme", "geo", release.MetaWrite{Summary: str("two")}); err != nil {
			t.Fatal(err)
		}
		if err := signed(t0.Add(30*time.Second), body("d"), "one"); !errors.Is(err, release.ErrStale) {
			t.Fatalf("a request signed before a token's write: %v", err)
		}
		m, _ = rel.EntryMeta(ctx, admin, "acme", "", "tenant:acme", "geo")
		if !m.SignedAt.Equal(t0.Add(time.Minute)) || m.SignedBody != "" || m.Summary != "two" || m.SetBy != tenantAdmin.String() {
			t.Fatalf("after a token's write: %+v", m)
		}
		// the event names the signing key, by its id and fingerprint
		evs, _ := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "catalogue.meta", Limit: 10})
		if all := evs[len(evs)-1].Data + evs[0].Data; len(evs) != 2 || !strings.Contains(all, `"key":"`+keyID+`"`) || !strings.Contains(all, `"fingerprint":"SHA256:k"`) {
			t.Fatalf("the events: %+v", evs)
		}
		// a revoked key: nothing is written
		_, err = rel.SetEntryMeta(ctx, key, "acme", "", "tenant:acme", "geo",
			release.MetaWrite{Summary: str("three"), SignedAt: t0.Add(2 * time.Minute), BodySHA256: body("e"), KeyID: store.NewID()})
		if !errors.Is(err, store.ErrSourceGone) {
			t.Fatalf("a revoked key's write: %v", err)
		}
	})
}

// Spec 0036: an icon counts toward its source's byte cap; a key's write beyond it is refused, an
// administrator's is not bounded.
func TestEntryMetaCatalogueFull(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		_, _, key := metaEnv(t, en)
		rel := en.rel
		src, _ := en.st.ResolveSource(ctx, "tenant:acme")
		used, err := en.st.SourceUsage(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		ic := newIcon(t, 64)
		rel.MaxBytes = used + int64(len(ic.Data)) - 1
		if _, err := rel.SetEntryMeta(ctx, key, "acme", "", "tenant:acme", "geo", release.MetaWrite{Icon: ic}); !errors.Is(err, store.ErrCatalogueFull) {
			t.Fatalf("a key beyond the cap: %v", err)
		}
		v, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "geo", release.MetaWrite{Icon: ic})
		if err != nil {
			t.Fatalf("a server administrator is not bounded: %v", err)
		}
		if n, _ := en.st.SourceUsage(ctx, src); n != used+int64(len(ic.Data)) {
			t.Fatalf("the usage counts the icon: %d", n)
		}
		// the same icon again, by its bytes: no growth, so within the cap
		rel.MaxBytes = used + int64(len(ic.Data))
		later := time.Now().UTC().Truncate(time.Second).Add(time.Minute) // past the token write's mark
		if _, err := rel.SetEntryMeta(ctx, key, "acme", "", "tenant:acme", "geo", release.MetaWrite{Icon: ic,
			SignedAt: later, BodySHA256: strings.Repeat("f", 64)}); err != nil {
			t.Fatalf("the same icon again: %v", err)
		}
		if _, err := rel.SetEntryMeta(ctx, key, "acme", "", "tenant:acme", "geo", release.MetaWrite{
			Icon: &release.IconInput{Keep: v.IconSHA256}, SignedAt: later.Add(time.Second),
			BodySHA256: strings.Repeat("e", 64)}); err != nil {
			t.Fatalf("kept by its hash: %v", err)
		}
	})
}
