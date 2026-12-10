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

// Migration 0072 (spec 0053 phase 5b-3) on every dialect: a level-71 store holding a licence is
// refused with nothing applied (liftClean); licenses is made again with an id key and a nullable
// tenant (a server row), one row per entry and level (two filtered unique indexes: a tenant's row
// and a server row of one entry both stored, a second of either refused), its tenant a foreign key,
// without source, upstream_id and their index; a level-71 binary no longer runs here (min_reader 72).
func TestMigrationServerLicences(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		level71 := func() (*store.Store, any, func(string) string) {
			s, at, id := level67(t, e)
			if err := store.MigrateTo(ctx, s, 71); err != nil {
				t.Fatal(err)
			}
			return s, at, id
		}
		s, at, id := level71()
		if err := store.ExecRaw(ctx, s, "INSERT INTO licenses (tenant_id, package_type, name, entry_source, license_id, issuer, holder_id, holder, "+
			"plan_name, token, key_fp, issued_at, expires_at, grace_until, source, visibility, actor, updated_at, version) VALUES (?, "+
			"'duckdb_extension', 'acl', ?, 'l1', 'https://i.example', 'acme', '', 'pro', 't', 'k', 1, 2, 3, 'import', 'private', 'os:1:t', ?, 1)",
			id("t"), store.TenantSource(id("t")), at); err != nil {
			t.Fatal(err)
		}
		err := s.Migrate(ctx)
		if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0072_server_licences") ||
			!strings.Contains(err.Error(), "holds a licence,") {
			t.Fatalf("a level-71 store holding a licence: %v", err)
		}
		if err := store.CheckAs(ctx, s, 71); err != nil {
			t.Fatalf("applied: %v", err)
		}

		s, at, id = level71()
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 71); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-71 binary: %v", err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 72 AND min_reader = 72"); err != nil || n != 1 {
			t.Fatalf("migration 0072 needs a reader at 72: %d %v", n, err)
		}
		row := func(rid, tenant, entry string) error {
			var tid any
			if tenant != "" {
				tid = tenant
			}
			return store.ExecRaw(ctx, s, "INSERT INTO licenses (id, tenant_id, package_type, name, entry_source, license_id, issuer, holder_id, "+
				"holder, plan_name, token, key_fp, issued_at, expires_at, grace_until, visibility, actor, updated_at, version) VALUES (?, ?, "+
				"'duckdb_extension', 'acl', ?, 'l1', 'https://i.example', 'acme', '', 'pro', 't', 'k', 1, 2, 3, 'private', 'os:1:t', ?, 1)",
				rid, tid, entry, at)
		}
		up := store.UpstreamSource(id("u"))
		noErr(t, row(id("a"), id("t"), up))                       // the tenant's row of the entry
		noErr(t, row(id("b"), "", up))                            // and the server row beside it
		noErr(t, row(id("c"), "", store.UpstreamSource(id("v")))) // another entry's server row
		if err := row(id("d"), "", up); err == nil {
			t.Error("a second server row of an entry stored")
		}
		if err := row(id("e"), id("t"), up); err == nil {
			t.Error("a second row of a tenant's entry stored")
		}
		if err := row(id("f"), id("z"), up); err == nil {
			t.Error("a row of no tenant stored")
		}
		if err := row(id("a"), id("t"), store.TenantSource(id("t"))); err == nil {
			t.Error("a second row of one id stored")
		}
		if n, err := store.CountRaw(ctx, s, "licenses", "tenant_id IS NULL"); err != nil || n != 2 {
			t.Errorf("server rows: %d %v", n, err)
		}
		idx := map[string][2]string{"sqlite": {"sqlite_master", "type = 'index' AND name = ?"}, "postgres": {"pg_indexes", "indexname = ?"},
			"sqlserver": {"sys.indexes", "name = ?"}}[e.Name]
		for name, want := range map[string]int64{"ux_licenses_tenant": 1, "ux_licenses_server": 1, "ix_licenses_upstream": 0} {
			if n, err := store.CountRaw(ctx, s, idx[0], idx[1], name); err != nil || n != want {
				t.Errorf("index %s: %d %v, want %d", name, n, err, want)
			}
		}
		// how a row arrived is its level, and its upstream its entry (the columns gone)
		for _, gone := range []string{"source", "upstream_id"} {
			if _, err := store.CountRaw(ctx, s, "licenses", gone+" IS NOT NULL"); err == nil {
				t.Errorf("licenses.%s stays", gone)
			}
		}
		// read through today's code: the server row as the server's, the tenant's as its own
		ls, err := s.ServerLicenses(ctx, pkgtype.Default, "")
		if err != nil || len(ls) != 2 || ls[0].TenantID != "" || ls[0].Level() != store.LevelServer {
			t.Errorf("the server rows read: %+v %v", ls, err)
		}
	})
}

// Spec 0053 phase 5b-3 with two tenants on one licensed entry, an upstream's of the first (until
// 5b-6 an upstream is a tenant's): the store's candidates of the entry are the tenant's own row first,
// then the server row of its sources' entries (which of them is served is the service's: the first
// that counts); the second tenant's candidates are its own row only, the server row of another
// tenant's upstream none of its; the list (two reads by UNION ALL) and a name's read agree; the levels
// hold their writes apart (a second row per level, older per level); the reader of an upstream's
// rows is by its entry; expiry lists both levels.
func TestServerLicences(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		acme, beta := store.Tenant{Name: "acme"}, store.Tenant{Name: "beta"}
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.CreateTenant(ctx, &acme); err != nil {
				return err
			}
			return tx.CreateTenant(ctx, &beta)
		})
		u := store.Upstream{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://r.example", Mode: store.ModeMirror,
			Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "tresor"}}}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		entry := store.UpstreamSource(u.ID)
		row := func(tenantID, token string, iat int64) store.License {
			l := testLicense(tenantID, "tresor", "org-1")
			l.Entry, l.Token, l.IssuedAt, l.LicenseID = entry, token, iat, token
			if tenantID == "" {
				l.Actor = "system:licenses"
			}
			return l
		}
		lock := func(l store.License) string {
			if l.TenantID == "" {
				return store.ServerLicenseLock(l.Entry)
			}
			return store.LicenseLock(l.TenantID)
		}
		put := func(l store.License, expected int64) (store.License, error) {
			err := s.InTxLocks(ctx, []string{lock(l)}, func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, expected) })
			return l, err
		}
		server, err := put(row("", "relayed", 10), 0)
		noErr(t, err)
		if server.ID == "" || server.Version != 1 || server.Level() != store.LevelServer || server.Source() != store.LicenseUpstream ||
			server.Upstream() != u.ID {
			t.Fatalf("the server row: %+v", server)
		}
		cands := func(tenantID string) []string {
			t.Helper()
			ls, err := s.EntryLicenses(ctx, tenantID, pkgtype.Default, "tresor", entry)
			noErr(t, err)
			var out []string
			for _, l := range ls {
				out = append(out, l.Level()+":"+l.Token)
			}
			return out
		}
		listed := func(tenantID string) []string {
			t.Helper()
			ls, err := s.ListLicenses(ctx, tenantID, pkgtype.Default)
			noErr(t, err)
			var out []string
			for _, l := range ls {
				out = append(out, l.Level()+":"+l.Token)
			}
			var names []string
			inTx(t, s, func(tx *store.Tx) error {
				ns, err := tx.NameLicenses(ctx, tenantID, pkgtype.Default, "tresor")
				for _, l := range ns {
					names = append(names, l.Level()+":"+l.Token)
				}
				return err
			})
			if !slices.Equal(out, names) {
				t.Errorf("the list %v and the name's %v", out, names)
			}
			return out
		}
		if got := cands(acme.ID); !slices.Equal(got, []string{"server:relayed"}) || !slices.Equal(listed(acme.ID), got) {
			t.Fatalf("acme's candidates: %v %v", got, listed(acme.ID))
		}
		// spec 0053 phase 5b-6: every server row is every tenant's candidate (an upstream is the server's)
		if got := cands(beta.ID); !slices.Equal(got, []string{"server:relayed"}) || !slices.Equal(listed(beta.ID), got) {
			t.Fatalf("beta's candidates: %v %v", got, listed(beta.ID))
		}
		// each tenant's own row of the entry, first among its candidates
		_, err = put(row(acme.ID, "acme-own", 5), 0)
		noErr(t, err)
		_, err = put(row(beta.ID, "beta-own", 20), 0)
		noErr(t, err)
		if got := cands(acme.ID); !slices.Equal(got, []string{"tenant:acme-own", "server:relayed"}) || !slices.Equal(listed(acme.ID), got) {
			t.Fatalf("acme's candidates: %v %v", got, listed(acme.ID))
		}
		if got := cands(beta.ID); !slices.Equal(got, []string{"tenant:beta-own", "server:relayed"}) || !slices.Equal(listed(beta.ID), got) {
			t.Fatalf("beta's candidates: %v %v", got, listed(beta.ID))
		}
		// the levels apart: a second server row of the entry is a conflict, the server's replacement
		// keeps its id and changes neither tenant's, and older is per level
		if _, err := put(row("", "again", 11), 0); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a second server row: %v", err)
		}
		if l, err := put(row("", "renewed", 30), server.Version); err != nil || l.ID != server.ID || l.Version != 2 {
			t.Fatalf("the server row replaced: %+v %v", l, err)
		}
		later := func(tenantID string, iat int64) int {
			var n int
			inTx(t, s, func(tx *store.Tx) error {
				ls, err := tx.LaterLicenses(ctx, tenantID, pkgtype.Default, "tresor", entry, "https://issuer.example", "org-1", iat)
				n = len(ls)
				return err
			})
			return n
		}
		if later("", 25) != 1 || later(acme.ID, 25) != 0 || later(acme.ID, 1) != 1 || later(beta.ID, 25) != 0 {
			t.Errorf("older per level: server %d, acme %d/%d, beta %d", later("", 25), later(acme.ID, 25), later(acme.ID, 1), later(beta.ID, 25))
		}
		if got := cands(acme.ID); !slices.Equal(got, []string{"tenant:acme-own", "server:renewed"}) || cands(beta.ID)[0] != "tenant:beta-own" {
			t.Fatalf("after the server's replacement: %v %v", got, cands(beta.ID))
		}
		// the upstream's rows, by its entry
		inTx(t, s, func(tx *store.Tx) error {
			ls, err := tx.UpstreamLicenses(ctx, u.ID)
			if err == nil && (len(ls) != 1 || ls[0].Token != "renewed") {
				t.Errorf("the upstream's rows: %+v", ls)
			}
			return err
		})
		// the server rows of one entry, read by it, and every entry's by entry and name
		for _, n := range []string{"zeta", "alpha"} {
			l := row("", n, 40)
			l.Name, l.Entry = n, store.UpstreamSource("0192f0c4-1b2a-7c3d-8e4f-0123456789ab")
			_, err := put(l, 0)
			noErr(t, err)
		}
		names := func(entry string) []string {
			t.Helper()
			ls, err := s.ServerLicenses(ctx, pkgtype.Default, entry)
			noErr(t, err)
			var out []string
			for _, l := range ls {
				out = append(out, l.Entry+"/"+l.Name)
			}
			return out
		}
		other := store.UpstreamSource("0192f0c4-1b2a-7c3d-8e4f-0123456789ab")
		if got := names(other); !slices.Equal(got, []string{other + "/alpha", other + "/zeta"}) {
			t.Errorf("one entry's server rows: %v", got)
		}
		all := names("")
		want := []string{other + "/alpha", other + "/zeta", entry + "/tresor"}
		if entry < other {
			want = []string{entry + "/tresor", other + "/alpha", other + "/zeta"}
		}
		if !slices.Equal(all, want) {
			t.Errorf("every server row: %v, want %v", all, want)
		}
		noErr(t, store.ExecRaw(ctx, s, "DELETE FROM licenses WHERE entry_source = ?", other))
		// acme's row removed: only the server row is left to it
		inTx(t, s, func(tx *store.Tx) error {
			own, err := tx.GetLicense(ctx, acme.ID, pkgtype.Default, "tresor", entry)
			if err != nil {
				return err
			}
			return tx.DeleteLicense(ctx, own, 0)
		})
		if got := cands(acme.ID); !slices.Equal(got, []string{"server:renewed"}) {
			t.Fatalf("acme after its row went: %v", got)
		}
		// expiry lists both levels
		if ls, err := s.ExpiredLicenses(ctx, 4103049600); err != nil || len(ls) != 2 {
			t.Fatalf("the expired: %+v %v", ls, err)
		}
		if n, err := store.CountRaw(ctx, s, "licenses", "tenant_id IS NULL"); err != nil || n != 1 {
			t.Fatalf("server rows: %d %v", n, err)
		}
	})
}
