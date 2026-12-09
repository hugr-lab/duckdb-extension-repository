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
// and a server row of one entry both stored, a second of either refused), its tenant a foreign key;
// a level-71 binary no longer runs here (min_reader 72).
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
				"holder, plan_name, token, key_fp, issued_at, expires_at, grace_until, source, visibility, actor, updated_at, version) VALUES (?, ?, "+
				"'duckdb_extension', 'acl', ?, 'l1', 'https://i.example', 'acme', '', 'pro', 't', 'k', 1, 2, 3, 'upstream', 'private', 'os:1:t', ?, 1)",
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
		for _, name := range []string{"ux_licenses_tenant", "ux_licenses_server", "ix_licenses_upstream"} {
			if n, err := store.CountRaw(ctx, s, idx[0], idx[1], name); err != nil || n != 1 {
				t.Errorf("index %s: %d %v", name, n, err)
			}
		}
		// read through today's code: the server row as the server's, the tenant's as its own
		ls, err := s.ListLicenses(ctx, "", pkgtype.Default)
		if err != nil || len(ls) != 2 || ls[0].TenantID != "" || ls[0].Level() != store.LevelServer {
			t.Errorf("the server rows read: %+v %v", ls, err)
		}
	})
}

// Spec 0053 phase 5b-3 with two tenants on one licensed entry, an upstream's of the first (until
// 5b-6 an upstream is a tenant's): the server row serves the upstream's tenant, its own row of the
// entry winning there (removed, the server row is served again); the second tenant's own row of the
// entry is its own, and the server row is no row it serves (its sources do not hold the upstream);
// the levels hold their writes apart (older and the compare-and-set per level), and expiry lists
// both.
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
		u := store.Upstream{TenantID: acme.ID, Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://r.example", Mode: store.ModeMirror,
			Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "tresor"}}}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		entry := store.UpstreamSource(u.ID)
		row := func(tenantID, token string, iat int64) store.License {
			l := testLicense(tenantID, "tresor", "org-1")
			l.Entry, l.Token, l.IssuedAt, l.LicenseID = entry, token, iat, token
			if tenantID == "" {
				l.Source, l.UpstreamID, l.Actor = store.LicenseUpstream, u.ID, "system:licenses"
			}
			return l
		}
		put := func(l store.License, expected int64) (store.License, error) {
			err := s.InTxLocks(ctx, []string{store.LicenseLock(l.TenantID)}, func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, expected) })
			return l, err
		}
		server, err := put(row("", "relayed", 10), 0)
		noErr(t, err)
		if server.ID == "" || server.Version != 1 || server.Level() != store.LevelServer {
			t.Fatalf("the server row: %+v", server)
		}
		served := func(tenantID string) string {
			t.Helper()
			l, err := s.ServedLicense(ctx, tenantID, pkgtype.Default, "tresor", entry)
			if errors.Is(err, store.ErrNotFound) {
				return ""
			}
			noErr(t, err)
			return l.Token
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
		if served(acme.ID) != "relayed" || !slices.Equal(listed(acme.ID), []string{"server:relayed"}) {
			t.Fatalf("acme serves the server row: %q %v", served(acme.ID), listed(acme.ID))
		}
		if served(beta.ID) != "" || len(listed(beta.ID)) != 0 {
			t.Fatalf("beta serves another tenant's upstream's server row: %q %v", served(beta.ID), listed(beta.ID))
		}
		// each tenant's own row of the entry; acme's wins in acme, older or not
		_, err = put(row(acme.ID, "acme-own", 5), 0)
		noErr(t, err)
		_, err = put(row(beta.ID, "beta-own", 20), 0)
		noErr(t, err)
		if served(acme.ID) != "acme-own" || !slices.Equal(listed(acme.ID), []string{"tenant:acme-own"}) {
			t.Fatalf("acme's own row: %q %v", served(acme.ID), listed(acme.ID))
		}
		if served(beta.ID) != "beta-own" || !slices.Equal(listed(beta.ID), []string{"tenant:beta-own"}) {
			t.Fatalf("beta's own row: %q %v", served(beta.ID), listed(beta.ID))
		}
		// the levels apart: a second server row of the entry is a conflict, the server's replacement
		// changes neither tenant's, and older is per level
		if _, err := put(row("", "again", 11), 0); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a second server row: %v", err)
		}
		if _, err := put(row("", "renewed", 30), server.Version); err != nil {
			t.Fatal(err)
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
		if served(acme.ID) != "acme-own" || served(beta.ID) != "beta-own" {
			t.Fatalf("after the server's replacement: %q %q", served(acme.ID), served(beta.ID))
		}
		// acme's row removed: the server row is served there again
		var own store.License
		inTx(t, s, func(tx *store.Tx) error {
			var err error
			if own, err = tx.GetLicense(ctx, acme.ID, pkgtype.Default, "tresor", entry); err != nil {
				return err
			}
			return tx.DeleteLicense(ctx, own, 0)
		})
		if served(acme.ID) != "renewed" || !slices.Equal(listed(acme.ID), []string{"server:renewed"}) {
			t.Fatalf("acme after its row went: %q %v", served(acme.ID), listed(acme.ID))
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
