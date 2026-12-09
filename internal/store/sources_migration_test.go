package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0069 (spec 0053 phase 5a-4) on a level-68 store holding a live, a deleting and a deleted
// tenant (raw rows): each tenant gets its source's row, removed at its deletion's start for the
// deleting and the deleted one; the catalogue's tables lose tenant_id (and builds legacy_duplicate),
// a release's source its default; a live upstream's name is unique in its tenant (until 5b), a live
// tenant's among tenants; a level-68 binary no longer runs here (min_reader 69).
func TestMigrationSources(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s, at, id := level67(t, e)
		if err := store.MigrateTo(ctx, s, 68); err != nil {
			t.Fatal(err)
		}
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version, deleting_at) VALUES (?, 'old', '', 'suspended', ?, 1, ?)",
				id("o"), at, at},
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version, deleting_at, deleted_at) " +
				"VALUES (?, 'gone', '', 'suspended', ?, 1, ?, ?)", id("x"), at, at, at},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 68); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-68 binary: %v", err)
		}
		// one row a tenant, its id the tenant's, removed at its deletion's start
		for _, c := range []struct {
			where string
			args  []any
		}{
			{"kind = 'tenant' AND id = ? AND tenant_id = ? AND name = 'acme' AND removed_at IS NULL", []any{id("t"), id("t")}},
			{"kind = 'tenant' AND id = ? AND tenant_id = ? AND name = 'old' AND removed_at = (SELECT deleting_at FROM tenants WHERE id = ?)",
				[]any{id("o"), id("o"), id("o")}},
			{"kind = 'tenant' AND id = ? AND tenant_id = ? AND name = 'gone' AND removed_at = (SELECT deleting_at FROM tenants WHERE id = ?)",
				[]any{id("x"), id("x"), id("x")}},
		} {
			if n, err := store.CountRaw(ctx, s, "sources", c.where, c.args...); err != nil || n != 1 {
				t.Errorf("sources where %s: %d %v", c.where, n, err)
			}
		}
		if n, err := store.CountRaw(ctx, s, "sources", "1 = 1"); err != nil || n != 3 {
			t.Fatalf("sources: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "sources", "kind = 'tenant' AND id = ? AND tenant_id = ?", id("o"), id("o")); err != nil || n != 1 {
			t.Fatalf("a deleting tenant's source is still its: %d %v", n, err)
		}
		// the catalogue is the server's
		for _, c := range [][2]string{{"builds", "tenant_id"}, {"builds", "legacy_duplicate"}, {"build_license_keys", "tenant_id"},
			{"entry_meta", "tenant_id"}} {
			if _, err := store.CountRaw(ctx, s, c[0], c[1]+" IS NOT NULL"); err == nil {
				t.Errorf("%s.%s stays", c[0], c[1])
			}
		}
		// a release names its source: no default
		own := store.TenantSource(id("t"))
		if err := store.ExecRaw(ctx, s, "INSERT INTO builds (id, source, name, package_version, platform, abi, duckdb_version, slot, "+
			"body_hash, origin, created_at, created_by, checked) VALUES (?, ?, 'acl', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, "+
			"'admin', ?, 'os:1:t', ?)", id("b"), own, strings.Repeat("1", 64), at, true); err != nil {
			t.Fatal(err)
		}
		if err := store.ExecRaw(ctx, s, "INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, "+
			"visibility, seq, created_at, created_by, state_changed_at, state_changed_by, version, origin) VALUES (?, ?, ?, ?, 'acl', '1.0', "+
			"'linux_amd64', 'v2.0.0', 'active', 'public', 1, ?, 'os:1:t', ?, 'os:1:t', 1, 'placement')", id("r"), id("t"), id("c"), id("b"),
			at, at); err == nil {
			t.Error("a release without its source stored")
		}
		// a live upstream's name is unique in its tenant, a removed one's is free; another tenant's
		// upstream has a name of its own (until 5b)
		upstream := func(sid, tenant string, removed bool) error {
			q := "INSERT INTO sources (id, kind, name, tenant_id) VALUES (?, 'upstream', 'core', ?)"
			args := []any{sid, tenant}
			if removed {
				q = "INSERT INTO sources (id, kind, name, tenant_id, removed_at) VALUES (?, 'upstream', 'core', ?, ?)"
				args = append(args, at)
			}
			return store.ExecRaw(ctx, s, q, args...)
		}
		if err := upstream(id("u"), id("t"), true); err != nil {
			t.Fatal(err)
		}
		if err := upstream(id("v"), id("t"), false); err != nil {
			t.Fatalf("a live upstream named as a removed one: %v", err)
		}
		if err := upstream(id("w"), id("t"), false); err == nil {
			t.Error("two live upstreams of one name in a tenant stored")
		}
		if err := upstream(id("w"), id("o"), false); err != nil {
			t.Errorf("another tenant's upstream of the name: %v", err)
		}
		if err := store.ExecRaw(ctx, s, "INSERT INTO sources (id, kind, name, tenant_id) VALUES (?, 'tenant', 'acme', ?)", id("y"), id("y")); err == nil {
			t.Error("two live tenants of one name stored")
		}
		if err := upstream(id("t"), id("t"), true); err != nil {
			t.Fatalf("an upstream source with a tenant's id (another kind): %v", err)
		}
	})
}
