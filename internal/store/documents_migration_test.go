package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0071 (spec 0053 phase 5b-2) on a bootstrapped level-70 store (raw rows): a store holding
// a document is refused with nothing applied ("start from a fresh store"); a clean
// one gets attachments made again (a source's entry and body, no tenant, origin or feed columns; its
// writer the source or the server; one successor per document) with its indexes and builds' by
// name, and tenant_documents (keyed by tenant, type, source and name; its tenant a tenant's). A
// level-70 binary no longer runs here (min_reader 71).
func TestMigrationDocuments(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		level70 := func() (*store.Store, any, func(string) string) {
			s, at, id := level67(t, e)
			if err := store.MigrateTo(ctx, s, 70); err != nil {
				t.Fatal(err)
			}
			return s, at, id
		}
		for what, seed := range map[string]string{
			"a document": "INSERT INTO attachments (id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary, origin, " +
				"attached_by, visibility, feedable, version, created_at, issuer, issuer_id, issued_at) VALUES ('d0000000-0000-0000-0000-000000000000', " +
				"'t0000000-0000-0000-0000-000000000000', '" + strings.Repeat("1", 64) + "', 'notes', 'text/markdown', 'N', 1, '" +
				strings.Repeat("0", 64) + "', '{}', 'tenant', 'os:1:t', 'administrators', ?, 1, ?, '', 'd0000000-0000-0000-0000-000000000000', ?)",
		} {
			s, at, _ := level70()
			if err := store.ExecRaw(ctx, s, seed, false, at, at); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			err := s.Migrate(ctx)
			if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0071_documents") ||
				!strings.Contains(err.Error(), "holds "+what+",") {
				t.Fatalf("a level-70 store holding %s: %v", what, err)
			}
			if err := store.CheckAs(ctx, s, 70); err != nil {
				t.Fatalf("%s: applied: %v", what, err)
			}
		}

		s, _, id := level70()
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 70); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-70 binary: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 71 AND min_reader = 71"); err != nil || n != 1 {
			t.Fatalf("migration 0071 needs a reader at 71: %d %v", n, err)
		}
		tables, err := store.Tables(ctx, s)
		if err != nil || !slices.Contains(tables, "attachments") || !slices.Contains(tables, "tenant_documents") {
			t.Fatalf("the tables: %v %v", tables, err)
		}
		for _, gone := range []string{"tenant_id", "origin", "issuer", "issuer_id", "issued_at", "feedable", "key_fp", "statement",
			"signature", "seq", "narrowed", "source_origin", "valid_until", "removed_at", "withdrawn_at"} {
			if _, err := store.CountRaw(ctx, s, "attachments", gone+" IS NOT NULL"); err == nil {
				t.Errorf("attachments.%s stays", gone)
			}
		}
		for _, kept := range []string{"source", "package_type", "name", "body_hash", "written_by", "supersedes"} {
			if _, err := store.CountRaw(ctx, s, "attachments", kept+" IS NOT NULL"); err != nil {
				t.Errorf("attachments.%s: %v", kept, err)
			}
		}
		own := store.TenantSource(id("t"))
		doc := func(n, writer, visibility string) error {
			return store.ExecRaw(ctx, s, "INSERT INTO attachments (id, source, package_type, name, body_hash, kind, media_type, title, size, "+
				"content_hash, summary, written_by, attached_by, visibility, version, created_at) VALUES (?, ?, 'duckdb_extension', 'acl', ?, "+
				"'notes', 'text/markdown', 'N', 1, ?, '{}', ?, 'os:1:t', ?, 1, ?)", id(n), own, strings.Repeat("1", 64), strings.Repeat("0", 64),
				writer, visibility, store.TimeArg(s, s.Now()))
		}
		noErr(t, doc("a", store.WriterSource, store.VisibleAdministrators))
		noErr(t, doc("b", store.WriterServer, store.VisibleReaders))
		if err := doc("c", "tenant", store.VisibleReaders); err == nil {
			t.Error("a document of an unknown writer stored")
		}
		if err := doc("e", store.WriterServer, "everyone"); err == nil {
			t.Error("a document of an unknown visibility stored")
		}
		// read through today's code
		if a, err := s.GetAttachment(ctx, id("b")); err != nil || a.Source != own || a.WrittenBy != store.WriterServer || a.Name != "acl" {
			t.Errorf("a document read back: %+v %v", a, err)
		}
		row := func(tenant string) error {
			return store.ExecRaw(ctx, s, "INSERT INTO tenant_documents (tenant_id, package_type, source, name, set_by, set_at) "+
				"VALUES (?, 'duckdb_extension', ?, 'acl', 'os:1:t', ?)", tenant, store.UpstreamSource(id("u")), store.TimeArg(s, s.Now()))
		}
		noErr(t, row(id("t")))
		if err := row(id("t")); err == nil {
			t.Error("a tenant's visibility of an entry twice")
		}
		if err := row(id("z")); err == nil {
			t.Error("a visibility row of no tenant stored")
		}
		if rows, err := s.ListTenantDocuments(ctx, id("t"), store.TenantDocumentsAfter{}, 0); err != nil || len(rows) != 1 ||
			rows[0].Source != store.UpstreamSource(id("u")) {
			t.Errorf("the tenant's rows: %+v %v", rows, err)
		}
		// the indexes: a source's entry's body, a name, a source's own documents, one successor per
		// document, builds by name and body; the tenant's body index gone with the table
		idx := map[string][2]string{"sqlite": {"sqlite_master", "type = 'index' AND name = ?"}, "postgres": {"pg_indexes", "indexname = ?"},
			"sqlserver": {"sys.indexes", "name = ?"}}[e.Name]
		for name, want := range map[string]int64{"ix_attachments_source": 1, "ix_attachments_name": 1, "ix_attachments_writer": 1,
			"ux_attachments_supersedes": 1, "ix_builds_name": 1, "ix_attachments_body": 0} {
			if n, err := store.CountRaw(ctx, s, idx[0], idx[1], name); err != nil || n != want {
				t.Errorf("index %s: %d %v, want %d", name, n, err, want)
			}
		}
		noErr(t, store.ExecRaw(ctx, s, "UPDATE attachments SET supersedes = ? WHERE id = ?", id("a"), id("b")))
		noErr(t, doc("f", store.WriterServer, store.VisibleReaders)) // without supersedes: many may
		if err := store.ExecRaw(ctx, s, "UPDATE attachments SET supersedes = ? WHERE id = ?", id("a"), id("f")); err == nil {
			t.Error("a document superseded twice")
		}
	})
}
