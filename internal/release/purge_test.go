package release_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-1: a build a release holds is purged by nobody; the server's purge of a
// taken-back build drops its dead releases first (?releases=drop), their slots kept, each told as
// release.purge; a build not taken back keeps its releases. The purge is told in the source's tenant
// and at the server; the take-back's rows outlive the tombstone, so the body never arrives again.
// A tenant source's arrival and metadata are told at the server too.
func TestServerPurge(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		must(t, func() error { return land("geo", "1.0", "linux_amd64") })
		must(t, func() error { return land("geo", "2.0", "linux_amd64") })
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "geo", "tenant:acme", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"1.0", "2.0"} {
			if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "tenant:acme", Version: v}); err != nil {
				t.Fatal(err)
			}
		}
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		builds := map[string]string{}
		rels, err := p.st.ListReleases(ctx, prod.ID, "geo")
		if err != nil || len(rels) != 2 {
			t.Fatalf("placed: %+v %v", rels, err)
		}
		for _, r := range rels {
			builds[r.PackageVersion] = r.BuildID
		}
		if _, err := p.rel.PurgeEntry(ctx, admin, "acme", builds["1.0"]); !errors.Is(err, store.ErrReleased) {
			t.Fatalf("the tenant purges a released build: %v", err)
		}
		if _, _, err := p.rel.PurgeBuild(ctx, admin, builds["1.0"], true); !errors.Is(err, release.ErrState) {
			t.Fatalf("a build not taken back, its releases dropped: %v", err)
		}
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "geo", "1.0", "CVE"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.rel.PurgeBuild(ctx, admin, builds["1.0"], false); !errors.Is(err, store.ErrReleased) {
			t.Fatalf("a taken-back build's releases kept: %v", err)
		}
		b, dropped, err := p.rel.PurgeBuild(ctx, admin, builds["1.0"], true)
		if err != nil || !b.Purged() || len(dropped) != 1 || dropped[0].ChannelID != prod.ID {
			t.Fatalf("purged: %+v %+v %v", b, dropped, err)
		}
		if rels, err := p.st.ListReleases(ctx, prod.ID, "geo"); err != nil || len(rels) != 1 || rels[0].PackageVersion != "2.0" {
			t.Fatalf("the channel's releases: %+v %v", rels, err)
		}
		if slots, err := p.st.PurgedSlots(ctx, prod.ID, "tenant:"+p.tenantID, "geo"); err != nil || len(slots) != 1 || slots[0].PackageVersion != "1.0" {
			t.Fatalf("the dropped release's slot: %+v %v", slots, err)
		}
		if _, _, err := p.rel.PurgeBuild(ctx, admin, builds["1.0"], true); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a tombstone purged again: %v", err)
		}
		if err := land("geo", "1.0", "linux_amd64"); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a taken-back tombstone's body again: %v", err)
		}
		events := func(tenant string, kind audit.Kind) []store.Event {
			t.Helper()
			evs, err := p.st.ListEvents(ctx, tenant, store.EventFilter{Kind: string(kind)})
			if err != nil {
				t.Fatal(err)
			}
			return evs
		}
		if evs := events(p.tenantID, "release.purge"); len(evs) != 1 {
			t.Fatalf("the dropped release told: %+v", evs)
		}
		for _, tenant := range []string{p.tenantID, audit.ServerTenant} {
			evs := events(tenant, "catalogue.purge")
			if len(evs) != 1 || !strings.Contains(evs[0].Data, `"releases":1`) || !strings.Contains(evs[0].Data, `"source":"tenant:acme"`) {
				t.Fatalf("the purge told in %s: %+v", tenant, evs)
			}
			if evs := events(tenant, "catalogue.arrival"); len(evs) != 2 {
				t.Fatalf("the arrivals told in %s: %+v", tenant, evs)
			}
		}
		// a tenant administrator's purge of its own source's build: told in the tenant and at the server
		must(t, func() error { return land("geo", "3.0", "linux_amd64") })
		vs, err := p.rel.CatalogueVersions(ctx, admin, "acme", "duckdb_extension", "tenant:acme", "geo")
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vs {
			if v.Version != "3.0" {
				continue
			}
			if _, err := p.rel.PurgeEntry(ctx, admin, "acme", v.Builds[0].ID); err != nil {
				t.Fatal(err)
			}
		}
		for _, tenant := range []string{p.tenantID, audit.ServerTenant} {
			if evs := events(tenant, "catalogue.purge"); len(evs) != 2 {
				t.Fatalf("the tenant's purge told in %s: %+v", tenant, evs)
			}
		}
		summary := "geography"
		if _, err := p.rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "geo", release.MetaWrite{Summary: &summary}); err != nil {
			t.Fatal(err)
		}
		for _, tenant := range []string{p.tenantID, audit.ServerTenant} {
			if evs := events(tenant, "catalogue.meta"); len(evs) != 1 {
				t.Fatalf("the metadata told in %s: %+v", tenant, evs)
			}
		}
	})
}

// Spec 0053 phase 5b-1: publishers.tenant_keys off, a tenant's principal uploads nothing by hand
// (403: authz.ErrServerOnly), its keys still publish, and an OS actor's add stays; on, a principal's
// upload is a tenant administrator's.
func TestTenantKeysOff(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p, land := publisherPlacing(t, en)
		principal := authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/dev", Tenant: "acme"}
		upload := func(a authz.Actor, version string) error {
			_, _, err := p.rel.AddToCatalogue(ctx, a, "acme", bytes.NewReader(built(t, cpp(version), "geo_duckdb_cpp_init")),
				publish("geo", version, "linux_amd64"))
			return err
		}
		must(t, func() error { return upload(principal, "1.0") })
		p.rel.TenantKeysOff = true
		if err := upload(principal, "1.1"); !errors.Is(err, authz.ErrServerOnly) {
			t.Fatalf("a principal's upload with tenant_keys off: %v", err)
		}
		must(t, func() error { return land("geo", "1.2", "linux_amd64") }) // a key's publication
		if _, _, err := p.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(built(t, cpp("1.3"), "geo_duckdb_cpp_init")),
			release.AddOptions{Name: "geo"}); err != nil {
			t.Fatalf("an OS actor's add: %v", err)
		}
		// a take-back stays the tenant administrators'
		if _, err := p.rel.TakeBack(ctx, principal, "acme", "", "", "geo", "1.0", "pulled"); err != nil {
			t.Fatalf("a take-back with tenant_keys off: %v", err)
		}
	})
}
