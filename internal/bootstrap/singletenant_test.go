package bootstrap_test

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// sqliteEnv is the bootstrap's environment on a SQLite store: the cases of spec 0051 that read no
// engine's own behaviour.
func sqliteEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, storetest.Engine{Name: "sqlite", Open: func(t testing.TB) *store.Store { return storetest.SQLite(t) }})
}

// Spec 0051: a section without a tenant is the server's (its versions): applied and recorded without
// a tenant, its events at the server with the subject server; accepted and re-armed the same way.
func TestServerSection(t *testing.T) {
	en := sqliteEnv(t)
	b := config.Bootstrap{Versions: []config.BootstrapVersion{{Version: "v2.0.1", Kind: "release", CAPIs: []string{"v1.2.0"}}}}
	res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
	if err != nil || !res.Applied {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if len(res.Plan.Items) != 1 || res.Plan.Items[0].Kind != "version" || res.Plan.Items[0].Action != bootstrap.Create {
		t.Fatalf("the plan: %+v", res.Plan.Items)
	}
	if ts, err := en.st.ListTenants(ctx); err != nil || len(ts) != 0 {
		t.Fatalf("a server's section made a tenant: %+v %v", ts, err)
	}
	rec, err := en.st.GetBootstrap(ctx)
	if err != nil || rec.Tenant != "" || rec.State != store.BootstrapApplied {
		t.Fatalf("the record: %+v %v", rec, err)
	}
	evs := en.events(t, "bootstrap.apply")
	if len(evs) != 1 || evs[0].TenantID != audit.ServerTenant || evs[0].Subject != "server" {
		t.Fatalf("bootstrap.apply: %+v", evs)
	}
	if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Already {
		t.Fatalf("again: %+v %v", res, err)
	}
	b.Versions = append(b.Versions, config.BootstrapVersion{Version: "v2.0.2", Kind: "release"})
	if err := bootstrap.Accept(ctx, en.d, b, authz.OSActor()); err != nil {
		t.Fatal(err)
	}
	if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"bootstrap.accept", "bootstrap.rearm"} {
		if evs := en.events(t, kind); len(evs) != 1 || evs[0].TenantID != audit.ServerTenant || evs[0].Subject != "server" {
			t.Fatalf("%s: %+v", kind, evs)
		}
	}
}

// Spec 0051: the rules a channel and a tenant are made by, checked by the plan before anything is
// applied: the words a later route at the root may take, on every server; on a single-tenant server
// a channel named as a tenant (its own, made in the same run, or a deleted one's). A channel the
// store holds already is not checked again.
func TestNewNames(t *testing.T) {
	refused := func(t *testing.T, p bootstrap.Plan, kind, name, why string) {
		t.Helper()
		for _, i := range p.Refusals() {
			if i.Kind == kind && i.Name == name && strings.Contains(i.Detail, why) {
				return
			}
		}
		t.Errorf("%s %s is not refused for %q: %+v", kind, name, why, p.Items)
	}
	plan := func(t *testing.T, en *env, b config.Bootstrap) bootstrap.Plan {
		t.Helper()
		res, err := bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.Bootstrap, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		return res.Plan
	}
	ch := func(names ...string) []config.BootstrapChannel {
		var out []config.BootstrapChannel
		for _, n := range names {
			out = append(out, config.BootstrapChannel{Name: n, Kind: store.ChannelPassthrough})
		}
		return out
	}
	t.Run("multi-tenant", func(t *testing.T) {
		en := sqliteEnv(t)
		p := plan(t, en, config.Bootstrap{Tenant: config.BootstrapTenant{Name: "login"}})
		refused(t, p, "tenant", "login", "reserved for a route at the server's root")
		p = plan(t, en, config.Bootstrap{Tenant: config.BootstrapTenant{Name: "acme"}, Channels: ch("assets", "acme", "prod")})
		refused(t, p, "channel", "assets", "reserved for a route at the server's root")
		if len(p.Refusals()) != 1 { // a channel named as its tenant is no conflict on a multi-tenant server
			t.Fatalf("refusals: %+v", p.Refusals())
		}
	})
	t.Run("single-tenant", func(t *testing.T) {
		en := sqliteEnv(t)
		en.d.Tenants.DefaultTenant = "main"
		// a deleted tenant's tombstone, made as a multi-tenant server would have
		multi := *en.d.Tenants
		multi.DefaultTenant = ""
		if _, err := multi.CreateTenant(ctx, authz.OSActor(), "gone", ""); err != nil {
			t.Fatal(err)
		}
		const at = "2026-12-01T00:00:00.000000Z"
		if err := store.ExecRaw(ctx, en.st, "UPDATE tenants SET state = 'suspended', deleting_at = ?, deleted_at = ? WHERE name = 'gone'", at, at); err != nil {
			t.Fatal(err)
		}
		p := plan(t, en, config.Bootstrap{Tenant: config.BootstrapTenant{Name: "main"}, Channels: ch("main", "gone", "prod", "v2")})
		refused(t, p, "channel", "main", "the name is a tenant's")
		refused(t, p, "channel", "gone", "the name is a tenant's")
		refused(t, p, "channel", "v2", "reserved for a route at the server's root")
		if len(p.Refusals()) != 3 {
			t.Fatalf("refusals: %+v", p.Refusals())
		}
		// a channel made before the rules is not refused when the section names it again
		if _, err := multi.CreateTenant(ctx, authz.OSActor(), "main", ""); err != nil {
			t.Fatal(err)
		}
		mt, _ := en.st.GetTenant(ctx, "main")
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error { // the store's own rules know no tenant's name
			return tx.CreateChannel(ctx, &store.Channel{TenantID: mt.ID, Name: "gone", Kind: store.ChannelPassthrough})
		}); err != nil {
			t.Fatal(err)
		}
		p = plan(t, en, config.Bootstrap{Tenant: config.BootstrapTenant{Name: "main"}, Channels: ch("gone")})
		if len(p.Refusals()) != 0 {
			t.Fatalf("an existing channel refused: %+v", p.Refusals())
		}
	})
}

// Spec 0051 (the review): the bootstrap's plan refuses a tenant to make named as a channel of the
// tenant holding the short-prefix mark (any server), and, on a single-tenant server, a tenant to
// make while another row holds the mark; a single-tenant server's tenant the bootstrap makes is
// marked where it is made.
func TestBootstrapShortPrefix(t *testing.T) {
	en := sqliteEnv(t)
	multi := *en.d.Tenants
	if _, err := multi.CreateTenant(ctx, authz.OSActor(), "acme", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := multi.CreateChannel(ctx, authz.OSActor(), "acme", "prod", store.ChannelPassthrough, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := en.st.MarkShortPrefix(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	plan := func(b config.Bootstrap) bootstrap.Plan {
		t.Helper()
		res, err := bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.Bootstrap, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		return res.Plan
	}
	if p := plan(config.Bootstrap{Tenant: config.BootstrapTenant{Name: "prod"}}); len(p.Refusals()) != 1 ||
		!strings.Contains(p.Refusals()[0].Detail, "a channel of tenant acme, which holds the host's short prefixes") {
		t.Fatalf("a tenant named as the holder's channel: %+v", p.Items)
	}
	en.d.Tenants.DefaultTenant = "main"
	if p := plan(config.Bootstrap{Tenant: config.BootstrapTenant{Name: "main"}}); len(p.Refusals()) != 1 ||
		!strings.Contains(p.Refusals()[0].Detail, "tenant acme holds the host's short prefixes") {
		t.Fatalf("a single-tenant server's tenant while another holds the mark: %+v", p.Items)
	}
	// on a store where nothing is marked, the bootstrap makes the tenant marked
	en2 := sqliteEnv(t)
	en2.d.Tenants.DefaultTenant = "main"
	if res, err := bootstrap.Run(ctx, en2.d, config.Bootstrap{Tenant: config.BootstrapTenant{Name: "main"}}, serveOpts); err != nil || !res.Applied {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if m, err := en2.st.GetTenant(ctx, "main"); err != nil || m.ShortPrefixAt.IsZero() {
		t.Fatalf("the bootstrap's tenant is not marked: %+v %v", m, err)
	}
}
