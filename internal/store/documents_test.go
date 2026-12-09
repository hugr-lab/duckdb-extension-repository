package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5b-2, with two tenants: a tenant sees a document of its own source (the server's
// report on its build too), of an entry a server administrator made visible to it (a row per tenant,
// type, source and name: another name, type or tenant sees nothing by it), or written by an upstream
// source; nothing else. The server sees every document.
func TestDocumentRules(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		acme, _ := fixture(t, s)
		other := store.Tenant{Name: "other"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &other) })
		own, u := store.TenantSource(acme.ID), testUpstream(t, s, acme, "repo")
		up := store.UpstreamSource(u.ID)
		ob := cppBuild(acme, "geo", "1.0", "a")
		ub := cppBuild(acme, "geo", "1.0", "b")
		ub.Source = up
		for _, b := range []*store.Build{&ob, &ub} {
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, acme.ID, b) })
		}
		doc := func(title, source, body, writer string) string {
			a := store.Attachment{Source: source, PackageType: pkgtype.DuckDBExtension, Name: "geo", BodyHash: body, Kind: store.KindNotes,
				MediaType: "text/markdown", Title: title, Size: 1, ContentHash: strings.Repeat("0", 64), Summary: `{}`, WrittenBy: writer,
				AttachedBy: "os:1:t", Visibility: store.VisibleReaders}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &a) })
			return a.ID
		}
		doc("own's server report", own, ob.BodyHash, store.WriterServer)
		doc("own's notes", own, ob.BodyHash, store.WriterSource)
		doc("upstream's server report", up, ub.BodyHash, store.WriterServer)
		doc("upstream's own", up, ub.BodyHash, store.WriterSource) // an index brings these (6b)
		sees := func(tenant string) []string {
			t.Helper()
			as, err := s.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "geo", Tenant: tenant})
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, a := range as {
				out = append(out, a.Title)
			}
			slices.Sort(out)
			return out
		}
		check := func(what, tenant string, want ...string) {
			t.Helper()
			slices.Sort(want)
			if got := sees(tenant); !slices.Equal(got, want) {
				t.Errorf("%s: %v, want %v", what, got, want)
			}
		}
		set := func(tenant, packageType, source, name string) {
			t.Helper()
			inTx(t, s, func(tx *store.Tx) error {
				_, err := tx.SetTenantDocuments(ctx, &store.TenantDocuments{TenantID: tenant, PackageType: packageType, Source: source, Name: name, SetBy: "os:1:t"})
				return err
			})
		}
		check("the source", acme.ID, "own's server report", "own's notes", "upstream's own")
		check("another tenant", other.ID, "upstream's own")
		check("the server", "", "own's server report", "own's notes", "upstream's server report", "upstream's own")
		// rows of another name, another type, another tenant show nothing
		set(other.ID, pkgtype.DuckDBExtension, own, "acl")
		set(other.ID, "adbc_driver", own, "geo")
		set(acme.ID, pkgtype.DuckDBExtension, own, "geo") // the source's own row: nothing more
		check("rows of other entries", other.ID, "upstream's own")
		// a server administrator's row shows the entry's documents, whoever wrote them
		set(other.ID, pkgtype.DuckDBExtension, own, "geo")
		check("a row of acme's geo", other.ID, "own's server report", "own's notes", "upstream's own")
		set(acme.ID, pkgtype.DuckDBExtension, up, "geo")
		check("a row of the upstream's geo", acme.ID, "own's server report", "own's notes", "upstream's server report", "upstream's own")
		// narrowed to a source: the rules still hold
		if as, err := s.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "geo", Source: up, Tenant: other.ID}); err != nil ||
			len(as) != 1 || as[0].Title != "upstream's own" {
			t.Errorf("another tenant, the upstream's: %+v %v", as, err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.ClearTenantDocuments(ctx, other.ID, pkgtype.DuckDBExtension, own, "geo")
		})
		check("the row cleared", other.ID, "upstream's own")
	})
}

// A tenant's visibility rows (spec 0053 phase 5b-2): written once (a second write answers the stored
// row, unchanged), cleared once, listed by type, source and name; a source must be one.
func TestTenantDocuments(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		row := func(source, name, by string) (store.TenantDocuments, bool, error) {
			d := store.TenantDocuments{TenantID: tn.ID, PackageType: pkgtype.DuckDBExtension, Source: source, Name: name, SetBy: by}
			var isNew bool
			err := s.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				isNew, err = tx.SetTenantDocuments(ctx, &d)
				return err
			})
			return d, isNew, err
		}
		src := store.UpstreamSource(store.NewID())
		if d, isNew, err := row(src, "geo", "os:1:a"); err != nil || !isNew || d.SetAt.IsZero() {
			t.Fatalf("a new row: %+v %v %v", d, isNew, err)
		}
		if d, isNew, err := row(src, "geo", "os:1:b"); err != nil || isNew || d.SetBy != "os:1:a" {
			t.Fatalf("again: %+v %v %v", d, isNew, err)
		}
		if _, _, err := row(store.TenantSource(tn.ID), "acl", "os:1:a"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := row("tenant", "acl", "os:1:a"); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("no source: %v", err)
		}
		rows, err := s.ListTenantDocuments(ctx, tn.ID)
		if err != nil || len(rows) != 2 || rows[0].Name != "acl" || rows[1].Source != src {
			t.Fatalf("rows: %+v %v", rows, err)
		}
		clear := func() error {
			return s.InTx(ctx, "", func(tx *store.Tx) error {
				return tx.ClearTenantDocuments(ctx, tn.ID, pkgtype.DuckDBExtension, src, "geo")
			})
		}
		if err := clear(); err != nil {
			t.Fatal(err)
		}
		if err := clear(); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cleared twice: %v", err)
		}
	})
}
