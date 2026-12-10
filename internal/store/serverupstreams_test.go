package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0075 (spec 0053 phase 5b-6) on every dialect: a level-74 store holding an upstream, a
// bundle's upload or a bundle's import is refused with nothing applied (liftClean: start from a fresh
// store); a store with none passes, its tenants' sources kept. From then on upstreams, bundle_imports,
// bundle_uploads, license_syncs and sources have no tenant_id, an upstream's name is unique, and a
// level-74 binary no longer runs here (min_reader 75).
func TestMigrationServerUpstreams(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		level74 := func() (*store.Store, any, func(string) string) {
			s, at, id := level67(t, e)
			if err := store.MigrateTo(ctx, s, 74); err != nil {
				t.Fatal(err)
			}
			return s, at, id
		}
		for _, c := range []struct {
			what string
			rows [][]any
		}{
			{"an upstream,", [][]any{
				{"INSERT INTO upstreams (id, tenant_id, name, kind, mode, visibility, state, version, request_dry_run, created_at, created_by) " +
					"VALUES (?, ?, 'core', 'duckdb-core', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')", "u", "t", false, "at"},
				{"INSERT INTO sources (id, kind, name, tenant_id) VALUES (?, 'upstream', 'core', ?)", "u", "t"},
			}},
			{"a bundle's upload,", [][]any{
				{"INSERT INTO bundle_uploads (id, tenant_id, size, chunk_size, options, state, attempts, created_by, created_at, updated_at) " +
					"VALUES (?, ?, 10, 10, '{}', 'uploading', 0, 'os:1:t', ?, ?)", "p", "t", "at", "at"},
			}},
			{"a bundle's import,", [][]any{
				{"INSERT INTO bundle_imports (id, tenant_id, manifest_id, manifest_created_at, manifest_sha256, exporter, bundle_key, dry_run, " +
					"state, counts, started_at, actor) VALUES (?, ?, ?, ?, ?, '{}', ?, ?, 'done', '{}', ?, 'os:1:t')",
					"m", "t", "n", "at", strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64), false, "at"},
			}},
		} {
			s, at, id := level74()
			for _, q := range c.rows {
				args := make([]any, 0, len(q)-1)
				for _, a := range q[1:] {
					switch a {
					case "at":
						a = at
					case "u", "t", "p", "m", "n":
						a = id(a.(string))
					}
					args = append(args, a)
				}
				if err := store.ExecRaw(ctx, s, q[0].(string), args...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
			err := s.Migrate(ctx)
			if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0075_server_upstreams") ||
				!strings.Contains(err.Error(), "holds "+c.what) {
				t.Fatalf("a level-74 store holding %s %v", c.what, err)
			}
			if err := store.CheckAs(ctx, s, 74); err != nil {
				t.Fatalf("applied: %v", err)
			}
		}

		s, at, id := level74()
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 74); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-74 binary: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 75 AND min_reader = 75"); err != nil || n != 1 {
			t.Fatalf("migration 0075 needs a reader at 75: %d %v", n, err)
		}
		// the tenant's source kept, without a tenant
		if n, err := store.CountRaw(ctx, s, "sources", "kind = 'tenant' AND id = ? AND name = 'acme'", id("t")); err != nil || n != 1 {
			t.Fatalf("the tenant's source: %d %v", n, err)
		}
		for _, table := range []string{"upstreams", "bundle_imports", "bundle_uploads", "license_syncs", "sources"} {
			if _, err := store.CountRaw(ctx, s, table, "tenant_id IS NULL"); err == nil {
				t.Errorf("%s still has tenant_id", table)
			}
		}
		upstream := func(uid, name string) error {
			return store.ExecRaw(ctx, s, "INSERT INTO upstreams (id, name, kind, mode, visibility, state, version, request_dry_run, created_at, "+
				"created_by) VALUES (?, ?, 'duckdb-core', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')", uid, name, false, at)
		}
		if err := upstream(id("u"), "core"); err != nil {
			t.Fatal(err)
		}
		if err := upstream(id("w"), "core"); err == nil {
			t.Error("a second upstream named core stored")
		}
		for _, q := range [][]any{
			{"INSERT INTO sources (id, kind, name) VALUES (?, 'upstream', 'core')", id("u")},
			{"INSERT INTO license_syncs (upstream_id, last_run_at, last_result) VALUES (?, ?, '{}')", id("u"), at},
			{"INSERT INTO upstream_keys (upstream_id, fingerprint) VALUES (?, ?)", id("u"), "sha256:" + strings.Repeat("c", 64)},
			{"INSERT INTO bundle_uploads (id, size, chunk_size, options, state, attempts, created_by, created_at, updated_at) " +
				"VALUES (?, 10, 10, '{}', 'uploading', 0, 'os:1:t', ?, ?)", id("p"), at, at},
			{"INSERT INTO bundle_upload_chunks (upload_id, n, object_key, size, sha256, received_at) VALUES (?, 0, 'uploads/x', 10, ?, ?)",
				id("p"), strings.Repeat("d", 64), at},
			{"INSERT INTO bundle_imports (id, manifest_id, manifest_created_at, manifest_sha256, exporter, bundle_key, dry_run, state, counts, " +
				"started_at, actor) VALUES (?, ?, ?, ?, '{}', ?, ?, 'done', '{}', ?, 'os:1:t')",
				id("m"), id("n"), at, strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64), false, at},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Errorf("%s: %v", q[0], err)
			}
		}
		// an upstream's children still cascade with it
		if err := store.ExecRaw(ctx, s, "DELETE FROM upstreams WHERE id = ?", id("u")); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"license_syncs", "upstream_keys"} {
			if n, err := store.CountRaw(ctx, s, table, "upstream_id = ?", id("u")); err != nil || n != 0 {
				t.Errorf("%s left by the upstream's delete: %d %v", table, n, err)
			}
		}
	})
}
