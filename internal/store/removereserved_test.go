package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0061 (spec 0052) on a level-60 database that holds reserved names with their sources, a
// tenant shadow, a tenant whose shadows were backfilled and entries with allow_reserved: the three
// reserved tables, shadows and both columns are gone, an upstream's entries are read and written
// without the column, and a level-60 binary no longer runs here (min_reader 61).
func TestMigrationRemoveReserved(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 60); err != nil {
			t.Fatal(err)
		}
		now := store.TimeArg(s, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
		const tid, cid, uid = "t0000000-0000-0000-0000-000000000000", "c0000000-0000-0000-0000-000000000000", "u0000000-0000-0000-0000-000000000000"
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version, shadows_backfilled) VALUES (?, 'acme', '', 'active', ?, 1, ?)", tid, now, true},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)", cid, tid, now},
			{"INSERT INTO reserved_names (package_type, name, kind, added_at) VALUES ('duckdb_extension', 'kista_x', 'core', ?)", now},
			{"INSERT INTO reserved_name_sources (package_type, name, source, added_at) VALUES ('duckdb_extension', 'kista_x', 'admin:os:1:t', ?)", now},
			{"UPDATE reserved_version SET version = version + 1 WHERE id = 1"},
			{"INSERT INTO shadows (tenant_id, name, created_at, created_by) VALUES (?, 'httpfs', ?, 'os:1:t')", tid, now},
			{"INSERT INTO upstreams (id, tenant_id, name, kind, prefix, channel_id, mode, visibility, state, version, request_dry_run, created_at, created_by) " +
				"VALUES (?, ?, 'repo', 'repository', 'https://r.example', ?, 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')", uid, tid, cid, false, now},
			{"INSERT INTO upstream_platforms (upstream_id, platform) VALUES (?, 'linux_amd64')", uid},
			{"INSERT INTO upstream_entries (upstream_id, name, allow_reserved, eager) VALUES (?, 'httpfs', ?, ?)", uid, true, false},
			{"INSERT INTO upstream_entries (upstream_id, name, allow_reserved, eager) VALUES (?, 'acl', ?, ?)", uid, false, true},
			{"INSERT INTO upstream_versions (upstream_id, name, package_version) VALUES (?, 'acl', '1.0')", uid},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		if n, err := store.CountRaw(ctx, s, "reserved_names", "kind = 'core'"); err != nil || n < 2 {
			t.Fatalf("the seed of migration 0030 and the name added: %d %v", n, err)
		}
		if err := store.MigrateTo(ctx, s, store.LastBeforeClean); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 61 AND min_reader = 61"); err != nil || n != 1 {
			t.Fatalf("migration 0061 needs a reader at 61: %d %v", n, err)
		}
		for _, table := range []string{"reserved_names", "reserved_name_sources", "reserved_version", "shadows"} {
			if _, err := store.CountRaw(ctx, s, table, "1 = 1"); err == nil {
				t.Errorf("%s is still there", table)
			}
		}
		if _, err := store.CountRaw(ctx, s, "upstream_entries", "allow_reserved IS NOT NULL"); err == nil {
			t.Error("upstream_entries.allow_reserved is still there")
		}
		if _, err := store.CountRaw(ctx, s, "tenants", "shadows_backfilled IS NOT NULL"); err == nil {
			t.Error("tenants.shadows_backfilled is still there")
		}
		if tn, err := s.GetTenant(ctx, "acme"); err != nil || tn.ID != tid {
			t.Fatalf("the tenant: %+v %v", tn, err)
		}
		if _, err := s.GetServeChannel(ctx, "acme", "prod"); err != nil {
			t.Fatalf("the channel as serving reads it: %v", err)
		}
		// the entries from before, and one written since
		inTx(t, s, func(tx *store.Tx) error {
			u, err := tx.GetUpstreamAt63(ctx, tid, "repo")
			if err != nil {
				return err
			}
			want := []store.UpstreamEntry{{Name: "acl", Versions: []string{"1.0"}, Eager: true}, {Name: "httpfs"}}
			if !slices.EqualFunc(u.Entries, want, func(a, b store.UpstreamEntry) bool {
				return a.Name == b.Name && a.Eager == b.Eager && slices.Equal(a.Versions, b.Versions)
			}) {
				t.Errorf("the entries from before: %+v", u.Entries)
			}
			return tx.PutUpstreamEntry(ctx, u.ID, store.UpstreamEntry{Name: "json", Versions: []string{"2.0"}})
		})
		inTx(t, s, func(tx *store.Tx) error {
			u, err := tx.GetUpstreamAt63(ctx, tid, "repo")
			if e, ok := u.Entry("json"); err == nil && (!ok || !slices.Equal(e.Versions, []string{"2.0"}) || len(u.Entries) != 3) {
				t.Errorf("an entry written since: %+v", u.Entries)
			}
			return err
		})
		if err := store.CheckAs(ctx, s, 60); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-60 binary on a level-61 database: %v", err)
		}
	})
}
