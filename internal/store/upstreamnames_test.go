package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0049 (spec 0039 PR 2) needs a reader at 49: a level-48 binary would fetch no
// discovered name, and count none in the tenant's cells.
func TestMigrationUpstreamNames(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 48); err != nil {
			t.Fatal(err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 49 AND min_reader = 49"); err != nil || n != 1 {
			t.Fatalf("migration 0049 needs a reader at 49: %d %v", n, err)
		}
		if err := store.CheckAs(ctx, s, 48); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-48 binary on a level-49 database: %v", err)
		}
	})
}

// Spec 0039 PR 2: a "*" mirror's names on every dialect: kept within the room, a cut listing
// removing none, a complete one removing those that left; a name listed later is its entry's, counted
// once; the upstream's removal takes them.
func TestUpstreamNames(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		at := store.TimeArg(s, time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC))
		const tid, cid = "t0000000-0000-0000-0000-000000000000", "c0000000-0000-0000-0000-000000000000"
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)", tid, at},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)", cid, tid, at},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatal(err)
			}
		}
		u := store.Upstream{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://r.example",
			Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchLazy,
			Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "*"}}}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		set := func(names []string, complete bool, room int) int {
			t.Helper()
			var over int
			inTx(t, s, func(tx *store.Tx) error {
				cur, err := tx.GetUpstreamByID(ctx, u.ID)
				if err != nil {
					return err
				}
				_, over, err = tx.SetUpstreamNames(ctx, cur, names, complete, room)
				return err
			})
			return over
		}
		get := func() store.Upstream {
			t.Helper()
			var cur store.Upstream
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				cur, err = tx.GetUpstreamByID(ctx, u.ID)
				return err
			})
			return cur
		}
		if over := set([]string{"a", "b", "c"}, true, 2); over != 1 || !slices.Equal(get().Discovered, []string{"a", "b"}) {
			t.Fatalf("within the room: %d %v", over, get().Discovered)
		}
		// a cut listing removes nothing and adds within the room
		if over := set([]string{"c", "d"}, false, 3); over != 1 || !slices.Equal(get().Discovered, []string{"a", "b", "c"}) {
			t.Fatalf("a cut listing: %d %v", over, get().Discovered)
		}
		// a complete one removes those that left
		if set([]string{"b", "c"}, true, 3); !slices.Equal(get().Discovered, []string{"b", "c"}) {
			t.Fatalf("a complete listing: %v", get().Discovered)
		}
		// b listed: its entry's, counted once
		inTx(t, s, func(tx *store.Tx) error { return tx.PutUpstreamEntry(ctx, u.ID, store.UpstreamEntry{Name: "b"}) })
		if cur := get(); !slices.Equal(cur.Discovered, []string{"c"}) || len(cur.Names()) != 2 {
			t.Fatalf("b listed: %v", cur.Names())
		}
		cur := get()
		inTx(t, s, func(tx *store.Tx) error { return tx.DeleteUpstream(ctx, cur, 0) })
		if n, err := store.CountRaw(ctx, s, "upstream_names", "1 = 1"); err != nil || n != 0 {
			t.Fatalf("names left: %d %v", n, err)
		}
	})
}

// Migration 0074 (spec 0053 phase 5b-5) on every dialect: a level-73 store holding an upstream (or a
// build, or a row naming a source) is refused with nothing applied, as every migration of phase 5 that
// changes meaning refuses it (liftClean: start from a fresh store); a store with none passes. From
// then on a second live upstream of a name is refused whatever its tenant, a removed one's row keeps
// its name and frees it, and a tenant source may bear an upstream's name; a level-73 binary no longer
// runs here (min_reader 74).
func TestMigrationUpstreamNamesServerWide(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		level73 := func() (*store.Store, any, func(string) string) {
			s, at, id := level67(t, e)
			if err := store.MigrateTo(ctx, s, 73); err != nil {
				t.Fatal(err)
			}
			for _, q := range [][]any{
				{"INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'beta', '', 'active', ?, 1)", id("b"), at},
				{"INSERT INTO sources (id, kind, name, tenant_id) VALUES (?, 'tenant', 'beta', ?)", id("b"), id("b")},
			} {
				if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
			return s, at, id
		}
		s, at, id := level73()
		for _, q := range [][]any{
			{"INSERT INTO upstreams (id, tenant_id, name, kind, mode, visibility, state, version, request_dry_run, created_at, created_by) " +
				"VALUES (?, ?, 'core', 'duckdb-core', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')", id("u"), id("t"), false, at},
			{"INSERT INTO sources (id, kind, name, tenant_id) VALUES (?, 'upstream', 'core', ?)", id("u"), id("t")},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		err := s.Migrate(ctx)
		if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0074_upstream_names") ||
			!strings.Contains(err.Error(), "holds an upstream,") {
			t.Fatalf("a level-73 store holding an upstream: %v", err)
		}
		if err := store.CheckAs(ctx, s, 73); err != nil {
			t.Fatalf("applied: %v", err)
		}

		s, at, id = level73()
		if err := store.MigrateTo(ctx, s, 74); err != nil { // sources keep tenant_id until 0075
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 73); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-73 binary: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 74 AND min_reader = 74"); err != nil || n != 1 {
			t.Fatalf("migration 0074 needs a reader at 74: %d %v", n, err)
		}
		source := func(sid, kind, name, tenant string, removed bool) error {
			q, args := "INSERT INTO sources (id, kind, name, tenant_id) VALUES (?, ?, ?, ?)", []any{sid, kind, name, tenant}
			if removed {
				q, args = "INSERT INTO sources (id, kind, name, tenant_id, removed_at) VALUES (?, ?, ?, ?, ?)", append(args, at)
			}
			return store.ExecRaw(ctx, s, q, args...)
		}
		if err := source(id("u"), "upstream", "core", id("t"), false); err != nil {
			t.Fatal(err)
		}
		if err := source(id("w"), "upstream", "core", id("b"), false); err == nil {
			t.Error("another tenant's live upstream named as a live one stored")
		}
		if err := source(id("w"), "upstream", "core", id("t"), false); err == nil {
			t.Error("the tenant's second live upstream of a name stored")
		}
		for _, c := range []struct {
			sid, kind, name, tenant string
			removed                 bool
		}{{id("x"), "upstream", "core", id("b"), true}, {id("y"), "upstream", "edge", id("b"), false}, {id("z"), "tenant", "core", id("z"), false}} {
			if err := source(c.sid, c.kind, c.name, c.tenant, c.removed); err != nil {
				t.Errorf("%+v: %v", c, err)
			}
		}
		if err := store.ExecRaw(ctx, s, "UPDATE sources SET removed_at = ? WHERE kind = 'upstream' AND id = ?", at, id("u")); err != nil {
			t.Fatal(err)
		}
		if err := source(id("w"), "upstream", "core", id("b"), false); err != nil {
			t.Errorf("a removed upstream's name taken by another tenant: %v", err)
		}
	})
}
