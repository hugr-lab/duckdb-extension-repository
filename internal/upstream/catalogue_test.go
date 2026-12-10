package upstream_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/serve"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0053 phase 4b: the upstream tests on rules. An upstream fills the catalogue; the channel it is
// made in follows it, and another channel takes it by a follow of its own.

// channelReleases lists a channel's releases of a name.
func (en *env) channelReleases(t *testing.T, channel, name string) []store.Candidate {
	t.Helper()
	rs, err := en.rel.List(ctx, admin, "acme", channel, name)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// A run lands its builds in the catalogue (cells landed, then unchanged), with the upstream's
// arrival events; the channel it was made in and another that follows it both place them at once.
// Unfollowed in its home channel, the upstream keeps filling the catalogue for the other.
func TestRunFillsCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		u, err := en.add(en.specOne(store.UpstreamEntry{Name: "acl"}))
		if err != nil {
			t.Fatal(err)
		}
		if f, err := en.rel.Follow(ctx, admin, "acme", "prod", "upstream:acme-repo"); err != nil || f.Mode != store.RuleAuto {
			t.Fatalf("the home channel's follow: %+v %v", f, err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 || len(r.Problems) != 0 {
			t.Fatalf("the first run: %+v", r)
		}
		for _, ch := range []string{"prod", "other"} {
			rs := en.channelReleases(t, ch, "acl")
			if len(rs) != 1 || rs[0].Origin != store.OriginUpstream || rs[0].Source != store.UpstreamSource(u.ID) || rs[0].Seq == 0 ||
				!strings.Contains(rs[0].Provenance, `"placed":"auto"`) {
				t.Fatalf("%s: %+v", ch, rs)
			}
			v, err := en.rel.Source(ctx, admin, "acme", ch, "acl")
			if err != nil || v.Mode != store.RuleFollow {
				t.Fatalf("%s's rule: %+v %v", ch, v, err)
			}
		}
		evs, err := en.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "catalogue.arrival"}) // the server's (spec 0053 phase 5b-6)
		if err != nil || len(evs) != 1 {
			t.Fatalf("the arrival: %+v %v", evs, err)
		}
		var f map[string]any
		if err := json.Unmarshal([]byte(evs[0].Data), &f); err != nil || f["upstream"] != "acme-repo" || f["source"] != "upstream:acme-repo" ||
			f["trigger"] != "sync" || f["upstream_key"] == "" || f["upstream_key"] == nil || f["key"] != nil ||
			!strings.HasSuffix(f["url"].(string), "/v2.0.0/linux_amd64/acl.duckdb_extension.gz") {
			t.Fatalf("the arrival's fields: %v %v", f, err)
		}
		if r := en.sync(t, false); r.Counts[store.CellUnchanged] != 1 {
			t.Fatalf("the run again: %+v", r)
		}
		// the home channel unfollows it: the next version reaches the other channel only
		if err := en.rel.RemoveFollow(ctx, admin, "acme", "prod", "upstream:acme-repo"); err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("2.0", "v2.0.0"), 2, "acl_duckdb_cpp_init"))
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run of 2.0: %+v", r)
		}
		if rs := en.channelReleases(t, "other", "acl"); len(rs) != 2 || rs[0].PackageVersion != "2.0" {
			t.Fatalf("other after 2.0: %+v", rs)
		}
		if rs := en.channelReleases(t, "prod", "acl"); len(rs) != 1 || rs[0].PackageVersion != "1.0" {
			t.Fatalf("prod, which follows it no more (its rule manual now): %+v", rs)
		}
	})
}

// The eager matrix is the DuckDB versions registered on the server, or the upstream's own list: no
// channel drives it. A channel places the builds its own DuckDB versions serve.
func TestMatrixServer(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		for _, v := range []string{"v2.0.0", "v2.1.0"} {
			en.repo.put(v, "linux_amd64", "acl", signed(t, en.key, cpp("1.0", v), 1, "acl_duckdb_cpp_init"))
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "other", []string{"v2.1.0"}, nil)
			return err
		})
		sp := en.spec(store.UpstreamEntry{Name: "acl"})
		if _, err := en.add(sp); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 2 {
			t.Fatalf("a run of the server's matrix: %+v", r)
		}
		if rs := en.channelReleases(t, "prod", "acl"); len(rs) != 1 || rs[0].Slot != "v2.0.0" {
			t.Fatalf("prod serves v2.0.0 only: %+v", rs)
		}
		if rs := en.channelReleases(t, "other", "acl"); len(rs) != 2 {
			t.Fatalf("other serves both: %+v", rs)
		}
		// its own list: one version, registered on the server; an unregistered one is refused
		own := en.spec(store.UpstreamEntry{Name: "geo"})
		own.Name, own.DuckDBVersions = "own", []string{"v9.9.9"}
		if _, err := en.addIn(own, "other"); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "not registered") {
			t.Fatalf("an unregistered version: %v", err)
		}
		own.DuckDBVersions = []string{"v2.1.0"}
		u, err := en.addIn(own, "other")
		if err != nil || len(u.DuckDBVersions) != 1 {
			t.Fatalf("its own list: %+v %v", u, err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.0.0"), 3, "geo_duckdb_cpp_init"))
		en.repo.put("v2.1.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.1.0"), 3, "geo_duckdb_cpp_init"))
		if _, err := en.up.Sync(ctx, admin, "own", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		cells, err := en.up.Cells(ctx, admin, "own", "", [3]string{}, 10)
		if err != nil || len(cells) != 1 || cells[0].DuckDBVersion != "v2.1.0" || cells[0].Outcome != store.CellLanded {
			t.Fatalf("its own matrix's cells: %+v %v", cells, err)
		}
	})
}

// A lazy mirror is asked from any channel that takes it: a follow of another channel; a channel
// whose rule of the name names another source, or that neither follows it nor has a rule naming
// it, asks nothing, and a miss offered for it fetches nothing.
func TestLazyAskThroughFollow(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "b", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "b_duckdb_cpp_init"))
		sp := en.spec(store.UpstreamEntry{Name: "b"})
		sp.FetchMode = store.FetchLazy
		u, err := en.add(sp)
		if err != nil {
			t.Fatal(err)
		}
		if err := en.rel.RemoveFollow(ctx, admin, "acme", "prod", "upstream:acme-repo"); err != nil {
			t.Fatal(err)
		}
		other, err := en.st.GetChannel(ctx, "acme", "other")
		if err != nil {
			t.Fatal(err)
		}
		miss := func(channelID string) release.Miss {
			return release.Miss{TenantID: en.tenantID(t), UpstreamID: u.ID, ChannelID: channelID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
				Name: "b", Lazy: true}
		}
		// neither channel takes it: no snapshot offers it, and a miss fetches nothing
		for _, ch := range []string{"prod", "other"} {
			if pt := en.snapshot(t, ch).PullThroughFor("v2.0.0", "linux_amd64", "b"); pt != nil {
				t.Fatalf("%s offers to an upstream it does not take: %+v", ch, pt)
			}
		}
		p := en.puller()
		p.Offer(miss(other.ID))
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "b")); g != 0 {
			t.Fatalf("a miss in a channel that does not take the upstream fetched %d times", g)
		}
		// other follows it: its miss is an ask, fetched into the catalogue and placed there
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		if pt := en.snapshot(t, "other").PullThroughFor("v2.0.0", "linux_amd64", "b"); pt == nil || pt.UpstreamID != u.ID || !pt.Lazy {
			t.Fatalf("other's snapshot: %+v", pt)
		}
		p = en.puller()
		p.Offer(miss(other.ID))
		p.Drain(ctx)
		if rs := en.channelReleases(t, "other", "b"); len(rs) != 1 || rs[0].Origin != store.OriginUpstream {
			t.Fatalf("other after its ask: %+v", rs)
		}
		if rs := en.channelReleases(t, "prod", "b"); len(rs) != 0 {
			t.Fatalf("prod, which follows it no more: %+v", rs)
		}
		if asks, _ := p.Asks(ctx); asks[upstream.AskFetched] != 1 {
			t.Fatalf("the asks: %v", asks)
		}
		// a rule of other naming another source wins the name: other asks the upstream nothing more
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "acme", "other", "b", ownLabel, store.RuleManual)
			return err
		})
		if pt := en.snapshot(t, "other").PullThroughFor("v2.0.0", "linux_amd64", "b"); pt != nil {
			t.Fatalf("a rule naming another source: %+v", pt)
		}
	})
}

// A pull-through upstream is asked from a channel whose rule of the name names it, without a follow:
// that name only.
func TestPullThroughByRule(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "geo_duckdb_cpp_init"))
		u, err := en.add(en.pullSpec(store.UpstreamEntry{Name: "*"}))
		if err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "acme", "other", "tresor", "upstream:pull", store.RuleAuto)
			return err
		})
		snap := en.snapshot(t, "other")
		if pt := snap.PullThroughFor("v2.0.0", "linux_amd64", "tresor"); pt == nil || pt.UpstreamID != u.ID || pt.Lazy {
			t.Fatalf("the rule's name: %+v", pt)
		}
		if pt := snap.PullThroughFor("v2.0.0", "linux_amd64", "geo"); pt != nil {
			t.Fatalf("a name no rule names, the upstream not followed: %+v", pt)
		}
		other, err := en.st.GetChannel(ctx, "acme", "other")
		if err != nil {
			t.Fatal(err)
		}
		p := en.puller()
		p.Offer(release.Miss{TenantID: en.tenantID(t), UpstreamID: u.ID, ChannelID: other.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
			Name: "tresor"})
		p.Drain(ctx)
		if rs := en.channelReleases(t, "other", "tresor"); len(rs) != 1 || rs[0].Source != store.UpstreamSource(u.ID) {
			t.Fatalf("other after the miss: %+v", rs)
		}
	})
}

// A passthrough channel made to follow an upstream of another channel (spec 0053 phase 4b): checked
// at its creation (a duckdb-core upstream, eager mirror or bundle, public), it takes its builds with
// DuckDB's signature; a server administrator's change of the upstream that breaks it proceeds (phase
// 5b-6, P25): the follow stays, the channel serves nothing while the upstream is unfit and its tenant
// is told (follow.unfit), and serves again once it fits (follow.fit).
func TestCreatePassthrough(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		file := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", file)
		h := en.passthrough(t, "json") // core, made in the passthrough channel mirror
		// a lazy core mirror, and a private one, made in prod
		lazy := upstream.Spec{Name: "lazy", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "json"}}, FetchMode: store.FetchLazy, Visibility: store.Public}
		priv := upstream.Spec{Name: "priv", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "inet"}}}
		pub := upstream.Spec{Name: "pub", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "parquet"}}, Visibility: store.Public, DuckDBVersions: []string{"v2.0.0"}}
		comm := upstream.Spec{Name: "comm", Kind: store.UpstreamCommunity, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "h3"}}, Visibility: store.Public}
		pt := upstream.Spec{Name: "pt", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "*"}}, Mode: store.ModePullThrough, Visibility: store.Public}
		repo := en.spec(store.UpstreamEntry{Name: "acl"})
		repo.Visibility = store.Public
		for _, sp := range []upstream.Spec{lazy, priv, pub, comm, pt, repo} {
			follow := "prod"
			if sp.Name == "comm" || sp.Name == "pt" || sp.Name == "acme-repo" {
				follow = "other"
			}
			if _, err := en.addIn(sp, follow); err != nil {
				t.Fatal(err)
			}
		}
		for name, want := range map[string]string{"lazy": "eager mirror", "priv": "public", "acme-nope": "none of", "comm": "duckdb-core",
			"pt": "eager mirror", "acme-repo": "duckdb-core"} {
			if _, err := en.ten.CreatePassthrough(ctx, admin, "acme", "auto-"+name, name); !errors.Is(err, store.ErrInvalid) ||
				!strings.Contains(err.Error(), want) {
				t.Fatalf("a passthrough channel following %s: %v", name, err)
			}
		}
		ch, err := en.ten.CreatePassthrough(ctx, admin, "acme", "autoload", "pub")
		if err != nil || ch.Kind != store.ChannelPassthrough {
			t.Fatalf("a passthrough channel following pub: %+v %v", ch, err)
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "autoload", []string{"v2.0.0"}, nil)
			return err
		})
		if fs, err := en.rel.Follows(ctx, admin, "acme", "autoload"); err != nil || len(fs) != 1 || fs[0].Source != "upstream:pub" {
			t.Fatalf("its one follow: %+v %v", fs, err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "autoload", "upstream:core", ""); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a second follow: %v", err)
		}
		// its builds, placed with DuckDB's signature
		pq := signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "parquet_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "parquet", pq)
		if _, err := en.up.Sync(ctx, admin, "pub", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		code, body, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/parquet.duckdb_extension")
		if code != 200 || string(body) != string(pq) {
			t.Fatalf("the passthrough channel serves %d (%d bytes)", code, len(body))
		}
		// spec 0053 phase 5b-6 (P25): what makes pub unfit proceeds; the follow stays, the channel
		// serves nothing and its tenant is told, each time it stops or starts fitting
		serves := func(want int) {
			t.Helper()
			if code, _, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/parquet.duckdb_extension"); code != want {
				t.Fatalf("the passthrough channel serves %d, want %d", code, want)
			}
		}
		for _, c := range []struct {
			unfit func() error
			fit   func() error
		}{
			{func() error { _, err := en.up.Set(ctx, admin, "pub", store.Private, "", 0); return err },
				func() error { _, err := en.up.Set(ctx, admin, "pub", store.Public, "", 0); return err }},
			{func() error { _, err := en.up.SetFetchMode(ctx, admin, "pub", store.FetchLazy, 0); return err },
				func() error { _, err := en.up.SetFetchMode(ctx, admin, "pub", store.FetchEager, 0); return err }},
		} {
			unfit, fit := len(en.tenantEvents(t, "follow.unfit")), len(en.tenantEvents(t, "follow.fit"))
			if err := c.unfit(); err != nil {
				t.Fatalf("pub made unfit: %v", err)
			}
			serves(404)
			if fs, err := en.rel.Follows(ctx, admin, "acme", "autoload"); err != nil || len(fs) != 1 || fs[0].Source != "upstream:pub" {
				t.Fatalf("the follow while unfit: %+v %v", fs, err)
			}
			if evs := en.tenantEvents(t, "follow.unfit"); len(evs) != unfit+1 || !strings.Contains(evs[0].Data, "upstream:pub") ||
				!strings.Contains(evs[0].Data, "serves nothing") || evs[0].Subject != "channel:autoload" {
				t.Fatalf("follow.unfit: %+v", evs)
			}
			if err := c.fit(); err != nil {
				t.Fatalf("pub made fit again: %v", err)
			}
			serves(200)
			if evs := en.tenantEvents(t, "follow.fit"); len(evs) != fit+1 || evs[0].Subject != "channel:autoload" {
				t.Fatalf("follow.fit: %+v", evs)
			}
		}
		// spec 0053 phase 4c (review): pub removed, the channel serves nothing and follows nothing;
		// it follows another public core mirror again (a second follow, a manual one, a private
		// upstream refused), which takes the names once it brings their builds (phase 4d, the owner's:
		// a removed source's rule counts as none; nothing succeeds it)
		if err := en.up.Remove(ctx, admin, "pub", 0); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/parquet.duckdb_extension"); code != 404 {
			t.Fatalf("a passthrough channel without its upstream serves %d", code)
		}
		pub2 := pub
		pub2.Name = "pub2"
		if _, err := en.add(pub2); err != nil {
			t.Fatal(err)
		}
		for src, mode := range map[string]string{"upstream:priv": "", "upstream:pub2": store.RuleManual, ownLabel: ""} {
			if _, err := en.rel.SetFollow(ctx, admin, "acme", "autoload", src, mode); !errors.Is(err, store.ErrInvalid) {
				t.Fatalf("a passthrough channel following %s %q: %v", src, mode, err)
			}
		}
		if v, err := en.rel.SetFollow(ctx, admin, "acme", "autoload", "upstream:pub2", ""); err != nil || v.Mode != store.RuleAuto {
			t.Fatalf("following pub2: %+v %v", v, err)
		}
		if code, _, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/parquet.duckdb_extension"); code != 404 {
			t.Fatalf("parquet before pub2 brought it: %d", code)
		}
		if _, err := en.up.Sync(ctx, admin, "pub2", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		if code, body, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/parquet.duckdb_extension"); code != 200 || string(body) != string(pq) {
			t.Fatalf("pub2 took parquet: %d (%d bytes)", code, len(body))
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "autoload", "parquet"); err != nil || v.Source != "upstream:pub2" || v.Mode != store.RuleFollow {
			t.Fatalf("parquet's rule: %+v %v", v, err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "autoload", "upstream:pub2", ""); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("its follow set again: %v", err)
		}
	})
}

// Core and community versions are often commit hashes, which kista does not order (spec 0053 phase
// 4b): an upstream's build that arrived later is the newer, whatever its version's string. A hash
// sorting lower than the one served replaces it, in a signed channel (current) and in a passthrough
// channel; a version yanked in the signed channel is not placed there again.
func TestUpstreamOrderByArrival(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		first := signed(t, en.key, cpp("f0e1d2c", "v2.0.0"), 1, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", first)
		h := en.passthrough(t, "json") // core, made in the passthrough channel mirror
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:core", ""); err != nil {
			t.Fatal(err)
		}
		if r := en.syncCore(t); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the first run: %+v", r)
		}
		placePass(en) // prod: the placement pass's (spec 0053 phase 5b-6, P22)
		second := signed(t, en.key, cpp("0a1b2c3", "v2.0.0"), 2, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", second)
		if r := en.syncCore(t); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the second run: %+v", r)
		}
		placePass(en) // prod: the placement pass's (spec 0053 phase 5b-6, P22)
		current := func(ch string) string {
			var cur store.Candidate
			for _, r := range en.channelReleases(t, ch, "json") {
				if r.State == store.ReleaseActive && r.Seq > cur.Seq {
					cur = r
				}
			}
			return cur.PackageVersion
		}
		if got := current("prod"); got != "0a1b2c3" {
			t.Fatalf("prod's current version: %q", got)
		}
		code, body, _ := fetch(t, h, "GET", "/acme/mirror/v2.0.0/linux_amd64/json.duckdb_extension")
		if code != 200 || string(body) != string(second) {
			t.Fatalf("the passthrough channel serves %d (%d bytes): not the later build", code, len(body))
		}
		v, err := en.rel.Source(ctx, admin, "acme", "prod", "json")
		if err != nil || v.Current != "0a1b2c3" || v.Newest != "0a1b2c3" {
			t.Fatalf("prod's rule: %+v %v", v, err)
		}
		// yanked in prod, the later hash is not placed again by the pass
		for _, r := range en.channelReleases(t, "prod", "json") {
			if r.PackageVersion == "0a1b2c3" {
				if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "json", r.ID, release.Yank, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
		(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, true)
		if rs := en.channelReleases(t, "prod", "json"); len(rs) != 2 {
			t.Fatalf("prod after the pass: %+v", rs)
		}
	})
}

// Registering a DuckDB version grows every matrix without a list of its own (spec 0053 phase 4b): it
// is refused, naming them, when an upstream would pass the matrix cap (phase 5b-6, P23: per
// upstream, no tenant's sum); an upstream given its own list is not counted; a development build
// grows a repository upstream's only.
func TestAddVersionAtCaps(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		sp := en.spec(store.UpstreamEntry{Name: "a"}, store.UpstreamEntry{Name: "b"})
		if _, err := en.add(sp); err != nil {
			t.Fatal(err)
		}
		core := upstream.Spec{Name: "core", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "json"}}}
		if _, err := en.add(core); err != nil {
			t.Fatal(err)
		}
		was := store.CurrentCeilings()
		c := was
		c.UpstreamCells = 5
		store.SetCeilings(c)
		defer store.SetCeilings(was)
		_, err := en.ten.AddVersion(ctx, admin, "v2.2.0", "release", nil)
		if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "acme-repo (6 cells)") || strings.Contains(err.Error(), "core") {
			t.Fatalf("a version past an upstream's cap: %v", err)
		}
		if known, _ := en.st.DuckDBVersionKnown(ctx, "v2.2.0"); known {
			t.Fatal("the version was registered")
		}
		// a development build grows the repository upstream only: core takes none
		if _, err := en.ten.AddVersion(ctx, admin, "eb0d9df1a2", "dev", nil); !errors.Is(err, store.ErrInvalid) || strings.Contains(err.Error(), "core") {
			t.Fatalf("a development build: %v", err)
		}
		// its own list: not counted; the version is registered, and the others' mirrors are due
		if _, err := en.up.SetDuckDBVersions(ctx, admin, "acme-repo", []string{"v2.0.0"}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.ten.AddVersion(ctx, admin, "v2.2.0", "release", nil); err != nil {
			t.Fatalf("with its own list: %v", err)
		}
	})
}

// Spec 0053 phase 5b-6 (P22, the coordinator's review): a first install of a lazy mirror's cell is
// answered 200 or 503, never 404, while its build is coming or already landed. A run lands the cells
// someone asked for and places them in no signed channel; a request's retry meanwhile is coming (a
// cell the run's lease holds, or one it landed), and its offer places the landed cell in the asking
// channel from the catalogue, so a later retry is served (DuckDB's retries, each awaited: no fixed
// sleep decides the outcome). b's later body, of a
// version sorting lower, is the newer once the pass places it (its cell's record orders the
// upstream's versions).
func TestLazyFirstInstall(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := lazySetup(t, en)
		en.ask(t, u, "v2.0.0", "linux_amd64", "b")
		en.ask(t, u, "v2.0.0", "linux_amd64", "c")
		miss := func(name string) release.Miss {
			return release.Miss{TenantID: en.tenantID(t), UpstreamID: u.ID, ChannelID: en.chID(t, "prod"), DuckDBVersion: "v2.0.0",
				Platform: "linux_amd64", Name: name, Principal: "user:alice", Lazy: true}
		}
		served := func(name string) bool {
			t.Helper()
			return en.snapshot(t, "prod").Flat("v2.0.0", "linux_amd64", name, release.Everything) != nil
		}
		// a request's answer and its offer, as serving makes them: coming, then fetched
		retry := func(name string) bool {
			t.Helper()
			p := en.puller()
			coming, err := p.Ask(ctx, true, miss(name))
			if err != nil {
				t.Fatal(err)
			}
			p.Offer(miss(name))
			p.Drain(ctx)
			return coming
		}
		// an install: requests until one is served, each a 503 meanwhile (a 404 fails it), as DuckDB
		// retries, within a deadline
		install := func(name string) bool {
			t.Helper()
			for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) { // a slow engine's bound, not a timing
				if served(name) {
					return true
				}
				if !retry(name) {
					return false // answered 404
				}
			}
			return false
		}
		gate := make(chan struct{})
		en.repo.mu.Lock()
		en.repo.gate[cellPath("v2.0.0", "linux_amd64", "c")] = gate
		en.repo.mu.Unlock()
		free := sync.OnceFunc(func() { close(gate) })
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.MakeDue(ctx, u.ID) })
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			en.run.Once(ctx) // no placement pass
		}()
		defer func() { free(); <-done }() // a failure below does not leave the run waiting
		<-en.repo.hit
		deadline := time.Now().Add(time.Minute) // a slow engine's bound, not a timing
		for en.cell(t, "b").Outcome != store.CellLanded && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if en.cell(t, "b").Outcome != store.CellLanded || len(en.releases(t, "b")) != 0 {
			t.Fatalf("b while the run downloads c: %s, %+v (the run places in no signed channel)", en.cell(t, "b").Outcome, en.releases(t, "b"))
		}
		// c: the run's lease holds it, coming; b: landed, coming, and the offer places it
		if !retry("c") {
			t.Fatal("c while the run holds its lease: not coming")
		}
		if !install("b") {
			t.Fatalf("b landed by the run: coming and placed by a retry's offer: %+v", en.releases(t, "b"))
		}
		free()
		<-done
		if served("c") {
			t.Fatal("c placed by the run")
		}
		if !install("c") {
			t.Fatalf("c landed by the run: %+v", en.releases(t, "c"))
		}
		// b's cell brings another body, of a version sorting lower: the newer once placed
		en.repo.put("v2.0.0", "linux_amd64", "b", signed(t, en.key, cpp("0.9", "v2.0.0"), 2, "b_duckdb_cpp_init"))
		en.runDue(t, u)
		newest := false
		for _, r := range en.releases(t, "b") {
			newest = newest || r.PackageVersion == "0.9" && r.State == store.ReleaseActive
		}
		if !newest {
			t.Fatalf("b's new body: %+v", en.releases(t, "b"))
		}
	})
}

// Spec 0053 phase 5b-6 (the coordinator's review): tenants asking for one lazy cell are each served
// on their retry. acme's ask fetches it and places it in acme's channel; beta's first request is
// coming, and its offer places it in beta's channel (unchanged: remembered for beta's channel only),
// so gamma's, a third tenant's, is coming and placed too, not refused for upstreams.negative_ttl.
func TestLazyTenantsServed(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := lazySetup(t, en)
		p := en.puller() // one replica's puller for every request: its memory is shared
		for i, tenant := range []string{"acme", "beta", "gamma"} {
			if tenant != "acme" {
				en.tenant(t, tenant)
				if _, err := en.rel.SetFollow(ctx, admin, tenant, "prod", store.SourceUpstreamPrefix+u.Name, ""); err != nil {
					t.Fatal(err)
				}
			}
			tn, err := en.st.GetTenant(ctx, tenant)
			if err != nil {
				t.Fatal(err)
			}
			ch, err := en.st.GetChannel(ctx, tenant, "prod")
			if err != nil {
				t.Fatal(err)
			}
			m := release.Miss{TenantID: tn.ID, UpstreamID: u.ID, ChannelID: ch.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
				Name: "b", Principal: "user:" + tenant, Lazy: true}
			if coming, err := p.Ask(ctx, true, m); err != nil || !coming {
				t.Fatalf("%s's first request (%d before it): %v %v", tenant, i, coming, err)
			}
			p.Offer(m)
			p.Drain(ctx)
			if ch, err = en.st.GetChannel(ctx, tenant, "prod"); err != nil { // its release version moved
				t.Fatal(err)
			}
			snap, err := (&release.Snapshots{Store: en.st}).Get(ctx, ch)
			if err != nil {
				t.Fatal(err)
			}
			if snap.Flat("v2.0.0", "linux_amd64", "b", release.Everything) == nil {
				t.Fatalf("%s's retry is not served", tenant)
			}
		}
		if gets, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "b")); gets < 1 {
			t.Fatalf("b fetched %d times", gets)
		}
	})
}

// Spec 0053 phase 4d (the owner's: succession is removed): an upstream followed in prod without the
// name takes nothing when an entry adds it; its run lands the name's build, and prod's follow then
// takes it, whose rule named a removed upstream (counted as none), with a release of its own: the
// removed one's (yanked) is not given to it.
func TestNoSuccessionByEntry(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.put("v2.0.0", "linux_amd64", "acl", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "acl_duckdb_cpp_init"))
		if _, err := en.add(en.spec(store.UpstreamEntry{Name: "acl"})); err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		first := en.releases(t, "acl")
		if len(first) != 1 {
			t.Fatalf("the first release: %+v", first)
		}
		if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "acl", first[0].ID, release.Yank, 0); err != nil {
			t.Fatal(err)
		}
		if err := en.up.Remove(ctx, admin, "acme-repo", 0); err != nil {
			t.Fatal(err)
		}
		u, err := en.add(en.spec(store.UpstreamEntry{Name: "other"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.PutEntry(ctx, admin, "acme-repo", store.UpstreamEntry{Name: "acl"}); err != nil {
			t.Fatal(err)
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Source == "upstream:acme-repo" {
			t.Fatalf("taken at the entry: %+v %v", v, err)
		}
		if rs := en.releases(t, "acl"); len(rs) != 1 || rs[0].Source == store.UpstreamSource(u.ID) {
			t.Fatalf("after the entry: %+v", rs)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] < 1 {
			t.Fatalf("the run: %+v", r)
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "acl"); err != nil || v.Source != "upstream:acme-repo" || v.Mode != store.RuleFollow {
			t.Fatalf("after the run: %+v %v", v, err)
		}
		rs := en.releases(t, "acl")
		if len(rs) != 2 || !slices.ContainsFunc(rs, func(r store.Candidate) bool {
			return r.ID == first[0].ID && r.State == store.ReleaseYanked && r.Source != store.UpstreamSource(u.ID)
		}) || !slices.ContainsFunc(rs, func(r store.Candidate) bool {
			return r.Source == store.UpstreamSource(u.ID) && r.State == store.ReleaseActive
		}) {
			t.Fatalf("the releases: %+v", rs)
		}
	})
}

// Spec 0053 phase 4d (the owner's): a name a mirror's "*" discovers whose rule names a removed
// upstream is taken by the channel's follow of the mirror once its build lands, with a release of
// its own; the removed one's release keeps its source.
func TestNoSuccessionByDiscovery(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.kista()
		en.repo.put("v2.0.0", "linux_amd64", "geo", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "geo_duckdb_cpp_init"))
		en.repo.mu.Lock()
		en.repo.names = []string{"geo"}
		en.repo.mu.Unlock()
		if _, err := en.add(en.spec(store.UpstreamEntry{Name: "geo"})); err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		first := en.releases(t, "geo")
		if len(first) != 1 {
			t.Fatalf("the first release: %+v", first)
		}
		if err := en.up.Remove(ctx, admin, "acme-repo", 0); err != nil {
			t.Fatal(err)
		}
		u, err := en.add(en.spec(store.UpstreamEntry{Name: "*"}))
		if err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts["discovered"] != 1 {
			t.Fatalf("the run: %+v", r)
		}
		v, err := en.rel.Source(ctx, admin, "acme", "prod", "geo")
		if err != nil || v.Source != "upstream:acme-repo" {
			t.Fatalf("the rule: %+v %v", v, err)
		}
		rs := en.releases(t, "geo")
		if len(rs) != 2 || !slices.ContainsFunc(rs, func(r store.Candidate) bool {
			return r.ID == first[0].ID && r.Source != store.UpstreamSource(u.ID)
		}) {
			t.Fatalf("the releases: %+v", rs)
		}
	})
}

// The placement pass places into a passthrough channel: one created to follow a duckdb-core upstream
// whose builds landed before it existed takes them at the pass's next look (spec 0053 phase 4b).
func TestPassthroughPlacedByPass(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		file := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", file)
		h := en.passthrough(t) // DuckDB's core repository is the fake one; core is made in mirror, listing nothing
		pub := upstream.Spec{Name: "pub", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "json"}}, Visibility: store.Public}
		if _, err := en.add(pub); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.Sync(ctx, admin, "pub", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		if _, err := en.ten.CreatePassthrough(ctx, admin, "acme", "autoload", "pub"); err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "autoload", []string{"v2.0.0"}, nil)
			return err
		})
		if code, _, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/json.duckdb_extension"); code != 404 {
			t.Fatalf("before the pass: %d", code)
		}
		(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, false)
		code, body, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/json.duckdb_extension")
		if code != 200 || string(body) != string(file) {
			t.Fatalf("after the pass: %d (%d bytes)", code, len(body))
		}
	})
}

// A lazy mirror's miss in a channel that follows it once another channel's fetch landed the build:
// the asking channel places it (spec 0053 phase 4b), from the catalogue, asking the source nothing
// (phase 5b-6, the coordinator's review: the run keeps the cell current). A follow's set and removal
// renew the channel's snapshot at once. The worker fetches nothing for a channel whose rule of the
// name names another source, nor for another tenant's miss.
func TestLazyAskPlacesFromCatalogue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := lazySetup(t, en)
		other, err := en.st.GetChannel(ctx, "acme", "other")
		if err != nil {
			t.Fatal(err)
		}
		miss := func(channelID, tenantID string) release.Miss {
			return release.Miss{TenantID: tenantID, UpstreamID: u.ID, ChannelID: channelID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
				Name: "b", Lazy: true}
		}
		p := en.puller()
		p.Offer(miss(en.chID(t, "prod"), en.tenantID(t)))
		p.Drain(ctx)
		if rs := en.channelReleases(t, "prod", "b"); len(rs) != 1 {
			t.Fatalf("prod after its ask: %+v", rs)
		}
		if rs := en.channelReleases(t, "other", "b"); len(rs) != 0 {
			t.Fatalf("other, which does not follow it: %+v", rs)
		}
		// the snapshot follows the follow, at once
		snaps := &release.Snapshots{Store: en.st}
		offered := func(name string) bool {
			c, err := en.st.GetChannel(ctx, "acme", "other")
			if err != nil {
				t.Fatal(err)
			}
			snap, err := snaps.Get(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			return snap.PullThroughFor("v2.0.0", "linux_amd64", name) != nil
		}
		if offered("b") {
			t.Fatal("offered before the follow")
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		if !offered("b") || !offered("c") {
			t.Fatal("not offered after the follow")
		}
		before, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "b"))
		p.Offer(miss(other.ID, en.tenantID(t)))
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "b")); g != before {
			t.Fatalf("other's ask asked the source %d times", g-before)
		}
		if rs := en.channelReleases(t, "other", "b"); len(rs) != 1 {
			t.Fatalf("other after its ask, from the catalogue: %+v", rs)
		}
		if err := en.rel.RemoveFollow(ctx, admin, "acme", "other", "upstream:acme-repo"); err != nil {
			t.Fatal(err)
		}
		// b keeps the rule the follow wrote (a rule of the name selects the upstream); c had none
		if !offered("b") || offered("c") {
			t.Fatal("offered after the follow's removal")
		}
		// a rule of other naming another source: the worker fetches nothing for it
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", ""); err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "acme", "other", "c", ownLabel, store.RuleManual)
			return err
		})
		before, _ = en.repo.count(cellPath("v2.0.0", "linux_amd64", "c"))
		cm := miss(other.ID, en.tenantID(t))
		cm.Name = "c"
		p = en.puller()
		p.Offer(cm)
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "c")); g != before {
			t.Fatal("fetched for a channel whose rule names another source")
		}
		// another tenant's miss, its channel following none of the server's upstreams: nothing fetched
		// (spec 0053 phase 5b-6: the upstream is the server's; a channel's follow or rule admits)
		beta := en.tenant(t, "beta")
		cm = miss(en.chIDIn(t, "beta", "prod"), beta.ID)
		cm.Name = "c"
		p.Offer(cm)
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.0.0", "linux_amd64", "c")); g != before {
			t.Fatal("fetched for another tenant's miss")
		}
	})
}

// An upstream's versions are ordered per channel cell (spec 0053 phase 4b): in a cell (DuckDB
// version, platform) the version whose body the upstream's own cell of it holds is the newer, so a
// DuckDB line served on its own builds (an LTS's patch beside a newer line's version; a development
// build's ids) is placed in its cell, whatever the other lines hold.
func TestUpstreamOrderPerCell(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		const dev = "eb0d9df1a2"
		must(t, func() error {
			_, err := en.ten.AddVersion(ctx, admin, dev, "dev", nil)
			return err
		})
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "prod", []string{"v2.1.0", dev}, nil) // v2.0.0 it serves
			return err
		})
		sp := en.spec(store.UpstreamEntry{Name: "json"}) // the server's matrix: v2.0.0, v2.1.0 and the development build
		sp.Visibility = store.Public
		if _, err := en.add(sp); err != nil {
			t.Fatal(err)
		}
		h := serve.NewHandler(en.st, en.ks, en.blob, serve.Options{MaxDownloads: 8, MaxDownloadsPerClient: 8, MinRate: 1024,
			WriteIdleTimeout: 10 * time.Second, Log: slog.New(slog.DiscardHandler), PublicURL: "https://kista.example",
			Auths: &auth.TenantAuths{Store: en.st}, Snapshots: &release.Snapshots{Store: en.st}})
		h.SetReady(true)
		pad := 0
		put := func(duckdb, ver string) []byte {
			pad++
			f := signed(t, en.key, cpp(ver, duckdb), pad, "json_duckdb_cpp_init")
			en.repo.put(duckdb, "linux_amd64", "json", f)
			return f
		}
		serves := func(duckdb string, want []byte) {
			t.Helper()
			code, body, _ := fetch(t, h, "GET", "/acme/prod/"+duckdb+"/linux_amd64/json.duckdb_extension")
			if code != 200 || len(body) != len(want) || !bytes.Equal(body[:len(body)-256], want[:len(want)-256]) {
				t.Fatalf("prod's %s cell serves %d (%d bytes), not the build its upstream cell holds", duckdb, code, len(body))
			}
		}
		// aaa for every line
		aaa := map[string][]byte{"v2.0.0": put("v2.0.0", "aaa"), "v2.1.0": put("v2.1.0", "aaa"), dev: put(dev, "aaa")}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 3 {
			t.Fatalf("the first run: %+v", r)
		}
		for v, f := range aaa {
			serves(v, f)
		}
		// the LTS line's patch: bbb held for v2.0.0, aaa still for v2.1.0
		bbb := put("v2.0.0", "bbb")
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the LTS run: %+v", r)
		}
		serves("v2.0.0", bbb)
		serves("v2.1.0", aaa["v2.1.0"])
		// the development build's own id: ccc for it alone, then ddd for v2.1.0 alone
		ccc := put(dev, "ccc")
		en.sync(t, false)
		serves(dev, ccc)
		serves("v2.0.0", bbb)
		ddd := put("v2.1.0", "ddd")
		en.sync(t, false)
		serves("v2.1.0", ddd)
		serves(dev, ccc)
		serves("v2.0.0", bbb)
		// and the pass agrees: nothing older is placed back
		(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, true)
		serves("v2.0.0", bbb)
		serves("v2.1.0", ddd)
		serves(dev, ccc)
	})
}

// The worker asks as the snapshot offers (spec 0053 phase 4b: one rule): the first upstream the
// channel follows that lists the name for the cell decides, the cell's DuckDB version one of its
// matrix. An earlier followed eager mirror whose own list lacks the version does not decide it.
func TestAskPastAnEagerFollow(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		early := en.spec(store.UpstreamEntry{Name: "b"})
		early.Name, early.DuckDBVersions = "early", []string{"v2.0.0"}
		if _, err := en.addIn(early, "other"); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:early", ""); err != nil {
			t.Fatal(err)
		}
		u := lazySetup(t, en) // followed by prod after early
		prod, err := en.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		snap, err := (&release.Snapshots{Store: en.st}).Get(ctx, prod)
		if err != nil {
			t.Fatal(err)
		}
		if p := snap.PullThroughFor("v2.1.0", "linux_amd64", "b"); p == nil || p.UpstreamID != u.ID {
			t.Fatalf("v2.1.0's offer: %+v", p)
		}
		if p := snap.PullThroughFor("v2.0.0", "linux_amd64", "b"); p != nil {
			t.Fatalf("v2.0.0 is early's, eager: %+v", p)
		}
		before, _ := en.repo.count(cellPath("v2.1.0", "linux_amd64", "b"))
		p := en.puller()
		p.Offer(release.Miss{TenantID: en.tenantID(t), UpstreamID: u.ID, ChannelID: prod.ID, DuckDBVersion: "v2.1.0", Platform: "linux_amd64",
			Name: "b", Lazy: true})
		p.Drain(ctx)
		if g, _ := en.repo.count(cellPath("v2.1.0", "linux_amd64", "b")); g != before+1 {
			t.Fatalf("the worker asked the source %d times", g-before)
		}
		placed := false
		for _, r := range en.channelReleases(t, "prod", "b") {
			placed = placed || r.Slot == "v2.1.0" && r.Source == store.UpstreamSource(u.ID)
		}
		if !placed {
			t.Fatalf("prod after the ask: %+v", en.channelReleases(t, "prod", "b"))
		}
	})
}

// An upstream's own list takes a development build for a repository upstream only (spec 0053 phase
// 4b: DuckDB's repositories publish nothing for one), on add and when set.
func TestOwnListDevelopmentBuild(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		const dev = "eb0d9df1a2"
		must(t, func() error {
			_, err := en.ten.AddVersion(ctx, admin, dev, "dev", nil)
			return err
		})
		core := upstream.Spec{Name: "core", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "json"}}, DuckDBVersions: []string{"v2.0.0", dev}}
		if _, err := en.addIn(core, "other"); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "development build") {
			t.Fatalf("a core upstream's development build: %v", err)
		}
		core.DuckDBVersions = []string{"v2.0.0"}
		if _, err := en.addIn(core, "other"); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.SetDuckDBVersions(ctx, admin, "core", []string{dev}, 0); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("set on a core upstream: %v", err)
		}
		repo := en.spec(store.UpstreamEntry{Name: "acl"})
		repo.DuckDBVersions = []string{"v2.0.0", dev}
		if u, err := en.add(repo); err != nil || len(u.DuckDBVersions) != 2 {
			t.Fatalf("a repository upstream's development build: %+v %v", u, err)
		}
	})
}

// Spec 0053 phase 4c (review): a passthrough channel recovered onto an upstream that lists a subset
// of the removed one's names. A name its follow takes later (an entry added to the upstream) takes
// over the rule naming the removed upstream, with its release, and the channel serves it, and later
// versions of it; a name an administrator points at the upstream by hand keeps mode follow (the
// follow places it), never manual. (Discovery cannot reach it: a duckdb-core upstream takes no "*".)
func TestPassthroughRecoveryLaterNames(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		file := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", file)
		h := en.passthrough(t, "json")
		pub := upstream.Spec{Name: "pub", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "parquet"}, {Name: "inet"}}, Visibility: store.Public, DuckDBVersions: []string{"v2.0.0"}}
		if _, err := en.add(pub); err != nil {
			t.Fatal(err)
		}
		if _, err := en.ten.CreatePassthrough(ctx, admin, "acme", "autoload", "pub"); err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "autoload", []string{"v2.0.0"}, nil)
			return err
		})
		pq := signed(t, en.key, cpp("1.0", "v2.0.0"), 2, "parquet_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "parquet", pq)
		in := signed(t, en.key, cpp("1.0", "v2.0.0"), 3, "inet_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "inet", in)
		sync := func(name string) {
			t.Helper()
			if _, err := en.up.Sync(ctx, admin, name, false); err != nil {
				t.Fatal(err)
			}
			en.run.Once(ctx)
		}
		served := func(name string) (int, []byte) {
			t.Helper()
			code, body, _ := fetch(t, h, "GET", "/acme/autoload/v2.0.0/linux_amd64/"+name+".duckdb_extension")
			return code, body
		}
		sync("pub")
		for name, want := range map[string][]byte{"parquet": pq, "inet": in} {
			if code, body := served(name); code != 200 || string(body) != string(want) {
				t.Fatalf("%s through pub: %d", name, code)
			}
		}
		if err := en.up.Remove(ctx, admin, "pub", 0); err != nil {
			t.Fatal(err)
		}
		// pub2 lists json only; the channel follows it
		pub2 := upstream.Spec{Name: "pub2", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "json"}}, Visibility: store.Public, DuckDBVersions: []string{"v2.0.0"}}
		if _, err := en.addIn(pub2, "other"); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "autoload", "upstream:pub2", ""); err != nil {
			t.Fatal(err)
		}
		if code, _ := served("parquet"); code != 404 {
			t.Fatalf("parquet, pub2 not listing it: %d", code)
		}
		// inet pointed at pub2 by hand: mode follow, the follow's rule
		if v, err := en.rel.SetSource(ctx, admin, "acme", "autoload", "inet", "upstream:pub2", ""); err != nil || v.Mode != store.RuleFollow {
			t.Fatalf("inet's rule set by hand: %+v %v", v, err)
		}
		// parquet and inet added to pub2: the follow takes parquet over, with its release; inet is placed by its rule
		for _, n := range []string{"parquet", "inet"} {
			if _, err := en.up.PutEntry(ctx, admin, "pub2", store.UpstreamEntry{Name: n}); err != nil {
				t.Fatal(err)
			}
		}
		sync("pub2")
		if v, err := en.rel.Source(ctx, admin, "acme", "autoload", "parquet"); err != nil || v.Source != "upstream:pub2" || v.Mode != store.RuleFollow {
			t.Fatalf("parquet's rule taken over: %+v %v", v, err)
		}
		for name, want := range map[string][]byte{"parquet": pq, "inet": in} {
			if code, body := served(name); code != 200 || string(body) != string(want) {
				t.Fatalf("%s through pub2: %d", name, code)
			}
		}
		// a later version of parquet: placed by the follow's rule
		pq2 := signed(t, en.key, cpp("1.1", "v2.0.0"), 4, "parquet_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "parquet", pq2)
		sync("pub2")
		if code, body := served("parquet"); code != 200 || string(body) != string(pq2) {
			t.Fatalf("parquet 1.1 through pub2: %d", code)
		}
	})
}

// Spec 0053 phase 5b-6 (the coordinator's review): a lazy cell the server holds is served from the
// catalogue while its upstream is unreachable: acme's ask lands it, the repository then closes, and
// beta's and gamma's first requests are coming and their offers place the build, asking the source
// nothing; the cell keeps its body.
func TestLazyServedWhileUpstreamDown(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u := lazySetup(t, en)
		mk := func(tenant string) (release.Miss, store.Channel) {
			t.Helper()
			tn, err := en.st.GetTenant(ctx, tenant)
			if err != nil {
				t.Fatal(err)
			}
			ch, err := en.st.GetChannel(ctx, tenant, "prod")
			if err != nil {
				t.Fatal(err)
			}
			return release.Miss{TenantID: tn.ID, UpstreamID: u.ID, ChannelID: ch.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64",
				Name: "b", Principal: "user:" + tenant, Lazy: true}, ch
		}
		served := func(tenant string) bool {
			t.Helper()
			_, ch := mk(tenant)
			snap, err := (&release.Snapshots{Store: en.st}).Get(ctx, ch)
			if err != nil {
				t.Fatal(err)
			}
			return snap.Flat("v2.0.0", "linux_amd64", "b", release.Everything) != nil
		}
		p := en.puller()
		m, _ := mk("acme")
		if c, err := p.Ask(ctx, true, m); err != nil || !c {
			t.Fatalf("acme's first request: %v %v", c, err)
		}
		p.Offer(m)
		p.Drain(ctx)
		if !served("acme") {
			t.Fatal("acme's retry is not served")
		}
		body := en.cell(t, "b").BodyHash
		for _, tn := range []string{"beta", "gamma"} {
			en.tenant(t, tn)
			if _, err := en.rel.SetFollow(ctx, admin, tn, "prod", store.SourceUpstreamPrefix+u.Name, ""); err != nil {
				t.Fatal(err)
			}
		}
		en.repo.srv.Close() // the upstream unreachable
		q := en.puller()    // another replica's: no key read yet
		for _, tn := range []string{"beta", "gamma"} {
			m, _ := mk(tn)
			if c, err := q.Ask(ctx, true, m); err != nil || !c {
				t.Fatalf("%s's first request: %v %v", tn, c, err)
			}
			q.Offer(m)
			q.Drain(ctx)
			if !served(tn) {
				t.Fatalf("%s's retry is not served from the catalogue", tn)
			}
		}
		if c := en.cell(t, "b"); c.BodyHash != body || c.Outcome != store.CellLanded {
			t.Fatalf("the cell: %+v", c)
		}
	})
}
