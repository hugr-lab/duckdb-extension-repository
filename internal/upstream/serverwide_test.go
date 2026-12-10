package upstream_test

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0053 phase 5b-6: an upstream is the server's, and any tenant's channel follows it. Two tenants
// following one upstream: a run fetches the cell once and stores one build, places it in neither
// signed channel (P22), and the placement pass places that build in both, told in each tenant
// (release.place); the run and the arrival are told at the server, in neither tenant. A lazy fetch
// is admitted and gated per asking tenant: each asker's first request takes the gate keyed
// "ask <asking tenant> <host>", its fetch is admitted by its tenant's share (one a minute each: both
// start), and it is placed at once in the asking channel.
func TestUpstreamServerWide(t *testing.T) {
	t.Run("run", func(t *testing.T) { each(t, serverWideRun) })
	t.Run("lazy", func(t *testing.T) { each(t, serverWideLazy) })
}

// serverWideRun is TestUpstreamServerWide's run: one fetch, one build, placed in both by the pass.
func serverWideRun(t *testing.T, en *env) {
	beta := en.tenant(t, "beta")
	acme := en.tenantID(t)
	en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
	u, err := en.add(en.specOne(store.UpstreamEntry{Name: "tresor"})) // acme's prod follows it
	if err != nil {
		t.Fatal(err)
	}
	if _, err := en.rel.SetFollow(ctx, admin, "beta", "prod", store.SourceUpstreamPrefix+u.Name, ""); err != nil {
		t.Fatal(err)
	}
	betaReleases := func() []store.Candidate {
		t.Helper()
		rs, err := en.rel.List(ctx, admin, "beta", "prod", "tresor")
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}

	// the run: one fetch, one build, placed in neither signed channel
	if r := en.syncAlone(t, false); r.Counts[store.CellLanded] != 1 {
		t.Fatalf("the run: %+v", r)
	}
	if gets, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "tresor")); gets != 1 {
		t.Fatalf("the cell fetched %d times", gets)
	}
	if n, err := store.CountRaw(ctx, en.st, "builds", "source = ? AND name = 'tresor'", store.UpstreamSource(u.ID)); err != nil || n != 1 {
		t.Fatalf("builds: %d %v", n, err)
	}
	if len(en.releases(t, "tresor")) != 0 || len(betaReleases()) != 0 {
		t.Fatal("a run placed in a signed channel")
	}

	// the pass places the one build in both tenants' channels
	placePass(en)
	a, b := en.releases(t, "tresor"), betaReleases()
	if len(a) != 1 || len(b) != 1 || a[0].BuildID != b[0].BuildID || a[0].TenantID != acme || b[0].TenantID != beta.ID {
		t.Fatalf("placed: acme %+v, beta %+v", a, b)
	}
	for name, tid := range map[string]string{"acme": acme, "beta": beta.ID} {
		if evs, err := en.st.ListEvents(ctx, tid, store.EventFilter{Kind: "release.place"}); err != nil || len(evs) != 1 {
			t.Errorf("%s: release.place: %+v %v", name, evs, err)
		}
		for _, kind := range []string{"upstream.run", "catalogue.arrival", "upstream.add"} {
			if evs, err := en.st.ListEvents(ctx, tid, store.EventFilter{Kind: kind}); err != nil || len(evs) != 0 {
				t.Errorf("%s: %s in the tenant: %+v %v", name, kind, evs, err)
			}
		}
	}
	if evs, err := en.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "upstream.run"}); err != nil || len(evs) != 1 {
		t.Fatalf("upstream.run at the server: %+v %v", evs, err)
	}
	arrivals, err := en.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "catalogue.arrival"})
	if err != nil || len(arrivals) != 1 || arrivals[0].Actor != "system:upstream:"+u.Name {
		t.Fatalf("catalogue.arrival at the server: %+v %v", arrivals, err)
	}
}

// serverWideLazy is TestUpstreamServerWide's lazy asks: gated per asking tenant.
func serverWideLazy(t *testing.T, en *env) {
	beta := en.tenant(t, "beta")
	acme := en.tenantID(t)
	u := lazySetup(t, en) // acme's prod follows it, v2.1.0
	must(t, func() error {
		_, err := en.ten.SetChannelVersions(ctx, admin, "beta", "prod", []string{"v2.1.0"}, nil)
		return err
	})
	if _, err := en.rel.SetFollow(ctx, admin, "beta", "prod", store.SourceUpstreamPrefix+u.Name, ""); err != nil {
		t.Fatal(err)
	}
	en.up.ForgetHostGates()
	// each asker a name of its own: each fetch is a first request. One fetch a minute per tenant:
	// admitted per asking tenant, both start (keyed by the upstream, the second would wait a minute;
	// the coordinator's review of 5b-6)
	p := en.puller()
	p.Limits = upstream.PullLimits{TenantPerMinute: 1}
	p.Offer(release.Miss{TenantID: acme, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.1.0",
		Platform: "linux_amd64", Name: "b", Principal: "user:a", Lazy: true})
	p.Offer(release.Miss{TenantID: beta.ID, UpstreamID: u.ID, ChannelID: en.chIDIn(t, "beta", "prod"), DuckDBVersion: "v2.1.0",
		Platform: "linux_amd64", Name: "c", Principal: "user:b", Lazy: true})
	p.Drain(ctx)
	asks := map[string]int{}
	for k, c := range en.up.HostGateCaps() {
		if rest, ok := strings.CutPrefix(k, "ask "); ok {
			tenant, _, _ := strings.Cut(rest, " ")
			asks[tenant] = c
		}
	}
	if len(asks) != 2 || asks[acme] == 0 || asks[beta.ID] == 0 {
		t.Fatalf("the lazy gates, per asking tenant: %v", en.up.HostGateCaps())
	}
	// each placed at once in its asking channel only (the pass not run)
	in := func(tenant, name string) int {
		t.Helper()
		rs, err := en.rel.List(ctx, admin, tenant, "prod", name)
		if err != nil {
			t.Fatal(err)
		}
		return len(rs)
	}
	if in("acme", "b") != 1 || in("beta", "c") != 1 || in("acme", "c") != 0 || in("beta", "b") != 0 {
		t.Fatalf("placed: acme b %d c %d, beta b %d c %d", in("acme", "b"), in("acme", "c"), in("beta", "b"), in("beta", "c"))
	}
}
