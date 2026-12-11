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
// type, source and name: another name, type or tenant sees nothing by it; by a row the server's
// documents and the source's own readers heads only, never one the source keeps to its
// administrators nor an older version behind such a head), or written by an upstream source; nothing
// else. The server sees every document.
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
			inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), b) })
		}
		docOf := func(title, source, body, writer, kind, visibility, supersedes string) string {
			a := store.Attachment{Source: source, PackageType: pkgtype.DuckDBExtension, Name: "geo", BodyHash: body, Kind: kind,
				MediaType: "text/markdown", Title: title, Size: 1, ContentHash: strings.Repeat("0", 64), Summary: `{}`, WrittenBy: writer,
				AttachedBy: "os:1:t", Visibility: visibility, Supersedes: supersedes}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &a) })
			return a.ID
		}
		doc := func(title, source, body, writer string) string {
			return docOf(title, source, body, writer, store.KindNotes, store.VisibleReaders, "")
		}
		doc("own's server report", own, ob.BodyHash, store.WriterServer)
		doc("own's notes", own, ob.BodyHash, store.WriterSource)
		// the source's own, kept to its administrators; a readers SBOM superseded by an administrators one
		docOf("own's private review", own, ob.BodyHash, store.WriterSource, store.KindReview, store.VisibleAdministrators, "")
		old := docOf("own's old sbom", own, ob.BodyHash, store.WriterSource, store.KindSBOM, store.VisibleReaders, "")
		docOf("own's new sbom", own, ob.BodyHash, store.WriterSource, store.KindSBOM, store.VisibleAdministrators, old)
		// the server's, kept to administrators: a row shows it (its visibility is for the index)
		docOf("own's server notes", own, ob.BodyHash, store.WriterServer, store.KindSBOM, store.VisibleAdministrators, "")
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
		ownAll := []string{"own's server report", "own's notes", "own's private review", "own's old sbom", "own's new sbom", "own's server notes"}
		check("the source", acme.ID, append(ownAll, "upstream's own")...)
		check("another tenant", other.ID, "upstream's own")
		check("the server", "", append(ownAll, "upstream's server report", "upstream's own")...)
		// rows of another name, another type, another tenant show nothing
		set(other.ID, pkgtype.DuckDBExtension, own, "acl")
		set(other.ID, "adbc_driver", own, "geo")
		set(acme.ID, pkgtype.DuckDBExtension, own, "geo") // the source's own row: nothing more
		check("rows of other entries", other.ID, "upstream's own")
		// a server administrator's row shows the entry's documents, whoever wrote them
		set(other.ID, pkgtype.DuckDBExtension, own, "geo")
		check("a row of acme's geo", other.ID, "own's server report", "own's notes", "own's server notes", "upstream's own")
		set(acme.ID, pkgtype.DuckDBExtension, up, "geo")
		check("a row of the upstream's geo", acme.ID, append(ownAll, "upstream's server report", "upstream's own")...)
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
		rows, err := s.ListTenantDocuments(ctx, tn.ID, store.TenantDocumentsAfter{}, 0)
		if err != nil || len(rows) != 2 || rows[0].Name != "acl" || rows[1].Source != src {
			t.Fatalf("rows: %+v %v", rows, err)
		}
		// keyset pages by (type, source, name): a later name of the same source, then another type
		if _, _, err := row(src, "hex", "os:1:a"); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.SetTenantDocuments(ctx, &store.TenantDocuments{TenantID: tn.ID, PackageType: "adbc_driver", Source: src, Name: "aa", SetBy: "os:1:a"})
			return err
		})
		var seen []string
		after := store.TenantDocumentsAfter{}
		for range 5 {
			page, err := s.ListTenantDocuments(ctx, tn.ID, after, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			seen = append(seen, page[0].PackageType+"/"+page[0].Name)
			after = store.TenantDocumentsAfter{PackageType: page[0].PackageType, Source: page[0].Source, Name: page[0].Name}
		}
		if want := []string{"adbc_driver/aa", "duckdb_extension/acl", "duckdb_extension/geo", "duckdb_extension/hex"}; !slices.Equal(seen, want) {
			t.Fatalf("pages: %v, want %v", seen, want)
		}
		clear := func() error {
			return s.InTx(ctx, "", func(tx *store.Tx) error {
				return tx.ClearTenantDocuments(ctx, tn.ID, pkgtype.DuckDBExtension, src, "geo")
			})
		}
		// one entry's row (spec 0053 phase 5c-9): by its tenant, type, source and name, none of another
		if d, err := s.TenantDocumentsOf(ctx, tn.ID, pkgtype.DuckDBExtension, src, "geo"); err != nil || d.SetBy != "os:1:a" || d.Name != "geo" ||
			d.Source != src || d.SetAt.IsZero() {
			t.Fatalf("one row: %+v %v", d, err)
		}
		if d, err := s.TenantDocumentsOf(ctx, tn.ID, "adbc_driver", src, "aa"); err != nil || d.PackageType != "adbc_driver" {
			t.Fatalf("one row of another type: %+v %v", d, err)
		}
		for _, k := range [][4]string{{tn.ID, "adbc_driver", src, "geo"}, {tn.ID, pkgtype.DuckDBExtension, store.TenantSource(tn.ID), "geo"},
			{tn.ID, pkgtype.DuckDBExtension, src, "ge"}, {store.NewID(), pkgtype.DuckDBExtension, src, "geo"}} {
			if _, err := s.TenantDocumentsOf(ctx, k[0], k[1], k[2], k[3]); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("no row %v: %v", k, err)
			}
		}
		if err := clear(); err != nil {
			t.Fatal(err)
		}
		if err := clear(); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cleared twice: %v", err)
		}
		if _, err := s.TenantDocumentsOf(ctx, tn.ID, pkgtype.DuckDBExtension, src, "geo"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a cleared row read: %v", err)
		}
	})
}

// A purge and the documents (spec 0053 phase 5b-2, post-PR review): the purge deletes the source's
// own documents of the body in its transaction, so the same body published again starts with none;
// the tombstone keeps the server's, which the server's view lists (marked as on a purged build) and a
// tenant's does not, until the body revives.
func TestPurgeDocuments(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		own := store.TenantSource(tn.ID)
		b := cppBuild(tn, "tresor", "1.0", "a")
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
		doc := func(writer string) store.Attachment {
			a := store.Attachment{Source: own, PackageType: pkgtype.DuckDBExtension, Name: "tresor", BodyHash: b.BodyHash, Kind: store.KindNotes,
				MediaType: "text/markdown", Title: writer, Size: 1, ContentHash: strings.Repeat("0", 64), Summary: `{}`, WrittenBy: writer,
				AttachedBy: "os:1:t", Visibility: store.VisibleReaders}
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &a) })
			return a
		}
		mine, theirs := doc(store.WriterSource), doc(store.WriterServer)
		list := func(tenant string) map[string]bool {
			t.Helper()
			as, err := s.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "tresor", Tenant: tenant})
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]bool{}
			for _, a := range as {
				out[a.ID] = a.BuildPurged
			}
			return out
		}
		if got := list(""); len(got) != 2 || got[mine.ID] || got[theirs.ID] {
			t.Fatalf("before the purge: %v", got)
		}
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, "", b.ID); return err })
		if _, err := s.GetAttachment(ctx, mine.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the source's document kept by the purge: %v", err)
		}
		if got := list(""); len(got) != 1 || !got[theirs.ID] {
			t.Fatalf("the server's view of the tombstone: %v", got)
		}
		if got := list(tn.ID); len(got) != 0 {
			t.Fatalf("the tenant's view of the tombstone: %v", got)
		}
		// the same body again: the server's document is read again, not purged; the source's never comes back
		noErr(t, store.ExecRaw(ctx, s, "UPDATE builds SET purged_at = NULL WHERE id = ?", b.ID))
		if got := list(tn.ID); len(got) != 1 || got[theirs.ID] {
			t.Fatalf("the tenant's view after the revival: %v", got)
		}
	})
}
