package release_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// buildVisibility is the visibility of a source's build of a name's version in the catalogue.
func (p placing) buildVisibility(t *testing.T, source, name, version string) string {
	t.Helper()
	vs, err := p.rel.CatalogueVersions(ctx, admin, "acme", pkgtype.DuckDBExtension, source, name)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if v.Version == version && len(v.Builds) == 1 {
			return v.Builds[0].Visibility
		}
	}
	t.Fatalf("no build of %s %s from %s: %+v", name, version, source, vs)
	return ""
}

// Spec 0053 phase 4a: a release is public only if its build is, unless the tenant is the build's
// source (spec 0053 phase 5a-3: its own source, tenant:<id>, its keys' builds included); a mirror's build is as its upstream is now (made public
// later, its releases may be; removed, none); a credential's allow_public is a ceiling, never a way
// past the rule; a release made private no longer narrows its build.
func TestPublicRule(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		prod, err := en.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		// an upstream's private build (a private mirror's), placed into prod: private, as its build
		u := store.Upstream{TenantID: prod.TenantID, Name: "theirs", Kind: store.UpstreamRepo, Prefix: "https://repo.example/acme/stable",
			Mode: store.ModeMirror, FetchMode: store.FetchEager, Visibility: store.Private, State: store.UpstreamActive,
			CreatedBy: "os:1:t"}
		b := store.Build{Source: store.UpstreamSource(u.ID), Name: "json", PackageVersion: "1.0", Platform: "linux_amd64",
			ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("c", 64), Origin: store.OriginUpstream, Visibility: store.Private,
			Checked: true, CreatedBy: "system:upstream:acme/theirs", Provenance: `{"credential":"open"}`}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error {
				if err := tx.InsertUpstream(ctx, &u); err != nil {
					return err
				}
				b.Source = store.UpstreamSource(u.ID)
				return tx.FindOrInsertBuild(ctx, u.TenantID, &b)
			})
		})
		rs, _, err := p.rel.Place(ctx, admin, "acme", "prod", "json", release.PlaceOptions{Source: "upstream:theirs", Version: "1.0"})
		if err != nil || len(rs) != 1 || rs[0].Visibility != store.Private {
			t.Fatalf("an upstream's private build placed: %+v %v", rs, err)
		}
		// its credential allows public releases: a ceiling only, the upstream is private
		p.rel.MayPublish = func(_ context.Context, _ *store.Tx, _, c string, _ time.Time) bool { return c == "open" }
		if _, err := p.rel.Apply(ctx, admin, "acme", "prod", "json", rs[0].ID, release.SetPublic, 0); !errors.Is(err, release.ErrState) ||
			!strings.Contains(err.Error(), "private") {
			t.Fatalf("a private upstream's build released public: %v", err)
		}
		// the upstream made public: its builds are public now, its credential still the ceiling
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.SetUpstream(ctx, &u, store.Public, "", 0) })
		})
		p.rel.MayPublish = nil
		if _, err := p.rel.Apply(ctx, admin, "acme", "prod", "json", rs[0].ID, release.SetPublic, 0); !errors.Is(err, release.ErrState) {
			t.Fatalf("a public upstream's release past its credential: %v", err)
		}
		p.rel.MayPublish = func(_ context.Context, _ *store.Tx, _, c string, _ time.Time) bool { return c == "open" }
		if r, err := p.rel.Apply(ctx, admin, "acme", "prod", "json", rs[0].ID, release.SetPublic, 0); err != nil || r.Visibility != store.Public {
			t.Fatalf("the upstream made public later: %+v %v", r, err)
		}
		// removed: its builds are private again
		if _, err := p.rel.Apply(ctx, admin, "acme", "prod", "json", rs[0].ID, release.SetPrivate, 0); err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error {
				cur, err := tx.GetUpstreamByID(ctx, u.ID)
				if err != nil {
					return err
				}
				return tx.DeleteUpstream(ctx, cur, 0)
			})
		})
		if _, err := p.rel.Apply(ctx, admin, "acme", "prod", "json", rs[0].ID, release.SetPublic, 0); !errors.Is(err, release.ErrState) {
			t.Fatalf("a removed upstream's release made public: %v", err)
		}
		// the tenant's own private build (its key's): released public all the same
		o := publish("tresor", "1.0", "linux_amd64")
		o.Private = true
		if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, cpp("1.0"), "tresor_duckdb_cpp_init")), o); err != nil {
			t.Fatal(err)
		}
		rs, _, err = p.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"})
		if err != nil || len(rs) != 1 || rs[0].Visibility != store.Private {
			t.Fatalf("the tenant's private build placed: %+v %v", rs, err)
		}
		if r, err := p.rel.Apply(ctx, admin, "acme", "prod", "tresor", rs[0].ID, release.SetPublic, 0); err != nil || r.Visibility != store.Public {
			t.Fatalf("the tenant's own private build released public: %+v %v", r, err)
		}
		// a release made private no longer narrows its build: placed elsewhere, it is public again
		p.land(t, "geo", "1.0")
		rs, _, err = p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"})
		if err != nil || len(rs) != 1 || rs[0].Visibility != store.Public {
			t.Fatalf("a public build placed: %+v %v", rs, err)
		}
		if _, err := p.rel.Apply(ctx, admin, "acme", "prod", "geo", rs[0].ID, release.SetPrivate, 0); err != nil {
			t.Fatal(err)
		}
		if v := p.buildVisibility(t, "tenant:acme", "geo", "1.0"); v != store.Public {
			t.Fatalf("a release made private narrowed its build: %s", v)
		}
		rs, _, err = p.rel.Place(ctx, admin, "acme", "staging", "geo", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"})
		if err != nil || len(rs) != 1 || rs[0].Visibility != store.Public {
			t.Fatalf("placed into staging after prod's release was made private: %+v %v", rs, err)
		}
	})
}

// Spec 0053 phase 4a: the tenant's own source arrives in the catalogue only. An administrator's
// upload by hand lands in the catalogue (catalogue.arrival), and its placement by hand writes the
// manual rule where the name has none (phase 4d: catalogue add, then release place); the same body
// again is the build and the release it has. Spec 0053 phase 5a-3: the source is tenant:<id>, it
// takes automatic rules, and an upload is placed at its arrival as a publication is.
func TestTenantUploadByHand(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		tn, _ := en.st.GetTenant(ctx, "acme")
		own := store.TenantSource(tn.ID)
		file := built(t, cpp("1.0"), "tresor_duckdb_cpp_init")
		upload := func(file []byte, name string) (store.Release, bool, error) {
			t.Helper()
			b, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(file), release.AddOptions{Name: name})
			if err != nil {
				return store.Release{}, false, err
			}
			rs, existed, err := en.rel.Place(ctx, admin, "acme", "prod", name, release.PlaceOptions{Source: "tenant:acme", Version: b.PackageVersion})
			if err != nil || len(rs) != 1 {
				return store.Release{}, existed, err
			}
			return rs[0], existed, nil
		}
		r, existed, err := upload(file, "tresor")
		if err != nil || existed || r.Source != own {
			t.Fatalf("an upload by hand: %+v %v %v", r, existed, err)
		}
		v, err := en.rel.Source(ctx, admin, "acme", "prod", "tresor")
		if err != nil || v.Source != "tenant:acme" || v.Mode != store.RuleManual {
			t.Fatalf("the rule a placement by hand wrote: %+v %v", v, err)
		}
		vs, err := en.rel.CatalogueVersions(ctx, admin, "acme", pkgtype.DuckDBExtension, "tenant:acme", "tresor")
		if err != nil || len(vs) != 1 || len(vs[0].Builds) != 1 || len(vs[0].Builds[0].Placed) != 1 {
			t.Fatalf("the upload in the catalogue: %+v %v", vs, err)
		}
		for kind, want := range map[string]int{"catalogue.arrival": 1, "release.place": 1} {
			evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: kind})
			if err != nil || len(evs) != want {
				t.Fatalf("%s: %+v %v", kind, evs, err)
			}
		}
		if again, existed, err := upload(file, "tresor"); err != nil || !existed || again.ID != r.ID {
			t.Fatalf("the same body again: %+v %v %v", again, existed, err)
		}
		if evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "catalogue.arrival"}); err != nil || len(evs) != 1 {
			t.Fatalf("an arrival told again: %+v %v", evs, err)
		}
		// a name whose rule an administrator set keeps it (spec 0053 phase 4d: a new rule set without a
		// mode is manual)
		if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "acl", "tenant:acme", ""); err != nil {
			t.Fatal(err)
		}
		if _, _, err := upload(built(t, cpp("1.0"), "acl_duckdb_cpp_init"), "acl"); err != nil {
			t.Fatal(err)
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Mode != store.RuleManual || v.SetBy != admin.String() {
			t.Fatalf("a rule set before: %+v %v", v, err)
		}
		// spec 0053 phase 5a-3: an automatic rule of the tenant's own source places an upload at its
		// arrival (PlaceBuild)
		if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "geo", "tenant:acme", store.RuleAuto); err != nil {
			t.Fatalf("the tenant's own source, automatic: %v", err)
		}
		b, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(built(t, cpp("1.0"), "geo_duckdb_cpp_init")),
			release.AddOptions{Name: "geo"})
		if err != nil {
			t.Fatal(err)
		}
		if placed, err := en.rel.PlaceBuild(ctx, strings.TrimPrefix(b.Source, store.SourceTenantPrefix), b); err != nil || len(placed) != 1 || placed[0].Channel != "prod" {
			t.Fatalf("an upload placed at its arrival: %+v %v", placed, err)
		}
	})
}
