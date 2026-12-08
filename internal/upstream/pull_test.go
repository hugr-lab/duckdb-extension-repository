package upstream_test

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

func (en *env) puller() *upstream.Puller {
	return &upstream.Puller{Service: en.up, Holder: "test", Log: slog.New(slog.DiscardHandler)}
}

func (en *env) pullSpec(entries ...store.UpstreamEntry) upstream.Spec {
	sp := en.spec(entries...)
	sp.Name, sp.Mode = "pull", store.ModePullThrough
	return sp
}

func (en *env) snapshot(t *testing.T, channel string) *release.Snapshot {
	t.Helper()
	c, err := en.st.GetChannel(ctx, "acme", channel)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := (&release.Snapshots{Store: en.st}).Get(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestPullThrough(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "anyext", signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "anyext_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "tresor"}, store.UpstreamEntry{Name: "*"}))
		if err != nil {
			t.Fatal(err)
		}
		// a mirror upstream of the channel lists "listed": "*" does not take it
		mirror := en.spec(store.UpstreamEntry{Name: "listed"})
		mirror.Name = "mirror"
		if _, err := en.up.Add(ctx, admin, "acme", mirror); err != nil {
			t.Fatal(err)
		}
		// a pull-through upstream is not run
		if _, err := en.up.Sync(ctx, admin, "acme", "pull", false); err == nil {
			t.Fatal("a sync of a pull-through upstream")
		}
		// the channel's snapshot says which cells a miss may offer, without the database
		snap := en.snapshot(t, "prod")
		for _, c := range []struct {
			version, platform, name string
			want                    bool
		}{
			{"v2.0.0", "linux_amd64", "tresor", true},
			{"v2.0.0", "linux_amd64", "anyext", true},  // "*"
			{"v2.0.0", "linux_amd64", "json", true},    // spec 0052: a core name as any other
			{"v2.0.0", "linux_amd64", "http", false},   // an alias: never "*"
			{"v2.0.0", "linux_amd64", "listed", false}, // another upstream lists it
			{"v2.0.0", "osx_arm64", "tresor", false},   // a platform it does not fetch
			{"v9.9.9", "linux_amd64", "tresor", false}, // a version the channel does not serve
		} {
			if got := ptID(snap.PullThroughFor(c.version, c.platform, c.name)) == u.ID; got != c.want {
				t.Errorf("%+v: %v", c, got)
			}
		}
		p := en.puller()
		miss := func(name string) release.Miss {
			return release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: name}
		}
		p.Offer(miss("tresor"))
		p.Offer(miss("tresor")) // queued once
		p.Offer(miss("anyext"))
		p.Offer(miss("gone"))
		p.Drain(ctx)
		for _, n := range []string{"tresor", "anyext"} {
			if rs := en.releases(t, n); len(rs) != 1 || rs[0].Origin != store.OriginUpstream {
				t.Fatalf("%s pulled: %+v", n, rs)
			}
		}
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "tresor")); g != 1 {
			t.Fatalf("tresor fetched %d times", g)
		}
		// cells: the listed name's and released "*" names'; a "*" miss leaves none
		cells, _ := en.up.Cells(ctx, admin, "acme", "pull", "", [3]string{}, 10)
		if len(cells) != 2 {
			t.Fatalf("cells: %+v", cells)
		}
		// a miss is remembered: it is not fetched again within negative_ttl
		p.Offer(miss("gone"))
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "gone")); g != 1 {
			t.Fatalf("a remembered miss was fetched %d times", g)
		}
		// a yanked pulled release still misses: it is not fetched again
		rel := en.releases(t, "anyext")[0].Release
		if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "anyext", rel.ID, release.Yank, 0); err != nil {
			t.Fatal(err)
		}
		en.repo.touch("v2.0.0", "linux_amd64", "anyext")
		p.Offer(miss("anyext"))
		p.Drain(ctx)
		p.Offer(miss("anyext"))
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "anyext")); g != 2 {
			t.Fatalf("a yanked cell was fetched %d times", g)
		}
		// "*" takes no name a mirror of the channel lists since (the worker checks again)
		en.repo.put("v2.0.0", "linux_amd64", "late", signed(t, en.key, cpp("1.0", "v2.0.0"), 4, "late_duckdb_cpp_init"))
		p.Offer(miss("late"))
		if _, err := en.up.PutEntry(ctx, admin, "acme", "mirror", store.UpstreamEntry{Name: "late"}); err != nil {
			t.Fatal(err)
		}
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "late")); g != 0 {
			t.Fatal("\"*\" took a name a mirror lists")
		}
		// the cell's lease row is gone after the fetch
		var leases int
		if err := store.QueryRowRaw(ctx, en.st, "SELECT COUNT(*) FROM leases WHERE name LIKE 'kista/upstream/%/%'", &leases); err != nil || leases != 0 {
			t.Fatalf("cell leases left: %d %v", leases, err)
		}
		// a listed name whose body a pull refuses is an upstream.rejected event, as in a run (spec 0010)
		other, _ := rsa.GenerateKey(rand.Reader, 2048)
		en.repo.put("v2.0.0", "linux_amd64", "forged", signed(t, other, cpp("1.0", "v2.0.0"), 5, "forged_duckdb_cpp_init"))
		if _, err := en.up.PutEntry(ctx, admin, "acme", "pull", store.UpstreamEntry{Name: "forged"}); err != nil {
			t.Fatal(err)
		}
		p.Offer(miss("forged"))
		p.Drain(ctx)
		evs, _ := en.st.ListEvents(ctx, u.TenantID, store.EventFilter{Kind: "upstream.rejected"})
		if len(evs) != 1 || !strings.Contains(evs[0].Data, `"name":"forged"`) {
			t.Fatalf("upstream.rejected of a pull: %+v", evs)
		}
		// a paused upstream does not fetch
		cur, _ := en.up.Get(ctx, admin, "acme", "pull")
		if _, err := en.up.Set(ctx, admin, "acme", "pull", "", store.UpstreamPaused, cur.Version); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "later", signed(t, en.key, cpp("1.0", "v2.0.0"), 3, "later_duckdb_cpp_init"))
		p.Offer(miss("later"))
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "later")); g != 0 {
			t.Fatal("a paused upstream fetched")
		}
		if snap := en.snapshot(t, "prod"); ptID(snap.PullThroughFor("v2.0.0", "linux_amd64", "later")) != "" {
			t.Fatal("a paused upstream is offered misses")
		}
	})
}

// Spec 0053 phase 5a: pull-through's and lazy mirrors' shares are settings (upstreams.pull_*,
// upstreams.negative_max), the Puller's Limits, each binding alone: a fresh Puller per limit, the
// others at their defaults (which would take every miss here). The fetches at once per tenant are
// TestAdmitPerTenant's.
func TestPullLimits(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "*"}))
		if err != nil {
			t.Fatal(err)
		}
		miss := func(tenant, caller, name string) release.Miss {
			return release.Miss{TenantID: tenant, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0",
				Platform: "linux_amd64", Name: name, Principal: caller, Lazy: true}
		}
		// the queue and its shares (an offer touches no database; nothing here is drained): three
		// offers, two queued, one dropped
		for _, c := range []struct {
			what   string
			limits upstream.PullLimits
			offer  func(i int) release.Miss
		}{
			{"a caller's share", upstream.PullLimits{CallerShare: 2},
				func(i int) release.Miss { return miss(u.TenantID, "client:a", fmt.Sprintf("a%d", i)) }},
			{"a tenant's share", upstream.PullLimits{TenantShare: 2},
				func(i int) release.Miss { return miss(u.TenantID, fmt.Sprintf("client:%d", i), fmt.Sprintf("b%d", i)) }},
			{"the queue", upstream.PullLimits{Queue: 2},
				func(i int) release.Miss {
					return miss(fmt.Sprintf("tenant-%d", i), fmt.Sprintf("client:%d", i), fmt.Sprintf("c%d", i))
				}},
		} {
			p := en.puller()
			p.Limits = c.limits
			for i := range 3 {
				p.Offer(c.offer(i))
			}
			if q := p.Queued(); q != 2 {
				t.Fatalf("%s: %d queued", c.what, q)
			}
			if asks, _ := p.Asks(ctx); asks[upstream.AskDropped] != 1 {
				t.Fatalf("%s: dropped %v", c.what, asks)
			}
		}
		// a tenant's fetches a minute: the second miss is dropped when its turn comes
		p := en.puller()
		p.Limits = upstream.PullLimits{TenantPerMinute: 1}
		p.Offer(miss(u.TenantID, "client:a", "m1"))
		p.Offer(miss(u.TenantID, "client:a", "m2"))
		p.Drain(ctx)
		for name, want := range map[string]int{"m1": 1, "m2": 0} {
			if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", name)); g != want {
				t.Fatalf("%s fetched %d times", name, g)
			}
		}
		// the cells remembered: at one, remembering another forgets the first, which is fetched again
		p = en.puller()
		p.Limits = upstream.PullLimits{NegativeMax: 1}
		fetch := func(name string) {
			p.Offer(miss(u.TenantID, "client:a", name))
			p.Drain(ctx)
		}
		fetches := func(names ...string) int {
			n := 0
			for _, name := range names {
				g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", name))
				n += g
			}
			return n
		}
		fetch("g1")
		fetch("g1")
		if g := fetches("g1"); g != 1 {
			t.Fatalf("a remembered miss was fetched %d times", g)
		}
		fetch("g2")
		fetch("g1")
		if g := fetches("g1"); g != 2 {
			t.Fatalf("a forgotten miss was fetched %d times", g)
		}
		// at two, a third forgets one of them, never both: offered together then, one is fetched again
		// (the other still remembered when offered)
		p = en.puller()
		p.Limits = upstream.PullLimits{NegativeMax: 2}
		for _, name := range []string{"h1", "h2", "h3"} {
			fetch(name)
		}
		p.Offer(miss(u.TenantID, "client:a", "h1"))
		p.Offer(miss(u.TenantID, "client:a", "h2"))
		p.Drain(ctx)
		if g := fetches("h1", "h2"); g != 3 {
			t.Fatalf("h1 and h2 fetched %d times: the cache forgot both, or neither", g)
		}
	})
}

// Spec 0053 phase 5a: the host gates' sizes are the settings where the gates are made: a run's and a
// pull-through fetch's gate per upstream host (upstreams.max_per_host, the service's PerHost), a lazy
// mirror's first requests' gate per host and tenant (upstreams.pull_max_per_host, LazyPerHost).
func TestHostGateSettings(t *testing.T) {
	gates := func(t *testing.T, en *env) (host, ask map[string]int) {
		t.Helper()
		host, ask = map[string]int{}, map[string]int{}
		for k, c := range en.up.HostGateCaps() {
			if strings.HasPrefix(k, "ask ") {
				ask[k] = c
			} else {
				host[k] = c
			}
		}
		return host, ask
	}
	t.Run("a run", func(t *testing.T) {
		each(t, func(t *testing.T, en *env) {
			en.up.Config.PerHost, en.up.Config.LazyPerHost = 3, 2
			en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
			if _, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "acl"})); err != nil {
				t.Fatal(err)
			}
			en.sync(t, false)
			if host, ask := gates(t, en); len(host) != 1 || len(ask) != 0 || slices.Collect(maps.Values(host))[0] != 3 {
				t.Fatalf("the gates: %v %v", host, ask)
			}
		})
	})
	t.Run("a pull-through fetch", func(t *testing.T) {
		each(t, func(t *testing.T, en *env) {
			en.up.Config.PerHost, en.up.Config.LazyPerHost = 3, 2
			en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
			u, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "tresor"}))
			if err != nil {
				t.Fatal(err)
			}
			p := en.puller()
			p.Offer(release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0",
				Platform: "linux_amd64", Name: "tresor"})
			p.Drain(ctx)
			if host, ask := gates(t, en); len(host) != 1 || len(ask) != 0 || slices.Collect(maps.Values(host))[0] != 3 {
				t.Fatalf("the gates: %v %v", host, ask)
			}
		})
	})
	t.Run("a lazy fetch", func(t *testing.T) {
		each(t, func(t *testing.T, en *env) {
			en.up.Config.PerHost, en.up.Config.LazyPerHost = 3, 2
			u := lazySetup(t, en)
			p := en.puller()
			p.Offer(release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.1.0",
				Platform: "linux_amd64", Name: "b", Principal: "user:alice", Lazy: true})
			p.Drain(ctx)
			host, ask := gates(t, en)
			if len(ask) != 1 || len(host) > 1 || len(host) == 1 && slices.Collect(maps.Values(host))[0] != 3 {
				t.Fatalf("the gates: %v %v", host, ask)
			}
			for k, c := range ask {
				if !strings.HasPrefix(k, "ask "+u.TenantID+" ") || c != 2 {
					t.Fatalf("the lazy gate: %s %d", k, c)
				}
			}
		})
	})
}

// Two replicas missing the same cell fetch it once.
func TestPullThroughOnce(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p0 := cellPath("v2.0.0", "linux_amd64", "tresor")
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		u, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		gate := make(chan struct{})
		en.repo.mu.Lock()
		en.repo.gate[p0] = gate
		en.repo.mu.Unlock()
		m := release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "tresor"}
		a, b := en.puller(), en.puller()
		b.Holder = "other"
		a.Offer(m)
		b.Offer(m)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); a.Drain(ctx) }()
		<-en.repo.hit
		b.Drain(ctx) // the cell's lease is held
		close(gate)
		wg.Wait()
		if g, _ := en.repo.count(p0); g != 1 {
			t.Fatalf("fetched %d times", g)
		}
		if rs := en.releases(t, "tresor"); len(rs) != 1 {
			t.Fatalf("releases: %+v", rs)
		}
	})
}

// ptID is the upstream a miss of a cell is offered to, or "".
func ptID(p *store.PullThrough) string {
	if p == nil {
		return ""
	}
	return p.UpstreamID
}
