package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0070 (spec 0053 phase 5b-1) on a bootstrapped level-69 store (raw rows): taken_back is
// made, unique on its six members (no other index), with no writer column (only a server
// administrator lifts); the body index covers purged_at (the collector's tombstone check);
// withdrawn_versions and builds.withdrawn_reason go; a remote's revocations go (the owner's: never
// read or applied): upstream_revocations, upstream_blocks, upstream_yanks, upstreams.revocations and
// revocations_etag (remote_kista stays), and builds.revoked_at; the verb publish leaves every grant
// and group grant, one left with no verb deleted and one that became the same as an older one
// deleted (the older stays), the rest kept with their other verbs. A level-69 binary no longer runs
// here (min_reader 70).
func TestMigrationTakenBack(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s, at, id := level67(t, e)
		if err := store.MigrateTo(ctx, s, 69); err != nil {
			t.Fatal(err)
		}
		later := store.TimeArg(s, time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC))
		grant := func(n, kind, value, verbs string, when any) []any {
			return []any{"INSERT INTO grants (id, tenant_id, issuer_id, kind, value, package_type, verbs, created_at, created_by) " +
				"VALUES (?, ?, ?, ?, ?, '*', ?, ?, 'os:1:t')", id(n), id("t"), id("i"), kind, value, verbs, when}
		}
		groupGrant := func(n, value, verbs string, when any) []any {
			return []any{"INSERT INTO package_group_grants (id, tenant_id, group_id, issuer_id, kind, value, verbs, created_at, created_by) " +
				"VALUES (?, ?, ?, ?, 'role', ?, ?, ?, 'os:1:t')", id(n), id("t"), id("g"), id("i"), value, verbs, when}
		}
		for _, q := range [][]any{
			// publish alone; first, in the middle and last; making a newer grant the same as the
			// older issuer-wide one (b: install); a grant without it
			grant("1", "role", "dev", "publish", at),
			grant("2", "issuer", "", "publish install", later),
			grant("3", "role", "ops", "admin publish install", at),
			grant("4", "role", "ci", "promote publish", at),
			grant("5", "subject", "ann", "audit", at),
			// the group's: d (level67's, install publish), the same as an older one, mixed
			groupGrant("e", "dev", "install", at),
			groupGrant("f", "dev", "install publish", later),
			groupGrant("h", "qa", "publish install", at),
			groupGrant("j", "ops", "publish", at),
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 69); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-69 binary: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 70 AND min_reader = 70"); err != nil || n != 1 {
			t.Fatalf("migration 0070 needs a reader at 70: %d %v", n, err)
		}
		tables, err := store.Tables(ctx, s)
		if err != nil || !slices.Contains(tables, "taken_back") {
			t.Fatalf("the tables: %v %v", tables, err)
		}
		for _, gone := range []string{"withdrawn_versions", "upstream_revocations", "upstream_blocks", "upstream_yanks"} {
			if slices.Contains(tables, gone) {
				t.Errorf("%s stays", gone)
			}
		}
		for _, c := range [][2]string{{"builds", "withdrawn_reason"}, {"builds", "revoked_at"}, {"upstreams", "revocations"},
			{"upstreams", "revocations_etag"}} {
			if _, err := store.CountRaw(ctx, s, c[0], c[1]+" IS NOT NULL"); err == nil {
				t.Errorf("%s.%s stays", c[0], c[1])
			}
		}
		if _, err := store.CountRaw(ctx, s, "upstreams", "remote_kista = ?", true); err != nil {
			t.Errorf("upstreams.remote_kista, what names discovery reads: %v", err)
		}
		// the unique index's leading columns are the version's: no second index
		idx := map[string][2]string{"sqlite": {"sqlite_master", "type = 'index' AND name = ?"}, "postgres": {"pg_indexes", "indexname = ?"},
			"sqlserver": {"sys.indexes", "name = ?"}}[e.Name]
		if n, err := store.CountRaw(ctx, s, idx[0], idx[1], "ix_taken_back_version"); err != nil || n != 0 {
			t.Errorf("ix_taken_back_version: %d %v", n, err)
		}
		if _, err := store.CountRaw(ctx, s, "builds", "withdrawn_at IS NOT NULL"); err != nil {
			t.Errorf("builds.withdrawn_at, the row's mark: %v", err)
		}
		if _, err := store.CountRaw(ctx, s, "builds", "purged_at IS NOT NULL"); err != nil {
			t.Errorf("builds.purged_at, a tombstone's mark: %v", err)
		}
		if _, err := store.CountRaw(ctx, s, "taken_back", "written_by IS NOT NULL"); err == nil {
			t.Error("taken_back.written_by: a lift is the server's alone")
		}
		// the body index covers purged_at (DeadBodies' and DeleteBody's tombstone check)
		bodyIndex := map[string][2]string{
			"sqlite":   {"sqlite_master", "type = 'index' AND name = 'ix_builds_body' AND sql LIKE '%purged_at%'"},
			"postgres": {"pg_indexes", "indexname = 'ix_builds_body' AND indexdef LIKE '%purged_at%'"},
			"sqlserver": {"sys.index_columns ic JOIN sys.indexes i ON i.object_id = ic.object_id AND i.index_id = ic.index_id " +
				"JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id",
				"i.name = 'ix_builds_body' AND c.name = 'purged_at'"}}[e.Name]
		if n, err := store.CountRaw(ctx, s, bodyIndex[0], bodyIndex[1]); err != nil || n != 1 {
			t.Errorf("ix_builds_body covering purged_at: %d %v", n, err)
		}
		// grants: publish gone, empty and duplicate grants deleted
		for _, c := range []struct {
			table, id, verbs string // verbs "": deleted
		}{{"grants", id("a"), "admin install"}, {"grants", id("b"), "install"}, {"grants", id("1"), ""}, {"grants", id("2"), ""},
			{"grants", id("3"), "admin install"}, {"grants", id("4"), "promote"}, {"grants", id("5"), "audit"},
			{"package_group_grants", id("d"), "install"}, {"package_group_grants", id("e"), "install"}, {"package_group_grants", id("f"), ""},
			{"package_group_grants", id("h"), "install"}, {"package_group_grants", id("j"), ""}} {
			want := int64(1)
			where, args := "id = ? AND verbs = ?", []any{c.id, c.verbs}
			if c.verbs == "" {
				want, where, args = 0, "id = ?", []any{c.id}
			}
			if n, err := store.CountRaw(ctx, s, c.table, where, args...); err != nil || n != want {
				t.Errorf("%s %s: %d %v (want verbs %q)", c.table, c.id, n, err, c.verbs)
			}
		}
		if n, _ := store.CountRaw(ctx, s, "grants", "verbs LIKE '%publish%'"); n != 0 {
			t.Errorf("grants naming publish: %d", n)
		}
		// taken_back: unique on its six members
		row := func(n, platform, body string) error {
			return store.ExecRaw(ctx, s, "INSERT INTO taken_back (id, source, package_type, name, package_version, platform, body_hash, taken_by, "+
				"reason, taken_at) VALUES (?, ?, 'duckdb_extension', 'acl', '1.0', ?, ?, 'os:1:t', 'CVE', ?)", id(n),
				store.TenantSource(id("t")), platform, body, at)
		}
		noErr(t, row("v", "", ""))
		noErr(t, row("w", "linux_amd64", "aa"))
		if err := row("x", "", ""); err == nil {
			t.Error("a second row of the version stored")
		}
		if err := row("y", "linux_amd64", "aa"); err == nil {
			t.Error("a second row of the build stored")
		}
		// read through today's code: the version's row refuses its builds
		b := store.Build{Source: store.TenantSource(id("t")), PackageType: "duckdb_extension", Name: "acl", PackageVersion: "1.0",
			Platform: "osx_arm64", BodyHash: "cc"}
		if taken, err := s.TakenBack(ctx, b); err != nil || !taken {
			t.Errorf("the version's row: %v %v", taken, err)
		}
		if rows, err := s.TakeBacks(ctx, store.TakeBackFilter{Name: "acl"}); err != nil || len(rows) != 2 {
			t.Errorf("the rows: %+v %v", rows, err)
		}
	})
}
